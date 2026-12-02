// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import "testing"

// TestInternalPagesBlocked opens a page as each client style does and
// sends it to Chromium's own pages and to the container's files, by
// Page.navigate and by the page's own script: the image's managed policy
// refuses each, Chromium shows its blocked-page error, and no page of
// them loads; chrome://headless, the one allowed, is not refused by the
// policy, and holds no page. A page on the public internet still loads, and its
// screenshot and PDF, what changedetection.io takes of a page, still
// work.
func TestInternalPagesBlocked(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true})
	for _, style := range []string{"playwright", "pyppeteer"} {
		l.session(t, style, "-", "page", "goto:"+l.fixtureURL("/"), "title:"+fixtureTitle,
			"blocked:chrome://inspect", "blocked:file:///proc/1/status",
			"blocked:chrome://version", "blocked:devtools://devtools/bundled/inspector.html",
			"blocked:view-source:"+l.fixtureURL("/"),
			// The one chrome:// address allowed, which headless Chromium
			// starts on and --dump-dom needs: the policy lets it through,
			// and Chromium has no page there for a client to open
			"notblocked:chrome://headless",
			"goto:"+l.fixtureURL("/"), "title:"+fixtureTitle, "shot", "pdf")
	}
}
