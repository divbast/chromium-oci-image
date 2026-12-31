// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"fmt"
	"maps"
	"sync"
	"testing"

	"github.com/divbast/ci/harness"
)

// oneSlot is the setting of a launcher with one browser slot.
var oneSlot = map[string]string{"MAX_CONCURRENT_CHROME_PROCESSES": "1"}

// with is base and more, in one new map.
func with(base map[string]string, more ...string) map[string]string {
	m := map[string]string{}
	maps.Copy(m, base)
	for i := 0; i+1 < len(more); i += 2 {
		m[more[i]] = more[i+1]
	}
	return m
}

// busyLine is the launcher's log line for a connection refused for want
// of a slot, from where it was refused.
const busyLine = "every browser slot is taken (MAX_CONCURRENT_CHROME_PROCESSES is 1)"

// TestQueue: with one slot, a second connection waits, starting no
// browser, while the first holds the slot, and is taken once the first
// closes.
func TestQueue(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{env: oneSlot})
	harness.RunAppRecords(t, l.p, "limits", testToken, "queue")
	harness.Equal(harness.NewChecks(t), "no connection is refused", 0, len(l.logLines(t, "refused a connection", 0)))
}

// TestQueueTimeout: with one slot and CONNECTION_QUEUE_TIMEOUT=2, a
// second connection is refused 503 with Retry-After once 2 s have passed,
// with one log line, and the first is still served.
func TestQueueTimeout(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{env: with(oneSlot, "CONNECTION_QUEUE_TIMEOUT", "2")})
	harness.RunAppRecords(t, l.p, "limits", testToken, "refuse", "2")
	lines := l.logLines(t, "refused a connection", 1)
	harness.NewChecks(t).True("the refusal is logged once", len(lines) == 1 && anyHolds(lines, busyLine), fmt.Sprintf("%q", lines))
}

// TestDropExcess: with one slot, DROP_EXCESS_CONNECTIONS=true and a
// queue timeout of 60 s, a second connection is refused 503 at once,
// not after the queue timeout, and the first is still served.
func TestDropExcess(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{env: with(oneSlot, "DROP_EXCESS_CONNECTIONS", "true", "CONNECTION_QUEUE_TIMEOUT", "60")})
	harness.RunAppRecords(t, l.p, "limits", testToken, "refuse", "0")
	lines := l.logLines(t, "refused a connection", 1)
	harness.NewChecks(t).True("the refusal is logged once", len(lines) == 1 && anyHolds(lines, busyLine), fmt.Sprintf("%q", lines))
}

// TestCrashedBrowserLeavesNothing: with two slots, one connection holds
// a page while a second one's renderers, then its browser, are killed.
// The second's page reports the crash and its connection ends; its slot
// is free again, since a third connection is taken beside the first; the
// first is still served; once all are closed nothing is left: no
// process, no zombie, no profile; and the launcher logs one line saying
// the crashed browser ended on its own, and none for the others.
func TestCrashedBrowserLeavesNothing(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true, env: map[string]string{"MAX_CONCURRENT_CHROME_PROCESSES": "2"}})
	var wg sync.WaitGroup
	wg.Go(func() {
		l.session(t, "pyppeteer", "-", "page", "goto:"+l.fixtureURL("/"), "hold:other")
	})
	harness.RunAppRecords(t, l.p, "waitfile", "other.held", "120")
	l.session(t, "playwright", "-", "page", "goto:"+l.fixtureURL("/"), "crash")
	l.session(t, "pyppeteer", "-", "page", "goto:"+l.fixtureURL("/"), "title:"+fixtureTitle)
	harness.RunAppRecords(t, l.p, "mkfile", "other")
	wg.Wait()
	harness.RunAppRecords(t, l.p, "leftovers", "30")
	lines := l.logLines(t, "the browser for a connection from ", 1)
	harness.NewChecks(t).True("one plain log line says the crashed browser ended on its own",
		len(lines) == 1 && anyHolds(lines, "the browser for a connection from 127.0.0.1 ended on its own"), fmt.Sprintf("%q", lines))
}

// TestFiftyConnectionsLeaveNothing runs 50 connections, 5 at a time,
// every fifth headful, each opening a page: once all are closed, no
// Chromium or Xvfb is left, no process is a zombie, and /tmp holds no
// profile, X lock file or X socket.
func TestFiftyConnectionsLeaveNothing(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{})
	harness.RunAppRecords(t, l.p, "churn", testToken, "50", "5")
	harness.RunAppRecords(t, l.p, "leftovers", "30")
}
