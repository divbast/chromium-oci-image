// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/divbast/ci/harness/probekit"
)

// The fixture's ports, in its own container.
const (
	fixturePort        = 8080
	httpProxyPort      = 8081
	socksPort          = 1080
	httpLoginProxyPort = 8082
	socksLoginPort     = 1081
	// udpPort takes UDP, as a STUN or TURN server would, and logs each
	// datagram: a session must never send one
	udpPort = 3478
)

// The login the fixture's login proxies want. The password holds a colon,
// as a password may, which only the first colon of a Basic login splits
// from the user name.
const (
	fixtureProxyUser = "divbast"
	fixtureProxyPass = "proxy:pass"
)

// fixtureTitle is the title of the fixture's page.
const fixtureTitle = "divbast fixture"

// pageHeight is how tall, in CSS pixels, the fixture's page is: far past
// any viewport, so only a full-page screenshot is this tall.
const pageHeight = 3000

// fixture is the fixture subcommand, its container's PID 1: the page
// server, an HTTP proxy and a SOCKS5 proxy, and one of each that wants
// the login fixtureProxyUser and fixtureProxyPass, until the container
// stops. Each logs every request it takes, a line each, to stdout, which
// is the container's log.
//
// The page server answers / with a page fixtureTitle names, pageHeight
// tall; /redirect?to=<url> with a 302 to url; /sub?src=<url> with a page
// that loads url as an image; and /headers with a page whose title names
// the Proxy- headers it was sent. The proxies answer every request
// themselves, with a page whose title says which proxy took it and for
// which host, and forward nothing. The HTTP login proxy answers a request
// without the login with a 407 and a Basic challenge; the SOCKS5 one
// wants it by RFC 1929, and logs a wrong one.
func fixture(ctx context.Context, _ *probekit.Output, _ []string) error {
	logger := log.New(&lineWriter{}, "", 0)
	errs := make(chan error, 6)
	var lc net.ListenConfig
	listen := func(port int) (net.Listener, error) {
		return lc.Listen(ctx, "tcp", ":"+strconv.Itoa(port))
	}
	pages, err := listen(fixturePort)
	if err != nil {
		return err
	}
	proxy, err := listen(httpProxyPort)
	if err != nil {
		return err
	}
	socks, err := listen(socksPort)
	if err != nil {
		return err
	}
	loginProxy, err := listen(httpLoginProxyPort)
	if err != nil {
		return err
	}
	loginSocks, err := listen(socksLoginPort)
	if err != nil {
		return err
	}
	serve := func(l net.Listener, h http.Handler) {
		srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
		errs <- srv.Serve(l)
	}
	udp, err := lc.ListenPacket(ctx, "udp", ":"+strconv.Itoa(udpPort))
	if err != nil {
		return err
	}
	go func() { errs <- serveUDP(udp, logger) }()
	go serve(pages, pageServer(logger))
	go serve(proxy, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logger.Printf("fixture: the http proxy took %s %s", r.Method, r.Host)
		proxiedPage(w, "http", r.Host)
	}))
	go func() { errs <- serveSOCKS(socks, logger, false) }()
	go serve(loginProxy, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != basicLogin(fixtureProxyUser, fixtureProxyPass) {
			logger.Printf("fixture: the http-login proxy asked for a login for %s", r.Host)
			w.Header().Set("Proxy-Authenticate", `Basic realm="fixture"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		logger.Printf("fixture: the http-login proxy took %s %s", r.Method, r.Host)
		proxiedPage(w, "http-login", r.Host)
	}))
	go func() { errs <- serveSOCKS(loginSocks, logger, true) }()
	return <-errs
}

// lineWriter writes each log line to stdout.
type lineWriter struct{}

func (lineWriter) Write(p []byte) (int, error) { return fmt.Print(string(p)) }

// pageServer is the fixture's page server.
func pageServer(logger *log.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		logger.Printf("fixture: the page server took %s %s", r.Method, r.URL.Path)
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><title>%s</title>
<body style="margin:0"><div style="height:%dpx;background:linear-gradient(#fff,#06c)">fixture page</div>`, fixtureTitle, pageHeight)
	})
	mux.HandleFunc("/webrtc", func(w http.ResponseWriter, r *http.Request) {
		logger.Printf("fixture: the page server took %s %s", r.Method, r.URL.Path)
		// The fixture's own address, as this connection reached it, so
		// the page names its STUN and TURN servers with no lookup
		host := "127.0.0.1"
		if a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
			if h, _, err := net.SplitHostPort(a.String()); err == nil {
				host = h
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, webrtcPage, fixtureTitle, html.EscapeString(net.JoinHostPort(host, strconv.Itoa(udpPort))))
	})
	mux.HandleFunc("/headers", func(w http.ResponseWriter, r *http.Request) {
		// The Proxy- headers the page server was sent, by name, in the
		// title: a site must never see one
		var names []string
		for k := range r.Header {
			if k == "Proxy" || strings.HasPrefix(k, "Proxy-") {
				names = append(names, k)
			}
		}
		slices.Sort(names)
		got := "none"
		if len(names) > 0 {
			got = strings.Join(names, ",")
		}
		logger.Printf("fixture: the page server took %s %s", r.Method, r.URL.Path)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, "<!doctype html><title>proxy headers: %s</title>", html.EscapeString(got))
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		logger.Printf("fixture: the page server took %s %s", r.Method, r.URL.Path)
		// Redirecting where the test asks is the point: to an address the
		// egress filter must refuse
		http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound) //nolint:gosec // G710: a test fixture's redirect, on an internal network
	})
	mux.HandleFunc("/sub", func(w http.ResponseWriter, r *http.Request) {
		logger.Printf("fixture: the page server took %s %s", r.Method, r.URL.Path)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><title>%s</title><img src="%s">`,
			fixtureTitle, html.EscapeString(r.URL.Query().Get("src")))
	})
	return mux
}

// proxiedTitle is the title of the page a proxy answers with.
func proxiedTitle(kind, host string) string {
	return "proxied by the " + kind + " proxy for " + host
}

// proxiedPage answers with the page a proxy of kind gives for host.
func proxiedPage(w http.ResponseWriter, kind, host string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(w, "<!doctype html><title>%s</title>", html.EscapeString(proxiedTitle(kind, host)))
}

// serveSOCKS takes SOCKS5 connections on l: no authentication, CONNECT
// alone. It forwards nothing: it reads the one HTTP request that follows
// and answers it with the proxied page.
func serveSOCKS(l net.Listener, logger *log.Logger, login bool) error {
	kind := "socks5"
	if login {
		kind = "socks5-login"
	}
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer func() { _ = c.Close() }()
			_ = c.SetDeadline(time.Now().Add(30 * time.Second))
			host, err := socksHandshake(c, login)
			if err != nil {
				logger.Printf("fixture: the %s proxy refused a connection: %v", kind, err)
				return
			}
			logger.Printf("fixture: the %s proxy took CONNECT %s", kind, host)
			br := bufio.NewReader(c)
			req, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			rw := &responseBuffer{header: http.Header{}}
			proxiedPage(rw, kind, req.Host)
			resp := &http.Response{
				StatusCode: http.StatusOK, ProtoMajor: 1, ProtoMinor: 1,
				Header: rw.header, ContentLength: int64(len(rw.body)), Close: true,
				Body: io.NopCloser(bytes.NewReader(rw.body)),
			}
			_ = resp.Write(c)
		}()
	}
}

// socksHandshake answers a SOCKS5 greeting and CONNECT, and returns the
// host:port asked for. With login, it wants the fixture's user name and
// password, by RFC 1929.
func socksHandshake(c net.Conn, login bool) (string, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(c, hdr[:]); err != nil || hdr[0] != 5 {
		return "", errors.New("not a SOCKS5 greeting")
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		return "", err
	}
	if login {
		if err := socksLogin(c, methods); err != nil {
			return "", err
		}
	} else if _, err := c.Write([]byte{5, 0}); err != nil {
		return "", err
	}
	var req [4]byte
	if _, err := io.ReadFull(c, req[:]); err != nil || req[0] != 5 || req[1] != 1 {
		return "", errors.New("not a SOCKS5 CONNECT")
	}
	var host string
	switch req[3] {
	case 1, 4:
		ip := make([]byte, map[byte]int{1: 4, 4: 16}[req[3]])
		if _, err := io.ReadFull(c, ip); err != nil {
			return "", err
		}
		host = net.IP(ip).String()
	case 3:
		var n [1]byte
		if _, err := io.ReadFull(c, n[:]); err != nil {
			return "", err
		}
		name := make([]byte, n[0])
		if _, err := io.ReadFull(c, name); err != nil {
			return "", err
		}
		host = string(name)
	default:
		return "", errors.New("an address type SOCKS5 does not have")
	}
	var port [2]byte
	if _, err := io.ReadFull(c, port[:]); err != nil {
		return "", err
	}
	if _, err := c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return "", err
	}
	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(port[:])))), nil
}

// webrtcPage gathers WebRTC candidates against a STUN and a TURN server,
// at the address it is given, which is the fixture's UDP listener, and
// says in its title once gathering ends, or 5 seconds pass.
const webrtcPage = `<!doctype html><title>%s</title><script>
const server = "%s";
const pc = new RTCPeerConnection({iceServers: [
  {urls: "stun:" + server},
  {urls: "turn:" + server + "?transport=udp", username: "u", credential: "p"},
]});
let n = 0;
pc.onicecandidate = e => { if (e.candidate) n++; };
const done = () => { document.title = "webrtc done: " + n + " candidates"; };
pc.onicegatheringstatechange = () => { if (pc.iceGatheringState === "complete") done(); };
setTimeout(done, 5000);
pc.createDataChannel("x");
pc.createOffer().then(o => pc.setLocalDescription(o));
</script>`

// serveUDP logs every datagram c takes, with where it came from.
func serveUDP(c net.PacketConn, logger *log.Logger) error {
	buf := make([]byte, 2048)
	for {
		n, from, err := c.ReadFrom(buf)
		if err != nil {
			return err
		}
		logger.Printf("fixture: the udp listener took %d bytes from %s", n, from)
	}
}

// socksLogin picks the user name and password method, which the client
// must offer, and checks the login it sends.
func socksLogin(c net.Conn, methods []byte) error {
	if !slices.Contains(methods, 2) {
		_, _ = c.Write([]byte{5, 0xff})
		return errors.New("no user name and password offered")
	}
	if _, err := c.Write([]byte{5, 2}); err != nil {
		return err
	}
	var hdr [2]byte
	if _, err := io.ReadFull(c, hdr[:]); err != nil || hdr[0] != 1 {
		return errors.New("not a user name and password")
	}
	user := make([]byte, hdr[1])
	if _, err := io.ReadFull(c, user); err != nil {
		return err
	}
	if _, err := io.ReadFull(c, hdr[:1]); err != nil {
		return err
	}
	pass := make([]byte, hdr[0])
	if _, err := io.ReadFull(c, pass); err != nil {
		return err
	}
	if string(user) != fixtureProxyUser || string(pass) != fixtureProxyPass {
		_, _ = c.Write([]byte{1, 1})
		return errors.New("a wrong user name or password")
	}
	_, err := c.Write([]byte{1, 0})
	return err
}

// basicLogin is the Proxy-Authorization of a Basic login.
func basicLogin(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

// responseBuffer is an http.ResponseWriter that keeps what it is given.
type responseBuffer struct {
	header http.Header
	body   []byte
}

func (b *responseBuffer) Header() http.Header { return b.header }
func (b *responseBuffer) WriteHeader(int)     {}
func (b *responseBuffer) Write(p []byte) (int, error) {
	b.body = append(b.body, p...)
	return len(p), nil
}
