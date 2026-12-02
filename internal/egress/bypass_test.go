// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package egress

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestParseBypassRefuses(t *testing.T) {
	t.Parallel()
	for _, list := range []string{
		"://a.example",
		"ws://a.example",
		"wss://a.example",
		"ftp://a.example",
		"socks5://a.example",
		"http://10.0.0.0/8",
		"http://<local>",
		"a?.example",
		`a\*.example`,
		"[fefe::]/40",
		"10.0.0.0/33",
		"10.1/16",
		"a.example:http",
		"a.example:65536",
		"a.example:-1",
		"127.1",
		"0x7f.0.0.1",
		"127.000.0.1",
		"::1",
		"a b.example",
		"bücher.example",
		"a.example/path",
		"<loopback>",
	} {
		if b, err := ParseBypass(list); err == nil {
			t.Errorf("ParseBypass(%q) = %v, want an error", list, b)
		} else if !strings.Contains(err.Error(), "the rule ") {
			t.Errorf("ParseBypass(%q): %q does not name the rule", list, err)
		}
	}
}

func TestBypassMatches(t *testing.T) {
	t.Parallel()
	type target struct {
		host string
		port uint16
	}
	for list, want := range map[string]map[target]bool{
		// Chromium's own examples
		"foobar.com": {
			{"foobar.com", 443}: true, {"FooBar.com", 80}: true, {"www.foobar.com", 443}: false, {"foobar.com.", 443}: false,
		},
		"*foobar.com": {
			{"foobar.com", 443}: true, {"blahfoobar.com", 443}: true, {"foo.foobar.com", 80}: true, {"foobar.org", 443}: false,
		},
		"*.org:443": {
			{"a.org", 443}: true, {"a.b.org", 443}: true, {"a.org", 80}: false, {"org", 443}: false,
		},
		".google.com": {
			{"calendar.google.com", 443}: true, {"foo.bar.google.com", 443}: true, {"google.com", 443}: false,
		},
		"x.*.y.com:99": {
			{"x.a.y.com", 99}: true, {"x.a.b.y.com", 99}: true, {"x.y.com", 99}: false, {"x.a.y.com", 98}: false,
		},
		"*": {
			{"anything.example", 1}: true, {"10.0.0.1", 443}: true,
		},
		// IP literals, compared as addresses, with and without a port
		// (loopback addresses would match the implicit rules anyway)
		"203.0.113.1": {
			{"203.0.113.1", 80}: true, {"203.0.113.2", 80}: false, {"example.com", 80}: false,
		},
		"[2001:db8:0::1]": {
			{"2001:db8::1", 443}: true, {"2001:db8::2", 443}: false,
		},
		"[2001:db8::1]:99": {
			{"2001:db8::1", 99}: true, {"2001:db8::1", 98}: false,
		},
		"10.0.0.1:8080": {
			{"10.0.0.1", 8080}: true, {"10.0.0.1", 80}: false,
		},
		// Ranges apply to IP literals alone, never to a name
		"192.168.1.1/16": {
			{"192.168.7.9", 443}: true, {"192.169.0.1", 443}: false, {"lan.example", 443}: false, {"::ffff:192.168.0.1", 443}: true,
		},
		"fefe:13::abc/33": {
			{"fefe:13::1", 443}: true, {"fefe:14::1", 443}: false,
		},
		// A wildcard pattern reads an IP literal as text, as Chromium does
		"192.168.*": {
			{"192.168.0.1", 443}: true, {"10.0.0.1", 443}: false,
		},
		"*.10": {
			{"1.2.3.10", 443}: true, {"a.10", 443}: true, {"1.2.3.11", 443}: false,
		},
		"<local>": {
			{"intranet", 80}: true, {"intranet.", 80}: false, {"a.example", 80}: false, {"2001:db8::1", 80}: false, {"10.0.0.1", 80}: false,
		},
		// Separators, spaces and empty entries
		"a.example ; b.example,,c.example;\t": {
			{"a.example", 1}: true, {"b.example", 1}: true, {"c.example", 1}: true, {"d.example", 1}: false,
		},
		// No list: Chromium's implicit rules alone
		"": {
			{"localhost", 80}: true, {"LOCALHOST", 80}: true, {"localhost.", 80}: true, {"a.localhost", 80}: true,
			{"127.0.0.1", 80}: true, {"127.9.9.9", 80}: true, {"::1", 80}: true,
			{"169.254.169.254", 80}: true, {"fe80::1", 80}: true,
			{"0.0.0.0", 80}: true, {"::", 80}: true, {"::ffff:0.0.0.0", 80}: true,
			{"10.0.0.1", 80}: false, {"example.com", 80}: false, {"localhost.example", 80}: false,
		},
		// <-loopback> takes the implicit rules away
		"<-loopback>": {
			{"localhost", 80}: false, {"127.0.0.1", 80}: false, {"169.254.169.254", 80}: false,
		},
		"<-Loopback>": {
			{"localhost", 80}: false,
		},
		// Playwright's own list: <-loopback>, then the user's
		"<-loopback>,*.lan,10.0.0.0/8": {
			{"printer.lan", 631}: true, {"10.1.2.3", 443}: true, {"localhost", 80}: false, {"example.com", 443}: false,
		},
		// Later rules win: a rule after <-loopback> bypasses again
		"<-loopback>;127.0.0.1": {
			{"127.0.0.1", 80}: true, {"localhost", 80}: false,
		},
		"127.0.0.1;<-loopback>": {
			{"127.0.0.1", 80}: false,
		},
	} {
		b, err := ParseBypass(list)
		if err != nil {
			t.Errorf("ParseBypass(%q) = %v", list, err)
			continue
		}
		// A rule with no scheme decides alike for a tunnel and a plain
		// request
		for tg, w := range want {
			for _, tunnel := range []bool{false, true} {
				if got := b.Matches(tg.host, tg.port, tunnel); got != w {
					t.Errorf("ParseBypass(%q).Matches(%q, %d, %v) = %v, want %v", list, tg.host, tg.port, tunnel, got, w)
				}
			}
		}
	}
}

