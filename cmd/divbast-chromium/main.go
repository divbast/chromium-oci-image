// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Command divbast-chromium is the image's PID 1: it serves the Chrome
// DevTools Protocol on port 3000, starting one sandboxed Chromium per
// connection.
//
// Usage:
//
//	divbast-chromium serve            check Chromium's sandbox, then serve on :3000
//	divbast-chromium health           check the launcher, as the HEALTHCHECK does
//	divbast-chromium version          print Chromium's version
//	divbast-chromium seccomp-profile  print the seccomp profile the image needs
//
// serve reads its settings from the environment, reads Chromium's
// version, and starts one headless Chromium to see a renderer start in
// its seccomp-bpf sandbox. Without that it exits 1, in one line naming
// the profile. It then takes a connection on any path as a websocket,
// after checking, in order, its token, its options and that a browser
// slot is free, and relays it to a Chromium of its own, which stops when
// the connection ends. A status endpoint on 127.0.0.1:3001 reports the
// version and how the last Chromium start went, for health. On SIGTERM
// or SIGINT it stops taking connections, closes those it has, stops
// every Chromium, and exits 0.
//
// health prints nothing when the launcher is healthy, and one line saying
// what is wrong when it is not.
//
// Exit codes:
//
//	0  served until stopped, healthy, or printed
//	1  a setting, the sandbox, a listener or health failed
//	2  the command line is wrong
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	chromiumoci "github.com/divbast/chromium-oci-image"
	"github.com/divbast/chromium-oci-image/internal/browser"
	"github.com/divbast/chromium-oci-image/internal/status"
)

// The launcher's ports: the app's, on every address, and the status
// endpoint's, on loopback alone. The status port is a first value, to be
// confirmed.
const (
	appPort    = 3000
	statusPort = 3001
)

// healthWithin bounds health, under the HEALTHCHECK's 10 s timeout.
const healthWithin = 8 * time.Second

// config is what run uses that the tests change.
type config struct {
	// getenv looks a setting up.
	getenv func(string) string
	// chromium is Chromium's binary.
	chromium string
	// appAddr and statusAddr are where serve listens.
	appAddr, statusAddr string
	// statusURL is the status endpoint's /healthz, which health asks, and
	// proc is the /proc whose socket tables it reads for appPort.
	statusURL, proc string
	appPort         int
	// start starts one browser.
	start startFunc
	// stopWithin bounds a stop.
	stopWithin time.Duration
	// listening, when set, is told the addresses serve listens on.
	listening func(app, status string)
}

// image is the configuration the image runs with.
func image() config {
	return config{
		getenv:     os.Getenv,
		chromium:   browser.Chromium,
		appAddr:    fmt.Sprintf(":%d", appPort),
		statusAddr: fmt.Sprintf("127.0.0.1:%d", statusPort),
		statusURL:  fmt.Sprintf("http://127.0.0.1:%d/healthz", statusPort),
		proc:       "/proc",
		appPort:    appPort,
		start:      startChromium,
		stopWithin: stopWithin,
	}
}

func main() {
	// One line each, with no time: the engine's log adds that
	log.SetFlags(0)
	cfg := image()
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr, &cfg))
}

// usage is the line a wrong command line gets.
const usage = "usage: divbast-chromium serve|health|version|seccomp-profile"

// run runs the command args name, and returns its exit code.
func run(ctx context.Context, args []string, stdout, stderr io.Writer, cfg *config) int {
	if len(args) != 1 {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "serve":
		return serve(ctx, stderr, cfg)
	case "health":
		hctx, cancel := context.WithTimeout(ctx, healthWithin)
		defer cancel()
		err := status.Check(hctx, status.Probe{
			StatusURL: cfg.statusURL,
			Version:   func(ctx context.Context) (string, error) { return browser.Version(ctx, cfg.chromium) },
			Proc:      cfg.proc,
			Port:      cfg.appPort,
		})
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	case "version":
		v, err := browser.Version(ctx, cfg.chromium)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "divbast-chromium: Chromium's version could not be read:", err)
			return 1
		}
		_, _ = fmt.Fprintln(stdout, v)
		return 0
	case "seccomp-profile":
		if _, err := stdout.Write(chromiumoci.SeccompProfile); err != nil {
			return 1
		}
		return 0
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return 2
}
