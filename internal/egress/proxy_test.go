// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// publicIP stands for a site on the public internet. The test dialer sends
// a connection for it to a test server on loopback.
const publicIP = "93.184.215.14"

// fakeResolver answers from a map and counts what it is asked.
type fakeResolver struct {
	mu      sync.Mutex
	answers map[string][]netip.Addr
	asked   []string
}

func (r *fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, host)
	a, ok := r.answers[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return a, nil
}

func (r *fakeResolver) questions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.asked)
}

func resolver(answers map[string][]string) *fakeResolver {
	r := &fakeResolver{answers: map[string][]netip.Addr{}}
	for host, as := range answers {
		for _, a := range as {
			r.answers[host] = append(r.answers[host], netip.MustParseAddr(a))
		}
	}
	return r
}

// testDialer sends each checked ip:port it is asked for to a real loopback
// address, and records every address it is asked for.
type testDialer struct {
	mu     sync.Mutex
	routes map[string]string
	dialed []string
}

func (d *testDialer) dial(ctx context.Context, network, address string) (net.Conn, error) {
	d.mu.Lock()
	d.dialed = append(d.dialed, address)
	to, ok := d.routes[address]
	d.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("test dialer: no route to %s", address)
	}
	if to == "broken" {
		// A connection that takes nothing written to it
		mine, theirs := net.Pipe()
		_ = theirs.Close()
		return mine, nil
	}
	var nd net.Dialer
	return nd.DialContext(ctx, network, to)
}

func (d *testDialer) addresses() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.dialed)
}

// logLines collects what the filter logs.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logLines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

// start makes a filter, starts it and returns its address.
func start(t *testing.T, allow bool, upstream string, r Resolver, d *testDialer, l *logLines) string {
	t.Helper()
	var u *url.URL
	if upstream != "" {
		var err error
		if u, err = url.Parse(upstream); err != nil {
			t.Fatal(err)
		}
	}
	f, err := New(allow, u, r)
	if err != nil {
		t.Fatal(err)
	}
	f.Dial = d.dial
	f.Logf = l.logf
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	addr, err := f.Listen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

// startWith is start for a test that sets more of the filter first.
func startWith(t *testing.T, f *Filter) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	addr, err := f.Listen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

// backend is an HTTP server on loopback that answers with what it was
// asked: the request line's target and the Host header.
func backend(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var proxyHeaders []string
		for k := range r.Header {
			if k == "Proxy" || strings.HasPrefix(k, "Proxy-") {
				proxyHeaders = append(proxyHeaders, k)
			}
		}
		// A plain-text answer to the test's own client, never rendered
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprintf(w, "target=%s host=%s proxy-headers=%v", r.RequestURI, r.Host, proxyHeaders) //nolint:gosec // G705: a text/plain answer to a test client, not a page
	}))
	t.Cleanup(s.Close)
	return s
}

func hostOf(t *testing.T, s *httptest.Server) string {
	t.Helper()
	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

// dialFilter opens a connection to the filter at addr, closed when the
// test ends.
func dialFilter(t *testing.T, addr string) net.Conn {
	t.Helper()
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	return c
}

// readAnswer reads one response from br, and returns its status and body.
func readAnswer(t *testing.T, br *bufio.Reader, req *http.Request) (status int, body string) {
	t.Helper()
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if req != nil && req.Method == http.MethodConnect {
		// A tunnel's answer has no body: what follows is the tunnel's
		return resp.StatusCode, ""
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// connect asks the filter at addr to CONNECT to target, with the login
// the fake proxies want, as Chromium sends it once its client has given
// one, and returns the connection and the filter's answer. A direct
// target never sees the login.
func connect(t *testing.T, addr, target string) (c net.Conn, br *bufio.Reader, status int) {
	t.Helper()
	c = dialFilter(t, addr)
	if _, err := fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n%s\r\n", target, target, goodLogin); err != nil {
		t.Fatal(err)
	}
	br = bufio.NewReader(c)
	status, _ = readAnswer(t, br, &http.Request{Method: http.MethodConnect})
	return c, br, status
}

// getThrough sends a GET for host over an open tunnel and returns the body.
func getThrough(t *testing.T, c net.Conn, br *bufio.Reader, host string) string {
	t.Helper()
	if _, err := fmt.Fprintf(c, "GET /through HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", host); err != nil {
		t.Fatal(err)
	}
	_, body := readAnswer(t, br, nil)
	return body
}

// plainGet sends an absolute-form request to the filter at addr, with
// header, or the login the fake proxies want when header holds none, and
// returns the answer's status and body.
func plainGet(t *testing.T, addr, rawURL, header string) (status int, body string) {
	t.Helper()
	if !strings.Contains(header, "Proxy-Authorization:") {
		header += goodLogin
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	c := dialFilter(t, addr)
	if _, err := fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\nProxy-Connection: keep-alive\r\n%s\r\n", rawURL, u.Host, header); err != nil {
		t.Fatal(err)
	}
	return readAnswer(t, bufio.NewReader(c), nil)
}

const refusedLine = "divbast-chromium: refused a connection to %s: it resolves only to addresses that are not on the public internet"

// TestConnectPublicAllowed is a CONNECT to a name that resolves to a
// public address: the filter opens the tunnel to that address.
func TestConnectPublicAllowed(t *testing.T) {
	t.Parallel()
	b := backend(t)
	r := resolver(map[string][]string{"public.example": {publicIP}})
	d := &testDialer{routes: map[string]string{publicIP + ":443": hostOf(t, b)}}
	var l logLines
	addr := start(t, false, "", r, d, &l)
	c, br, status := connect(t, addr, "public.example:443")
	if status != http.StatusOK {
		t.Fatalf("CONNECT answered %d, want 200", status)
	}
	if got := getThrough(t, c, br, "public.example"); got != "target=/through host=public.example proxy-headers=[]" {
		t.Errorf("through the tunnel: %q", got)
	}
	if got := d.addresses(); !slices.Equal(got, []string{publicIP + ":443"}) {
		t.Errorf("dialed %v", got)
	}
	if got := l.all(); len(got) != 0 {
		t.Errorf("logged %q, want nothing", got)
	}
}

// TestConnectPrivateRefused is a CONNECT to a name and to literal
// addresses that are not on the public internet: 403, nothing dialed, and
// one log line naming the host alone.
func TestConnectPrivateRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ target, host string }{
		{"private.example:443", "private.example"},
		{"10.1.2.3:443", "10.1.2.3"},
		{"[::1]:443", "::1"},
		{"[::ffff:169.254.169.254]:80", "::ffff:169.254.169.254"},
		{"localhost:9222", "localhost"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			t.Parallel()
			r := resolver(map[string][]string{
				"private.example": {"10.0.0.1", "fd00::1"},
				"localhost":       {"127.0.0.1", "::1"},
			})
			d := &testDialer{}
			var l logLines
			addr := start(t, false, "", r, d, &l)
			_, _, status := connect(t, addr, tc.target)
			if status != http.StatusForbidden {
				t.Errorf("CONNECT answered %d, want 403", status)
			}
			if got := d.addresses(); len(got) != 0 {
				t.Errorf("dialed %v, want nothing", got)
			}
			want := []string{fmt.Sprintf(refusedLine, tc.host)}
			if got := l.all(); !slices.Equal(got, want) {
				t.Errorf("logged %q, want %q", got, want)
			}
		})
	}
}

