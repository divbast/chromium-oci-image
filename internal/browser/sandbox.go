// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package browser

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/divbast/chromium-oci-image/internal/options"
	"github.com/divbast/chromium-oci-image/internal/settings"
	"github.com/divbast/chromium-oci-image/internal/supervise"
)

// Chromium is Debian's Chromium binary, as the image ships it.
const Chromium = chromium

// ErrNoSandbox is CheckSandbox's error when Chromium ended, or failed to
// start, with no renderer in its seccomp-bpf sandbox.
var ErrNoSandbox = errors.New("browser: no renderer started in Chromium's seccomp-bpf sandbox")

// rendererSandbox is what Chromium logs, at --v=1, once a renderer's
// seccomp-bpf sandbox is on. That sandbox starts only inside the
// namespace sandbox, so the line shows both are on.
const rendererSandbox = "Activated seccomp-bpf sandbox for process type: renderer"

// sandboxPage is the page the sandbox check loads: no network is needed.
const sandboxPage = "data:text/html,<p>sandbox</p>"

// drainWithin bounds how long the check reads what Chromium still logs
// once it has stopped it: a process that left its group may hold the
// pipe open.
const drainWithin = time.Second

// tailLines is how many of the last lines Chromium logged CheckSandbox
// returns, and maxTailLine the most bytes of each it keeps.
const (
	tailLines   = 20
	maxTailLine = 2048
)

// CheckSandbox starts bin once, headless, as Start starts Chromium, its
// traffic going to the egress filter at proxyAddr, with one page and
// logging on, and returns a nil error once a renderer logs that its
// seccomp-bpf sandbox is on; it then stops it. It returns ErrNoSandbox
// when Chromium ends, or cannot start, with no such line; and another
// error when s's start timeout passes first, or ctx ends. What Chromium
// logged goes nowhere: the last tailLines lines of it are returned, each
// cut to maxTailLine bytes, for an error to be read with. It leaves no
// process and no profile behind.
func CheckSandbox(ctx context.Context, bin string, s settings.Settings, proxyAddr string) (tail []string, err error) {
	l := &launcher{bin: bin, grace: StopGrace}
	return l.checkSandbox(ctx, s, proxyAddr)
}

func (l *launcher) checkSandbox(ctx context.Context, s settings.Settings, proxyAddr string) (tail []string, err error) {
	deadline := time.NewTimer(s.StartTimeout)
	defer deadline.Stop()
	profile, err := os.MkdirTemp(l.tmp, profilePattern)
	if err != nil {
		return nil, fmt.Errorf("browser: %w", err)
	}
	defer removeProfile(profile)
	home := filepath.Join(profile, "home")
	if err = os.Mkdir(home, 0o700); err != nil {
		return nil, fmt.Errorf("browser: %w", err)
	}
	env := []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
	}
	args := append(argv(l.bin, options.Options{}, profile, proxyAddr),
		"--enable-logging=stderr", "--v=1", "--dump-dom", sandboxPage)
	r, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("browser: %w", err)
	}
	defer func() { _ = r.Close() }()
	p, err := supervise.Start(args, env, nil, w)
	_ = w.Close()
	if err != nil {
		return nil, fmt.Errorf("%w: Chromium could not be started: %w", ErrNoSandbox, err)
	}
	found := make(chan struct{})
	drained := make(chan struct{})
	lines := &lastLines{}
	go func() {
		defer close(drained)
		watch(r, lines, found)
	}()

	var result error
	select {
	case <-found:
	case <-p.Done():
		// What it logged last may still be in the pipe
		select {
		case <-found:
		case <-drained:
		case <-time.After(drainWithin):
		}
		select {
		case <-found:
		default:
			result = fmt.Errorf("%w: Chromium ended, %s", ErrNoSandbox, describe(p.Status()))
		}
	case <-deadline.C:
		result = fmt.Errorf("browser: Chromium logged no renderer in its sandbox within %s", s.StartTimeout)
	case <-ctx.Done():
		result = fmt.Errorf("browser: the sandbox check was given up: %w", ctx.Err())
	}
	l.stop(p)
	select {
	case <-drained:
	case <-time.After(drainWithin):
	}
	return lines.get(), result
}

// lastLines keeps the last tailLines lines it is given.
type lastLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *lastLines) add(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.lines) == tailLines {
		l.lines = l.lines[1:]
	}
	l.lines = append(l.lines, line)
}

func (l *lastLines) get() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

// watch reads r to its end, however long a line is, so Chromium never
// blocks on a full pipe; keeps each line in lines, cut to maxTailLine
// bytes; and closes found the first time a line holds rendererSandbox.
func watch(r io.Reader, lines *lastLines, found chan<- struct{}) {
	br := bufio.NewReaderSize(r, maxTailLine)
	seen := false
	var line []byte
	full := false // the line so far is cut short already
	for {
		chunk, err := br.ReadSlice('\n')
		chunk = bytes.TrimSuffix(chunk, []byte("\n"))
		if !seen && bytes.Contains(chunk, []byte(rendererSandbox)) {
			seen = true
			close(found)
		}
		if !full {
			line = append(line, chunk[:min(len(chunk), maxTailLine-len(line))]...)
			full = len(line) == maxTailLine
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case err == nil || len(line) > 0:
			lines.add(strings.ToValidUTF8(string(line), "?"))
		}
		line, full = line[:0], false
		if err != nil {
			return
		}
	}
}

// describe says how a process ended.
func describe(ws syscall.WaitStatus) string {
	if ws.Signaled() {
		return "killed by " + ws.Signal().String()
	}
	return fmt.Sprintf("exit status %d", ws.ExitStatus())
}

// versionPattern is chromium --version's one line: the name, the dotted
// version, and the space Debian's build leaves after it.
var versionPattern = regexp.MustCompile(`\AChromium (\d+\.\d+\.\d+\.\d+) ?\n?\z`)

// versionWithin bounds chromium --version.
const versionWithin = 10 * time.Second

// Version runs bin --version, and returns the dotted version it prints,
// such as 156.0.8078.114. It refuses any output but one Chromium version.
func Version(ctx context.Context, bin string) (string, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return "", fmt.Errorf("browser: %w", err)
	}
	defer func() { _ = r.Close() }()
	p, err := supervise.Start([]string{bin, "--version"}, nil, w, nil)
	_ = w.Close()
	if err != nil {
		return "", fmt.Errorf("chromium --version could not be started: %w", err)
	}
	read := make(chan []byte, 1)
	go func() {
		out, _ := io.ReadAll(io.LimitReader(r, 4096))
		read <- out
	}()
	timer := time.NewTimer(versionWithin)
	defer timer.Stop()
	select {
	case <-p.Done():
	case <-timer.C:
		p.Signal(syscall.SIGKILL)
		<-p.Done()
		return "", fmt.Errorf("chromium --version did not end within %s", versionWithin)
	case <-ctx.Done():
		p.Signal(syscall.SIGKILL)
		<-p.Done()
		return "", ctx.Err()
	}
	var out []byte
	select {
	case out = <-read:
	case <-time.After(drainWithin):
	}
	if ws := p.Status(); !ws.Exited() || ws.ExitStatus() != 0 {
		return "", fmt.Errorf("chromium --version failed: %s", describe(ws))
	}
	m := versionPattern.FindSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("chromium --version printed %q, which is not a Chromium version", out)
	}
	return string(m[1]), nil
}
