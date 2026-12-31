// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/divbast/ci/harness"
)

// The login the fixture's login proxies want, as the probe's fixture
// checks it.
const (
	proxyUser = "divbast"
	proxyPass = "proxy:pass"
)

// TestProxyLogin loads a page through each of the fixture's proxies that
// want a login, named in the connection's URL and as a browser context's
// proxyServer, by a client of each style. The filter answers Chromium
// with a 407; Chromium asks the client, over Fetch, as changedetection.io's
// Playwright and pyppeteer fetchers answer, and sends the request again
// with the login, which the filter gives the proxy, and the page loads.
// A page the context's bypass list sends direct, once the login is
// given, reaches the site with no Proxy- header. No log line of the
// launcher holds the password.
func TestProxyLogin(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true})
	httpLogin := "http://" + l.fixture + ":" + strconv.Itoa(httpLoginProxyPort)
	socksLogin := "socks5://" + l.fixture + ":" + strconv.Itoa(socksLoginPort)
	login := "login:" + proxyUser + "|" + proxyPass
	through := func(kind string) []string {
		return []string{
			login,
			"goto:http://site.example/", "title:" + proxiedTitle(kind, "site.example"),
			"logins:more",
		}
	}
	for _, style := range []string{"playwright", "pyppeteer"} {
		for _, p := range []struct{ kind, url string }{{"http-login", httpLogin}, {"socks5-login", socksLogin}} {
			// In the connection's URL
			l.session(t, style, "--proxy-server="+url.QueryEscape(p.url), append([]string{"page"}, through(p.kind)...)...)
			// As a browser context's proxy, with the fixture bypassed
			steps := append([]string{"context:" + p.url + "|" + l.fixture}, through(p.kind)...)
			l.session(t, style, "-", append(steps, "goto:"+l.fixtureURL("/headers"), "title:proxy headers: none")...)
		}
	}
	checks := harness.NewChecks(t)
	wants := []string{
		"the http-login proxy asked for a login for site.example",
		"the http-login proxy took GET site.example",
		"the socks5-login proxy took CONNECT site.example:80",
	}
	took := linesOf(t, l.fixtureC, "fixture: the ", 0, wants...)
	for _, want := range wants {
		checks.True("the fixture logged: "+want, anyHolds(took, want), fmt.Sprintf("%q", took))
	}
	checks.True("the SOCKS5 proxy never saw a wrong login", !anyHolds(took, "a wrong user name or password"), fmt.Sprintf("%q", took))
	logs, err := l.c.Logs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(proxyUser + ":" + proxyPass))
	for _, secret := range []string{proxyPass, encoded} {
		checks.True("no log line holds "+secret, !strings.Contains(logs, secret), "")
	}
}