// TestAllowRestricted is the same private name with the operator's
// setting on: the filter dials it.
func TestAllowRestricted(t *testing.T) {
	t.Parallel()
	b := backend(t)
	r := resolver(map[string][]string{"private.example": {"10.0.0.1"}})
	d := &testDialer{routes: map[string]string{"10.0.0.1:443": hostOf(t, b)}}
	var l logLines
	addr := start(t, true, "", r, d, &l)
	c, br, status := connect(t, addr, "private.example:443")
	if status != http.StatusOK {
		t.Fatalf("CONNECT answered %d, want 200", status)
	}
	if got := getThrough(t, c, br, "private.example"); !strings.HasPrefix(got, "target=/through") {
		t.Errorf("through the tunnel: %q", got)
	}
	if got := l.all(); len(got) != 0 {
		t.Errorf("logged %q, want nothing", got)
	}
}

// TestMixedAnswersDialPublicOnly is a name whose answers are public and
// private at once, private first: the filter dials the public one alone,
// and when that one cannot be reached it fails rather than try a private
// one.
func TestMixedAnswersDialPublicOnly(t *testing.T) {
	t.Parallel()
	mixed := []string{"10.0.0.1", "127.0.0.1", "fd00::1", "169.254.169.254", publicIP, "100.64.0.1"}
	t.Run("public reachable", func(t *testing.T) {
		t.Parallel()
		b := backend(t)
		r := resolver(map[string][]string{"mixed.example": mixed})
		d := &testDialer{routes: map[string]string{
			publicIP + ":443":     hostOf(t, b),
			"10.0.0.1:443":        hostOf(t, b),
			"127.0.0.1:443":       hostOf(t, b),
			"[fd00::1]:443":       hostOf(t, b),
			"100.64.0.1:443":      hostOf(t, b),
			"169.254.169.254:443": hostOf(t, b),
		}}
		var l logLines
		addr := start(t, false, "", r, d, &l)
		_, _, status := connect(t, addr, "mixed.example:443")
		if status != http.StatusOK {
			t.Fatalf("CONNECT answered %d, want 200", status)
		}
		if got := d.addresses(); !slices.Equal(got, []string{publicIP + ":443"}) {
			t.Errorf("dialed %v, want only %s:443", got, publicIP)
		}
	})
	t.Run("public unreachable", func(t *testing.T) {
		t.Parallel()
		b := backend(t)
		r := resolver(map[string][]string{"mixed.example": mixed})
		// Every private answer has a route, and the public one has none
		d := &testDialer{routes: map[string]string{
			"10.0.0.1:443":  hostOf(t, b),
			"127.0.0.1:443": hostOf(t, b),
			"[fd00::1]:443": hostOf(t, b),
		}}
		var l logLines
		addr := start(t, false, "", r, d, &l)
		_, _, status := connect(t, addr, "mixed.example:443")
		if status != http.StatusBadGateway {
			t.Errorf("CONNECT answered %d, want 502", status)
		}
		if got := d.addresses(); !slices.Equal(got, []string{publicIP + ":443"}) {
			t.Errorf("dialed %v, want only %s:443", got, publicIP)
		}
	})
}

// TestNoSecondResolution holds that a name is resolved once per request,
// that what is dialed is the address checked, as an IP literal nothing can
// resolve again, and that a literal is never resolved at all.
func TestNoSecondResolution(t *testing.T) {
	t.Parallel()
	b := backend(t)
	r := resolver(map[string][]string{"public.example": {publicIP, "2606:4700:4700::1111"}})
	d := &testDialer{routes: map[string]string{
		publicIP + ":443":            hostOf(t, b),
		"[2606:4700:4700::1111]:443": hostOf(t, b),
		publicIP + ":80":             hostOf(t, b),
	}}
	var l logLines
	addr := start(t, false, "", r, d, &l)
	_, _, status := connect(t, addr, "public.example:443")
	if status != http.StatusOK {
		t.Fatalf("CONNECT answered %d", status)
	}
	if got := r.questions(); !slices.Equal(got, []string{"public.example"}) {
		t.Errorf("resolver asked %v, want public.example once", got)
	}
	for _, a := range d.addresses() {
		ap, err := netip.ParseAddrPort(a)
		if err != nil {
			t.Fatalf("dialed %q, which is not an IP literal: %v", a, err)
		}
		if ap.Addr() != netip.MustParseAddr(publicIP) {
			t.Errorf("dialed %s, want the checked %s", a, publicIP)
		}
	}
	// A literal goes straight to the check: the resolver hears nothing more
	_, _, status = connect(t, addr, publicIP+":443")
	if status != http.StatusOK {
		t.Fatalf("CONNECT to a literal answered %d", status)
	}
	// Nor does it for a plain request's absolute URL, resolved once too
	if status, _ := plainGet(t, addr, "http://public.example/", ""); status != http.StatusOK {
		t.Fatalf("plain GET answered %d", status)
	}
	if got := r.questions(); !slices.Equal(got, []string{"public.example", "public.example"}) {
		t.Errorf("resolver asked %v, want public.example twice in all", got)
	}
}

