// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/divbast/ci/harness"
)

// TestPlaywrightStyleSession connects as Playwright's connect_over_cdp
// does, offering permessage-deflate, which the launcher agrees, and
// auto-attaching to targets: it opens a page in a browser context of its
// own, takes its flattened session from Target.attachedToTarget, and
// lets it run with Runtime.runIfWaitingForDebugger.
// The page loads the fixture through the egress filter, a full-page
// screenshot is as tall as the page, and the page evaluates JavaScript.
// The browser runs headless, with no Xvfb.
func TestPlaywrightStyleSession(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true})
	l.session(t, "playwright", "-", "deflate:yes", "page", "headless",
		"goto:"+l.fixtureURL("/"), "title:"+fixtureTitle, "shot")
	// The line noBrowserStarted looks for is there when a browser starts
	harness.Equal(harness.NewChecks(t), "the one browser wrote its DevTools line", 1, len(linesOf(t, l.c, devToolsLine, 1)))
}

// TestPyppeteerStyleSession is the same as pyppeteer's connect does it:
// no extension offered, and the page opened in the default context.
// By default the page reads navigator.webdriver as true.
func TestPyppeteerStyleSession(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true})
	l.session(t, "pyppeteer", "-", "deflate:no", "page", "headless",
		"goto:"+l.fixtureURL("/"), "title:"+fixtureTitle, "shot", "webdriver:true")
}

// TestHideWebdriver: with CHROME_HIDE_WEBDRIVER=true, a page reads
// navigator.webdriver as false.
func TestHideWebdriver(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true, env: map[string]string{"CHROME_HIDE_WEBDRIVER": "true"}})
	l.session(t, "pyppeteer", "-", "page", "goto:"+l.fixtureURL("/"), "webdriver:false")
}

// TestEveryRendererSandboxed opens pages in two browser contexts, which
// Chromium gives a renderer each, and checks every renderer from inside
// the container: each is in a PID and a user namespace of its own,
// Chromium's namespace sandbox, and runs seccomp-bpf filters of its own
// beyond the container's profile, its seccomp-bpf sandbox.
func TestEveryRendererSandboxed(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true})
	l.session(t, "playwright", "-", "page", "goto:"+l.fixtureURL("/"),
		"page", "goto:"+l.fixtureURL("/"), "title:"+fixtureTitle, "sandbox:2")
}

// The handshake's answers, as the launcher writes them.
const (
	bodyToken = "The token is missing or wrong."
	bodyProxy = "The proxy server in the connection URL is not on the public internet."
)

// handshake runs the probe's handshake subcommand: query, as is, must be
// answered with status, its body holding body.
func (l *launched) handshake(t *testing.T, query string, status int, body string) {
	t.Helper()
	harness.RunAppRecords(t, l.p, "handshake", query, strconv.Itoa(status), body)
}

// tokenQuery is the query with the test token, then extra.
func tokenQuery(extra string) string {
	return "token=" + url.QueryEscape(testToken) + "&" + extra
}

// devToolsLine opens the line every Chromium the launcher starts writes
// to the container's log, once it listens for DevTools; the boot check's
// Chromium writes it too, but keeps its output out of the log.
const devToolsLine = "DevTools listening on ws://127.0.0.1:"

// noBrowserStarted checks the launcher started no browser: no Chromium
// wrote its DevTools line to the log. A browser that started and stopped
// again leaves no process or profile, but leaves that line.
func (l *launched) noBrowserStarted(t *testing.T) {
	t.Helper()
	harness.Equal(harness.NewChecks(t), "no browser started", 0, len(linesOf(t, l.c, devToolsLine, 0)))
}

// TestOptionRefused connects with options off the allowed list: each is
// refused 400, the body and the one log line naming the option and never
// its value, and no browser starts.
func TestOptionRefused(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{})
	const value = "value-never-logged"
	for _, opt := range []string{"--no-sandbox", "--disable-web-security", "--remote-debugging-address", "log-cdp", "--user-data-dir"} {
		l.handshake(t, tokenQuery(url.QueryEscape(opt)+"="+value), http.StatusBadRequest, `an option "`+opt+`" is not allowed`)
	}
	l.noBrowserStarted(t)
	// One line for each of the five options
	lines := l.logLines(t, "refused a connection", 5)
	checks := harness.NewChecks(t)
	for _, opt := range []string{"--no-sandbox", "--disable-web-security", "--remote-debugging-address", "log-cdp", "--user-data-dir"} {
		checks.True("one log line names "+opt, anyHolds(lines, `an option "`+opt+`" is not allowed`), fmt.Sprintf("%q", lines))
	}
	checks.True("no log line holds an option's value", !anyHolds(lines, value), fmt.Sprintf("%q", lines))
}

