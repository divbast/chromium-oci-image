// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package browser

import (
	"bufio"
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

	"github.com/divbast/chromium-oci-image/internal/supervise"
)

// Xvfb's screen when the connection and the settings give no window
// size: the size Xvfb gives its screen by default.
const defaultScreenW, defaultScreenH = 1280, 1024

// firstDisplay is the first display number taken, as xvfb-run's.
const firstDisplay = 99

// displays hands out X display numbers, one per headful Chromium. dir is
// where X servers keep their lock files and sockets: /tmp.
type displays struct {
	dir  string
	mu   sync.Mutex
	used map[int]bool
}

func newDisplays(dir string) *displays {
	return &displays{dir: dir, used: make(map[int]bool)}
}

// take takes the first display from 99 upward that is not in use here,
// and whose socket and lock file no X server left.
func (d *displays) take() (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for n := firstDisplay; n < firstDisplay+1<<16; n++ {
		if d.used[n] || exists(d.socket(n)) || exists(d.lock(n)) {
			continue
		}
		d.used[n] = true
		return n, nil
	}
	return 0, errors.New("browser: no X display number is free")
}

// release gives display n back, once its Xvfb has ended, removing the
// lock file and socket an Xvfb that was killed leaves.
func (d *displays) release(n int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	_ = os.Remove(d.lock(n))
	_ = os.Remove(d.socket(n))
	delete(d.used, n)
}

func (d *displays) socket(n int) string {
	return filepath.Join(d.dir, ".X11-unix", "X"+strconv.Itoa(n))
}

func (d *displays) lock(n int) string {
	return filepath.Join(d.dir, ".X"+strconv.Itoa(n)+"-lock")
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// startXvfb starts an Xvfb on display n, w by h, that listens on no TCP
// port and lets in only clients with the cookie it writes to the
// profile's Xauthority, with its framebuffer in the profile, and waits
// until it takes clients. Xvfb compiles its keyboard map through /bin/sh,
// which the image does not have: the library xkbexec names, preloaded
// into Xvfb alone, runs xkbcomp for it.
func (l *launcher) startXvfb(ctx context.Context, deadline <-chan time.Time,
	profile string, n, w, h int,
) (*supervise.Process, string, error) {
	cookie, err := newCookie()
	if err != nil {
		return nil, "", fmt.Errorf("browser: %w", err)
	}
	host, err := os.Hostname()
	if err != nil {
		return nil, "", fmt.Errorf("browser: %w", err)
	}
	auth := filepath.Join(profile, "Xauthority")
	if err = os.WriteFile(auth, xauthority(host, n, cookie), 0o600); err != nil {
		return nil, "", fmt.Errorf("browser: %w", err)
	}
	r, wr, err := os.Pipe()
	if err != nil {
		return nil, "", fmt.Errorf("browser: %w", err)
	}
	defer func() { _ = r.Close() }()
	argv := []string{
		l.xvfb, ":" + strconv.Itoa(n),
		"-screen", "0", strconv.Itoa(w) + "x" + strconv.Itoa(h) + "x24",
		"-nolisten", "tcp",
		"-auth", auth,
		"-fbdir", profile,
		"+extension", "RANDR",
		// Xvfb writes the display's number here once clients can connect
		"-displayfd", "1",
	}
	proc, err := supervise.Start(argv, []string{"LD_PRELOAD=" + l.xkbexec}, wr, os.Stderr)
	_ = wr.Close()
	if err != nil {
		return nil, "", fmt.Errorf("browser: Xvfb could not be started: %w", err)
	}
	ready := make(chan bool, 1)
	go func() {
		line, err := bufio.NewReader(r).ReadString('\n')
		ready <- err == nil && strings.TrimSpace(line) == strconv.Itoa(n)
	}()
	fail := func(err error) (*supervise.Process, string, error) {
		l.stop(proc)
		return nil, "", err
	}
	select {
	case ok := <-ready:
		if !ok {
			return fail(errors.New("browser: Xvfb ended before it took clients"))
		}
		return proc, auth, nil
	case <-deadline:
		return fail(errors.New("browser: Xvfb did not take clients within the start timeout"))
	case <-ctx.Done():
		return fail(fmt.Errorf("browser: the start was given up: %w", ctx.Err()))
	}
}

// stop sends SIGTERM to the process group of each of ps at once, and,
// once the one grace has passed, SIGKILL to each group whose leader has
// not ended, and returns once all of ps have been collected.
func (l *launcher) stop(ps ...*supervise.Process) {
	began := time.Now()
	killed := false
	defer func() {
		fmt.Fprintf(os.Stderr, "divbast-chromium: MEASURE browser stop took %s killed=%t\n", time.Since(began), killed)
	}()
	for _, p := range ps {
		p.Signal(syscall.SIGTERM)
	}
	grace := time.NewTimer(l.grace)
	defer grace.Stop()
wait:
	for _, p := range ps {
		select {
		case <-p.Done():
		case <-grace.C:
			break wait
		}
	}
	for _, p := range ps {
		select {
		case <-p.Done():
		default:
			killed = true
			p.Signal(syscall.SIGKILL)
		}
		<-p.Done()
	}
}
