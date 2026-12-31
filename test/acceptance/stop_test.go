// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/divbast/ci/harness"
)

// stopBound is how long the launcher may take to stop with sessions
// open: its own bound, 8 s, closing every connection and stopping every
// browser at once, with room for the engine to see PID 1 end.
const stopBound = 15 * time.Second

// TestSIGTERMWithOpenSessions holds two sessions open, one headful, and
// sends the launcher SIGTERM, as an engine's stop does: it exits 0
// within the bound, which it does only once every connection has closed
// and every browser and Xvfb has stopped, and never logs that stopping
// took too long.
func TestSIGTERMWithOpenSessions(t *testing.T) {
	t.Parallel()
	e, _ := underTest(t)
	l := launch(t, launchSpec{fixture: true})
	var wg sync.WaitGroup
	for i, query := range []string{"-", "headful=true"} {
		name := fmt.Sprintf("held-%d", i)
		wg.Go(func() {
			// The container stops under the session, so what it records
			// is not checked: the launcher's exit is
			_, _ = l.p.OutputApp(t.Context(), "session", testToken, "pyppeteer", query, "page", "goto:"+l.fixtureURL("/"), "hold:"+name)
		})
		harness.RunAppRecords(t, l.p, "waitfile", name+".held", "120")
	}
	sent := time.Now()
	kill := exec.CommandContext(t.Context(), e.Name(), "kill", "--signal", "TERM", l.c.ID) //nolint:gosec // G204: the engine ENGINE names, and the container the test started
	if out, err := kill.CombinedOutput(); err != nil {
		t.Fatalf("%s kill: %v: %s", e.Name(), err, out)
	}
	code, err := l.c.WaitExit(t.Context(), time.Minute)
	took := time.Since(sent)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	checks := harness.NewChecks(t)
	harness.Equal(checks, "the launcher exits 0 on SIGTERM with sessions open", 0, code)
	checks.True("it stops within "+stopBound.String(), took <= stopBound, took.String())
	harness.Equal(checks, "it never says stopping took too long", 0, len(l.logLines(t, "stopping took longer", 0)))
}

// failuresBeforeUnhealthy is how many browser starts in a row must fail
// before the launcher counts as unhealthy, as the launcher's own
// constant says.
const failuresBeforeUnhealthy = 3

// TestHealthFailureLines runs the shipped health probe where it must
// fail, and holds each failure to one line on stderr, with nothing on
// stdout and exit 1: in a container whose PID 1 is not the launcher, so
// nothing answers on the status port; and in a launcher whose last 3
// browsers in a row could not start, as when /tmp is full. Before /tmp
// fills, and after 1 or 2 starts failed, the same launcher is healthy,
// and its probe prints nothing.
func TestHealthFailureLines(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true, env: map[string]string{"CHROME_START_TIMEOUT": "10"}})
	checks := harness.NewChecks(t)
	health := func(c *harness.Container, what string, wantCode int, wantLine string) {
		t.Helper()
		res, err := c.Exec(t.Context(), nil, healthCmd...)
		if err != nil {
			t.Fatal(err)
		}
		harness.Equal(checks, what+": exit status", wantCode, res.Code)
		harness.Equal(checks, what+": nothing on stdout", "", string(res.Stdout))
		stderr := string(res.Stderr)
		if wantLine == "" {
			harness.Equal(checks, what+": nothing on stderr", "", stderr)
			return
		}
		checks.True(what+": one line on stderr, "+wantLine, strings.Count(stderr, "\n") == 1 && strings.HasPrefix(stderr, wantLine),
			fmt.Sprintf("%q", stderr))
	}

	health(l.fixtureC, "with no launcher", 1, "divbast-chromium: unhealthy: the launcher's status endpoint did not answer: ")

	l.session(t, "pyppeteer", "-", "page")
	health(l.c, "after a browser started", 0, "")

	harness.RunAppRecords(t, l.p, "fill")
	for i := 1; i < failuresBeforeUnhealthy; i++ {
		l.handshake(t, tokenQuery(""), 502, "The browser could not be started.")
		health(l.c, fmt.Sprintf("after %d browsers in a row could not start", i), 0, "")
	}
	l.handshake(t, tokenQuery(""), 502, "The browser could not be started.")
	health(l.c, "after 3 browsers in a row could not start", 1,
		"divbast-chromium: unhealthy: the last 3 Chromium starts failed: the container's log says why")
	checks.True("the log says why, once for each", len(l.logLines(t, "refused a connection from 127.0.0.1: its browser could not be started: ", failuresBeforeUnhealthy)) == failuresBeforeUnhealthy, "")
}

// TestTimeoutEndsSession connects with timeout=10000 and opens a page:
// once 10 s have passed, the launcher closes the connection with a normal
// close, 1000, whose reason names the timeout; its browser is stopped,
// leaving no process and no profile, before the client closes its own
// end; and the launcher logs it in one line.
func TestTimeoutEndsSession(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{})
	// Long enough that opening the page fits well inside it on a loaded
	// host: the ended step waits up to a minute for the close
	l.session(t, "playwright", "timeout=10000", "page",
		"ended:1000|the connection's timeout of 10000 ms passed", "gone")
	lines := l.logLines(t, "closed a connection from ", 1)
	harness.NewChecks(t).True("one log line says the timeout ended the connection",
		len(lines) == 1 && anyHolds(lines, "its timeout of 10000 ms passed"), fmt.Sprintf("%q", lines))
}
