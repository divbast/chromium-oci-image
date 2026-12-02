// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package pool

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/divbast/chromium-oci-image/internal/settings"
)

// waitFor bounds, in real time, every wait in these tests, so a test that
// goes wrong fails instead of hanging. Nothing waits for it to pass.
const waitFor = 10 * time.Second

func newPool(n int, queue time.Duration, drop bool) *Pool {
	return NewPool(settings.Settings{MaxBrowsers: n, QueueTimeout: queue, DropExcess: drop})
}

// acquired is Acquire's answer, for one run in a goroutine.
type acquired struct {
	release func()
	err     error
}

func acquireAsync(ctx context.Context, p *Pool) <-chan acquired {
	got := make(chan acquired, 1)
	go func() {
		release, err := p.Acquire(ctx)
		got <- acquired{release, err}
	}()
	return got
}

// mustAcquire takes a slot that is free.
func mustAcquire(t *testing.T, p *Pool) func() {
	t.Helper()
	release, err := p.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return release
}

func TestSlotsUpToMax(t *testing.T) {
	t.Parallel()
	p := newPool(3, 0, true)
	for range 3 {
		mustAcquire(t, p)
	}
	if _, err := p.Acquire(t.Context()); !errors.Is(err, ErrBusy) {
		t.Fatalf("a fourth Acquire gave %v, want ErrBusy", err)
	}
}

func TestQueueTimeout(t *testing.T) {
	t.Parallel()
	const queue = 200 * time.Millisecond
	p := newPool(1, queue, false)
	mustAcquire(t, p)
	began := time.Now()
	_, err := p.Acquire(t.Context())
	took := time.Since(began)
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v, want ErrBusy", err)
	}
	if took < queue || took > waitFor/2 {
		t.Errorf("the wait took %s, want a little over %s", took, queue)
	}
}

// TestQueueServed: a connection that waits gets the slot as soon as one is
// given back.
func TestQueueServed(t *testing.T) {
	t.Parallel()
	p := newPool(1, waitFor, false)
	release := mustAcquire(t, p)
	got := acquireAsync(t.Context(), p)
	select {
	case a := <-got:
		t.Fatalf("Acquire returned %v while the slot was taken", a.err)
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case a := <-got:
		if a.err != nil {
			t.Fatal(a.err)
		}
		a.release()
	case <-time.After(waitFor):
		t.Fatal("the waiting connection never got the slot")
	}
}

func TestDropExcess(t *testing.T) {
	t.Parallel()
	p := newPool(1, waitFor, true)
	mustAcquire(t, p)
	began := time.Now()
	if _, err := p.Acquire(t.Context()); !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v, want ErrBusy", err)
	}
	if took := time.Since(began); took > waitFor/10 {
		t.Errorf("a dropped connection waited %s", took)
	}
}

// TestZeroQueueTimeout: CONNECTION_QUEUE_TIMEOUT=0 waits not at all, as
// sockpuppetbrowser's asyncio.wait_for with a timeout of 0: a free slot is
// taken at once, and with every slot taken the connection is refused at
// once.
func TestZeroQueueTimeout(t *testing.T) {
	t.Parallel()
	p := newPool(2, 0, false)
	for range 2 {
		began := time.Now()
		mustAcquire(t, p)
		if took := time.Since(began); took > waitFor/100 {
			t.Errorf("taking a free slot took %s", took)
		}
	}
	began := time.Now()
	if _, err := p.Acquire(t.Context()); !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v, want ErrBusy", err)
	}
	if took := time.Since(began); took > waitFor/100 {
		t.Errorf("the refusal took %s", took)
	}
}

// TestClientGoneWhileQueued: a client that leaves while it waits gives up
// its place at once, and takes no slot: the slot given back next goes to
// the one still waiting.
func TestClientGoneWhileQueued(t *testing.T) {
	t.Parallel()
	p := newPool(1, waitFor, false)
	release := mustAcquire(t, p)
	ctx, cancel := context.WithCancel(t.Context())
	gone := acquireAsync(ctx, p)
	time.Sleep(50 * time.Millisecond) // first in the queue
	waiting := acquireAsync(t.Context(), p)
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case a := <-gone:
		if !errors.Is(a.err, context.Canceled) {
			t.Fatalf("got %v, want context.Canceled", a.err)
		}
	case <-time.After(waitFor):
		t.Fatal("Acquire did not return when the client left")
	}
	release()
	select {
	case a := <-waiting:
		if a.err != nil {
			t.Fatal(a.err)
		}
		a.release()
	case <-time.After(waitFor):
		t.Fatal("the slot went to the client that left")
	}
	// Every slot is free again
	mustAcquire(t, p)
}

// TestReleaseTwice: giving a slot back twice frees it once.
func TestReleaseTwice(t *testing.T) {
	t.Parallel()
	p := newPool(2, 0, false)
	release := mustAcquire(t, p)
	mustAcquire(t, p)
	release()
	release()
	mustAcquire(t, p)
	if _, err := p.Acquire(t.Context()); !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v; a second release freed a slot it did not hold", err)
	}
}
