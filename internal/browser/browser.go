// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package browser starts one sandboxed Chromium per connection, in a
// profile of its own under /tmp, headless, or headful on an Xvfb of its
// own, and stops it: its whole process group, its Xvfb, then its profile.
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/divbast/chromium-oci-image/internal/options"
	"github.com/divbast/chromium-oci-image/internal/settings"
	"github.com/divbast/ci/supervise"
)

// StopGrace is how long Chromium has to end after SIGTERM before Stop
// kills its process group, and Xvfb's with it. The longest stop seen,
// with ten connections open on a heavy page, took 115 ms.
const StopGrace = 3 * time.Second

// The image's files the launcher runs: Debian's Chromium binary (its
// /usr/bin/chromium is a shell script, and the image has no shell), Xvfb,
// and the library preloaded into Xvfb that runs xkbcomp without a shell.
const (
	chromium = "/usr/lib/chromium/chromium"
	xvfb     = "/usr/bin/Xvfb"
	xkbexec  = "/usr/lib/divbast-chromium/xkbcomp-exec.so"
)

// xDir is where X servers keep their lock files and sockets.
const xDir = "/tmp"

// xDisplays are the display numbers this process's Xvfbs use.
var xDisplays = newDisplays(xDir)

// pollEvery is how often a start looks for Chromium's DevTools port file.
const pollEvery = 25 * time.Millisecond

// profilePattern names a profile folder, for os.MkdirTemp.
const profilePattern = "chromium-*"

// Browser is one running Chromium.
type Browser struct {
	// DevToolsURL is the browser's DevTools websocket, on 127.0.0.1.
	DevToolsURL string

	l       *launcher
	proc    *supervise.Process
	xvfb    *supervise.Process // nil when headless
	display int
	profile string
	once    sync.Once
}

// Start starts a Chromium for one connection, with o's choices, under s's
// start timeout, its traffic going through the egress filter at
// proxyAddr, and returns once Chromium's DevTools websocket is open.
// Headful, it first starts the Xvfb Chromium draws on, and waits until it
// takes clients. It fails if Chromium or its Xvfb ends first, or the two
// are not ready within the start timeout; and if ctx
// ends first, as when the client leaves, with ctx's error. A start that
// fails leaves no process and no profile behind.
//
// ctx bounds the start alone: the Chromium runs until Stop.
func Start(ctx context.Context, o options.Options, s settings.Settings, proxyAddr string) (*Browser, error) {
	l := &launcher{bin: chromium, xvfb: xvfb, xkbexec: xkbexec, grace: StopGrace, displays: xDisplays}
	return l.start(ctx, o, s, proxyAddr)
}

// launcher is what Start uses that the tests change: the binaries, the
// preload library, the stop grace, the folder profiles are made in,
// os.TempDir() when empty, and the display numbers.
type launcher struct {
	bin, xvfb, xkbexec string
	grace              time.Duration
	tmp                string
	displays           *displays
}

func (l *launcher) start(ctx context.Context, o options.Options, s settings.Settings, proxyAddr string) (*Browser, error) {
	deadline := time.NewTimer(s.StartTimeout)
	defer deadline.Stop()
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
	b := &Browser{l: l, profile: profile}
	if o.Headful {
		w, h := o.WindowW, o.WindowH
		if w == 0 || h == 0 {
			w, h = defaultScreenW, defaultScreenH
		}
		if b.display, err = l.displays.take(); err != nil {
			removeProfile(profile)
			return nil, err
		}
		var auth string
		b.xvfb, auth, err = l.startXvfb(ctx, deadline.C, profile, b.display, w, h)
		if err != nil {
			l.displays.release(b.display)
			removeProfile(profile)
			return nil, err
		}
		env = append(env, "DISPLAY=:"+strconv.Itoa(b.display), "XAUTHORITY="+auth)
	}
	// Chromium's log lines go to the container's log unchanged. They can
	// name the pages Chromium loads. A session's Chromium logs at its
	// default level, which leaves out each renderer's sandbox line: the
	// boot check reads that line once, from a Chromium of its own, and the
	// acceptance suite checks every renderer's sandbox in /proc instead
	// The first page is blank, rather than the search engine's start
	// page, which Chromium would load
	b.proc, err = supervise.Start(append(argv(l.bin, o, s, profile, proxyAddr), "about:blank"), env, os.Stderr, os.Stderr)
	if err != nil {
		b.Stop()
		return nil, fmt.Errorf("browser: Chromium could not be started: %w", err)
	}
	url, err := b.waitPort(ctx, deadline.C, s.StartTimeout)
	if err != nil {
		b.Stop()
		return nil, err
	}
	b.DevToolsURL = url
	return b, nil
}

