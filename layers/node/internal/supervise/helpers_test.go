// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package supervise

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// waitFor bounds, in real time, every wait in these tests, so a test that
// goes wrong fails instead of hanging. Nothing waits for it to pass.
const waitFor = 10 * time.Second

// TestFakeNode is not a test. The tests run this binary again as the Node
// Run starts, and as the processes that Node starts, with FAKE_MODE naming
// what each does and FAKE_DIR a folder of the test's own.
func TestFakeNode(t *testing.T) {
	t.Parallel()
	mode := os.Getenv("FAKE_MODE")
	if mode == "" {
		return
	}
	os.Exit(fake(mode, os.Getenv("FAKE_DIR")))
}

// fake is a fake process's whole life, as mode says. A fake Node writes
// the file ready in dir once it is set up, and only then: the tests signal
// nothing before it exists.
func fake(mode, dir string) int {
	switch mode {
	case "stop":
		// Node as an app runs it, with a handler in place of its default
		// one, to record the signal: it exits 128 + 15 on SIGTERM, as
		// Node's default handler does. Any other signal it records, and
		// exits 2 on
		sig := notify(syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT)
		if !ready(dir, os.Getpid()) {
			return 2
		}
		s := <-sig
		if !write(filepath.Join(dir, "signal"), s.String()) || s != syscall.SIGTERM {
			return 2
		}
		return 143
	case "default":
		// Node left to the kernel's default action, which a SIGTERM kills
		if !ready(dir, os.Getpid()) {
			return 2
		}
		sleepForever()
	case "slow":
		// Started, and not set up for a while: SIGTERM, if it comes then,
		// kills it by the kernel's default action
		if !write(filepath.Join(dir, "started"), "") {
			return 2
		}
		time.Sleep(time.Second)
		sig := notify(syscall.SIGTERM)
		if !ready(dir, os.Getpid()) {
			return 2
		}
		<-sig
		return 143
	case "count":
		// Records every signal it gets for a while after the first, then
		// exits 143, as Node would have on the first
		sig := notify(syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT)
		if !ready(dir, os.Getpid()) {
			return 2
		}
		got := []string{(<-sig).String()}
		if !write(filepath.Join(dir, "first"), "") {
			return 2
		}
		for end := time.After(300 * time.Millisecond); ; {
			select {
			case s := <-sig:
				got = append(got, s.String())
				continue
			case <-end:
			}
			break
		}
		if !write(filepath.Join(dir, "signals"), strings.Join(got, ",")) {
			return 2
		}
		return 143
	case "exit0":
		return 0
	case "exit1":
		return 1
	case "deaf":
		signal.Ignore(syscall.SIGTERM)
		if !ready(dir, os.Getpid()) {
			return 2
		}
		sleepForever()
	case "orphan":
		// Starts a process that starts another and exits, so the last one
		// outlives its parent, and is ready once that parent has exited,
		// with the orphan's PID
		sig := notify(syscall.SIGTERM)
		if spawn("double-fork", dir).Run() != nil {
			return 2
		}
		pid, err := os.ReadFile(filepath.Join(dir, "orphan-pid")) //nolint:gosec // G304: the test's own folder
		if err != nil {
			return 2
		}
		n, err := strconv.Atoi(string(pid))
		if err != nil || !ready(dir, n) {
			return 2
		}
		<-sig
		return 143
	case "double-fork":
		leaf := spawn("sleep", dir)
		if leaf.Start() != nil || !write(filepath.Join(dir, "orphan-pid"), strconv.Itoa(leaf.Process.Pid)) {
			return 2
		}
		return 0
	case "sleep":
		sleepForever()
	}
	return 2
}

func notify(sigs ...os.Signal) <-chan os.Signal {
	c := make(chan os.Signal, 1)
	signal.Notify(c, sigs...)
	return c
}

// spawn is this binary as a fake process in mode, with its parent's
// environment.
func spawn(mode, dir string) *exec.Cmd {
	cmd := exec.CommandContext(context.Background(), os.Args[0], "-test.run=^TestFakeNode$") //nolint:gosec // G204: the test binary itself
	// exec.Cmd takes the last of two values, so the parent's own go
	cmd.Env = []string{"FAKE_MODE=" + mode, "FAKE_DIR=" + dir}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "FAKE_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	return cmd
}

