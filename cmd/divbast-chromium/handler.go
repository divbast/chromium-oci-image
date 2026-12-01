// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/divbast/chromium-oci-image/internal/egress"
	"github.com/divbast/chromium-oci-image/internal/options"
	"github.com/divbast/chromium-oci-image/internal/pool"
	"github.com/divbast/chromium-oci-image/internal/relay"
	"github.com/divbast/chromium-oci-image/internal/settings"
	"github.com/divbast/chromium-oci-image/internal/status"
)

// retryAfter is the Retry-After a connection refused for want of a slot
// gets, in seconds.
const retryAfter = "10"

// maxContextFilters is the most browser contexts with a proxy of their
// own one connection may open: each has an egress filter, which listens
// until the connection ends. Playwright opens one context per page, and
// changedetection.io one connection per check, so this is far past use.
const maxContextFilters = 64

// What the handshake answers. None holds anything the client sent but an
// option's name.
const (
	bodyNotWebsocket = "This port takes Chrome DevTools Protocol connections over a websocket only."
	bodyToken        = "The token is missing or wrong."
	bodyQuery        = "The connection URL's query could not be read."
	bodyBusy         = "Every browser slot is taken. Try again later."
	bodyStart        = "The browser could not be started."
	bodyProxy        = "The proxy server in the connection URL is not on the public internet."
)

// errTooManyContexts is newFilter's error past maxContextFilters.
var errTooManyContexts = errors.New("too many browser contexts with a proxy")

// startFunc starts one browser for a connection, with its options, its
// traffic going to the egress filter at proxyAddr, and returns its
// DevTools websocket and how to stop it.
type startFunc func(ctx context.Context, o options.Options, s settings.Settings, proxyAddr string) (devTools string, stop func(), err error)

// handler takes the launcher's connections: it checks each one's token,
// then its options, then takes a browser slot, starts the browser, and
// relays the connection to it until either ends.
type handler struct {
	s      settings.Settings
	status *status.Status
	pool   *pool.Pool
	start  startFunc
	log    *log.Logger
	// conns counts the connections past the token check, so a stop can
	// wait for each to close and its browser to stop. Once stopping is
	// set, under mu, no connection is added: a WaitGroup must not be
	// added to while it is waited on from zero
	mu       sync.Mutex
	stopping bool
	conns    sync.WaitGroup
}

// newHandler is a handler under s, recording each start in st, taking
// slots from p, starting browsers with start and logging to w.
func newHandler(s settings.Settings, st *status.Status, p *pool.Pool, start startFunc, w io.Writer) *handler {
	return &handler{s: s, status: st, pool: p, start: start, log: log.New(w, "", 0)}
}

// enter counts a connection in, unless a stop has begun.
func (h *handler) enter() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopping {
		return false
	}
	h.conns.Add(1)
	return true
}

