// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package browser

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/divbast/chromium-oci-image/internal/options"
)

func TestArgvHeadful(t *testing.T) {
	t.Parallel()
	dir := fake(t, "port")
	o := options.Options{WindowW: 1280, WindowH: 720, Headful: true}
	b, err := launch(t, t.Context(), dir, StopGrace, o, testSettings())
	if err != nil {
		t.Fatal(err)
	}
	r := recorded(t, dir)
	x := recordedAs(t, dir, "record-xvfb.json")
	p := profileOf(t, r.Argv)
	auth := filepath.Join(p, "Xauthority")

	want := []string{
		filepath.Join(dir, "chromium"),
		"--disable-gpu",
		"--disable-dev-shm-usage",
		"--disk-cache-size=33554432",
		"--disable-crash-reporter",
		"--no-first-run",
		"--disable-quic",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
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
		"--disable-features=Translate,MediaRouter,DialMediaRouteProvider,OptimizationHints,NetworkTimeServiceQuerying,AimEnabled,PreconnectToSearch",
		"--gaia-url=https://gaia.invalid",
		"--component-updater=url-source=https://components.invalid",
		"--remote-debugging-address=127.0.0.1",
		"--remote-debugging-port=0",
		"--user-data-dir=" + p,
		"--proxy-server=http://" + proxyAddr,
		"--proxy-bypass-list=<-loopback>",
		"--window-size=1280,720",
		"about:blank",
	}
	if !slices.Equal(r.Argv, want) {
		t.Errorf("chromium's argv\n got %q\nwant %q", r.Argv, want)
	}
	wantEnv := []string{
		"HOME=" + filepath.Join(p, "home"),
		"XDG_CONFIG_HOME=" + filepath.Join(p, "home", ".config"),
		"XDG_CACHE_HOME=" + filepath.Join(p, "home", ".cache"),
		"DISPLAY=:99",
		"XAUTHORITY=" + auth,
	}
	if !slices.Equal(r.Env, wantEnv) {
		t.Errorf("chromium's env\n got %q\nwant %q", r.Env, wantEnv)
	}

	wantX := []string{
		filepath.Join(dir, "Xvfb"), ":99",
		"-screen", "0", "1280x720x24",
		"-nolisten", "tcp",
		"-nolisten", "local",
		"-auth", auth,
		"-fbdir", p,
		"+extension", "RANDR",
		"-displayfd", "1",
	}
	if !slices.Equal(x.Argv, wantX) {
		t.Errorf("Xvfb's argv\n got %q\nwant %q", x.Argv, wantX)
	}
	if want := []string{"LD_PRELOAD=" + xkbexecPath}; !slices.Equal(x.Env, want) {
		t.Errorf("Xvfb's env %q, want %q", x.Env, want)
	}

	fi, err := os.Stat(auth)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("Xauthority's mode is %v", fi.Mode().Perm())
	}
	data, err := os.ReadFile(auth) //nolint:gosec // G304: a file in the test's own temporary folder
	if err != nil {
		t.Fatal(err)
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	head := xauthority(host, 99, make([]byte, cookieLen))
	if len(data) != len(head) || !slices.Equal(data[:len(head)-cookieLen], head[:len(head)-cookieLen]) {
		t.Errorf("Xauthority is %x, want an entry for %q, display 99", data, host)
	}
	if b.DevToolsURL == "" {
		t.Error("no DevTools URL")
	}
}

// TestHeadfulScreenDefault: with no window size, Xvfb's screen is the
// size Xvfb gives one by default, and Chromium gets no --window-size.
func TestHeadfulScreenDefault(t *testing.T) {
	t.Parallel()
	dir := fake(t, "port")
	if _, err := launch(t, t.Context(), dir, StopGrace, options.Options{Headful: true}, testSettings()); err != nil {
		t.Fatal(err)
	}
	if x := recordedAs(t, dir, "record-xvfb.json"); !slices.Contains(x.Argv, "1280x1024x24") {
		t.Errorf("Xvfb's argv %q has no 1280x1024x24 screen", x.Argv)
	}
	for _, a := range recorded(t, dir).Argv {
		if strings.HasPrefix(a, "--window-size") || a == "--headless" {
			t.Errorf("chromium's argv has %q", a)
		}
	}
}

// TestHeadlessHasNoDisplay: a headless Chromium starts no Xvfb and gets no
// display.
func TestHeadlessHasNoDisplay(t *testing.T) {
	t.Parallel()
	dir := fake(t, "port")
	if _, err := launch(t, t.Context(), dir, StopGrace, options.Options{}, testSettings()); err != nil {
		t.Fatal(err)
	}
	recorded(t, dir)
	if _, err := os.Stat(filepath.Join(dir, "record-xvfb.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a headless start ran Xvfb: %v", err)
	}
}