// TestBypassSchemes holds a rule's scheme to the kind of request: http://
// to a plain request alone, https:// to a tunnel alone, which is how
// Chromium sends https and wss through an HTTP proxy.
func TestBypassSchemes(t *testing.T) {
	t.Parallel()
	type target struct {
		host   string
		port   uint16
		tunnel bool
	}
	for list, want := range map[string]map[target]bool{
		"http://a.example": {
			{"a.example", 80, false}: true, {"a.example", 443, true}: false, {"a.example", 80, true}: false,
		},
		"https://a.example": {
			{"a.example", 443, true}: true, {"a.example", 80, false}: false,
		},
		"HTTPS://.b.example:8443": {
			{"x.b.example", 8443, true}: true, {"x.b.example", 8443, false}: false, {"x.b.example", 443, true}: false,
		},
		"http://203.0.113.1": {
			{"203.0.113.1", 80, false}: true, {"203.0.113.1", 443, true}: false,
		},
		"https://[2001:db8::1]:99": {
			{"2001:db8::1", 99, true}: true, {"2001:db8::1", 99, false}: false,
		},
		// Later rules win across schemes too
		"a.example;<-loopback>,http://localhost": {
			{"localhost", 80, false}: true, {"localhost", 443, true}: false, {"a.example", 443, true}: true,
		},
	} {
		b, err := ParseBypass(list)
		if err != nil {
			t.Errorf("ParseBypass(%q) = %v", list, err)
			continue
		}
		for tg, w := range want {
			if got := b.Matches(tg.host, tg.port, tg.tunnel); got != w {
				t.Errorf("ParseBypass(%q).Matches(%q, %d, %v) = %v, want %v", list, tg.host, tg.port, tg.tunnel, got, w)
			}
		}
	}
}

