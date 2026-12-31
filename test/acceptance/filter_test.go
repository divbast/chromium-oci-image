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

// proxyOffInternet is in the log line for a handshake refused over the
// connection URL's proxy.
const proxyOffInternet = "its proxy server is not on the public internet"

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

	lines := l.logLines(t, "refused a connection to ", 0,
		refusedLine("127.0.0.1"), refusedLine("localhost"), refusedLine(privateNet), refusedLine(metadata))
	checks := harness.NewChecks(t)
	for _, host := range []string{"127.0.0.1", "localhost", privateNet, metadata} {
		checks.True("the filter logs its refusal of "+host, anyHolds(lines, refusedLine(host)), fmt.Sprintf("%q", lines))
	}
	checks.True("the handshake's refusal of the URL's proxy is logged",
		anyHolds(l.logLines(t, "refused a connection from ", 0, proxyOffInternet), proxyOffInternet), "")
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
		"private:more", "private-path:/image.png",
		// The private listener answers a proxy's request as it answers any
		"context:http://"+private, "goto:http://site.example/", "title:"+privateTitle,
		"private:more")
	lines := l.logLines(t, "refused a connection to ", 0)
	harness.Equal(harness.NewChecks(t), "the filter refuses nothing", 0, len(lines))
}

// proxiedTitle is the title of the page the fixture's proxy of kind
// answers for host with, as the probe's fixture writes it.
func proxiedTitle(kind, host string) string {
	return "proxied by the " + kind + " proxy for " + host
}

// throughProxy loads, through a proxy of kind, a public name, a private
// network's address, and loopback by address and by name: each goes to
// the proxy, which answers it, and none reaches the private listener on
// the browser's own loopback. Where loopback leads is the proxy's to
// decide, from where it runs; the fixture's proxy answers every request
// itself.
func throughProxy(kind string) []string {
	return []string{
		"goto:http://site.example/", "title:" + proxiedTitle(kind, "site.example"),
		"goto:http://" + privateNet + "/", "title:" + proxiedTitle(kind, privateNet),
		"goto:http://" + private + "/", "title:" + proxiedTitle(kind, private),
		"goto:http://localhost:" + privatePort + "/", "title:" + proxiedTitle(kind, "localhost:"+privatePort),
		"private:0",
	}
}

// tookLoopback checks the fixture's proxies logged loopback's requests,
// by address and by name, as forwarded to them.
func tookLoopback(t *testing.T, checks *harness.Checks, l *launched) {
	t.Helper()
	wants := []string{
		"the http proxy took GET 127.0.0.1:", "the http proxy took GET localhost:",
		"the socks5 proxy took CONNECT 127.0.0.1:", "the socks5 proxy took CONNECT localhost:",
	}
	took := linesOf(t, l.fixtureC, "fixture: the ", 0, wants...)
	for _, want := range wants {
		checks.True("loopback is forwarded: "+want, anyHolds(took, want), fmt.Sprintf("%q", took))
	}
}

// The fixture's lines for the public name its proxies took.
const (
	httpTookSite  = "the http proxy took GET site.example"
	socksTookSite = "the socks5 proxy took CONNECT site.example:80"
)

// TestChainedProxyByURL names the fixture's HTTP proxy, then its SOCKS5
// proxy, in the connection's URL: a public name and a private network's
// address go to that proxy, which answers them, since only the proxy's
// own address is the filter's to check. Loopback, by address and by
// name, and the link-local metadata address go past the proxy, as
// Chromium's own rules send them when a proxy names no bypass list, to
// the filter, which refuses them: neither the proxy nor the private
// listener sees them.
func TestChainedProxyByURL(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true})
	for _, p := range []struct{ kind, url string }{
		{"http", "http://" + l.fixture + ":" + strconv.Itoa(httpProxyPort)},
		{"socks5", "socks5://" + l.fixture + ":" + strconv.Itoa(socksPort)},
	} {
		l.session(t, "playwright", "--proxy-server="+url.QueryEscape(p.url), "page",
			"goto:http://site.example/", "title:"+proxiedTitle(p.kind, "site.example"),
			"goto:http://"+privateNet+"/", "title:"+proxiedTitle(p.kind, privateNet),
			"goto:http://"+private+"/", "goto:http://localhost:"+privatePort+"/", "goto:http://"+metadata+"/",
			"private:0")
	}
	checks := harness.NewChecks(t)
	refused := l.logLines(t, "refused a connection to ", 0,
		refusedLine("127.0.0.1"), refusedLine("localhost"), refusedLine(metadata))
	for _, host := range []string{"127.0.0.1", "localhost", metadata} {
		checks.True("the filter refuses "+host+", sent past the proxy", anyHolds(refused, refusedLine(host)), fmt.Sprintf("%q", refused))
	}
	took := linesOf(t, l.fixtureC, "fixture: the ", 0, httpTookSite, socksTookSite)
	checks.True("the HTTP proxy took the requests", anyHolds(took, httpTookSite), fmt.Sprintf("%q", took))
	checks.True("the SOCKS5 proxy took the requests", anyHolds(took, socksTookSite), fmt.Sprintf("%q", took))
	for _, host := range []string{"127.0.0.1", "localhost", metadata} {
		checks.True("no proxy took "+host, !anyHolds(took, "proxy took GET "+host) && !anyHolds(took, "proxy took CONNECT "+host),
			fmt.Sprintf("%q", took))
	}
}

// TestChainedProxyByCDP names the fixture's proxies as browser contexts'
// proxyServer, as Playwright's new_context(proxy=...) does, with
// <-loopback> first in the bypass list: each context's pages, a private
// network's address and loopback among them, go to its proxy. A
// context's proxyBypassList sends the hosts it names past the proxy,
// straight to the egress filter, which still checks them: the fixture
// loads direct, and loopback is refused.
func TestChainedProxyByCDP(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true})
	httpProxy := "http://" + l.fixture + ":" + strconv.Itoa(httpProxyPort)
	steps := append([]string{"context:" + httpProxy}, throughProxy("http")...)
	steps = append(steps, "context:socks5://"+l.fixture+":"+strconv.Itoa(socksPort))
	steps = append(steps, throughProxy("socks5")...)
	l.session(t, "playwright", "-", append(steps,
		"context:"+httpProxy+"|"+l.fixture+",localhost",
		"goto:http://site.example/", "title:"+proxiedTitle("http", "site.example"),
		"goto:"+l.fixtureURL("/"), "title:"+fixtureTitle,
		"goto:http://localhost:"+privatePort+"/",
		"private:0")...)
	checks := harness.NewChecks(t)
	checks.True("the bypassed loopback is refused by the filter", anyHolds(l.logLines(t, "refused a connection to ", 0, refusedLine("localhost")), refusedLine("localhost")), "")
	tookLoopback(t, checks, l)
	const direct = "the page server took GET /"
	took := linesOf(t, l.fixtureC, "fixture: the ", 0, direct, httpTookSite, socksTookSite)
	checks.True("the bypassed fixture is reached direct", anyHolds(took, direct), fmt.Sprintf("%q", took))
	checks.True("the HTTP proxy took the requests", anyHolds(took, httpTookSite), fmt.Sprintf("%q", took))
	checks.True("the SOCKS5 proxy took the requests", anyHolds(took, socksTookSite), fmt.Sprintf("%q", took))
}
