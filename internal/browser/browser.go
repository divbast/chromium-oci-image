// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package browser starts one sandboxed Chromium per connection, in a
// profile of its own under /tmp, and stops it: its whole process group,
// then its profile.
//
// Chromium runs with both of its sandbox layers, always. Its flags are
// fixed here, beside the few a connection may choose, and its environment
// is HOME and the XDG folders under its profile, and nothing else: the
// launcher's own environment, the token's variable with it, never reaches
// it. Its traffic goes to the egress filter, loopback's included.
package browser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/divbast/chromium-oci-image/internal/options"
	"github.com/divbast/chromium-oci-image/internal/settings"
	"github.com/divbast/chromium-oci-image/internal/supervise"
)

// StopGrace is how long Chromium has to end after SIGTERM before Stop
// kills its process group. It is a first value, to be confirmed by
// measurement.
const StopGrace = 3 * time.Second

// chromium is Debian's Chromium binary. /usr/bin/chromium is a shell
// script, and the image has no shell.
const chromium = "/usr/lib/chromium/chromium"

// pollEvery is how often a start looks for Chromium's DevTools port file.
const pollEvery = 25 * time.Millisecond

// profilePattern names a profile folder, for os.MkdirTemp.
const profilePattern = "chromium-*"

// errHeadful refuses headful mode, which is not built yet.
var errHeadful = errors.New("browser: headful mode is not available yet")

// Browser is one running Chromium.
type Browser struct {
	// DevToolsURL is the browser's DevTools websocket, on 127.0.0.1.
	DevToolsURL string

	proc    *supervise.Process
	profile string
	grace   time.Duration
	once    sync.Once
}

// Start starts a Chromium for one connection, with o's choices, under s's
// start timeout, its traffic going through the egress filter at
// proxyAddr, and returns once Chromium's DevTools websocket is open. It
// fails if Chromium ends first, or has not opened it in time; and if ctx
// ends first, as when the client leaves, with ctx's error. A start that
// fails leaves no process and no profile behind.
//
// ctx bounds the start alone: the Chromium runs until Stop.
func Start(ctx context.Context, o options.Options, s settings.Settings, proxyAddr string) (*Browser, error) {
	return launcher{bin: chromium, grace: StopGrace}.start(ctx, o, s, proxyAddr)
}

// launcher is what Start uses that the tests change: the binary, the stop
// grace and the folder profiles are made in, os.TempDir() when empty.
type launcher struct {
	bin   string
	grace time.Duration
	tmp   string
}

func (l launcher) start(ctx context.Context, o options.Options, s settings.Settings, proxyAddr string) (*Browser, error) {
	if o.Headful {
		return nil, errHeadful
	}
	profile, err := os.MkdirTemp(l.tmp, profilePattern)
	if err != nil {
		return nil, fmt.Errorf("browser: %w", err)
	}
	home := filepath.Join(profile, "home")
	if err = os.Mkdir(home, 0o700); err != nil {
		removeProfile(profile)
		return nil, fmt.Errorf("browser: %w", err)
	}
	env := []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
	}
	// Chromium's log lines go to the container's log, where the boot
	// check and the suite read each renderer's sandbox line
	proc, err := supervise.Start(argv(l.bin, o, profile, proxyAddr), env, os.Stderr, os.Stderr)
	if err != nil {
		removeProfile(profile)
		return nil, fmt.Errorf("browser: Chromium could not be started: %w", err)
	}
	b := &Browser{proc: proc, profile: profile, grace: l.grace}
	url, err := b.waitPort(ctx, s.StartTimeout)
	if err != nil {
		b.Stop()
		return nil, err
	}
	b.DevToolsURL = url
	return b, nil
}

// argv is Chromium's command line. None of the flags a connection may
// choose can add another: each value is one argument, after its own flag.
func argv(bin string, o options.Options, profile, proxyAddr string) []string {
	a := []string{
		bin,
		"--headless",
		"--disable-gpu",
		"--disable-dev-shm-usage",
		"--disable-crash-reporter",
		"--no-first-run",
		"--disable-quic",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--remote-debugging-address=127.0.0.1",
		"--remote-debugging-port=0",
		"--user-data-dir=" + profile,
		"--proxy-server=http://" + proxyAddr,
		// Chromium sends loopback's traffic past its proxy unless told
		// not to: this sends it to the egress filter too, which refuses it
		"--proxy-bypass-list=<-loopback>",
	}
	if o.WindowW > 0 && o.WindowH > 0 {
		a = append(a, "--window-size="+strconv.Itoa(o.WindowW)+","+strconv.Itoa(o.WindowH))
	}
	if o.UserAgent != "" {
		a = append(a, "--user-agent="+o.UserAgent)
	}
	if o.Lang != "" {
		a = append(a, "--lang="+o.Lang)
	}
	return a
}

// waitPort waits for Chromium to write DevToolsActivePort into its
// profile, and returns the websocket URL it names.
func (b *Browser) waitPort(ctx context.Context, timeout time.Duration) (string, error) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	path := filepath.Join(b.profile, "DevToolsActivePort")
	for {
		// Read first, so a port written just before Chromium ends counts
		if url, ok := readPort(path); ok {
			return url, nil
		}
		select {
		case <-tick.C:
		case <-b.proc.Done():
			if url, ok := readPort(path); ok {
				return url, nil
			}
			return "", errors.New("browser: Chromium ended before it opened its DevTools port")
		case <-deadline.C:
			return "", fmt.Errorf("browser: Chromium did not open its DevTools port within %s", timeout)
		case <-ctx.Done():
			return "", fmt.Errorf("browser: the start was given up: %w", ctx.Err())
		}
	}
}

// readPort reads Chromium's DevToolsActivePort: the port on the first
// line, the browser's websocket path on the second. A file not yet
// written in full does not read.
func readPort(path string) (string, bool) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: a file in the profile the launcher made
	if err != nil {
		return "", false
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) < 2 {
		return "", false
	}
	port, err := strconv.Atoi(lines[0])
	if err != nil || port < 1 || port > 65535 || !strings.HasPrefix(lines[1], "/devtools/browser/") {
		return "", false
	}
	return "ws://127.0.0.1:" + strconv.Itoa(port) + lines[1], true
}

// Done is closed once Chromium has ended, by itself, by a crash or by
// Stop, and what was left of its process group has been killed.
func (b *Browser) Done() <-chan struct{} { return b.proc.Done() }

// Stop sends SIGTERM to Chromium's process group, SIGKILL once StopGrace
// has passed, waits for Chromium to be collected, and removes its
// profile. It returns once all of that is done; a second Stop does
// nothing more.
func (b *Browser) Stop() {
	b.once.Do(func() {
		b.proc.Signal(syscall.SIGTERM)
		grace := time.NewTimer(b.grace)
		defer grace.Stop()
		select {
		case <-b.proc.Done():
		case <-grace.C:
			b.proc.Signal(syscall.SIGKILL)
			<-b.proc.Done()
		}
		removeProfile(b.profile)
	})
}

// removeProfile removes a profile, trying again a few times: a process of
// the group may still be writing to it in the moment it is killed.
func removeProfile(profile string) {
	for range 5 {
		if err := os.RemoveAll(profile); err == nil {
			return
		}
		time.Sleep(pollEvery)
	}
	_ = os.RemoveAll(profile)
}
