// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/divbast/ci/harness"
)

// The probe's private listener, a page server on loopback in the
// launcher's container, as its session steps name it: by address and
// port, and by its port alone.
const (
	private     = "{private}"
	privatePort = "{private-port}"
)

// Addresses off the public internet that nothing in the test listens
// on: a private network's, and the link-local one cloud metadata
// services answer on. The filter refuses each without dialling it.
const (
	privateNet = "10.255.255.1"
	metadata   = "169.254.169.254"
)

// refusedLine is the filter's log line for a target it refuses.
func refusedLine(host string) string {
	return "refused a connection to " + host + ": it resolves only to addresses that are not on the public internet"
}

// TestPrivateAddressRefused has a page reach for addresses off the public
// internet, each through the egress filter, with
// ALLOW_IANA_RESTRICTED_ADDRESSES unset: loopback directly, by a name
// that resolves to it, by a redirect from the fixture and as an image
// on the fixture's page; a private network's address and the metadata
// address directly; and a browser context whose proxyServer is on
// loopback. Not one request reaches the private listener, the filter
// logs each refusal, the context is refused with a CDP error, and a
// proxy off the public internet in the connection's URL is refused at
// the handshake. The fixture, on a public address, still loads.
func TestPrivateAddressRefused(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true})
	localhost := "localhost:" + privatePort
	l.session(t, "playwright", "-", "page",
		"goto:"+l.fixtureURL("/"), "title:"+fixtureTitle,
		"goto:http://"+private+"/",
		"goto:http://"+localhost+"/",
		"goto:"+l.fixtureURL("/redirect?to=http://"+private+"/"),
		"goto:"+l.fixtureURL("/sub?src=http://"+localhost+"/image.png"),
		"goto:http://"+privateNet+"/",
		"goto:http://"+metadata+"/latest/meta-data/",
		"context-refused:http://"+private,
		"context-refused:socks5://"+localhost,
		"private:0")
	l.handshake(t, tokenQuery("--proxy-server="+url.QueryEscape("http://127.0.0.1:3128")), http.StatusBadRequest, bodyProxy)

	lines := l.logLines(t, "refused a connection to ")
	checks := harness.NewChecks(t)
	for _, host := range []string{"127.0.0.1", "localhost", privateNet, metadata} {
		checks.True("the filter logs its refusal of "+host, anyHolds(lines, refusedLine(host)), fmt.Sprintf("%q", lines))
	}
	checks.True("the handshake's refusal of the URL's proxy is logged",
		anyHolds(l.logLines(t, "refused a connection from "), "its proxy server is not on the public internet"), "")
}

// TestAllowRestrictedLetsThrough is the same with
// ALLOW_IANA_RESTRICTED_ADDRESSES=true: the private listener's page loads
// directly, by name and by redirect, its image is fetched, and a browser
// context whose proxyServer is the private listener is taken and used,
// and the filter refuses nothing.
func TestAllowRestrictedLetsThrough(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true, env: map[string]string{"ALLOW_IANA_RESTRICTED_ADDRESSES": "true"}})
	localhost := "localhost:" + privatePort
	l.session(t, "playwright", "-", "page",
		"goto:http://"+private+"/", "title:"+privateTitle,
		"goto:http://"+localhost+"/", "title:"+privateTitle,
		"goto:"+l.fixtureURL("/redirect?to=http://"+private+"/"), "title:"+privateTitle,
		"private:more",
		"goto:"+l.fixtureURL("/sub?src=http://"+localhost+"/image.png"), "title:"+fixtureTitle,
		"private:more",
		// The private listener answers a proxy's request as it answers any
		"context:http://"+private, "goto:http://site.example/", "title:"+privateTitle,
		"private:more")
	lines := l.logLines(t, "refused a connection to ")
	harness.Equal(harness.NewChecks(t), "the filter refuses nothing", 0, len(lines))
}

// proxiedTitle is the title of the page the fixture's proxy of kind
// answers for host with, as the probe's fixture writes it.
func proxiedTitle(kind, host string) string {
	return "proxied by the " + kind + " proxy for " + host
}

// TestChainedProxyByURL names the fixture's HTTP proxy, then its SOCKS5
// proxy, in the connection's URL: every page, a private network's
// address among them, goes to that proxy, which answers it, and the
// filter refuses nothing, since only the proxy's own address is its to
// check.
func TestChainedProxyByURL(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true})
	for _, p := range []struct{ kind, url string }{
		{"http", "http://" + l.fixture + ":" + strconv.Itoa(httpProxyPort)},
		{"socks5", "socks5://" + l.fixture + ":" + strconv.Itoa(socksPort)},
	} {
		l.session(t, "playwright", "--proxy-server="+url.QueryEscape(p.url), "page",
			"goto:http://site.example/", "title:"+proxiedTitle(p.kind, "site.example"),
			"goto:http://"+privateNet+"/", "title:"+proxiedTitle(p.kind, privateNet))
	}
	checks := harness.NewChecks(t)
	harness.Equal(checks, "the filter refuses nothing", 0, len(l.logLines(t, "refused a connection")))
	took := linesOf(t, l.fixtureC, "fixture: the ")
	checks.True("the HTTP proxy took the requests", anyHolds(took, "the http proxy took GET site.example"), fmt.Sprintf("%q", took))
	checks.True("the SOCKS5 proxy took the requests", anyHolds(took, "the socks5 proxy took CONNECT site.example:80"), fmt.Sprintf("%q", took))
}

// TestChainedProxyByCDP names the fixture's proxies as browser contexts'
// proxyServer, as Playwright's new_context(proxy=...) does: each
// context's pages go to its proxy. A context's proxyBypassList sends the
// hosts it names past the proxy, straight to the egress filter, which
// still checks them: the fixture loads direct, and loopback is refused.
func TestChainedProxyByCDP(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true})
	httpProxy := "http://" + l.fixture + ":" + strconv.Itoa(httpProxyPort)
	l.session(t, "playwright", "-",
		"context:"+httpProxy, "goto:http://site.example/", "title:"+proxiedTitle("http", "site.example"),
		"context:socks5://"+l.fixture+":"+strconv.Itoa(socksPort), "goto:http://site.example/", "title:"+proxiedTitle("socks5", "site.example"),
		"context:"+httpProxy+"|"+l.fixture+",localhost",
		"goto:http://site.example/", "title:"+proxiedTitle("http", "site.example"),
		"goto:"+l.fixtureURL("/"), "title:"+fixtureTitle,
		"goto:http://localhost:"+privatePort+"/",
		"private:0")
	checks := harness.NewChecks(t)
	checks.True("the bypassed loopback is refused by the filter", anyHolds(l.logLines(t, "refused a connection to "), refusedLine("localhost")), "")
	took := linesOf(t, l.fixtureC, "fixture: the ")
	checks.True("the bypassed fixture is reached direct", anyHolds(took, "the page server took GET /"), fmt.Sprintf("%q", took))
	checks.True("the HTTP proxy took the requests", anyHolds(took, "the http proxy took GET site.example"), fmt.Sprintf("%q", took))
	checks.True("the SOCKS5 proxy took the requests", anyHolds(took, "the socks5 proxy took CONNECT site.example:80"), fmt.Sprintf("%q", took))
}
