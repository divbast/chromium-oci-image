// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// headerTimeout is how long a client has to send its request's head.
	headerTimeout = 30 * time.Second
	// openTimeout is how long resolving, dialing and any upstream
	// proxy's handshake may take, together.
	openTimeout = 30 * time.Second
	// idleTimeout is how long a tunnel or a response may pass no data,
	// either way, before the filter closes it.
	idleTimeout = 5 * time.Minute
	// maxHeaderBytes is the most a request's head may take, as
	// net/http's default.
	maxHeaderBytes = 1 << 20
)

// Resolver looks a name up. net.DefaultResolver is one.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Filter is a forward proxy for one Chromium or one browser context. It
// takes CONNECT and absolute-form http:// requests, resolves each name
// once, and connects only to an address it has checked: one not
// Restricted, unless the operator allows those. With an upstream proxy it
// checks only the proxy's own address under the same rule, then hands
// the target to that proxy as given, a name unresolved, for the proxy to
// decide on; a target its Bypass list names it connects to itself, under
// the same check as without a proxy. Each failure is one log line naming
// the host alone.
//
// An upstream proxy that wants a login gets the client's: when it asks,
// the filter answers the client with a 407 of its own, with a Basic
// challenge, and the client, Chromium, asks its CDP client for a login
// and sends the request again with it in Proxy-Authorization. The filter
// gives that login to the upstream proxy alone: as Proxy-Authorization
// to an HTTP or HTTPS proxy, as the user name and password of RFC 1929
// to a SOCKS5 proxy. It never reaches a site, and never a log line. A
// login the proxy refuses is a 407 again, and a log line. With no
// upstream proxy, or for a target the bypass list names, the filter
// never asks for a login.
//
// Set the exported fields before Listen.
type Filter struct {
	// Dial opens a TCP connection to an ip:port the filter has checked.
	// nil means a net.Dialer.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// TLSConfig is for an https upstream proxy. nil means the system's
	// roots.
	TLSConfig *tls.Config
	// Logf writes one log line. nil means log.Printf.
	Logf func(format string, args ...any)
	// Bypass names the targets that go direct rather than through the
	// upstream proxy, checked as any direct connection is. nil sends
	// every target to the upstream proxy. Without an upstream proxy it
	// changes nothing.
	Bypass *Bypass

	allow     bool
	upstream  *url.URL // nil: direct
	proxyHost string
	proxyPort uint16
	resolver  Resolver
	idle      time.Duration // how long a connection may sit idle: idleTimeout
}

// New makes a filter. allowRestricted lets it reach Restricted addresses.
// upstream is the proxy to chain to, http://, https:// or socks5://
// host[:port], or nil to connect directly; it carries no credentials,
// which each request brings, as the client's Proxy-Authorization. A nil
// resolver means net.DefaultResolver.
func New(allowRestricted bool, upstream *url.URL, resolver Resolver) (*Filter, error) {
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	f := &Filter{allow: allowRestricted, resolver: resolver, idle: idleTimeout}
	if upstream == nil {
		return f, nil
	}
	var defaultPort string
	switch upstream.Scheme {
	case "http":
		defaultPort = "80"
	case "https":
		defaultPort = "443"
	case "socks5":
		defaultPort = "1080"
	default:
		return nil, errors.New("the upstream proxy must be http://, https:// or socks5://")
	}
	if upstream.User != nil {
		return nil, errors.New("the upstream proxy's URL must not carry a user name or password")
	}
	port := upstream.Port()
	if port == "" {
		port = defaultPort
	}
	host, p, why := hostPort(upstream.Hostname(), port)
	if why != "" {
		return nil, errors.New("the upstream proxy must be host:port, with a port from 1 to 65535")
	}
	f.upstream, f.proxyHost, f.proxyPort = upstream, host, p
	return f, nil
}

