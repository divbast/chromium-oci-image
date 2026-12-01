// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package supervise

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// waitFor bounds, in real time, every wait in these tests, so a test that
// goes wrong fails instead of hanging. Nothing waits for it to pass.
const waitFor = 10 * time.Second

func TestMain(m *testing.M) {
	if mode := os.Getenv("FAKE_MODE"); mode != "" {
		os.Exit(fake(mode, os.Getenv("FAKE_DIR")))
	}
	BecomeSubreaper()
	os.Exit(m.Run())
}

// fake is a fake process's whole life, as mode says. A process that
// starts a child writes the child's PID to dir's file child first.
func fake(mode, dir string) int {
	switch mode {
	case "exit3":
		return 3
	case "sleep":
		time.Sleep(time.Hour)
	case "parent", "parent-exit":
		self, err := os.Executable()
		if err != nil {
			return 2
		}
		null, err := os.Open(os.DevNull)
		if err != nil {
			return 2
		}
		c, err := os.StartProcess(self, []string{self}, &os.ProcAttr{
			Env:   []string{"FAKE_MODE=sleep"},
			Files: []*os.File{null, null, null},
		})
		if err != nil {
			return 2
		}
		tmp := filepath.Join(dir, "child.tmp")
		// G703: dir is the folder the test made, passed in FAKE_DIR
		if os.WriteFile(tmp, []byte(strconv.Itoa(c.Pid)), 0o600) != nil || //nolint:gosec // G703: as above
			os.Rename(tmp, filepath.Join(dir, "child")) != nil { //nolint:gosec // G703: as above
			return 2
		}
		if mode == "parent-exit" {
			return 0
		}
		time.Sleep(time.Hour)
	}
	return 2
}

// start starts this test binary as a fake in mode, with a folder of the
// test's own, and stops it when the test ends.
func start(t *testing.T, mode string) (p *Process, dir string) {
	t.Helper()
	dir = t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p, err = Start([]string{self}, []string{"FAKE_MODE=" + mode, "FAKE_DIR=" + dir}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.Signal(syscall.SIGKILL)
		<-p.Done()
	})
	return p, dir
}

// childPID waits for the fake's child's PID.
func childPID(t *testing.T, dir string) int {
	t.Helper()
	deadline := time.Now().Add(waitFor)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(filepath.Join(dir, "child")) //nolint:gosec // G304: a file in the test's own temporary folder
		if err == nil {
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the fake wrote no child PID")
	return 0
}

// waitDone waits for p to end.
func waitDone(t *testing.T, p *Process) {
	t.Helper()
	select {
	case <-p.Done():
	case <-time.After(waitFor):
		t.Fatal("the process did not end")
	}
}

// waitGone waits until pid names no process, not even a zombie: it has
// ended and been collected.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(waitFor)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("process %d is still there", pid)
}

func TestStartReportsExit(t *testing.T) {
	t.Parallel()
	p, _ := start(t, "exit3")
	waitDone(t, p)
	if ws := p.Status(); !ws.Exited() || ws.ExitStatus() != 3 {
		t.Fatalf("status %v, want exit 3", ws)
	}
	waitGone(t, p.Pid())
}

func TestStartFails(t *testing.T) {
	t.Parallel()
	if _, err := Start([]string{filepath.Join(t.TempDir(), "missing")}, nil, nil, nil); err == nil {
		t.Fatal("Start of a missing file did not fail")
	}
	if _, err := Start(nil, nil, nil, nil); err == nil {
		t.Fatal("Start of no command did not fail")
	}
}

// TestSignalReachesGroup: a signal reaches the process and what it
// started, its whole process group.
func TestSignalReachesGroup(t *testing.T) {
	t.Parallel()
	p, dir := start(t, "parent")
	child := childPID(t, dir)
	p.Signal(syscall.SIGTERM)
	waitDone(t, p)
	if ws := p.Status(); !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Fatalf("status %v, want killed by SIGTERM", ws)
	}
	waitGone(t, child)
}

// TestLeaderEndEndsGroup: once the process ends, by itself or by a crash,
// nothing it started is left running, and each is collected.
func TestLeaderEndEndsGroup(t *testing.T) {
	t.Parallel()
	p, dir := start(t, "parent-exit")
	child := childPID(t, dir)
	waitDone(t, p)
	if ws := p.Status(); !ws.Exited() || ws.ExitStatus() != 0 {
		t.Fatalf("status %v, want exit 0", ws)
	}
	waitGone(t, child)
}

// TestSignalAfterEnd: signalling a process that has ended and been
// collected does nothing, and does not block.
func TestSignalAfterEnd(t *testing.T) {
	t.Parallel()
	p, _ := start(t, "exit3")
	waitDone(t, p)
	p.Signal(syscall.SIGKILL)
}
