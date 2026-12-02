// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package egress

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// The login the fake proxies want, and the header a client sends it in.
var (
	goodLogin = "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("user:pa:ss")) + "\r\n"
	badLogin  = "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("user:wrong")) + "\r\n"
)

// answer is what the filter answered: its status, and its
// Proxy-Authenticate.
type answer struct {
	status    int
	challenge string
}

// connectWith asks the filter at addr to CONNECT to target with header,
// and returns the connection and the filter's answer.
func connectWith(t *testing.T, addr, target, header string) (c net.Conn, br *bufio.Reader, a answer) {
	t.Helper()
	c = dialFilter(t, addr)
	if _, err := fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n%s\r\n", target, target, header); err != nil {
		t.Fatal(err)
	}
	br = bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	// A tunnel's answer has no body: what follows is the tunnel's
	_ = resp.Body.Close()
	return c, br, answer{resp.StatusCode, resp.Header.Get("Proxy-Authenticate")}
}

// plainWith sends an absolute-form GET with header, and returns the
// answer and its body.
func plainWith(t *testing.T, addr, rawURL, header string) (a answer, body string) {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	c := dialFilter(t, addr)
	if _, err = fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\n%s\r\n", rawURL, u.Host, header); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer{resp.StatusCode, resp.Header.Get("Proxy-Authenticate")}, string(b)
}

// wantChallenge checks a is the filter's own 407, with a Basic
// challenge.
func wantChallenge(t *testing.T, what string, a answer) {
	t.Helper()
	if a.status != http.StatusProxyAuthRequired {
		t.Errorf("%s: answered %d, want 407", what, a.status)
		return
	}
	if !strings.HasPrefix(a.challenge, `Basic realm="`) {
		t.Errorf("%s: Proxy-Authenticate %q, want a Basic challenge", what, a.challenge)
	}
}

// loginProxy starts an upstream proxy of kind, http or socks5, that wants
// the login, in front of a backend, and a filter that chains to it. It
// returns the filter's address and its log.
func loginProxy(t *testing.T, kind string) (addr string, l *logLines, creds func() []string) {
	t.Helper()
	b := backend(t)
	pl := listen(t)
	r := resolver(map[string][]string{"proxy.example": {publicIP}})
	var upstream string
	switch kind {
	case "http":
		var p fakeHTTPProxy
		go p.serve(t, pl, hostOf(t, b))
		upstream = "http://proxy.example:3128"
		creds = func() []string { p.mu.Lock(); defer p.mu.Unlock(); return slices.Clone(p.auth) }
	case "socks5":
		var p fakeSOCKS5
		go p.serve(t, pl, hostOf(t, b))
		upstream = "socks5://proxy.example:1080"
		creds = func() []string { p.mu.Lock(); defer p.mu.Unlock(); return slices.Clone(p.creds) }
	}
	u, _ := url.Parse(upstream)
	d := &testDialer{routes: map[string]string{publicIP + ":" + u.Port(): pl.Addr().String()}}
	l = &logLines{}
	return start(t, false, upstream, r, d, l), l, creds
}