// TestBypassMappedAddresses holds an IP address rule to an IPv4 address
// in either form, as a range rule is.
func TestBypassMappedAddresses(t *testing.T) {
	t.Parallel()
	for list, host := range map[string]string{
		"203.0.113.1":          "::ffff:203.0.113.1",
		"[::ffff:203.0.113.1]": "203.0.113.1",
	} {
		b, err := ParseBypass(list)
		if err != nil {
			t.Fatal(err)
		}
		if !b.Matches(host, 443, true) {
			t.Errorf("ParseBypass(%q).Matches(%q) = false, want true", list, host)
		}
	}
}

// otherPublicIP is a second public address, for a host the filter
// reaches directly.
const otherPublicIP = "93.184.215.15"

// bypassFilter starts a filter that chains to a fake HTTP proxy on
// loopback, with the bypass list given, and a direct route from
// otherPublicIP:443 and :80 to a backend.
func bypassFilter(t *testing.T, allow bool, list string) (addr string, p *fakeHTTPProxy, d *testDialer, l *logLines) {
	t.Helper()
	b := backend(t)
	pl := listen(t)
	p = &fakeHTTPProxy{}
	go p.serve(t, pl, hostOf(t, b))
	r := resolver(map[string][]string{
		"proxy.example":   {publicIP},
		"direct.example":  {otherPublicIP},
		"private.example": {"10.0.0.7"},
	})
	d = &testDialer{routes: map[string]string{
		publicIP + ":3128":      pl.Addr().String(),
		otherPublicIP + ":443":  hostOf(t, b),
		otherPublicIP + ":80":   hostOf(t, b),
		"10.0.0.7:443":          hostOf(t, b),
		"127.0.0.1:443":         hostOf(t, b),
		"[2001:db8::1]:443":     hostOf(t, b),
		"[fefe:13::abc]:443":    hostOf(t, b),
		"[2001:db8:0:1::]:443":  hostOf(t, b),
		"[2001:db8::abcd]:9999": hostOf(t, b),
	}}
	l = &logLines{}
	u, _ := url.Parse("http://proxy.example:3128")
	f, err := New(allow, u, r)
	if err != nil {
		t.Fatal(err)
	}
	bp, err := ParseBypass(list)
	if err != nil {
		t.Fatal(err)
	}
	f.Dial, f.Logf, f.Bypass = d.dial, l.logf, bp
	return startWith(t, f), p, d, l
}

func (p *fakeHTTPProxy) asked() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.targets)
}

// TestBypassHostGoesDirect is a bypass host, by CONNECT and by plain
// HTTP: the filter connects to it itself, after the usual check, and the
// upstream proxy is never asked.
func TestBypassHostGoesDirect(t *testing.T) {
	t.Parallel()
	addr, p, d, l := bypassFilter(t, false, "<-loopback>,direct.example")
	c, br, status := connect(t, addr, "direct.example:443")
	if status != http.StatusOK {
		t.Fatalf("CONNECT answered %d, want 200", status)
	}
	if got := getThrough(t, c, br, "direct.example"); !strings.HasPrefix(got, "target=/through") {
		t.Errorf("through the tunnel: %q", got)
	}
	// Direct, a plain request goes in origin form, with no proxy header
	status, body := plainGet(t, addr, "http://direct.example/x?q=1", "")
	if status != http.StatusOK || !strings.HasPrefix(body, "target=/x?q=1 ") || !strings.Contains(body, "proxy-headers=[]") {
		t.Errorf("plain GET answered %d %q", status, body)
	}
	if got := p.asked(); len(got) != 0 {
		t.Errorf("the proxy was asked for %q, want nothing", got)
	}
	want := []string{otherPublicIP + ":443", otherPublicIP + ":80"}
	if got := d.addresses(); !slices.Equal(got, want) {
		t.Errorf("dialed %q, want %q", got, want)
	}
	if got := l.all(); len(got) != 0 {
		t.Errorf("logged %q", got)
	}
}