// fakeHTTPProxy is an upstream HTTP proxy on loopback. It takes CONNECT
// and absolute-form requests, wants the credentials, and sends whatever
// target it is given to the backend.
type fakeHTTPProxy struct {
	mu      sync.Mutex
	auth    []string
	targets []string
}

func (p *fakeHTTPProxy) serve(t *testing.T, l net.Listener, backendAddr string) {
	t.Helper()
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = c.Close() }()
			br := bufio.NewReader(c)
			req, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			p.mu.Lock()
			p.auth = append(p.auth, req.Header.Get("Proxy-Authorization"))
			if req.Method == http.MethodConnect {
				p.targets = append(p.targets, "CONNECT "+req.Host)
			} else {
				p.targets = append(p.targets, req.Method+" "+req.RequestURI)
			}
			p.mu.Unlock()
			if req.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("user:pa:ss")) {
				_, _ = io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\r\nContent-Length: 0\r\n\r\n")
				return
			}
			var nd net.Dialer
			up, err := nd.DialContext(context.Background(), "tcp", backendAddr)
			if err != nil {
				return
			}
			defer func() { _ = up.Close() }()
			if req.Method == http.MethodConnect {
				_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
			} else {
				req.Header.Del("Proxy-Authorization")
				_ = req.Write(up)
			}
			go func() { _, _ = io.Copy(up, br) }()
			_, _ = io.Copy(c, up)
		}()
	}
}

// fakeSOCKS5 is an upstream SOCKS5 proxy on loopback that wants
// user name and password authentication, or, with noAuth, takes a client
// that offers no authentication at all, and picks that. It records the
// methods each client offers.
type fakeSOCKS5 struct {
	noAuth  bool
	mu      sync.Mutex
	offered [][]byte
	creds   []string
	targets []string
}

func (p *fakeSOCKS5) serve(t *testing.T, l net.Listener, backendAddr string) {
	t.Helper()
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = c.Close() }()
			if err := p.handshake(c); err != nil {
				return
			}
			var nd net.Dialer
			up, err := nd.DialContext(context.Background(), "tcp", backendAddr)
			if err != nil {
				return
			}
			defer func() { _ = up.Close() }()
			go func() { _, _ = io.Copy(up, c) }()
			_, _ = io.Copy(c, up)
		}()
	}
}