// ready writes the file ready, holding pid, which a test reads.
func ready(dir string, pid int) bool {
	return write(filepath.Join(dir, "ready"), strconv.Itoa(pid))
}

// write writes text to path whole or not at all, by a rename, so no reader
// sees half of it.
func write(path, text string) bool {
	if os.WriteFile(path+".tmp", []byte(text), 0o600) != nil { //nolint:gosec // G703: the test's own folder, which the test names
		return false
	}
	return os.Rename(path+".tmp", path) == nil //nolint:gosec // G703: the test's own folder, which the test names
}

func sleepForever() {
	for {
		time.Sleep(time.Hour)
	}
}

// node is the argv and environment that run this binary as the fake Node
// in mode, writing in a folder of t's own, which it returns. A
// child built for the race detector would wait 1 s at exit for other
// goroutines' races unless GORACE says otherwise.
func node(t *testing.T, mode string) (argv, env []string, dir string) {
	t.Helper()
	dir = t.TempDir()
	argv = []string{os.Args[0], "-test.run=^TestFakeNode$"}
	env = append([]string{"FAKE_MODE=" + mode, "FAKE_DIR=" + dir, "GORACE=atexit_sleep_ms=0"}, os.Environ()...)
	return argv, env, dir
}

// result is what Run returned.
type result struct {
	code int
	err  error
}

// start calls Run on a goroutine of its own.
func start(t *testing.T, argv, env []string) <-chan result {
	t.Helper()
	done := make(chan result, 1)
	go func() {
		code, err := Run(t.Context(), argv, env)
		done <- result{code, err}
	}()
	return done
}

// finish waits for Run to return.
func finish(t *testing.T, done <-chan result) result {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(waitFor):
		t.Fatal("Run did not return")
		return result{}
	}
}

// waitFile waits for the fake Node to write path, or fails once Run has
// returned instead.
func waitFile(t *testing.T, path string, done <-chan result) {
	t.Helper()
	for end := time.Now().Add(waitFor); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		select {
		case r := <-done:
			t.Fatalf("Run returned %d, %v before %s was written", r.code, r.err, path)
		default:
		}
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	t.Fatalf("%s was never written", path)
}

// waitReady waits for the fake Node to be set up, and returns the PID
// it wrote, or fails once Run has returned instead.
func waitReady(t *testing.T, dir string, done <-chan result) int {
	t.Helper()
	path := filepath.Join(dir, "ready")
	for end := time.Now().Add(waitFor); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		select {
		case r := <-done:
			t.Fatalf("Run returned %d, %v before the fake Node was ready", r.code, r.err)
		default:
		}
		b, err := os.ReadFile(path) //nolint:gosec // G304: the test's own folder
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(string(b))
		if err != nil {
			t.Fatal(err)
		}
		return pid
	}
	t.Fatal("the fake Node never got ready")
	return 0
}

// signalPID1 sends sig to this process, which stands for the image's
// PID 1: Run, which has registered for it, catches it.
func signalPID1(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), sig); err != nil {
		t.Fatal(err)
	}
}

// needProc skips a test that reads /proc, which only Linux has.
func needProc(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skipf("needs Linux's /proc and child subreaper, which %s has not", runtime.GOOS)
	}
}

// procStat is a process's state and parent, from /proc/<pid>/stat, or
// ok false once no such process exists.
func procStat(t *testing.T, pid int) (state byte, ppid int, ok bool) {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return 0, 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	// pid (comm) state ppid …, where comm may hold anything, ")" too
	s := string(b)
	f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	if len(f) < 2 {
		t.Fatalf("/proc/%d/stat is %q", pid, s)
	}
	ppid, err = strconv.Atoi(f[1])
	if err != nil {
		t.Fatal(err)
	}
	return f[0][0], ppid, true
}

// zombies lists this process's children that have ended and not been
// collected.
func zombies(t *testing.T) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if state, ppid, ok := procStat(t, pid); ok && ppid == os.Getpid() && state == 'Z' {
			out = append(out, pid)
		}
	}
	return out
}
