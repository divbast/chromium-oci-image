// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/divbast/ci/harness/probekit"
)

// queueWatch is how long a queued connection is watched, while the first
// holds the one slot, for a second browser or a finished handshake, either
// of which means it was not queued. A browser starts well within it, so a
// launcher that did not queue would show; a slow host only shortens what
// the watch can see, and never fails a launcher that queues.
const queueWatch = 3 * time.Second

// limits is the limits subcommand, limits <token> <mode>, run against a
// launcher with one browser slot. The first connection takes the slot
// and opens a page; a second then asks for one:
//
//   - queue: the second waits while the first holds the slot, starting no
//     browser, and is taken once the first closes;
//   - refuse <seconds>: the second is refused 503 with Retry-After 10,
//     after at least that many seconds when above 0, or well before the
//     launcher's queue timeout, 60 s, when 0; the first is still served.
func limits(ctx context.Context, out *probekit.Output, args []string) error {
	ctx, cancel := context.WithTimeout(ctx, sessionWithin)
	defer cancel()
	token, mode := args[0], args[1]
	first, err := dial(ctx, stylePyppeteer, tokenQuery(token, ""))
	out.Record(err == nil, "the first connection is taken", "connected", fmt.Sprint(err))
	if err != nil {
		return nil
	}
	defer first.Close()
	p, err := first.NewPage(ctx, "")
	out.Record(err == nil, "the first connection opens a page", "a page", fmt.Sprint(err))
	if err != nil {
		return nil
	}
	switch mode {
	case "queue":
		queued(ctx, out, token, first)
	case "refuse":
		if len(args) != 3 {
			return errors.New("refuse takes the seconds the refusal comes after")
		}
		secs, err := strconv.Atoi(args[2])
		if err != nil || secs < 0 {
			return fmt.Errorf("want a whole number of seconds, not %q", args[2])
		}
		refused(ctx, out, token, time.Duration(secs)*time.Second)
		v, err := p.EvalString(ctx, `"still served"`)
		out.Record(err == nil && v == "still served", "the first connection is still served", "an answer", fmt.Sprintf("%q, %v", v, err))
	default:
		return fmt.Errorf("the mode must be queue or refuse, not %q", mode)
	}
	return nil
}

// queued checks a second connection waits for the first's slot.
func queued(ctx context.Context, out *probekit.Output, token string, first *client) {
	type result struct {
		c   *client
		err error
		at  time.Time
	}
	done := make(chan result, 1)
	go func() {
		c, err := dial(ctx, stylePyppeteer, tokenQuery(token, ""))
		done <- result{c, err, time.Now()}
	}()
	watch := time.NewTimer(queueWatch)
	defer watch.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	extra := 0
watching:
	for {
		select {
		case r := <-done:
			out.Record(false, "the second connection waits while the first holds the slot", "no answer yet", fmt.Sprint(r.err))
			if r.c != nil {
				r.c.Close()
			}
			return
		case <-tick.C:
			extra = max(extra, len(browsers())-1)
		case <-watch.C:
			break watching
		}
	}
	out.Record(true, "the second connection waits while the first holds the slot", "no answer yet", "none within "+queueWatch.String())
	out.Equal("no second browser starts while the first holds the slot", "0", strconv.Itoa(extra))
	closed := time.Now()
	first.Close()
	select {
	case r := <-done:
		out.Record(r.err == nil && !r.at.Before(closed), "the second connection is taken once the first closes",
			"connected after the close", fmt.Sprintf("%v, %s after the close", r.err, r.at.Sub(closed)))
		if r.c != nil {
			p, err := r.c.NewPage(ctx, "")
			out.Record(err == nil && p != nil, "the second connection opens a page", "a page", fmt.Sprint(err))
			r.c.Close()
		}
	case <-ctx.Done():
		out.Record(false, "the second connection is taken once the first closes", "connected", ctx.Err().Error())
	}
}

// refused checks a second connection is refused as busy: after at least
// after, or, when after is 0, well before the launcher's queue timeout.
func refused(ctx context.Context, out *probekit.Output, token string, after time.Duration) {
	start := time.Now()
	c, err := dial(ctx, stylePyppeteer, tokenQuery(token, ""))
	took := time.Since(start)
	if c != nil {
		c.Close()
	}
	var he *handshakeError
	ok := errors.As(err, &he) && he.Status == http.StatusServiceUnavailable
	out.Record(ok, "the second connection is refused as busy", "503", fmt.Sprint(err))
	if ok {
		out.Equal("the refusal says when to try again", "10", he.RetryAfter)
		out.Equal("the refusal's body", "Every browser slot is taken. Try again later.", he.Body)
	}
	if after > 0 {
		out.Record(took >= after, "the refusal comes once the queue timeout has passed", "at least "+after.String(), took.String())
	} else {
		out.Record(took < 30*time.Second, "the refusal comes at once, not after the queue timeout of 60s", "under 30s", took.String())
	}
}

// churn is the churn subcommand, churn <token> <n> <parallel>: it runs n
// sessions, parallel at a time, each opening a page and evaluating in it,
// every fifth headful, and records how many succeeded.
func churn(ctx context.Context, out *probekit.Output, args []string) error {
	n, err1 := strconv.Atoi(args[1])
	par, err2 := strconv.Atoi(args[2])
	if err1 != nil || err2 != nil || n < 1 || par < 1 {
		return fmt.Errorf("want two whole numbers above 0, not %q", args[1:])
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	var (
		mu     sync.Mutex
		failed []string
		wg     sync.WaitGroup
	)
	sem := make(chan struct{}, par)
	for i := range n {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			query := ""
			if i%5 == 4 {
				query = "headful=true"
			}
			if err := oneSession(ctx, args[0], query); err != nil {
				mu.Lock()
				failed = append(failed, fmt.Sprintf("session %d: %v", i, err))
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	out.Record(len(failed) == 0, fmt.Sprintf("%d sessions, %d at a time, each open a page and evaluate", n, par),
		"all", fmt.Sprintf("%d failed: %q", len(failed), failed))
	return nil
}

// oneSession connects, opens a page, evaluates in it, and closes.
func oneSession(ctx context.Context, token, query string) error {
	c, err := dial(ctx, stylePyppeteer, tokenQuery(token, query))
	if err != nil {
		return err
	}
	defer c.Close()
	p, err := c.NewPage(ctx, "")
	if err != nil {
		return err
	}
	v, err := p.EvalString(ctx, `"ok"`)
	if err == nil && v != "ok" {
		err = fmt.Errorf("evaluated %q", v)
	}
	return err
}