func (p *fakeSOCKS5) handshake(c net.Conn) error {
	buf := make([]byte, 262)
	if _, err := io.ReadFull(c, buf[:2]); err != nil || buf[0] != 5 {
		return errors.New("greeting")
	}
	methods := make([]byte, buf[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		return err
	}
	p.mu.Lock()
	p.offered = append(p.offered, methods)
	p.mu.Unlock()
	if p.noAuth && slices.Contains(methods, 0) {
		if _, err := c.Write([]byte{5, 0}); err != nil {
			return err
		}
		return p.request(c, buf)
	}
	if !slices.Contains(methods, 2) {
		_, _ = c.Write([]byte{5, 0xff})
		return errors.New("no user/password method offered")
	}
	if _, err := c.Write([]byte{5, 2}); err != nil {
		return err
	}
	if _, err := io.ReadFull(c, buf[:2]); err != nil || buf[0] != 1 {
		return errors.New("auth version")
	}
	user := make([]byte, buf[1])
	if _, err := io.ReadFull(c, user); err != nil {
		return err
	}
	if _, err := io.ReadFull(c, buf[:1]); err != nil {
		return err
	}
	pass := make([]byte, buf[0])
	if _, err := io.ReadFull(c, pass); err != nil {
		return err
	}
	p.mu.Lock()
	p.creds = append(p.creds, string(user)+":"+string(pass))
	p.mu.Unlock()
	if string(user) != "user" || string(pass) != "pa:ss" {
		_, _ = c.Write([]byte{1, 1})
		return errors.New("bad credentials")
	}
	if _, err := c.Write([]byte{1, 0}); err != nil {
		return err
	}
	return p.request(c, buf)
}

// request reads a SOCKS5 CONNECT and answers it.
func (p *fakeSOCKS5) request(c net.Conn, buf []byte) error {
	if _, err := io.ReadFull(c, buf[:4]); err != nil || buf[0] != 5 || buf[1] != 1 {
		return errors.New("request")
	}
	var target string
	switch buf[3] {
	case 3:
		if _, err := io.ReadFull(c, buf[:1]); err != nil {
			return err
		}
		name := make([]byte, buf[0])
		if _, err := io.ReadFull(c, name); err != nil {
			return err
		}
		target = string(name)
	case 1:
		if _, err := io.ReadFull(c, buf[:4]); err != nil {
			return err
		}
		target = netip.AddrFrom4([4]byte(buf[:4])).String()
	default:
		return errors.New("address type")
	}
	if _, err := io.ReadFull(c, buf[:2]); err != nil {
		return err
	}
	p.mu.Lock()
	p.targets = append(p.targets, fmt.Sprintf("%s:%d", target, int(buf[0])<<8|int(buf[1])))
	p.mu.Unlock()
	_, err := c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	return err
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// TestUpstreamProxyPrivateRefused is an upstream proxy, of each kind, at a
// private address: the filter refuses before dialing anything.
func TestUpstreamProxyPrivateRefused(t *testing.T) {
	t.Parallel()
	for _, upstream := range []string{"http://proxy.example:3128", "https://proxy.example", "socks5://proxy.example:1080"} {
		t.Run(upstream, func(t *testing.T) {
			t.Parallel()
			r := resolver(map[string][]string{"proxy.example": {"192.168.1.1"}, "public.example": {publicIP}})
			d := &testDialer{}
			var l logLines
			addr := start(t, false, upstream, r, d, &l)
			_, _, status := connect(t, addr, "public.example:443")
			if status != http.StatusForbidden {
				t.Errorf("CONNECT answered %d, want 403", status)
			}
			if status, _ := plainGet(t, addr, "http://public.example/", ""); status != http.StatusForbidden {
				t.Errorf("plain GET answered %d, want 403", status)
			}
			if got := d.addresses(); len(got) != 0 {
				t.Errorf("dialed %v, want nothing", got)
			}
			want := "divbast-chromium: refused a connection to the proxy proxy.example: it resolves only to addresses that are not on the public internet"
			if got := l.all(); !slices.Equal(got, []string{want, want}) {
				t.Errorf("logged %q, want %q twice", got, want)
			}
		})
	}
}

// TestUpstreamProxyGetsEveryTarget holds that, with a chosen proxy, the
// proxy decides where its clients may go: a private address given as the
// target goes to the proxy unchecked, by HTTP CONNECT and by SOCKS5 alike.
func TestUpstreamProxyGetsEveryTarget(t *testing.T) {
	t.Parallel()
	t.Run("http", func(t *testing.T) {
		t.Parallel()
		b := backend(t)
		pl := listen(t)
		var p fakeHTTPProxy
		go p.serve(t, pl, hostOf(t, b))
		r := resolver(map[string][]string{"proxy.example": {publicIP}})
		d := &testDialer{routes: map[string]string{publicIP + ":3128": pl.Addr().String()}}
		var l logLines
		u, _ := url.Parse("http://proxy.example:3128")
		f, err := New(false, u, r)
		if err != nil {
			t.Fatal(err)
		}
		f.Dial, f.Logf = d.dial, l.logf
		addr := startWith(t, f)
		c, br, status := connect(t, addr, "10.0.0.1:443")
		if status != http.StatusOK {
			t.Fatalf("CONNECT answered %d, want 200", status)
		}
		if got := getThrough(t, c, br, "10.0.0.1"); !strings.HasPrefix(got, "target=/through") {
			t.Errorf("through the chain: %q", got)
		}
		if status, _ := plainGet(t, addr, "http://192.168.1.1/x", ""); status != http.StatusOK {
			t.Errorf("plain GET answered %d, want 200", status)
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if want := []string{"CONNECT 10.0.0.1:443", "GET http://192.168.1.1/x"}; !slices.Equal(p.targets, want) {
			t.Errorf("the proxy was asked for %q, want %q", p.targets, want)
		}
		if got := l.all(); len(got) != 0 {
			t.Errorf("logged %q, want nothing", got)
		}
	})
	t.Run("socks5", func(t *testing.T) {
		t.Parallel()
		b := backend(t)
		pl := listen(t)
		var p fakeSOCKS5
		go p.serve(t, pl, hostOf(t, b))
		r := resolver(map[string][]string{"proxy.example": {publicIP}})
		d := &testDialer{routes: map[string]string{publicIP + ":1080": pl.Addr().String()}}
		var l logLines
		u, _ := url.Parse("socks5://proxy.example:1080")
		f, err := New(false, u, r)
		if err != nil {
			t.Fatal(err)
		}
		f.Dial, f.Logf = d.dial, l.logf
		addr := startWith(t, f)
		c, br, status := connect(t, addr, "127.0.0.1:443")
		if status != http.StatusOK {
			t.Fatalf("CONNECT answered %d, want 200", status)
		}
		if got := getThrough(t, c, br, "127.0.0.1"); !strings.HasPrefix(got, "target=/through") {
			t.Errorf("through the chain: %q", got)
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if want := []string{"127.0.0.1:443"}; !slices.Equal(p.targets, want) {
			t.Errorf("the proxy was asked for %q, want %q", p.targets, want)
		}
		if got := l.all(); len(got) != 0 {
			t.Errorf("logged %q, want nothing", got)
		}
	})
}

// secrets are the paths, queries and credentials the failure tests send,
// none of which may reach a log line.
var secrets = []string{"secret-path", "token", "s3cr3t", "hunter2", "user:", "pa:ss", "other-secret", "api_key", "k3y", "frag", "evil"}

func checkNoSecrets(t *testing.T, lines []string) {
	t.Helper()
	for _, line := range lines {
		for _, secret := range secrets {
			if strings.Contains(line, secret) {
				t.Errorf("log line %q carries %q", line, secret)
			}
		}
	}
}

// TestFailuresLogged is each way a connection can fail after its request
// is read: 502, or 407 for a login the proxy refuses, and one line naming
// the host, and the proxy, alone.
func TestFailuresLogged(t *testing.T) {
	t.Parallel()
	const probeURL = "http://user:hunter2@%s/secret-path?token=s3cr3t"
	for _, tc := range []struct {
		name, upstream, host, want string
		badCreds, tunnel           bool
	}{
		{
			name: "name does not resolve", host: "nowhere.example",
			want: "divbast-chromium: could not reach nowhere.example: its name does not resolve",
		},
		{
			name: "no address answers", host: "public.example",
			want: "divbast-chromium: could not reach public.example: none of its addresses answered",
		},
		{
			name: "proxy name does not resolve", upstream: "http://noproxy.example:3128", host: "site.example",
			want: "divbast-chromium: could not reach the proxy noproxy.example: its name does not resolve",
		},
		{
			name: "proxy does not answer", upstream: "socks5://proxy.example:1080", host: "site.example",
			want: "divbast-chromium: could not reach the proxy proxy.example: none of its addresses answered",
		},
		{
			name: "HTTP proxy refuses the credentials", upstream: "http://proxy.example:3128", host: "site.example",
			badCreds: true, tunnel: true,
			want: "divbast-chromium: could not reach site.example through the proxy proxy.example: the proxy answered 407",
		},
		{
			name: "SOCKS5 proxy refuses the credentials", upstream: "socks5://proxy.example:1080", host: "site.example",
			badCreds: true,
			want:     "divbast-chromium: could not reach site.example through the proxy proxy.example: the proxy refused the user name and password",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := resolver(map[string][]string{"public.example": {publicIP}, "proxy.example": {publicIP}})
			d := &testDialer{routes: map[string]string{}}
			if tc.badCreds {
				b := backend(t)
				hp, sp := listen(t), listen(t)
				var p fakeHTTPProxy
				var sx fakeSOCKS5
				go p.serve(t, hp, hostOf(t, b))
				go sx.serve(t, sp, hostOf(t, b))
				d.routes[publicIP+":3128"] = hp.Addr().String()
				d.routes[publicIP+":1080"] = sp.Addr().String()
			}
			var u *url.URL
			if tc.upstream != "" {
				u, _ = url.Parse(tc.upstream)
			}
			f, err := New(false, u, r)
			if err != nil {
				t.Fatal(err)
			}
			var l logLines
			f.Dial, f.Logf = d.dial, l.logf
			addr := startWith(t, f)
			// A login the fake proxies refuse
			wrong := "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("user:wrong-hunter2")) + "\r\n"
			var status int
			if tc.tunnel {
				_, _, a := connectWith(t, addr, tc.host+":443", wrong)
				status = a.status
			} else {
				status, _ = plainGet(t, addr, fmt.Sprintf(probeURL, tc.host), wrong)
			}
			want := http.StatusBadGateway
			if tc.badCreds {
				// The client sees the refusal, and may ask for another login
				want = http.StatusProxyAuthRequired
			}
			if status != want {
				t.Errorf("answered %d, want %d", status, want)
			}
			if got := l.all(); !slices.Equal(got, []string{tc.want}) {
				t.Errorf("logged %q, want %q", got, tc.want)
			}
			checkNoSecrets(t, l.all())
		})
	}
}

// TestMalformedLogged is each request the filter cannot take: 400 and one
// line saying what was wrong, never echoing the request. A connection
// closed before it sends anything is no request, and logs nothing.
func TestMalformedLogged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, raw, want string }{
		{
			"unreadable", "hello evil/secret-path?token=s3cr3t\r\n\r\n",
			"divbast-chromium: refused a request it could not read",
		},
		{
			"newline in the target", "CONNECT evil\nhost:443 HTTP/1.1\r\n\r\n",
			"divbast-chromium: refused a request it could not read",
		},
		{
			"origin form", "GET /secret-path?token=s3cr3t HTTP/1.1\r\nHost: h\r\n\r\n",
			"divbast-chromium: refused a request that is neither a CONNECT nor for an http:// URL",
		},
		{
			"other scheme", "GET ftp://user:hunter2@h/secret-path?token=s3cr3t HTTP/1.1\r\nHost: h\r\n\r\n",
			"divbast-chromium: refused a request that is neither a CONNECT nor for an http:// URL",
		},
		{
			"bad host", "GET http://evil!host/secret-path?token=s3cr3t HTTP/1.1\r\nHost: h\r\n\r\n",
			"divbast-chromium: refused a request whose host is neither a valid name nor an address",
		},
		{
			"bad port", "CONNECT h:99999 HTTP/1.1\r\nHost: h\r\n\r\n",
			"divbast-chromium: refused a request whose port is not from 1 to 65535",
		},
		{"nothing sent", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var l logLines
			addr := start(t, false, "", resolver(nil), &testDialer{}, &l)
			c := dialFilter(t, addr)
			if tc.raw == "" {
				_ = c.Close()
			} else {
				_, _ = io.WriteString(c, tc.raw)
				status, _ := readAnswer(t, bufio.NewReader(c), nil)
				if status != http.StatusBadRequest {
					t.Errorf("answered %d, want 400", status)
				}
			}
			var want []string
			if tc.want != "" {
				want = []string{tc.want}
			}
			// The line is written before the answer; for the closed
			// connection, give the filter a moment to have logged in error
			if tc.raw == "" {
				time.Sleep(100 * time.Millisecond)
			}
			if got := l.all(); !slices.Equal(got, want) {
				t.Errorf("logged %q, want %q", got, want)
			}
			checkNoSecrets(t, l.all())
		})
	}
}

