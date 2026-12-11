// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package browser

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCheckSandboxPasses: a Chromium that logs a renderer's seccomp-bpf
// line passes, it ran with
// the launcher's flags, headless, plus those that log the line and load
// one page, and nothing is left behind.
func TestCheckSandboxPasses(t *testing.T) {
	t.Parallel()
	dir := fake(t, "sandbox")
	if _, err := newLauncher(t, dir, StopGrace).checkSandbox(t.Context(), testSettings(), proxyAddr); err != nil {
		t.Fatalf("checkSandbox = %v, want nil", err)
	}
	r := recorded(t, dir)
	p := profileOf(t, r.Argv)
	want := []string{
		filepath.Join(dir, "chromium"),
		"--headless",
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
		"--enable-logging=stderr",
		"--v=1",
		"--dump-dom",
		sandboxPage,
	}
	if !slices.Equal(r.Argv, want) {
		t.Errorf("argv\n got %q\nwant %q", r.Argv, want)
	}
	waitGone(t, r.Pid)
	noProfile(t, p)
}

// TestCheckSandboxLongLine: a line longer than any buffer neither stops
// the check nor blocks Chromium, and is kept cut short.
func TestCheckSandboxLongLine(t *testing.T) {
	t.Parallel()
	dir := fake(t, "longline")
	tail, err := newLauncher(t, dir, StopGrace).checkSandbox(t.Context(), testSettings(), proxyAddr)
	if err != nil {
		t.Fatalf("checkSandbox = %v, want nil", err)
	}
	if len(tail) == 0 || tail[0] != strings.Repeat("x", maxTailLine) {
		t.Errorf("the long line was not kept, cut to %d bytes: %d lines", maxTailLine, len(tail))
	}
}

// TestCheckSandboxTail: what the check keeps of Chromium's stderr is its
// last tailLines lines, in order, without their line ends.
func TestCheckSandboxTail(t *testing.T) {
	t.Parallel()
	dir := fake(t, "manylines")
	tail, err := newLauncher(t, dir, StopGrace).checkSandbox(t.Context(), testSettings(), proxyAddr)
	if !errors.Is(err, ErrNoSandbox) {
		t.Fatalf("checkSandbox = %v, want ErrNoSandbox", err)
	}
	want := make([]string, 0, tailLines)
	for i := 50 - tailLines + 1; i <= 50; i++ {
		want = append(want, "line "+strconv.Itoa(i))
	}
	if !slices.Equal(tail, want) {
		t.Errorf("tail\n got %q\nwant %q", tail, want)
	}
}

// TestCheckSandboxRefuses: a Chromium that stops for want of a sandbox,
// one that ends with no renderer in its sandbox, and one that fails at
// once, each fail with ErrNoSandbox, leaving nothing behind.
func TestCheckSandboxRefuses(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"nosandbox", "quiet", "exit"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			dir := fake(t, mode)
			tail, err := newLauncher(t, dir, StopGrace).checkSandbox(t.Context(), testSettings(), proxyAddr)
			if !errors.Is(err, ErrNoSandbox) {
				t.Fatalf("checkSandbox = %v, want ErrNoSandbox", err)
			}
			if mode == "nosandbox" && (len(tail) != 1 || !strings.Contains(tail[0], "No usable sandbox!")) {
				t.Errorf("the tail is %q, want Chromium's own line", tail)
			}
			r := recorded(t, dir)
			waitGone(t, r.Pid)
			noProfile(t, profileOf(t, r.Argv))
		})
	}
}

// TestCheckSandboxTimeout: a Chromium that never logs the line is
// stopped once the start timeout has passed, and the check fails, but
// not with ErrNoSandbox: why it never came is not known.
func TestCheckSandboxTimeout(t *testing.T) {
	t.Parallel()
	dir := fake(t, "noport")
	s := testSettings()
	s.StartTimeout = 300 * time.Millisecond
	_, err := newLauncher(t, dir, 100*time.Millisecond).checkSandbox(t.Context(), s, proxyAddr)
	if err == nil || errors.Is(err, ErrNoSandbox) {
		t.Fatalf("checkSandbox = %v, want a timeout", err)
	}
	r := recorded(t, dir)
	waitGone(t, r.Pid)
	noProfile(t, profileOf(t, r.Argv))
}

// TestVersion reads Chromium's version from chromium --version, and
// refuses anything that is not exactly one Chromium version.
func TestVersion(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, out, want string
	}{
		{"debian", "Chromium 156.0.8078.114 \n", "156.0.8078.114"},
		{"no trailing space", "Chromium 156.0.8078.114\n", "156.0.8078.114"},
		{"short", "Chromium 156.0\n", ""},
		{"other browser", "Google Chrome 156.0.8078.114\n", ""},
		{"two lines", "Chromium 156.0.8078.114\nChromium 156.0.8078.115\n", ""},
		{"nothing", "", ""},
		{"missing", "-", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := fake(t, "port")
			if c.out != "-" {
				if err := os.WriteFile(filepath.Join(dir, "version"), []byte(c.out), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := Version(t.Context(), filepath.Join(dir, "chromium"))
			switch {
			case c.want == "" && err == nil:
				t.Errorf("Version = %q, want an error", got)
			case c.want != "" && (err != nil || got != c.want):
				t.Errorf("Version = %q, %v, want %q", got, err, c.want)
			}
		})
	}
}