// TestBypassSchemeRules sends a host direct for the one kind of request
// its rule's scheme names, and through the proxy for the other.
func TestBypassSchemeRules(t *testing.T) {
	t.Parallel()
	t.Run("http", func(t *testing.T) {
		t.Parallel()
		addr, p, _, _ := bypassFilter(t, false, "<-loopback>,http://direct.example")
		if status, body := plainGet(t, addr, "http://direct.example/x", ""); status != http.StatusOK || !strings.HasPrefix(body, "target=/x ") {
			t.Errorf("plain GET answered %d %q, want it direct", status, body)
		}
		if _, _, status := connect(t, addr, "direct.example:443"); status != http.StatusOK {
			t.Errorf("CONNECT answered %d, want 200", status)
		}
		if got := p.asked(); !slices.Equal(got, []string{"CONNECT direct.example:443"}) {
			t.Errorf("the proxy was asked for %q, want the CONNECT alone", got)
		}
	})
	t.Run("https", func(t *testing.T) {
		t.Parallel()
		addr, p, d, _ := bypassFilter(t, false, "<-loopback>,https://direct.example")
		if _, _, status := connect(t, addr, "direct.example:443"); status != http.StatusOK {
			t.Errorf("CONNECT answered %d, want 200", status)
		}
		if status, _ := plainGet(t, addr, "http://direct.example/x", ""); status != http.StatusOK {
			t.Errorf("plain GET answered %d, want 200", status)
		}
		if got := p.asked(); !slices.Equal(got, []string{"GET http://direct.example/x"}) {
			t.Errorf("the proxy was asked for %q, want the plain GET alone", got)
		}
		if got := d.addresses(); !slices.Contains(got, otherPublicIP+":443") {
			t.Errorf("dialed %q, want the CONNECT direct", got)
		}
	})
}

// TestBypassPrivateRefused is a bypass host at a private address: refused
// as any direct connection to one is, unless the operator allows them.
func TestBypassPrivateRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		list, target string
	}{
		{"<-loopback>,private.example", "private.example:443"},
		{"<-loopback>,10.0.0.0/8", "10.0.0.7:443"},
		// With no <-loopback>, Chromium's implicit rules send loopback direct
		{"", "127.0.0.1:443"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			t.Parallel()
			addr, p, d, l := bypassFilter(t, false, tc.list)
			if _, _, status := connect(t, addr, tc.target); status != http.StatusForbidden {
				t.Errorf("CONNECT answered %d, want 403", status)
			}
			if got := p.asked(); len(got) != 0 {
				t.Errorf("the proxy was asked for %q, want nothing", got)
			}
			if got := d.addresses(); len(got) != 0 {
				t.Errorf("dialed %q, want nothing", got)
			}
			host, _, _ := strings.Cut(tc.target, ":")
			if got, want := l.all(), fmt.Sprintf(refusedLine, host); !slices.Equal(got, []string{want}) {
				t.Errorf("logged %q, want %q", got, want)
			}

			addr, p, _, _ = bypassFilter(t, true, tc.list)
			if _, _, status := connect(t, addr, tc.target); status != http.StatusOK {
				t.Errorf("allowed, CONNECT answered %d, want 200", status)
			}
			if got := p.asked(); len(got) != 0 {
				t.Errorf("allowed, the proxy was asked for %q, want nothing", got)
			}
		})
	}
}