// TestUpstreamProxyChained is the filter chaining to an upstream proxy of
// each kind at a public address, with credentials: the target goes to the
// proxy by name, unresolved, and the credentials go with it.
func TestUpstreamProxyChained(t *testing.T) {
	t.Parallel()
	t.Run("http", func(t *testing.T) {
		t.Parallel()
		b := backend(t)
		pl := listen(t)
		var p fakeHTTPProxy
		go p.serve(t, pl, hostOf(t, b))
		r := resolver(map[string][]string{"proxy.example": {publicIP}})
		d := &testDialer{routes: map[string]string{publicIP + ":3128": pl.Addr().String()}}
		u, _ := url.Parse("http://proxy.example:3128")
		f, err := New(false, u, r)
		if err != nil {
			t.Fatal(err)
		}
		f.Dial = d.dial
		var l logLines
		f.Logf = l.logf
		addr := startWith(t, f)
		c, br, status := connect(t, addr, "site.example:443")
		if status != http.StatusOK {
			t.Fatalf("CONNECT answered %d", status)
		}
		if got := getThrough(t, c, br, "site.example"); got != "target=/through host=site.example proxy-headers=[]" {
			t.Errorf("through the chain: %q", got)
		}
		status2, body := plainGet(t, addr, "http://site.example/page?q=1", "")
		if status2 != http.StatusOK || body != "target=/page?q=1 host=site.example proxy-headers=[]" {
			t.Errorf("plain GET through the chain: %d %q", status2, body)
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:pa:ss"))
		if len(p.auth) != 2 || p.auth[0] != wantAuth || p.auth[1] != wantAuth {
			t.Errorf("the proxy saw credentials %q", p.auth)
		}
		if want := []string{"CONNECT site.example:443", "GET http://site.example/page?q=1"}; !slices.Equal(p.targets, want) {
			t.Errorf("the proxy was asked for %q, want %q", p.targets, want)
		}
		if got := r.questions(); slices.Contains(got, "site.example") {
			t.Errorf("the filter resolved the target itself: %v", got)
		}
	})
	t.Run("https", func(t *testing.T) {
		t.Parallel()
		b := backend(t)
		// An HTTPS proxy: the fake HTTP proxy behind TLS, with httptest's
		// certificate, which names example.com
		ts := httptest.NewUnstartedServer(nil)
		ts.StartTLS()
		cert := ts.TLS.Certificates[0]
		pool := x509.NewCertPool()
		pool.AddCert(ts.Certificate())
		ts.Close()
		pl := tls.NewListener(listen(t), &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
		var p fakeHTTPProxy
		go p.serve(t, pl, hostOf(t, b))
		r := resolver(map[string][]string{"example.com": {publicIP}})
		d := &testDialer{routes: map[string]string{publicIP + ":443": pl.Addr().String()}}
		u, _ := url.Parse("https://example.com")
		f, err := New(false, u, r)
		if err != nil {
			t.Fatal(err)
		}
		f.Dial = d.dial
		f.TLSConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		var l logLines
		f.Logf = l.logf
		addr := startWith(t, f)
		c, br, status := connect(t, addr, "site.example:443")
		if status != http.StatusOK {
			t.Fatalf("CONNECT answered %d", status)
		}
		if got := getThrough(t, c, br, "site.example"); got != "target=/through host=site.example proxy-headers=[]" {
			t.Errorf("through the chain: %q", got)
		}
	})
	t.Run("socks5", func(t *testing.T) {
		t.Parallel()
		b := backend(t)
		pl := listen(t)
		var p fakeSOCKS5
		go p.serve(t, pl, hostOf(t, b))
		r := resolver(map[string][]string{"proxy.example": {publicIP}})
		d := &testDialer{routes: map[string]string{publicIP + ":1080": pl.Addr().String()}}
		u, _ := url.Parse("socks5://proxy.example:1080")
		f, err := New(false, u, r)
		if err != nil {
			t.Fatal(err)
		}
		f.Dial = d.dial
		var l logLines
		f.Logf = l.logf
		addr := startWith(t, f)
		c, br, status := connect(t, addr, "site.example:443")
		if status != http.StatusOK {
			t.Fatalf("CONNECT answered %d", status)
		}
		if got := getThrough(t, c, br, "site.example"); got != "target=/through host=site.example proxy-headers=[]" {
			t.Errorf("through the chain: %q", got)
		}
		status2, body := plainGet(t, addr, "http://site.example/page?q=1", "")
		if status2 != http.StatusOK || body != "target=/page?q=1 host=site.example proxy-headers=[]" {
			t.Errorf("plain GET through the chain: %d %q", status2, body)
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if want := []string{"user:pa:ss", "user:pa:ss"}; !slices.Equal(p.creds, want) {
			t.Errorf("the proxy saw credentials %q", p.creds)
		}
		if want := []string{"site.example:443", "site.example:80"}; !slices.Equal(p.targets, want) {
			t.Errorf("the proxy was asked for %q, want %q", p.targets, want)
		}
		if got := r.questions(); slices.Contains(got, "site.example") {
			t.Errorf("the filter resolved the target itself: %v", got)
		}
	})
}

// TestPlainHTTPForwarded is an absolute-form request: the filter sends it
// on in origin form, without the proxy's own headers, and answers with
// the site's answer.
func TestPlainHTTPForwarded(t *testing.T) {
	t.Parallel()
	b := backend(t)
	r := resolver(map[string][]string{"public.example": {publicIP}})
	d := &testDialer{routes: map[string]string{publicIP + ":8080": hostOf(t, b)}}
	var l logLines
	addr := start(t, false, "", r, d, &l)
	status, body := plainGet(t, addr, "http://public.example:8080/a/b?c=d", "Proxy-Authorization: Basic eDp5\r\n")
	if status != http.StatusOK {
		t.Fatalf("GET answered %d", status)
	}
	if body != "target=/a/b?c=d host=public.example:8080 proxy-headers=[]" {
		t.Errorf("the site saw %q", body)
	}
	// Anything but http in absolute form, or an origin-form request, is refused
	status, _ = plainGet(t, addr, "ftp://public.example/x", "")
	if status != http.StatusBadRequest {
		t.Errorf("ftp:// answered %d, want 400", status)
	}
}

// TestLogNeverHasPathOrQuery refuses requests whose paths and queries
// carry secrets, and holds that the log names the host alone.
func TestLogNeverHasPathOrQuery(t *testing.T) {
	t.Parallel()
	r := resolver(map[string][]string{"private.example": {"10.0.0.1"}})
	d := &testDialer{}
	var l logLines
	addr := start(t, false, "", r, d, &l)
	status, _ := plainGet(t, addr, "http://user:hunter2@private.example/secret-path?token=s3cr3t#frag", "")
	if status != http.StatusForbidden {
		t.Errorf("GET answered %d, want 403", status)
	}
	status, _ = plainGet(t, addr, "http://private.example/other-secret?api_key=k3y", "")
	if status != http.StatusForbidden {
		t.Errorf("GET answered %d, want 403", status)
	}
	got := l.all()
	want := fmt.Sprintf(refusedLine, "private.example")
	if !slices.Equal(got, []string{want, want}) {
		t.Errorf("logged %q, want %q twice", got, want)
	}
	checkNoSecrets(t, got)
}

// rawRequest sends raw to the filter at addr and reads one answer.
func rawRequest(t *testing.T, addr, raw string) (c net.Conn, br *bufio.Reader, status int, body string) {
	t.Helper()
	c = dialFilter(t, addr)
	if _, err := io.WriteString(c, raw); err != nil {
		t.Fatal(err)
	}
	br = bufio.NewReader(c)
	status, body = readAnswer(t, br, nil)
	return c, br, status, body
}

// countingBackend is an HTTP server on loopback that records the host and
// target of each request it answers.
func countingBackend(t *testing.T) (s *httptest.Server, hits func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Host+r.RequestURI)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(s.Close)
	return s, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// TestEveryProxyHeaderStripped holds that no Proxy header, nor any
// Proxy-* one, whatever its case, reaches the site.
func TestEveryProxyHeaderStripped(t *testing.T) {
	t.Parallel()
	b := backend(t)
	r := resolver(map[string][]string{"public.example": {publicIP}})
	d := &testDialer{routes: map[string]string{publicIP + ":80": hostOf(t, b)}}
	var l logLines
	addr := start(t, false, "", r, d, &l)
	status, body := plainGet(t, addr, "http://public.example/",
		"Proxy: x\r\nProxy-Foo: y\r\nPROXY-BAR: z\r\nproxy-authorization: Basic eDp5\r\n")
	if status != http.StatusOK {
		t.Fatalf("GET answered %d", status)
	}
	if body != "target=/ host=public.example proxy-headers=[]" {
		t.Errorf("the site saw %q", body)
	}
}

// TestHostHeaderIgnored is an absolute-form request whose Host header
// names another host: the filter resolves, dials and forwards to the
// URL's host, the one it checked, alone.
func TestHostHeaderIgnored(t *testing.T) {
	t.Parallel()
	b := backend(t)
	r := resolver(map[string][]string{"public.example": {publicIP}, "private.example": {"10.0.0.1"}})
	d := &testDialer{routes: map[string]string{publicIP + ":80": hostOf(t, b), "10.0.0.1:80": hostOf(t, b)}}
	var l logLines
	addr := start(t, false, "", r, d, &l)
	_, _, status, body := rawRequest(t, addr, "GET http://public.example/x HTTP/1.1\r\nHost: private.example\r\n\r\n")
	if status != http.StatusOK || body != "target=/x host=public.example proxy-headers=[]" {
		t.Errorf("answered %d %q", status, body)
	}
	if got := r.questions(); !slices.Equal(got, []string{"public.example"}) {
		t.Errorf("resolver asked %v", got)
	}
	if got := d.addresses(); !slices.Equal(got, []string{publicIP + ":80"}) {
		t.Errorf("dialed %v", got)
	}
}

// TestSecondRequestGoesNowhere sends two plain requests on one client
// connection, pipelined and then one after the other: only the first
// reaches a site, and the second is neither resolved nor dialed.
func TestSecondRequestGoesNowhere(t *testing.T) {
	t.Parallel()
	first := "GET http://public.example/first HTTP/1.1\r\nHost: public.example\r\n\r\n"
	second := "GET http://other.example/second HTTP/1.1\r\nHost: other.example\r\n\r\n"
	for _, pipelined := range []bool{true, false} {
		t.Run(fmt.Sprintf("pipelined=%t", pipelined), func(t *testing.T) {
			t.Parallel()
			b, hits := countingBackend(t)
			r := resolver(map[string][]string{"public.example": {publicIP}, "other.example": {"93.184.215.15"}})
			d := &testDialer{routes: map[string]string{publicIP + ":80": hostOf(t, b), "93.184.215.15:80": hostOf(t, b)}}
			var l logLines
			addr := start(t, false, "", r, d, &l)
			raw := first
			if pipelined {
				raw += second
			}
			c, br, status, _ := rawRequest(t, addr, raw)
			if status != http.StatusOK {
				t.Fatalf("first answered %d", status)
			}
			if !pipelined {
				_, _ = io.WriteString(c, second)
			}
			// The filter closes the connection after the first answer. When
			// the second request was written after that close, the kernel
			// answers it with a reset, which is the close as this side sees it
			if rest, err := io.ReadAll(br); (err != nil && !errors.Is(err, syscall.ECONNRESET)) || len(rest) != 0 {
				t.Errorf("after the first answer: %q, %v; want the connection closed", rest, err)
			}
			if got := hits(); !slices.Equal(got, []string{"public.example/first"}) {
				t.Errorf("the sites saw %q", got)
			}
			if got := r.questions(); !slices.Equal(got, []string{"public.example"}) {
				t.Errorf("resolver asked %v", got)
			}
			if got := d.addresses(); !slices.Equal(got, []string{publicIP + ":80"}) {
				t.Errorf("dialed %v", got)
			}
		})
	}
}

// TestFailedWriteUpstream is a plain request whose write to the site, or
// to the proxy, fails: 502 and one line, as for any other failure.
func TestFailedWriteUpstream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, upstream, route, want string }{
		{
			"direct", "", publicIP + ":80",
			"divbast-chromium: could not reach public.example: the connection failed",
		},
		{
			"chained", "http://proxy.example:3128", publicIP + ":3128",
			"divbast-chromium: could not reach public.example through the proxy proxy.example: the connection to the proxy failed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := resolver(map[string][]string{"public.example": {publicIP}, "proxy.example": {publicIP}})
			d := &testDialer{routes: map[string]string{tc.route: "broken"}}
			var l logLines
			addr := start(t, false, tc.upstream, r, d, &l)
			status, _ := plainGet(t, addr, "http://user:hunter2@public.example/secret-path?token=s3cr3t", "")
			if status != http.StatusBadGateway {
				t.Errorf("answered %d, want 502", status)
			}
			if got := l.all(); !slices.Equal(got, []string{tc.want}) {
				t.Errorf("logged %q, want %q", got, tc.want)
			}
			checkNoSecrets(t, l.all())
		})
	}
}