// TestHeadfulStopEndsXvfb: Stop ends Chromium and its Xvfb, removes the
// profile, and gives the display back.
func TestHeadfulStopEndsXvfb(t *testing.T) {
	t.Parallel()
	dir := fake(t, "port")
	l := newLauncher(t, dir, StopGrace)
	b, err := l.start(t.Context(), options.Options{Headful: true}, testSettings(), proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	r := recorded(t, dir)
	x := recordedAs(t, dir, "record-xvfb.json")
	b.Stop()
	waitGone(t, r.Pid)
	waitGone(t, x.Pid)
	noProfile(t, profileOf(t, r.Argv))
	n, err := l.displays.take()
	if err != nil || n != 99 {
		t.Errorf("the display was not given back: took %d, %v", n, err)
	}
}

// TestHeadfulCrashEndsXvfb: a Chromium that crashes ends Done, and Stop
// then ends its Xvfb too.
func TestHeadfulCrashEndsXvfb(t *testing.T) {
	t.Parallel()
	dir := fake(t, "crash")
	b, err := launch(t, t.Context(), dir, StopGrace, options.Options{Headful: true}, testSettings())
	if err != nil {
		t.Fatal(err)
	}
	r := recorded(t, dir)
	x := recordedAs(t, dir, "record-xvfb.json")
	if err := os.WriteFile(filepath.Join(dir, "crash"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitDone(t, b)
	b.Stop()
	waitGone(t, r.Pid)
	waitGone(t, x.Pid)
	noProfile(t, profileOf(t, r.Argv))
}

// TestXvfbFails: an Xvfb that ends, or is not ready in the start timeout,
// or whose client leaves meanwhile, fails the start before Chromium runs,
// and leaves no process, profile or display behind.
func TestXvfbFails(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, mode string
		cancel     bool
		want       error
	}{
		{"Xvfb ends", "exit", false, nil},
		{"Xvfb not ready", "noready", false, nil},
		{"client gone", "noready", true, context.Canceled},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := fake(t, "port")
			if err := os.WriteFile(filepath.Join(dir, "xvfbmode"), []byte(c.mode), 0o600); err != nil {
				t.Fatal(err)
			}
			l := newLauncher(t, dir, StopGrace)
			s := testSettings()
			s.StartTimeout = 300 * time.Millisecond
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if c.cancel {
				s.StartTimeout = waitFor
				go func() {
					recordedAs(t, dir, "record-xvfb.json")
					cancel()
				}()
			}
			b, err := l.start(ctx, options.Options{Headful: true}, s, proxyAddr)
			if err == nil || b != nil {
				t.Fatalf("got %v, %v; want an error", b, err)
			}
			if c.want != nil && !errors.Is(err, c.want) {
				t.Errorf("error %v, want %v", err, c.want)
			}
			x := recordedAs(t, dir, "record-xvfb.json")
			waitGone(t, x.Pid)
			if _, err := os.Stat(filepath.Join(dir, "record.json")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("chromium ran: %v", err)
			}
			if left, err := os.ReadDir(l.tmp); err != nil || len(left) != 0 {
				t.Errorf("left behind: %v %v", left, err)
			}
			if n, err := l.displays.take(); err != nil || n != 99 {
				t.Errorf("the display was not given back: took %d, %v", n, err)
			}
		})
	}
}

// TestHeadfulStopOneGrace: Stop sends SIGTERM to Chromium and its Xvfb
// together, and one grace covers both: two that ignore it are both
// killed once that one grace has passed, not one grace each.
func TestHeadfulStopOneGrace(t *testing.T) {
	t.Parallel()
	dir := fake(t, "ignoreterm")
	if err := os.WriteFile(filepath.Join(dir, "xvfbmode"), []byte("ignoreterm"), 0o600); err != nil {
		t.Fatal(err)
	}
	const grace = 500 * time.Millisecond
	l := newLauncher(t, dir, grace)
	b, err := l.start(t.Context(), options.Options{Headful: true}, testSettings(), proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	r := recorded(t, dir)
	x := recordedAs(t, dir, "record-xvfb.json")
	began := time.Now()
	b.Stop()
	if took := time.Since(began); took < grace || took >= grace+grace*4/5 {
		t.Errorf("Stop took %s, want a little over one grace of %s", took, grace)
	}
	waitGone(t, r.Pid)
	waitGone(t, x.Pid)
	noProfile(t, profileOf(t, r.Argv))
	if n, err := l.displays.take(); err != nil || n != 99 {
		t.Errorf("the display was not given back: took %d, %v", n, err)
	}
}
