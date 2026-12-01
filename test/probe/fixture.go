// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/divbast/ci/harness/probekit"
)

// The fixture's ports, in its own container.
const (
	fixturePort   = 8080
	httpProxyPort = 8081
	socksPort     = 1080
)

// fixtureTitle is the title of the fixture's page.
const fixtureTitle = "divbast fixture"

// pageHeight is how tall, in CSS pixels, the fixture's page is: far past
// any viewport, so only a full-page screenshot is this tall.
const pageHeight = 3000

// fixture is the fixture subcommand, its container's PID 1: the page
// server, an HTTP proxy and a SOCKS5 proxy, until the container stops.
// Each logs every request it takes, a line each, to stdout, which is the
// container's log.
//
// The page server answers / with a page fixtureTitle names, pageHeight
// tall; /redirect?to=<url> with a 302 to url; and /sub?src=<url> with a
// page that loads url as an image. Both proxies answer every request
// themselves, with a page whose title says which proxy took it and for
// which host, and forward nothing.
func fixture(ctx context.Context, _ *probekit.Output, _ []string) error {
	logger := log.New(&lineWriter{}, "", 0)
	errs := make(chan error, 3)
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
	serve := func(l net.Listener, h http.Handler) {
		srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
		errs <- srv.Serve(l)
	}
	go serve(pages, pageServer(logger))
	go serve(proxy, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logger.Printf("fixture: the http proxy took %s %s", r.Method, r.Host)
		proxiedPage(w, "http", r.Host)
	}))
	go func() { errs <- serveSOCKS(socks, logger) }()
	return <-errs
}

// lineWriter writes each log line to stdout.
type lineWriter struct{}

func (lineWriter) Write(p []byte) (int, error) { return fmt.Print(string(p)) }

// pageServer is the fixture's page server.
func pageServer(logger *log.Logger) http.Handler {
	mux := http.NewServeMux()
	heavyRoutes(mux)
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
func serveSOCKS(l net.Listener, logger *log.Logger) error {
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer func() { _ = c.Close() }()
			_ = c.SetDeadline(time.Now().Add(30 * time.Second))
			host, err := socksHandshake(c)
			if err != nil {
				logger.Printf("fixture: the socks5 proxy refused a connection: %v", err)
				return
			}
			logger.Printf("fixture: the socks5 proxy took CONNECT %s", host)
			br := bufio.NewReader(c)
			req, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			rw := &responseBuffer{header: http.Header{}}
			proxiedPage(rw, "socks5", req.Host)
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
// host:port asked for.
func socksHandshake(c net.Conn) (string, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(c, hdr[:]); err != nil || hdr[0] != 5 {
		return "", errors.New("not a SOCKS5 greeting")
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		return "", err
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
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