// idleSite is a TCP server on loopback. Given a head, it reads one request
// from each connection and answers with the head; then it echoes whatever
// comes until the far end goes, and reports each connection's end on
// ended.
func idleSite(t *testing.T, head string) (addr string, ended chan struct{}) {
	t.Helper()
	l := listen(t)
	ended = make(chan struct{}, 4)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				br := bufio.NewReader(c)
				if head != "" {
					if _, err := http.ReadRequest(br); err != nil {
						return
					}
					_, _ = io.WriteString(c, head)
				}
				_, _ = io.Copy(c, br)
				ended <- struct{}{}
			}()
		}
	}()
	return l.Addr().String(), ended
}

// idleFilter starts a filter whose idle timeout is idle, reaching site
// for public.example on port.
func idleFilter(t *testing.T, idle time.Duration, site string, port int) string {
	t.Helper()
	r := resolver(map[string][]string{"public.example": {publicIP}})
	d := &testDialer{routes: map[string]string{fmt.Sprintf("%s:%d", publicIP, port): site}}
	f, err := New(false, nil, r)
	if err != nil {
		t.Fatal(err)
	}
	var l logLines
	f.Dial, f.Logf, f.idle = d.dial, l.logf, idle
	return startWith(t, f)
}

// closedWithin reports whether reading from br ends, at EOF or on an error
// other than the deadline, within d.
func closedWithin(c net.Conn, br *bufio.Reader, d time.Duration) bool {
	_ = c.SetReadDeadline(time.Now().Add(d))
	_, err := io.Copy(io.Discard, br)
	var ne net.Error
	return !errors.As(err, &ne) || !ne.Timeout()
}