// TestBadValueRefused connects with allowed options given values out of
// their range: each is refused 400, naming the option and never the
// value, and no browser starts.
func TestBadValueRefused(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{})
	bad := []struct{ option, value string }{
		{"--window-size", "77777,1"},
		{"timeout", "3600001"},
		{"--proxy-server", "ftp://proxy-never-logged:21"},
		{"--lang", "not_a_tag_never_logged"},
	}
	for _, b := range bad {
		l.handshake(t, tokenQuery(url.QueryEscape(b.option)+"="+url.QueryEscape(b.value)), http.StatusBadRequest,
			`the option "`+b.option+`" is not valid`)
	}
	l.noBrowserStarted(t)
	lines := l.logLines(t, "refused a connection", len(bad))
	checks := harness.NewChecks(t)
	for _, b := range bad {
		checks.True("one log line names "+b.option, anyHolds(lines, `the option "`+b.option+`" is not valid`), fmt.Sprintf("%q", lines))
		checks.True("no log line holds "+b.option+"'s value", !anyHolds(lines, b.value), fmt.Sprintf("%q", lines))
	}
}

// TestTokenMissing connects with no token: refused 401, with one log line,
// and no browser starts.
func TestTokenMissing(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{})
	l.handshake(t, "", http.StatusUnauthorized, bodyToken)
	l.handshake(t, "--lang=de-DE", http.StatusUnauthorized, bodyToken)
	l.noBrowserStarted(t)
	lines := l.logLines(t, "refused a connection", 2)
	checks := harness.NewChecks(t)
	harness.Equal(checks, "a log line for each refusal", 2, len(lines))
	checks.True("each says the token is missing or wrong",
		!slices.ContainsFunc(lines, func(line string) bool { return !strings.Contains(line, "its token is missing or wrong") }),
		fmt.Sprintf("%q", lines))
}

// TestTokenWrong connects with a wrong token, a token given twice, and
// the token with a character more: each is refused 401, and no log line
// holds either token.
func TestTokenWrong(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{})
	const wrong = "wrong-token-never-logged-0123456789abcdef"
	for _, q := range []string{
		"token=" + wrong,
		"token=" + url.QueryEscape(testToken) + "x",
		"token=" + url.QueryEscape(testToken) + "&token=" + url.QueryEscape(testToken),
	} {
		l.handshake(t, q, http.StatusUnauthorized, bodyToken)
	}
	l.noBrowserStarted(t)
	// Waited for first, so that the log read below holds every refusal
	refusals := l.logLines(t, "refused a connection", 3)
	logs, err := l.c.Logs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	checks := harness.NewChecks(t)
	harness.Equal(checks, "a log line for each refusal", 3, len(refusals))
	checks.True("no log line holds the wrong token", !strings.Contains(logs, wrong), "")
	checks.True("no log line holds the token", !strings.Contains(logs, testToken), "")
}

// TestTokenFileCR gives the token in a file, as CHROMIUM_TOKEN_FILE
// names: a file ending in one \r\n serves with the token before it, and
// one whose token holds a stray \r stops the launcher at start, in one
// line naming the variable and the carriage return, and never the token.
func TestTokenFileCR(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	dir := secretDir(t, map[string]string{"crlf": testToken + "\r\n", "cr": testToken + "\r\r\n"})
	mount := []harness.Mount{{Source: dir, Target: "/run/secrets", ReadOnly: true}}

	l := launch(t, launchSpec{mounts: mount, env: map[string]string{"CHROMIUM_TOKEN": "", "CHROMIUM_TOKEN_FILE": "/run/secrets/crlf"}})
	l.session(t, "pyppeteer", "-", "page")

	abs, err := filepath.Abs(profile)
	if err != nil {
		t.Fatal(err)
	}
	// A launcher that took the token would serve until stopped: the run
	// is bounded, so that failure ends rather than hangs
	ctx, cancel := context.WithTimeout(t.Context(), startWithin)
	defer cancel()
	res, err := e.Run(ctx, t, &harness.RunSpec{
		Image:   image,
		Network: "none",
		Confine: harness.Contract(tmpfsSize),
		Env:     map[string]string{"CHROMIUM_TOKEN_FILE": "/run/secrets/cr"}, //nolint:gosec // G101: a path to the test's own token file, not a credential
		Mounts:  mount,
		Extra:   []string{"--security-opt", "seccomp=" + abs},
	})
	if ctx.Err() != nil {
		t.Fatalf("the launcher given a token with a carriage return did not exit within %s: it served", startWithin)
	}
	if err != nil {
		t.Fatal(err)
	}
	out := string(res.Stdout) + string(res.Stderr)
	checks := harness.NewChecks(t)
	harness.Equal(checks, "the launcher exits 1 on a token with a carriage return", 1, res.Code)
	harness.Equal(checks, "it says so in one line", "divbast-chromium: CHROMIUM_TOKEN_FILE: the secret holds a carriage return (\\r): "+
		"only the one \\n or \\r\\n that may end the file is taken off, and no secret may hold one\n", out)
	checks.True("the line never holds the token", !strings.Contains(out, testToken), "")
}

// secretDir writes files, by name, into a directory every user can read,
// for a container to mount read-only.
func secretDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil { //nolint:gosec // G306: read by the container's uid, which is not the test's
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // G302: entered by the container's uid, which is not the test's
		t.Fatal(err)
	}
	return dir
}
