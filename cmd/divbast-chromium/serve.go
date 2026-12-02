// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/divbast/chromium-oci-image/internal/browser"
	"github.com/divbast/chromium-oci-image/internal/egress"
	"github.com/divbast/chromium-oci-image/internal/options"
	"github.com/divbast/chromium-oci-image/internal/pool"
	"github.com/divbast/chromium-oci-image/internal/settings"
	"github.com/divbast/chromium-oci-image/internal/status"
	"github.com/divbast/chromium-oci-image/internal/supervise"
)

// stopWithin bounds a stop: closing every connection and stopping every
// Chromium, each with its own grace, browser.StopGrace, all at once.
// With ten connections open on a heavy page, a stop took under one
// second on arm64, under Docker and rootless Podman, and no browser
// needed killing. 8 s stays under the engines' default 10 s before they
// kill.
const stopWithin = 8 * time.Second

// readHeaderWithin is how long a client has to send its request's head.
const readHeaderWithin = 10 * time.Second

// noSandbox is the line serve stops on when Chromium's sandbox cannot
// start.
const noSandbox = "divbast-chromium: Chromium's sandbox cannot start: run the container with " +
	"--security-opt seccomp=chromium-seccomp.json (print it with: divbast-chromium seccomp-profile)"

// startChromium starts the image's Chromium, as the launcher's start.
func startChromium(ctx context.Context, o options.Options, s settings.Settings, proxyAddr string) (devTools string, stop func(), err error) {
	b, err := browser.Start(ctx, o, s, proxyAddr)
	if err != nil {
		return "", nil, err
	}
	return b.DevToolsURL, b.Stop, nil
}

// serve is the serve command: the boot checks, then the launcher, until
// SIGTERM or SIGINT. It returns the exit code.
func serve(ctx context.Context, stderr io.Writer, cfg *config) int {
	logger := log.New(stderr, "", 0)
	ctx, stopSignals := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stopSignals()
	supervise.BecomeSubreaper()

	s, err := settings.Load(cfg.getenv)
	if err != nil {
		logger.Println("divbast-chromium:", err)
		return 1
	}
	version, err := browser.Version(ctx, cfg.chromium)
	if err != nil {
		logger.Println("divbast-chromium: Chromium's version could not be read:", err)
		return 1
	}
	if err = checkSandbox(ctx, cfg, s); err != nil {
		if ctx.Err() != nil {
			return 0
		}
		logger.Println(err)
		return 1
	}

	var lc net.ListenConfig
	appL, err := lc.Listen(ctx, "tcp", cfg.appAddr)
	if err != nil {
		logger.Printf("divbast-chromium: cannot listen on %s: %v", cfg.appAddr, err)
		return 1
	}
	statusL, err := lc.Listen(ctx, "tcp", cfg.statusAddr)
	if err != nil {
		_ = appL.Close()
		logger.Printf("divbast-chromium: cannot listen on %s: %v", cfg.statusAddr, err)
		return 1
	}
	st := status.New(version)
	h := newHandler(s, st, pool.NewPool(s), cfg.start, stderr)
	base := func(net.Listener) context.Context { return ctx }
	appSrv := &http.Server{Handler: h, ReadHeaderTimeout: readHeaderWithin, BaseContext: base}
	statusSrv := &http.Server{Handler: st.Handler(), ReadHeaderTimeout: readHeaderWithin, BaseContext: base}
	failed := make(chan error, 2)
	for _, srv := range []struct {
		s *http.Server
		l net.Listener
	}{{appSrv, appL}, {statusSrv, statusL}} {
		go func() {
			if err := srv.s.Serve(srv.l); !errors.Is(err, http.ErrServerClosed) {
				failed <- fmt.Errorf("divbast-chromium: stopped listening on %s: %w", srv.l.Addr(), err)
			}
		}()
	}
	logger.Printf("divbast-chromium: Chromium %s starts with its sandbox; serving the Chrome DevTools Protocol on %s", version, appL.Addr())
	if cfg.listening != nil {
		cfg.listening(appL.Addr().String(), statusL.Addr().String())
	}

	code := 0
	select {
	case <-ctx.Done():
	case err := <-failed:
		logger.Println(err)
		code = 1
	}
	if !stop(ctx, cfg.stopWithin, logger, h, appSrv, statusSrv) {
		code = 1
	}
	return code
}

// checkSandbox starts one Chromium, headless, its traffic going to an
// egress filter of its own, to see a renderer start in its seccomp-bpf
// sandbox. What that Chromium logs stays out of the log unless the check
// fails: its error is then the one line serve stops on, followed by the
// last lines Chromium logged, to tell why.
func checkSandbox(ctx context.Context, cfg *config, s settings.Settings) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	f, err := egress.New(s.AllowRestricted, nil, nil)
	if err != nil {
		return fmt.Errorf("divbast-chromium: the egress filter could not be made: %w", err)
	}
	addr, err := f.Listen(ctx)
	if err != nil {
		return fmt.Errorf("divbast-chromium: the egress filter could not be started: %w", err)
	}
	tail, err := browser.CheckSandbox(ctx, cfg.chromium, s, addr)
	switch {
	case errors.Is(err, browser.ErrNoSandbox):
		return withTail(noSandbox, tail)
	case err != nil:
		return withTail(fmt.Sprintf("divbast-chromium: Chromium's sandbox could not be checked: %v", err), tail)
	}
	return nil
}

// stop closes the listeners, then waits, within the bound, for every
// connection to close and its browser to stop, and the status endpoint
// last. It reports whether all of that was done within the bound.
func stop(ctx context.Context, within time.Duration, logger *log.Logger, h *handler, servers ...*http.Server) bool {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), within)
	defer cancel()
	ok := true
	// The app's server first: once it has shut down, no connection can
	// start, and those left are relays, whose context has ended
	if err := servers[0].Shutdown(sctx); err != nil {
		ok = false
	}
	if !h.wait(sctx) {
		ok = false
	}
	for _, srv := range servers[1:] {
		if err := srv.Shutdown(sctx); err != nil {
			ok = false
		}
	}
	if !ok {
		logger.Printf("divbast-chromium: stopping took longer than %s: some browsers may not have ended", within)
	}
	return ok
}

// withTail is line, followed by what Chromium logged last, a line each.
func withTail(line string, tail []string) error {
	return errors.New(strings.Join(append([]string{line}, tail...), "\n"))
}