// TestProxyLoginRelayed chains to an HTTP and a SOCKS5 proxy that each
// want a user name and password. Without a login, the filter answers
// with its own 407 and a Basic challenge, as Chromium needs to ask its
// client for one, and logs nothing; with the right login, in the
// Proxy-Authorization the client retries with, the request goes through,
// and the site sees no Proxy- header; with a wrong one, the filter
// answers 407 again and logs the proxy's refusal. No log line holds the
// password, or the header's value.
func TestProxyLoginRelayed(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"http", "socks5"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			addr, l, _ := loginProxy(t, kind)

			_, _, resp := connectWith(t, addr, "site.example:443", "")
			wantChallenge(t, "CONNECT with no login", resp)
			resp, _ = plainWith(t, addr, "http://site.example/page", "")
			wantChallenge(t, "GET with no login", resp)
			if lines := l.all(); len(lines) != 0 {
				t.Errorf("a request with no login was logged: %q", lines)
			}

			c, br, resp := connectWith(t, addr, "site.example:443", goodLogin)
			if resp.status != http.StatusOK {
				t.Fatalf("CONNECT with the login answered %d", resp.status)
			}
			if got := getThrough(t, c, br, "site.example"); got != "target=/through host=site.example proxy-headers=[]" {
				t.Errorf("through the tunnel the site saw %q", got)
			}
			resp, body := plainWith(t, addr, "http://site.example/page?q=1", goodLogin)
			if resp.status != http.StatusOK || body != "target=/page?q=1 host=site.example proxy-headers=[]" {
				t.Errorf("GET with the login: %d %q", resp.status, body)
			}

			_, _, resp = connectWith(t, addr, "site.example:443", badLogin)
			wantChallenge(t, "CONNECT with a wrong login", resp)
			resp, _ = plainWith(t, addr, "http://site.example/page", badLogin)
			wantChallenge(t, "GET with a wrong login", resp)
			lines := l.all()
			if len(lines) != 2 {
				t.Errorf("a wrong login logged %q, want a line for each request", lines)
			}
			for _, line := range lines {
				if !strings.Contains(line, "could not reach site.example through the proxy proxy.example") {
					t.Errorf("log line %q does not name the proxy's refusal", line)
				}
				for _, secret := range []string{"wrong", "pa:ss", "dXNlcj", "Basic"} {
					if strings.Contains(line, secret) {
						t.Errorf("log line %q holds %q", line, secret)
					}
				}
			}
		})
	}
}

// TestProxyLoginSentToProxyAlone holds the client's login to the proxy:
// the HTTP proxy gets it, decoded and encoded again, as
// Proxy-Authorization, and the SOCKS5 proxy as its user name and
// password; a header that is not a Basic login counts as none.
func TestProxyLoginSentToProxyAlone(t *testing.T) {
	t.Parallel()
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:pa:ss"))
	addr, _, creds := loginProxy(t, "http")
	if _, _, resp := connectWith(t, addr, "site.example:443", goodLogin); resp.status != http.StatusOK {
		t.Fatalf("CONNECT answered %d", resp.status)
	}
	if got := creds(); !slices.Equal(got, []string{want}) {
		t.Errorf("the HTTP proxy saw %q, want %q", got, want)
	}
	for _, header := range []string{
		"Proxy-Authorization: Bearer abc\r\n",
		"Proxy-Authorization: Basic not-base64!\r\n",
		"Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("no-colon")) + "\r\n",
	} {
		_, _, resp := connectWith(t, addr, "site.example:443", header)
		wantChallenge(t, header, resp)
	}

	saddr, _, screds := loginProxy(t, "socks5")
	if _, _, resp := connectWith(t, saddr, "site.example:443", goodLogin); resp.status != http.StatusOK {
		t.Fatalf("SOCKS5 CONNECT answered %d", resp.status)
	}
	if got := screds(); !slices.Equal(got, []string{"user:pa:ss"}) {
		t.Errorf("the SOCKS5 proxy saw %q", got)
	}
}