// TestNonBypassGoesUpstream is every target the list does not name: the
// upstream proxy gets it, as given.
func TestNonBypassGoesUpstream(t *testing.T) {
	t.Parallel()
	addr, p, d, _ := bypassFilter(t, false, "<-loopback>,direct.example,10.0.0.0/8")
	for _, target := range []string{"other.example:443", "www.direct.example:443", "127.0.0.1:443", "private.example:443"} {
		if _, _, status := connect(t, addr, target); status != http.StatusOK {
			t.Errorf("CONNECT %s answered %d, want 200", target, status)
		}
	}
	if status, _ := plainGet(t, addr, "http://other.example/y", ""); status != http.StatusOK {
		t.Errorf("plain GET answered %d, want 200", status)
	}
	want := []string{
		"CONNECT other.example:443", "CONNECT www.direct.example:443", "CONNECT 127.0.0.1:443",
		"CONNECT private.example:443", "GET http://other.example/y",
	}
	if got := p.asked(); !slices.Equal(got, want) {
		t.Errorf("the proxy was asked for %q, want %q", got, want)
	}
	for _, a := range d.addresses() {
		if a != publicIP+":3128" {
			t.Errorf("dialed %s directly", a)
		}
	}
}

// TestBypassIPv6Target holds the target as Chromium writes it in a
// CONNECT, in brackets, to the rules.
func TestBypassIPv6Target(t *testing.T) {
	t.Parallel()
	addr, p, _, _ := bypassFilter(t, true, "<-loopback>,[2001:db8::1],fefe:13::/33,[2001:db8::abcd]:9999")
	for _, target := range []string{"[2001:db8::1]:443", "[fefe:13::abc]:443", "[2001:db8::abcd]:9999"} {
		if _, _, status := connect(t, addr, target); status != http.StatusOK {
			t.Errorf("CONNECT %s answered %d, want 200", target, status)
		}
	}
	if got := p.asked(); len(got) != 0 {
		t.Errorf("the proxy was asked for %q, want nothing", got)
	}
	if _, _, status := connect(t, addr, "[2001:db8:0:1::]:443"); status != http.StatusOK {
		t.Errorf("CONNECT answered %d, want 200", status)
	}
	if got := p.asked(); !slices.Equal(got, []string{"CONNECT [2001:db8:0:1::]:443"}) {
		t.Errorf("the proxy was asked for %q", got)
	}
}

// TestImplicitBypassChecked is a filter with an upstream proxy and only
// Chromium's implicit rules, as a proxy named in the connection URL
// gets: loopback and link-local go past the proxy, to the filter's own
// check, which refuses them, and the proxy is never asked; a private
// network's address, which no implicit rule names, goes to the proxy.
func TestImplicitBypassChecked(t *testing.T) {
	t.Parallel()
	b := backend(t)
	pl := listen(t)
	var p fakeHTTPProxy
	go p.serve(t, pl, hostOf(t, b))
	r := resolver(map[string][]string{"proxy.example": {publicIP}, "localhost": {"127.0.0.1"}})
	d := &testDialer{routes: map[string]string{publicIP + ":3128": pl.Addr().String()}}
	u, _ := url.Parse("http://proxy.example:3128")
	f, err := New(false, u, r)
	if err != nil {
		t.Fatal(err)
	}
	var l logLines
	f.Dial, f.Logf, f.Bypass = d.dial, l.logf, ImplicitBypass()
	addr := startWith(t, f)
	for _, target := range []string{"127.0.0.1:443", "localhost:443", "169.254.169.254:443", "[::1]:443"} {
		if _, _, status := connect(t, addr, target); status != http.StatusForbidden {
			t.Errorf("CONNECT %s answered %d, want 403", target, status)
		}
	}
	if status, _ := plainGet(t, addr, "http://localhost/x", ""); status != http.StatusForbidden {
		t.Errorf("GET localhost answered %d, want 403", status)
	}
	if _, _, status := connect(t, addr, "10.0.0.1:443"); status != http.StatusOK {
		t.Errorf("CONNECT 10.0.0.1 answered %d, want the proxy's 200", status)
	}
	if want := []string{"CONNECT 10.0.0.1:443"}; !slices.Equal(p.asked(), want) {
		t.Errorf("the proxy was asked for %q, want %q", p.asked(), want)
	}
}