func waitEnded(t *testing.T, ended chan struct{}, what string) {
	t.Helper()
	select {
	case <-ended:
	case <-time.After(2 * time.Second):
		t.Errorf("the site's side of %s stayed open", what)
	}
}

// TestIdleTimeout holds that a tunnel and a plain response close once no
// data has passed either way for the idle timeout, that data either way
// keeps them open, and that a plain request's client going away closes
// the connection to the site at once.
func TestIdleTimeout(t *testing.T) {
	t.Parallel()
	const idle = 300 * time.Millisecond
	t.Run("idle tunnel closes", func(t *testing.T) {
		t.Parallel()
		site, ended := idleSite(t, "")
		addr := idleFilter(t, idle, site, 443)
		c, br, status := connect(t, addr, "public.example:443")
		if status != http.StatusOK {
			t.Fatalf("CONNECT answered %d", status)
		}
		if !closedWithin(c, br, 2*time.Second) {
			t.Error("an idle tunnel stayed open")
		}
		waitEnded(t, ended, "an idle tunnel")
	})
	t.Run("busy tunnel stays open", func(t *testing.T) {
		t.Parallel()
		site, _ := idleSite(t, "")
		addr := idleFilter(t, idle, site, 443)
		c, br, status := connect(t, addr, "public.example:443")
		if status != http.StatusOK {
			t.Fatalf("CONNECT answered %d", status)
		}
		// Data every third of the timeout, for four times the timeout
		for i := range 12 {
			if _, err := fmt.Fprintf(c, "ping %d\n", i); err != nil {
				t.Fatalf("write %d: %v", i, err)
			}
			_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
			if _, err := br.ReadString('\n'); err != nil {
				t.Fatalf("echo %d: %v", i, err)
			}
			time.Sleep(idle / 3)
		}
		if !closedWithin(c, br, 2*time.Second) {
			t.Error("the tunnel stayed open once idle")
		}
	})
	t.Run("idle plain response closes", func(t *testing.T) {
		t.Parallel()
		// A response that promises a body it never sends
		site, ended := idleSite(t, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\npart")
		addr := idleFilter(t, idle, site, 80)
		c := dialFilter(t, addr)
		_, _ = io.WriteString(c, "GET http://public.example/ HTTP/1.1\r\nHost: public.example\r\n\r\n")
		if !closedWithin(c, bufio.NewReader(c), 2*time.Second) {
			t.Error("an idle response stayed open")
		}
		waitEnded(t, ended, "an idle response")
	})
	t.Run("plain client going away closes the site", func(t *testing.T) {
		t.Parallel()
		site, ended := idleSite(t, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\npart")
		addr := idleFilter(t, time.Minute, site, 80)
		c := dialFilter(t, addr)
		_, _ = io.WriteString(c, "GET http://public.example/ HTTP/1.1\r\nHost: public.example\r\n\r\n")
		br := bufio.NewReader(c)
		if _, err := br.Peek(1); err != nil {
			t.Fatal(err)
		}
		tc, ok := c.(*net.TCPConn)
		if !ok {
			t.Fatalf("the client connection is a %T", c)
		}
		_ = tc.CloseWrite()
		waitEnded(t, ended, "a response whose client went")
	})
}