// TestNoLoginWithoutProxy is a filter with no upstream proxy, and one
// whose bypass list sends the target direct: neither ever asks for a
// login, and a login the client sends never reaches the site.
func TestNoLoginWithoutProxy(t *testing.T) {
	t.Parallel()
	b := backend(t)
	r := resolver(map[string][]string{"site.example": {publicIP}, "proxy.example": {publicIP}})
	d := &testDialer{routes: map[string]string{publicIP + ":80": hostOf(t, b), publicIP + ":443": hostOf(t, b)}}
	var l logLines
	direct := start(t, false, "", r, d, &l)
	for _, header := range []string{"", goodLogin} {
		resp, body := plainWith(t, direct, "http://site.example/x", header)
		if resp.status != http.StatusOK || body != "target=/x host=site.example proxy-headers=[]" {
			t.Errorf("direct GET with %q: %d %q", header, resp.status, body)
		}
		c, br, resp := connectWith(t, direct, "site.example:443", header)
		if resp.status != http.StatusOK {
			t.Errorf("direct CONNECT with %q: %d", header, resp.status)
			continue
		}
		if got := getThrough(t, c, br, "site.example"); got != "target=/through host=site.example proxy-headers=[]" {
			t.Errorf("direct tunnel with %q: the site saw %q", header, got)
		}
	}

	u, _ := url.Parse("http://proxy.example:3128")
	f, err := New(false, u, r)
	if err != nil {
		t.Fatal(err)
	}
	if f.Bypass, err = ParseBypass("site.example"); err != nil {
		t.Fatal(err)
	}
	f.Dial, f.Logf = d.dial, l.logf
	bypassed := startWith(t, f)
	resp, body := plainWith(t, bypassed, "http://site.example/y", goodLogin)
	if resp.status != http.StatusOK || body != "target=/y host=site.example proxy-headers=[]" {
		t.Errorf("bypassed GET with a login: %d %q", resp.status, body)
	}
}

// TestSOCKS5OffersLoginOnlyWhenHeld holds the methods the filter offers a
// SOCKS5 proxy to the login it has: no authentication alone without
// one, so a proxy that takes none is never told of a login, and both
// with one, no authentication first. A proxy that takes no
// authentication works either way, and is sent no user name or password
// when it picks none; a proxy that wants a login, offered none, refuses,
// and the client gets the filter's 407, then gets through with the login.
func TestSOCKS5OffersLoginOnlyWhenHeld(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, noAuth bool) (string, *fakeSOCKS5) {
		t.Helper()
		b := backend(t)
		pl := listen(t)
		p := &fakeSOCKS5{noAuth: noAuth}
		go p.serve(t, pl, hostOf(t, b))
		r := resolver(map[string][]string{"proxy.example": {publicIP}})
		d := &testDialer{routes: map[string]string{publicIP + ":1080": pl.Addr().String()}}
		return start(t, false, "socks5://proxy.example:1080", r, d, &logLines{}), p
	}
	offered := func(p *fakeSOCKS5) [][]byte {
		p.mu.Lock()
		defer p.mu.Unlock()
		return slices.Clone(p.offered)
	}
	creds := func(p *fakeSOCKS5) []string {
		p.mu.Lock()
		defer p.mu.Unlock()
		return slices.Clone(p.creds)
	}

	t.Run("a proxy that takes no login, without a login, then with one", func(t *testing.T) {
		t.Parallel()
		addr, p := setup(t, true)
		for _, header := range []string{"", goodLogin} {
			if _, _, a := connectWith(t, addr, "site.example:443", header); a.status != http.StatusOK {
				t.Errorf("CONNECT with %q answered %d, want 200", header, a.status)
			}
		}
		if got, want := offered(p), [][]byte{{0}, {0, 2}}; !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("the filter offered %v, want %v", got, want)
		}
		if got := creds(p); len(got) != 0 {
			t.Errorf("the proxy was sent a login it did not ask for: %q", got)
		}
	})
	t.Run("a proxy that wants a login, with one, then without", func(t *testing.T) {
		t.Parallel()
		addr, p := setup(t, false)
		if _, _, a := connectWith(t, addr, "site.example:443", goodLogin); a.status != http.StatusOK {
			t.Errorf("CONNECT with the login answered %d, want 200", a.status)
		}
		_, _, a := connectWith(t, addr, "site.example:443", "")
		wantChallenge(t, "CONNECT with no login", a)
		if got, want := offered(p), [][]byte{{0, 2}, {0}}; !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("the filter offered %v, want %v", got, want)
		}
		if got := creds(p); !slices.Equal(got, []string{"user:pa:ss"}) {
			t.Errorf("the proxy saw %q", got)
		}
	})
}
