// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package browser

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockedBuffer is a buffer the sandbox check's reader and a test can use
// at once.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestCheckSandboxPasses: a Chromium that logs a renderer's seccomp-bpf
// line passes, its stderr goes on to the log as it came, it ran with
// the launcher's flags, headless, plus those that log the line and load
// one page, and nothing is left behind.
func TestCheckSandboxPasses(t *testing.T) {
	t.Parallel()
	dir := fake(t, "sandbox")
	var log lockedBuffer
	if err := newLauncher(t, dir, StopGrace).checkSandbox(t.Context(), testSettings(), proxyAddr, &log); err != nil {
		t.Fatalf("checkSandbox = %v, want nil", err)
	}
	r := recorded(t, dir)
	p := profileOf(t, r.Argv)
	want := []string{
		filepath.Join(dir, "chromium"),
		"--headless",
		"--disable-gpu",
		"--disable-dev-shm-usage",
		"--disable-crash-reporter",
		"--no-first-run",
		"--disable-quic",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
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
	if got := log.String(); !strings.Contains(got, "Failed to connect to the bus\n") ||
		!strings.Contains(got, rendererSandbox) {
		t.Errorf("the log has %q, want Chromium's stderr as it came", got)
	}
	waitGone(t, r.Pid)
	noProfile(t, p)
}

// TestCheckSandboxLongLine: a line longer than any buffer neither stops
// the check nor blocks Chromium.
func TestCheckSandboxLongLine(t *testing.T) {
	t.Parallel()
	dir := fake(t, "longline")
	var log lockedBuffer
	if err := newLauncher(t, dir, StopGrace).checkSandbox(t.Context(), testSettings(), proxyAddr, &log); err != nil {
		t.Fatalf("checkSandbox = %v, want nil", err)
	}
	if got := log.String(); !strings.Contains(got, strings.Repeat("x", 256<<10)+"\n") {
		t.Errorf("the long line did not reach the log whole")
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
			var log lockedBuffer
			err := newLauncher(t, dir, StopGrace).checkSandbox(t.Context(), testSettings(), proxyAddr, &log)
			if !errors.Is(err, ErrNoSandbox) {
				t.Fatalf("checkSandbox = %v, want ErrNoSandbox", err)
			}
			if mode == "nosandbox" && !strings.Contains(log.String(), "No usable sandbox!") {
				t.Errorf("the log has %q, want Chromium's own line", log.String())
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
	var log lockedBuffer
	err := newLauncher(t, dir, 100*time.Millisecond).checkSandbox(t.Context(), s, proxyAddr, &log)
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