// Listen starts the filter on a free port on 127.0.0.1 and returns its
// address. The filter, and every connection through it, stops when ctx
// ends.
func (f *Filter) Listen(ctx context.Context) (string, error) {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("egress filter: %w", err)
	}
	context.AfterFunc(ctx, func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(ctx, c)
		}
	}()
	return l.Addr().String(), nil
}

func (f *Filter) logf(format string, args ...any) {
	if f.Logf != nil {
		f.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

func (f *Filter) dial(ctx context.Context, address string) (net.Conn, error) {
	if f.Dial != nil {
		return f.Dial(ctx, "tcp", address)
	}
	d := net.Dialer{Timeout: openTimeout}
	return d.DialContext(ctx, "tcp", address)
}

// serve answers one client connection: one request, then the tunnel or
// the one response.
func (f *Filter) serve(ctx context.Context, c net.Conn) {
	defer func() { _ = c.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()

	lr := &io.LimitedReader{R: c, N: maxHeaderBytes}
	br := bufio.NewReader(lr)
	_ = c.SetReadDeadline(time.Now().Add(headerTimeout))
	// A connection closed or left idle before its first byte is no
	// request, and is not logged
	if _, err := br.Peek(1); err != nil {
		return
	}
	req, err := http.ReadRequest(br)
	if err != nil {
		f.logf("divbast-chromium: refused a request it could not read")
		reply(c, http.StatusBadRequest)
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	lr.N = math.MaxInt64

	host, port, why := target(req)
	if why != "" {
		f.logf("divbast-chromium: refused a request %s", why)
		reply(c, http.StatusBadRequest)
		return
	}
	plain := req.Method != http.MethodConnect
	// viaHTTP is a request that goes to an HTTP or HTTPS upstream proxy
	viaHTTP := f.upstream != nil && f.upstream.Scheme != "socks5" && !f.bypassed(host, port, !plain)
	// The login the client sends is for the upstream proxy alone: read
	// here, before the Proxy- headers are stripped, and used only
	// towards it
	login := proxyLogin(req.Header)
	octx, cancel := context.WithTimeout(ctx, openTimeout)
	up, status := f.open(octx, host, port, plain, login)
	cancel()
	if status == http.StatusProxyAuthRequired {
		replyLogin(c)
		return
	}
	if status != 0 {
		reply(c, status)
		return
	}
	defer func() { _ = up.Close() }()
	stopUp := context.AfterFunc(ctx, func() { _ = up.Close() })
	defer stopUp()

	// Data either way keeps the connection open; idle for f.idle, both
	// sides are closed
	w := watchIdle(f.idle, func() {
		_ = c.Close()
		_ = up.Close()
	})
	defer w.stop()

	if !plain {
		if _, err = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
			return
		}
		pipe(c, w.reader(br), up, w.reader(up))
		return
	}
	// One request per connection: a second one, to whatever host, comes
	// on a new connection and is checked afresh
	removeHopHeaders(req.Header)
	req.Close = true
	if viaHTTP {
		if login != nil {
			req.Header.Set("Proxy-Authorization", basicAuth(login))
		}
		err = req.WriteProxy(up)
	} else {
		err = req.Write(up)
	}
	if err != nil {
		if viaHTTP {
			f.logf("divbast-chromium: could not reach %s through the proxy %s: the connection to the proxy failed", host, f.proxyHost)
		} else {
			f.logf("divbast-chromium: could not reach %s: the connection failed", host)
		}
		reply(c, http.StatusBadGateway)
		return
	}
	// Nothing more the client sends goes anywhere; its going away ends
	// the request
	go func() {
		_, _ = io.Copy(io.Discard, w.reader(br))
		_ = up.Close()
	}()
	fromUp := bufio.NewReader(w.reader(up))
	if viaHTTP && proxyWantsLogin(fromUp) {
		// The proxy's own challenge stays with it: the client gets the
		// filter's, which it answers with a login for the filter to use
		if login != nil {
			f.logf("divbast-chromium: could not reach %s through the proxy %s: the proxy answered 407", host, f.proxyHost)
		}
		replyLogin(c)
		return
	}
	_, _ = io.Copy(c, fromUp)
}

// proxyWantsLogin reports whether the response r starts with is a 407,
// without reading past its status line.
func proxyWantsLogin(r *bufio.Reader) bool {
	head, err := r.Peek(len("HTTP/1.1 407"))
	return err == nil && strings.HasPrefix(string(head), "HTTP/1.") && string(head[9:12]) == "407"
}

// bypassed reports whether a target goes direct, by the bypass list,
// although there is an upstream proxy. tunnel is a CONNECT.
func (f *Filter) bypassed(host string, port uint16, tunnel bool) bool {
	return f.upstream != nil && f.Bypass != nil && f.Bypass.Matches(host, port, tunnel)
}

// target reads the host and port a request is for. Anything but CONNECT
// to host:port or an absolute http:// URL is refused, and so is a host
// that is neither an IP address without a zone nor a DNS name, so that
// the host is always safe to log. why, when not empty, says what was
// wrong, in words that never echo the request.
func target(req *http.Request) (host string, port uint16, why string) {
	if req.Method == http.MethodConnect {
		h, p, err := net.SplitHostPort(req.Host)
		if err != nil {
			return "", 0, "whose CONNECT target is not host:port"
		}
		return hostPort(h, p)
	}
	u := req.URL
	if u.Scheme != "http" || u.Host == "" || u.Opaque != "" {
		return "", 0, "that is neither a CONNECT nor for an http:// URL"
	}
	p := u.Port()
	if p == "" {
		p = "80"
	}
	return hostPort(u.Hostname(), p)
}

// hostPort checks a host and port: the host an IP address without a zone
// or a DNS name, the port from 1 to 65535. why, when not empty, says
// which is wrong.
func hostPort(h, p string) (host string, port uint16, why string) {
	const (
		badPort = "whose port is not from 1 to 65535"
		badHost = "whose host is neither a valid name nor an address"
	)
	n, err := strconv.ParseUint(p, 10, 16)
	if err != nil || n == 0 {
		return "", 0, badPort
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		if ip.Zone() != "" {
			return "", 0, badHost
		}
		return h, uint16(n), ""
	}
	if h == "" || len(h) > 253 {
		return "", 0, badHost
	}
	for _, r := range h {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '.' && r != '_' {
			return "", 0, badHost
		}
	}
	return h, uint16(n), ""
}

// open connects to the target, through the upstream proxy when there is
// one. It returns the connection, or the status to answer the client
// with.
func (f *Filter) open(ctx context.Context, host string, port uint16, plain bool, login *url.Userinfo) (c net.Conn, status int) {
	if invalidName(host) {
		// Nothing to look up, ask a proxy for, or tell: the browser's
		// own sign-in and component checks are sent here, and retry
		return nil, http.StatusBadGateway
	}
	if f.upstream == nil || f.bypassed(host, port, !plain) {
		return f.dialChecked(ctx, host, port, false)
	}
	// With a chosen proxy, where its clients may go is the proxy's to
	// decide: the target goes to it unchecked, and only the proxy's own
	// address is checked here
	c, status = f.dialChecked(ctx, f.proxyHost, f.proxyPort, true)
	if status != 0 {
		return nil, status
	}
	if f.upstream.Scheme == "https" {
		cfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if f.TLSConfig != nil {
			cfg = f.TLSConfig.Clone()
		}
		if cfg.ServerName == "" {
			cfg.ServerName = f.proxyHost
		}
		tc := tls.Client(c, cfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			_ = c.Close()
			f.logf("divbast-chromium: could not reach the proxy %s: its TLS handshake failed", f.proxyHost)
			return nil, http.StatusBadGateway
		}
		c = tc
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	var err error
	switch {
	case f.upstream.Scheme == "socks5":
		err = socks5Connect(c, host, port, login)
	case !plain:
		c, err = httpConnect(c, net.JoinHostPort(host, strconv.Itoa(int(port))), login)
	}
	if err != nil {
		_ = c.Close()
		var le loginError
		if errors.As(err, &le) && login == nil {
			// The first try, before the client has asked for a login: no
			// failure yet, so nothing to log
			return nil, http.StatusProxyAuthRequired
		}
		why := "the connection to the proxy failed"
		if pe := proxyError(""); errors.As(err, &pe) {
			why = string(pe)
		} else if errors.As(err, &le) {
			why = string(le)
		}
		f.logf("divbast-chromium: could not reach %s through the proxy %s: %s", host, f.proxyHost, why)
		if errors.As(err, &le) {
			return nil, http.StatusProxyAuthRequired
		}
		return nil, http.StatusBadGateway
	}
	_ = c.SetDeadline(time.Time{})
	return c, 0
}

// dialChecked resolves host once, keeps the answers that pass the check,
// and dials those, in order, by address, so nothing resolves the name
// again. When no answer passes, it logs the host and refuses; when the
// name does not resolve or no address answers, it logs the host and
// fails.
func (f *Filter) dialChecked(ctx context.Context, host string, port uint16, isProxy bool) (c net.Conn, status int) {
	what := host
	if isProxy {
		what = "the proxy " + host
	}
	var answers []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		answers = []netip.Addr{ip}
	} else if answers, err = f.resolver.LookupNetIP(ctx, "ip", host); err != nil {
		answers = nil
	}
	if len(answers) == 0 {
		f.logf("divbast-chromium: could not reach %s: its name does not resolve", what)
		return nil, http.StatusBadGateway
	}
	allowed := make([]netip.Addr, 0, len(answers))
	for _, ip := range answers {
		if f.allow || !Restricted(ip) {
			allowed = append(allowed, ip)
		}
	}
	if len(allowed) == 0 {
		f.logf("divbast-chromium: refused a connection to %s: it resolves only to addresses that are not on the public internet", what)
		return nil, http.StatusForbidden
	}
	for _, ip := range allowed {
		if c, err := f.dial(ctx, netip.AddrPortFrom(ip, port).String()); err == nil {
			return c, 0
		}
	}
	f.logf("divbast-chromium: could not reach %s: none of its addresses answered", what)
	return nil, http.StatusBadGateway
}

// invalidName reports whether host is under .invalid, which RFC 6761
// reserves as a name that never resolves, so it is never looked up.
func invalidName(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	return h == "invalid" || strings.HasSuffix(h, ".invalid")
}

// proxyError is what an upstream proxy's handshake went wrong on, in
// words fit for the log: never a path, a query or a credential.
type proxyError string

func (e proxyError) Error() string { return string(e) }

// loginError is an upstream proxy that wants a login, or refused the one
// it was given, in words fit for the log. The client is answered with
// the filter's own 407, so it can give a login, or see the refusal.
type loginError string

func (e loginError) Error() string { return string(e) }

// loginRealm names the filter in its challenge.
const loginRealm = "divbast-chromium proxy"

// replyLogin answers the client with a 407 and a Basic challenge, and
// closes: the client asks its user, or its CDP client, for a login, and
// sends the request again with it.
func replyLogin(w io.Writer) {
	_, _ = fmt.Fprintf(w, "HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm=%q\r\n"+
		"Content-Length: 0\r\nConnection: close\r\n\r\n", loginRealm)
}

// proxyLogin reads a Basic login from a request's Proxy-Authorization:
// a user name and a password, split at the first colon. Anything else
// counts as no login.
func proxyLogin(h http.Header) *url.Userinfo {
	scheme, value, ok := strings.Cut(strings.TrimSpace(h.Get("Proxy-Authorization")), " ")
	if !ok || !strings.EqualFold(scheme, "Basic") {
		return nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil {
		return nil
	}
	user, pass, ok := strings.Cut(string(raw), ":")
	if !ok {
		return nil
	}
	return url.UserPassword(user, pass)
}

// reply answers the client with an empty response and closes.
func reply(w io.Writer, status int) {
	_, _ = fmt.Fprintf(w, "HTTP/1.1 %d %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", status, http.StatusText(status))
}

// removeHopHeaders deletes the headers that are for this hop alone.
func removeHopHeaders(h http.Header) {
	for _, v := range h.Values("Connection") {
		for name := range strings.SplitSeq(v, ",") {
			if name = strings.TrimSpace(name); name != "" {
				h.Del(name)
			}
		}
	}
	for _, name := range []string{"Connection", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		h.Del(name)
	}
	// Every Proxy header and Proxy-* header is for the proxy alone
	for name := range h {
		if l := strings.ToLower(name); l == "proxy" || strings.HasPrefix(l, "proxy-") {
			delete(h, name)
		}
	}
}

func basicAuth(u *url.Userinfo) string {
	pass, _ := u.Password()
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(u.Username()+":"+pass))
}

// pipe copies both ways until both directions end, passing each end on as
// a half close where the connection has one.
func pipe(client net.Conn, fromClient io.Reader, up net.Conn, fromUp io.Reader) {
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(up, fromClient)
		closeWrite(up)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, fromUp)
		closeWrite(client)
		done <- struct{}{}
	}()
	<-done
	<-done
}

// idleWatch calls onIdle once no read through its readers has returned
// data for d.
type idleWatch struct {
	d      time.Duration
	last   atomic.Int64 // UnixNano of the last read that returned data
	mu     sync.Mutex
	t      *time.Timer
	ended  bool
	onIdle func()
}

func watchIdle(d time.Duration, onIdle func()) *idleWatch {
	w := &idleWatch{d: d, onIdle: onIdle}
	w.last.Store(time.Now().UnixNano())
	w.mu.Lock()
	w.t = time.AfterFunc(d, w.check)
	w.mu.Unlock()
	return w
}

// check runs when the timer fires: idle for d, it ends the connection;
// otherwise it waits out the rest of d from the last read.
func (w *idleWatch) check() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ended {
		return
	}
	if idle := time.Since(time.Unix(0, w.last.Load())); idle < w.d {
		w.t.Reset(w.d - idle)
		return
	}
	w.ended = true
	w.onIdle()
}

