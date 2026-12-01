// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package pool limits how many Chromiums run at once. A connection takes a
// slot before its Chromium starts and gives it back once that Chromium is
// stopped; past the limit it waits in a queue, as sockpuppetbrowser's
// connections do, or is refused at once.
package pool

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/divbast/chromium-oci-image/internal/settings"
)

// ErrBusy is Acquire's error when no slot came free: at once with
// DROP_EXCESS_CONNECTIONS, or once CONNECTION_QUEUE_TIMEOUT has passed.
var ErrBusy = errors.New("every browser slot is taken")

// Pool hands out MAX_CONCURRENT_CHROME_PROCESSES slots.
type Pool struct {
	// slots holds one value per slot taken. A send waits while it is
	// full, and the runtime wakes waiting senders in the order they came
	slots chan struct{}
	queue time.Duration
	drop  bool
}

// NewPool makes a pool with s's limit, queue timeout and drop setting.
func NewPool(s settings.Settings) *Pool {
	return &Pool{slots: make(chan struct{}, s.MaxBrowsers), queue: s.QueueTimeout, drop: s.DropExcess}
}

// Acquire takes a slot, waiting for one up to the queue timeout, or not at
// all when excess connections are dropped or the timeout is 0. It returns
// ErrBusy when none came free, and ctx's error, at once, when ctx ends
// first, as when the client leaves while it waits; a connection that gives
// up takes no slot and holds no place. release gives the slot back, once,
// however often it is called.
func (p *Pool) Acquire(ctx context.Context) (release func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case p.slots <- struct{}{}:
		return p.releaser(), nil
	default:
	}
	if p.drop || p.queue <= 0 {
		return nil, ErrBusy
	}
	timer := time.NewTimer(p.queue)
	defer timer.Stop()
	select {
	case p.slots <- struct{}{}:
		return p.releaser(), nil
	case <-timer.C:
		return nil, ErrBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *Pool) releaser() func() {
	var once sync.Once
	return func() { once.Do(func() { <-p.slots }) }
}
