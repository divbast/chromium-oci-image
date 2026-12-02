// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"testing"

	"github.com/divbast/ci/harness"
)

// headfulSteps loads the fixture headful and checks the browser and its
// Xvfb from inside the container: the page loads and a full-page
// screenshot works, the browser has no --headless, the one Xvfb
// listens on no TCP port, and it refuses an X client without the
// connection's cookie and takes one with it.
func headfulSteps(l *launched) []string {
	return []string{"page", "goto:" + l.fixtureURL("/"), "title:" + fixtureTitle, "shot", "headful"}
}

// TestHeadfulByEnv runs every browser headful with CHROME_HEADFUL=true.
func TestHeadfulByEnv(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true, env: map[string]string{"CHROME_HEADFUL": "true"}})
	l.session(t, "playwright", "-", headfulSteps(l)...)
	harness.RunAppRecords(t, l.p, "leftovers", "30")
}

// TestHeadfulByOption runs one connection's browser headful with
// headful=true in its URL; the next, without it, runs headless.
func TestHeadfulByOption(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true})
	l.session(t, "pyppeteer", "headful=true", headfulSteps(l)...)
	harness.RunAppRecords(t, l.p, "leftovers", "30")
	l.session(t, "pyppeteer", "-", "page", "headless")
}