func (w *idleWatch) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ended = true
	w.t.Stop()
}

// reader is r, each read that returns data counting as activity.
func (w *idleWatch) reader(r io.Reader) io.Reader { return &activeReader{r: r, w: w} }

type activeReader struct {
	r io.Reader
	w *idleWatch
}

func (a *activeReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 {
		a.w.last.Store(time.Now().UnixNano())
	}
	return n, err
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

// bufferedConn is a connection whose first bytes were read into r.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }

func (b *bufferedConn) CloseWrite() error {
	if cw, ok := b.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return b.Close()
}

// httpConnect asks an HTTP proxy to CONNECT to hostport.
func httpConnect(c net.Conn, hostport string, creds *url.Userinfo) (net.Conn, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n", hostport, hostport)
	if creds != nil {
		fmt.Fprintf(&b, "Proxy-Authorization: %s\r\n", basicAuth(creds))
	}
	b.WriteString("\r\n")
	if _, err := io.WriteString(c, b.String()); err != nil {
		return c, err
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		return c, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusProxyAuthRequired {
		return c, loginError("the proxy answered 407")
	}
	if resp.StatusCode/100 != 2 {
		return c, proxyError("the proxy answered " + strconv.Itoa(resp.StatusCode))
	}
	return &bufferedConn{Conn: c, r: br}, nil
}

// SOCKS5, RFC 1928, with RFC 1929's user name and password.
const (
	socksVersion   = 5
	socksNoAuth    = 0
	socksUserPass  = 2
	socksNoMethod  = 0xff
	socksConnect   = 1
	socksIPv4      = 1
	socksDomain    = 3
	socksIPv6      = 4
	userPassVer    = 1
	socksSucceeded = 0
)

// socks5Connect asks a SOCKS5 proxy to connect to host:port, giving a
// name as a name, for the proxy to resolve.
func socks5Connect(c net.Conn, host string, port uint16, creds *url.Userinfo) error {
	// A login is offered only when the client sent one, so a proxy that
	// takes none is never told of one. A proxy that wants a login refuses
	// the greeting without one, and the client is asked for one
	greeting := []byte{socksVersion, 1, socksNoAuth}
	if creds != nil {
		greeting = []byte{socksVersion, 2, socksNoAuth, socksUserPass}
	}
	if _, err := c.Write(greeting); err != nil {
		return err
	}
	var buf [2]byte
	if _, err := io.ReadFull(c, buf[:]); err != nil {
		return err
	}
	if buf[0] != socksVersion {
		return proxyError("the proxy does not speak SOCKS5")
	}
	switch buf[1] {
	case socksNoAuth:
	case socksUserPass:
		if creds == nil {
			return loginError("the proxy wants a user name and password")
		}
		if err := socksUserPassAuth(c, creds); err != nil {
			return err
		}
	case socksNoMethod:
		if creds == nil {
			// Offered no login, it wants one: ask the client for it
			return loginError("the proxy wants a user name and password")
		}
		return proxyError("the proxy accepts none of the offered ways to sign in")
	default:
		return proxyError("the proxy accepts none of the offered ways to sign in")
	}

	req := []byte{socksVersion, socksConnect, 0}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Is4() {
			req = append(req, socksIPv4)
		} else {
			req = append(req, socksIPv6)
		}
		req = append(req, ip.AsSlice()...)
	} else {
		var ok bool
		if req, ok = appendShort(append(req, socksDomain), host); !ok {
			return proxyError("the name is too long for SOCKS5")
		}
	}
	req = binary.BigEndian.AppendUint16(req, port)
	if _, err := c.Write(req); err != nil {
		return err
	}

	var head [4]byte
	if _, err := io.ReadFull(c, head[:]); err != nil {
		return err
	}
	if head[0] != socksVersion || head[1] != socksSucceeded {
		return proxyError("the proxy refused the connection, SOCKS5 reply " + strconv.Itoa(int(head[1])))
	}
	var skip int
	switch head[3] {
	case socksIPv4:
		skip = 4
	case socksIPv6:
		skip = 16
	case socksDomain:
		if _, err := io.ReadFull(c, buf[:1]); err != nil {
			return err
		}
		skip = int(buf[0])
	default:
		return proxyError("the proxy sent an unknown address type")
	}
	_, err := io.CopyN(io.Discard, c, int64(skip+2))
	return err
}

// appendShort appends s after its length in one byte, as SOCKS5 writes a
// name, a user name and a password. It reports false, and appends
// nothing, when s is longer than 255 bytes.
func appendShort(b []byte, s string) ([]byte, bool) {
	n := len(s)
	if n > math.MaxUint8 {
		return b, false
	}
	return append(append(b, uint8(n)), s...), true
}

func socksUserPassAuth(c net.Conn, creds *url.Userinfo) error {
	user := creds.Username()
	pass, _ := creds.Password()
	msg, okUser := appendShort([]byte{userPassVer}, user)
	msg, okPass := appendShort(msg, pass)
	if user == "" || !okUser || !okPass {
		return proxyError("a SOCKS5 user name must be 1 to 255 bytes, and a password at most 255")
	}
	if _, err := c.Write(msg); err != nil {
		return err
	}
	var buf [2]byte
	if _, err := io.ReadFull(c, buf[:]); err != nil {
		return err
	}
	if buf[1] != socksSucceeded {
		return loginError("the proxy refused the user name and password")
	}
	return nil
}