// argv is Chromium's command line. None of the flags a connection may
// choose can add another: each value is one argument, after its own flag.
func argv(bin string, o options.Options, s settings.Settings, profile, proxyAddr string) []string {
	a := []string{
		bin,
		"--disable-gpu",
		"--disable-dev-shm-usage",
		// The HTTP cache lives in the profile, on /tmp, and Chromium sizes
		// it from the free space it sees: a session in the default
		// context, as pyppeteer opens pages, took about 150 MiB of /tmp
		// on a page of large images. 32 MiB holds it to about half that
		"--disk-cache-size=33554432",
		"--disable-crash-reporter",
		"--no-first-run",
		"--disable-quic",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		// Nothing goes out but what a client asks for: no component or
		// field-trial downloads, sync, pings, safe-browsing models,
		// metrics or crash uploads, default apps, translation, network
		// time, or media device discovery. These are the switches of
		// Playwright's own launch (chromiumSwitches) that stop background
		// traffic, and the few more an idle session was seen to need
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-component-extensions-with-background-pages",
		"--disable-default-apps",
		"--disable-domain-reliability",
		"--disable-sync",
		"--disable-client-side-phishing-detection",
		"--disable-field-trial-config",
		"--disable-breakpad",
		"--no-pings",
		"--no-default-browser-check",
		"--no-service-autorun",
		"--metrics-recording-only",
		"--disable-search-engine-choice-screen",
		// AimEnabled stops the AI Mode eligibility request to
		// www.google.com at start, and PreconnectToSearch the early
		// connection to the default search engine. Both reach out on
		// their own when the search engine is Google, which is
		// Chromium's own default
		"--disable-features=Translate,MediaRouter,DialMediaRouteProvider,OptimizationHints,NetworkTimeServiceQuerying,AimEnabled,PreconnectToSearch",
		// Two checks no switch turns off, Google sign-in's account list
		// and the components' update check, sent to names under
		// .invalid, which never resolve: the egress filter refuses them
		// without a lookup, so neither leaves the container
		"--gaia-url=https://gaia.invalid",
		"--component-updater=url-source=https://components.invalid",
		"--remote-debugging-address=127.0.0.1",
		"--remote-debugging-port=0",
		"--user-data-dir=" + profile,
		"--proxy-server=http://" + proxyAddr,
		// Chromium sends loopback's traffic past its proxy unless told
		// not to: this sends it to the egress filter too, which refuses it
		"--proxy-bypass-list=<-loopback>",
	}
	// Makes pages read navigator.webdriver as false. The feature behind it
	// is otherwise on: --headless and --remote-debugging-port=0 each turn
	// it on
	if s.HideWebdriver {
		a = append(a, "--disable-blink-features=AutomationControlled")
	}
	if !o.Headful {
		a = slices.Insert(a, 1, "--headless")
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
func (b *Browser) waitPort(ctx context.Context, deadline <-chan time.Time, timeout time.Duration) (string, error) {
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
		case <-deadline:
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

// Stop sends SIGTERM to the process groups of Chromium and of its Xvfb,
// if it has one, together, and SIGKILL to what is left once one
// StopGrace has passed; waits for both to be collected; gives the display
// back; then removes the profile. It returns once all of that is done; a
// second Stop does nothing more.
func (b *Browser) Stop() {
	b.once.Do(func() {
		var ps []*supervise.Process
		for _, p := range []*supervise.Process{b.proc, b.xvfb} {
			if p != nil {
				ps = append(ps, p)
			}
		}
		b.l.stop(ps...)
		if b.xvfb != nil {
			b.l.displays.release(b.display)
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
