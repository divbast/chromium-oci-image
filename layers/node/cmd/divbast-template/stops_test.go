// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"bytes"
	"context"
	"os"
	"syscall"
	"testing"
	"time"
)

// These tests send SIGTERM to this process, which stands for the image's
// PID 1, so none runs in parallel: each catches it with a catcher of its
// own, which it stops at its end. The other tests in the package send no
// signal, and run only after these, being parallel.

// catcher is catchStops for t, stopped once t ends.
func catcher(t *testing.T) (*stops, context.Context) {
	t.Helper()
	s, ctx := catchStops()
	t.Cleanup(s.stop)
	return s, ctx
}

// stopPID1 sends SIGTERM to this process.
func stopPID1(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
}

// await waits for cond, or fails t.
func await(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s never happened", what)
		}
	}
}

// TestStopBeforeNode: a stop that comes while serve checks /config, before
// Node starts, is a stop the container asked for: serve starts nothing,
// says nothing, and exits 0, where the runtime's own end on SIGTERM would
// exit 2.
func TestStopBeforeNode(t *testing.T) { //nolint:paralleltest // signals this process
	s, ctx := catcher(t)
	stopPID1(t)
	await(t, "the stop", func() bool { return ctx.Err() != nil })
	var r recorder
	var stderr bytes.Buffer
	code := s.exit(serve(ctx, t.TempDir(), mounted, nil, s.running(r.run), &stderr))
	if code != 0 || r.calls != 0 || stderr.Len() != 0 {
		t.Errorf("serve() stopped before Node = %d, %d starts, %q; want 0, none, nothing", code, r.calls, stderr.String())
	}

	// A check that fails after the stop came still exits 0: the stop was
	// first
	stderr.Reset()
	if code := s.exit(serve(ctx, t.TempDir(), mounted, []string{"PORT=5055"}, s.running(r.run), &stderr)); code != 0 || r.calls != 0 {
		t.Errorf("exit of a refused serve after a stop = %d, %d starts; want 0, none", code, r.calls)
	}
}

// TestStopAfterNode: a stop that comes once Node has ended on its own,
// before PID 1 exits, is a stop the container asked for too: the exit is
// 0. Without one, Node's code passes on.
func TestStopAfterNode(t *testing.T) { //nolint:paralleltest // signals this process
	s, ctx := catcher(t)
	r := recorder{code: 1}
	var stderr bytes.Buffer
	code := serve(ctx, t.TempDir(), mounted, nil, s.running(r.run), &stderr)
	if code != 1 || r.calls != 1 || s.exit(code) != 1 {
		t.Fatalf("serve() = %d, %d starts, exit %d; want 1, one, 1", code, r.calls, s.exit(code))
	}
	stopPID1(t)
	await(t, "the stop", func() bool { return ctx.Err() != nil })
	if got := s.exit(code); got != 0 {
		t.Errorf("exit after a stop that came once Node had ended = %d, want 0", got)
	}
}

// TestStopWhileNodeRuns: a stop while Node runs reaches it through the
// context, which supervise.Run stops Node on even when the signal came
// before Run itself listened for it, and leaves the code Run gives as it
// is.
func TestStopWhileNodeRuns(t *testing.T) { //nolint:paralleltest // signals this process
	s, ctx := catcher(t)
	run := func(ctx context.Context, _ string, _, _ []string) (int, error) {
		stopPID1(t)
		<-ctx.Done()
		return 137, nil
	}
	var stderr bytes.Buffer
	if code := s.exit(serve(ctx, t.TempDir(), mounted, nil, s.running(run), &stderr)); code != 137 {
		t.Errorf("exit after a stop while Node ran = %d, want Run's 137", code)
	}
}