// wait refuses every connection from now on, waits for those counted in
// to end, and reports whether they did before ctx ended.
func (h *handler) wait(ctx context.Context) bool {
	h.mu.Lock()
	h.stopping = true
	h.mu.Unlock()
	done := make(chan struct{})
	go func() {
		h.conns.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !isWebsocket(r) {
		http.Error(w, bodyNotWebsocket, http.StatusNotFound)
		return
	}
	from := remoteIP(r)
	if !options.TokenOK(r.URL.Query(), h.s.Token) {
		h.refuse(w, http.StatusUnauthorized, bodyToken, from, "its token is missing or wrong")
		return
	}
	if !h.enter() {
		// The launcher is stopping: as busy, to come back later
		w.Header().Set("Retry-After", retryAfter)
		http.Error(w, bodyBusy, http.StatusServiceUnavailable)
		return
	}
	defer h.conns.Done()
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		h.refuse(w, http.StatusBadRequest, bodyQuery, from, "its query could not be read")
		return
	}
	o, err := options.Parse(q, h.s)
	if err != nil {
		h.refuse(w, http.StatusBadRequest, err.Error(), from, err.Error())
		return
	}
	ctx := r.Context()
	// The connection's own egress filter, which chains to the proxy the
	// URL names, if any: that proxy is checked now, once, so a client
	// that names one off the public internet is told so at once
	filter, err := egress.New(h.s.AllowRestricted, o.Proxy, nil)
	if err != nil {
		h.refuse(w, http.StatusBadRequest, err.Error(), from, err.Error())
		return
	}
	// A proxy in the URL comes with no bypass list: Chromium would send
	// loopback and link-local past it, as it does for a context's proxy
	// whose list does not say <-loopback>, and so does the filter, which
	// checks them as any direct target
	filter.Bypass = egress.ImplicitBypass()
	if err = filter.CheckProxy(ctx); err != nil {
		h.refuse(w, http.StatusBadRequest, bodyProxy, from, "its proxy server is not on the public internet")
		return
	}
	release, err := h.pool.Acquire(ctx)
	switch {
	case errors.Is(err, pool.ErrBusy):
		w.Header().Set("Retry-After", retryAfter)
		h.refuse(w, http.StatusServiceUnavailable, bodyBusy, from,
			"every browser slot is taken (MAX_CONCURRENT_CHROME_PROCESSES is "+strconv.Itoa(h.s.MaxBrowsers)+")")
		return
	case err != nil:
		h.log.Printf("divbast-chromium: a connection from %s ended while it waited for a browser slot", from)
		return
	}
	defer release()
	// Every egress filter of the connection stops with it
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	proxyAddr, err := filter.Listen(ctx)
	if err != nil {
		h.log.Printf("divbast-chromium: the egress filter for a connection from %s could not be started: %v", from, err)
		http.Error(w, bodyStart, http.StatusBadGateway)
		return
	}
	devTools, stopBrowser, err := h.start(ctx, o, h.s, proxyAddr)
	if err != nil {
		if ctx.Err() != nil {
			h.log.Printf("divbast-chromium: a connection from %s ended before its browser started", from)
			return
		}
		h.status.Started(err)
		h.refuse(w, http.StatusBadGateway, bodyStart, from, "its browser could not be started: "+err.Error())
		return
	}
	h.status.Started(nil)
	defer stopBrowser()

	client, err := relay.Accept(w, r)
	if err != nil {
		h.log.Printf("divbast-chromium: closed a connection from %s: its websocket handshake failed", from)
		return
	}
	// Every attempt counts toward the cap, a refused proxy's included:
	// a client that keeps trying is held to it too
	var contexts atomic.Int32
	newFilter := func(upstream *url.URL, bypass *egress.Bypass) (string, error) {
		if contexts.Add(1) > maxContextFilters {
			h.log.Printf("divbast-chromium: refused a browser context's proxy for a connection from %s: one connection may open at most %d", from, maxContextFilters)
			return "", errTooManyContexts
		}
		return h.listenFilter(ctx, upstream, bypass)
	}
	var timeout *sessionTimeout
	if o.Timeout > 0 {
		ms := o.Timeout.Milliseconds()
		timeout = startTimeout(o.Timeout, func() error {
			// A limit the client set itself: a normal close, saying which
			return client.Close(websocket.StatusNormalClosure, fmt.Sprintf("the connection's timeout of %d ms passed", ms))
		})
	}
	err = relay.Serve(ctx, client, devTools, newFilter)
	switch {
	case timeout != nil && timeout.ended():
		h.log.Printf("divbast-chromium: closed a connection from %s: its timeout of %d ms passed", from, o.Timeout.Milliseconds())
	case errors.Is(err, relay.ErrBrowserEnded):
		// Chromium crashed, or was killed: its own lines above say more
		h.log.Printf("divbast-chromium: the browser for a connection from %s ended on its own", from)
	case err != nil:
		h.log.Printf("divbast-chromium: closed a connection from %s: %v", from, err)
	}
}

// sessionTimeout closes a connection once its timeout passes, and tells
// afterwards whether that close is what ended it.
type sessionTimeout struct {
	timer *time.Timer
	fired chan struct{} // closed once the close has returned
	// byTimeout is set before fired is closed
	byTimeout bool
}

// startTimeout calls closeConn once after has passed, unless ended is
// called first.
func startTimeout(after time.Duration, closeConn func() error) *sessionTimeout {
	t := &sessionTimeout{fired: make(chan struct{})}
	t.timer = time.AfterFunc(after, func() {
		defer close(t.fired)
		// The first close of a connection ends it; any later one, as a
		// close by the relay when the browser crashed or the client left,
		// is told net.ErrClosed
		t.byTimeout = !errors.Is(closeConn(), net.ErrClosed)
	})
	return t
}

// ended stops the timer, and reports whether the timeout's close is what
// ended the connection: false when it never fired, or found the
// connection closed already.
func (t *sessionTimeout) ended() bool {
	if t.timer.Stop() {
		return false
	}
	<-t.fired
	return t.byTimeout
}

// listenFilter starts an egress filter that chains to upstream, nil for
// none, but for the targets bypass names, until ctx ends, and returns its
// address. Its error wraps relay.ErrProxyNotPublic when upstream is only
// at addresses not on the public internet.
func (h *handler) listenFilter(ctx context.Context, upstream *url.URL, bypass *egress.Bypass) (string, error) {
	f, err := egress.New(h.s.AllowRestricted, upstream, nil)
	if err != nil {
		return "", err
	}
	f.Bypass = bypass
	if err := f.CheckProxy(ctx); errors.Is(err, egress.ErrProxyRestricted) {
		return "", fmt.Errorf("%w: %w", relay.ErrProxyNotPublic, err)
	}
	return f.Listen(ctx)
}

// refuse answers the handshake with code and body, and logs why.
func (h *handler) refuse(w http.ResponseWriter, code int, body, from, why string) {
	h.log.Printf("divbast-chromium: refused a connection from %s: %s", from, why)
	http.Error(w, body, code)
}

// isWebsocket reports whether r asks for a websocket.
func isWebsocket(r *http.Request) bool {
	if r.Method != http.MethodGet || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return false
	}
	for _, v := range r.Header.Values("Connection") {
		for t := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), "upgrade") {
				return true
			}
		}
	}
	return false
}

// remoteIP is the client's address, without its port.
func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return "an unknown address"
	}
	return host
}
