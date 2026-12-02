// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package relay passes the Chrome DevTools Protocol between one client
// and one Chromium, and holds proxy settings to the egress filter.
//
// What the browser sends reaches the client untouched, in order. What the
// client sends is read as a CDP command first, and passes byte for byte
// but for one: Target.createBrowserContext, whose proxyServer is the one
// place a client may name a proxy. That proxy, with the client's
// proxyBypassList, is handed to a filter of its own, which chains to it
// and connects to the bypass hosts itself, checked; the browser is given
// that filter instead, with nothing bypassing it. Any other command that
// names a proxy anywhere, in its method's name or, but in a header name,
// in its fields, is answered with a CDP error and goes no further, so no
// browser context can reach the network but through a filter. So does every command that would carry commands
// the relay cannot read, such as a session that is not flattened, or
// open a way out it cannot see.
package relay

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/divbast/chromium-oci-image/internal/egress"
)

// The CDP errors and log lines for the commands that would carry
// commands the relay cannot read, or open a way out it cannot see.
const (
	msgNotFlattened      = "divbast-chromium: sessions must be flattened (flatten: true)"
	logNotFlattened      = "divbast-chromium: refused a CDP command that opens a session that is not flattened, whose commands the relay cannot read"
	msgMessageToTarget   = "divbast-chromium: Target.sendMessageToTarget is not supported: use flattened sessions"
	logMessageToTarget   = "divbast-chromium: refused Target.sendMessageToTarget, which carries a command the relay cannot read"
	msgExpose            = "divbast-chromium: Target.exposeDevToolsProtocol is not supported"
	logExpose            = "divbast-chromium: refused Target.exposeDevToolsProtocol, which would give a page a CDP channel of its own"
	msgAutoAttachRelated = "divbast-chromium: Target.autoAttachRelated is not supported: use Target.setAutoAttach with flatten: true"
	logAutoAttachRelated = "divbast-chromium: refused Target.autoAttachRelated, whose sessions may not be flattened"
	msgRemoteLocations   = "divbast-chromium: Target.setRemoteLocations is not supported"
	logRemoteLocations   = "divbast-chromium: refused Target.setRemoteLocations, which makes the browser connect to other hosts itself"
	msgOpenDevTools      = "divbast-chromium: Target.openDevTools is not supported"
	logOpenDevTools      = "divbast-chromium: refused Target.openDevTools, which opens a DevTools window with a CDP channel of its own"
	msgTethering         = "divbast-chromium: Tethering.bind is not supported"
	logTethering         = "divbast-chromium: refused Tethering.bind, which opens a port on the browser"
	msgExtensions        = "divbast-chromium: Extensions.loadUnpacked is not supported"
	logExtensions        = "divbast-chromium: refused Extensions.loadUnpacked: an extension can change the browser's proxy"
)

// refusal is the CDP error and the log line a refused command gets.
type refusal struct{ log, msg string }

// refusedMethods are the commands refused whatever their params.
var refusedMethods = map[string]refusal{
	"Target.sendMessageToTarget":    {logMessageToTarget, msgMessageToTarget},
	"Target.exposeDevToolsProtocol": {logExpose, msgExpose},
	"Target.autoAttachRelated":      {logAutoAttachRelated, msgAutoAttachRelated},
	"Target.setRemoteLocations":     {logRemoteLocations, msgRemoteLocations},
	"Target.openDevTools":           {logOpenDevTools, msgOpenDevTools},
	"Tethering.bind":                {logTethering, msgTethering},
	"Extensions.loadUnpacked":       {logExtensions, msgExtensions},
}

// ErrProxyNotPublic is what a newFilter wraps in its error when it
// refuses a proxy server for not being on the public internet, so that
// the client is told so.
var ErrProxyNotPublic = errors.New("the proxy server is not on the public internet")

// ErrBrowserEnded is what Serve returns when the browser's side ended on
// its own, as when Chromium crashed, while the client was still there.
var ErrBrowserEnded = errors.New("relay: the browser ended on its own")

// readLimit is the largest message either side may send: Playwright's own
// limit, 256 MiB.
const readLimit = 256 << 20

// tooBig is what logTooBig says readLimit is.
const tooBig = "256 MiB"

// dialTimeout is how long the browser's DevTools websocket has to open.
// It is on loopback, and Chromium is already listening.
const dialTimeout = 10 * time.Second

// The CDP errors a refused command is answered with.
const (
	msgProxyElsewhere = "divbast-chromium: proxy settings are only accepted in Target.createBrowserContext"
	msgProxyFields    = "divbast-chromium: Target.createBrowserContext takes a proxy only as proxyServer, one http://, https:// or socks5:// host:port, with proxyBypassList beside it"
	msgProxyRefused   = "divbast-chromium: this proxy server was refused; a proxy must be on the public internet"
	msgFilterFailed   = "divbast-chromium: the proxy could not be set up for this browser context"
	// msgBypassPrefix comes before the error naming the rule that
	// cannot be honoured.
	msgBypassPrefix = "divbast-chromium: proxyBypassList was refused: "
)

// The log lines, one for each fault. None carries what the client sent.
const (
	logMalformed      = "divbast-chromium: closed a connection: a message was not a well-formed CDP command"
	logBinary         = "divbast-chromium: closed a connection: the client sent a binary message, and CDP is text"
	logTooBig         = "divbast-chromium: closed a connection: a message was larger than " + tooBig
	logProxyElsewhere = "divbast-chromium: refused a CDP command that sets a proxy outside Target.createBrowserContext"
	logProxyFields    = "divbast-chromium: refused a browser context whose proxy settings are not one proxyServer of http://, https:// or socks5:// and a host:port"
	logProxyRefused   = "divbast-chromium: refused a browser context whose proxy server is not on the public internet"
	logFilterFailed   = "divbast-chromium: refused a browser context: the egress filter for its proxy could not be started"
	logBypass         = "divbast-chromium: refused a browser context whose proxyBypassList has a rule that cannot be honoured exactly"
)

// Accept accepts a client's websocket as the relay serves it: with
// permessage-deflate when the client offers it, as Playwright does, and
// refusing a page from another origin.
func Accept(w http.ResponseWriter, r *http.Request) (*websocket.Conn, error) {
	return websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionContextTakeover})
}

// Serve relays CDP between client and a browser's DevTools websocket,
// devTools, on loopback, until either
// side ends, or ctx does. newFilter starts an egress filter for one
// browser context, which chains to upstream but for the targets bypass
// names, and returns its address on loopback; its error wraps
// ErrProxyNotPublic when that is why it refused. Serve logs each fault
// in one line, and returns an error only when the browser could not be
// reached.
func Serve(ctx context.Context, client *websocket.Conn, devTools string, newFilter func(upstream *url.URL, bypass *egress.Bypass) (addr string, err error)) error {
	r := &relay{devTools: devTools, newFilter: newFilter, logf: log.Printf, limit: readLimit}
	return r.serve(ctx, client)
}

// relay is what Serve uses that the tests change.
type relay struct {
	devTools  string
	newFilter func(upstream *url.URL, bypass *egress.Bypass) (addr string, err error)
	logf      func(format string, args ...any)
	limit     int64 // the largest message either side may send
}

func (r *relay) serve(ctx context.Context, client *websocket.Conn) error {
	defer func() { _ = client.CloseNow() }()
	client.SetReadLimit(r.limit)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	dctx, dcancel := context.WithTimeout(ctx, dialTimeout)
	up, resp, err := websocket.Dial(dctx, r.devTools, nil)
	dcancel()
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		_ = client.Close(websocket.StatusInternalError, "the browser could not be reached")
		// The DevTools URL names the browser, so the error leaves it out
		if ue, ok := errors.AsType[*url.Error](err); ok {
			return errors.New("relay: could not reach the browser: " + ue.Err.Error())
		}
		return errors.New("relay: could not reach the browser")
	}
	defer func() { _ = up.CloseNow() }()
	up.SetReadLimit(r.limit)

	down := make(chan struct{})
	// clientDone is set once the client's side has ended; browserEnded,
	// by the reader of the browser's side, when that side ended first
	var clientDone, browserEnded atomic.Bool
	go func() {
		defer close(down)
		r.toClient(ctx, up, client, func() {
			// Decided before the client is closed, which ends the
			// client's side too
			if !clientDone.Load() && ctx.Err() == nil {
				browserEnded.Store(true)
			}
		})
	}()
	r.toBrowser(ctx, client, up)
	clientDone.Store(true)
	// The client has gone, or was closed: the browser's side goes too
	_ = up.Close(websocket.StatusNormalClosure, "")
	cancel()
	<-down
	if browserEnded.Load() {
		return ErrBrowserEnded
	}
	return nil
}

// toClient streams the browser's messages to the client, each untouched,
// until either side ends. When the browser's side ends, it calls
// browserGone, then closes the client.
func (r *relay) toClient(ctx context.Context, up, client *websocket.Conn, browserGone func()) {
	for {
		typ, rd, err := up.Reader(ctx)
		if err != nil {
			browserGone()
			_ = client.Close(websocket.StatusGoingAway, "the browser ended")
			return
		}
		w, err := client.Writer(ctx, typ)
		if err != nil {
			return
		}
		if _, err := io.Copy(w, rd); err != nil {
			// Half a message cannot be finished: the connection ends
			browserGone()
			_ = client.Close(websocket.StatusGoingAway, "the browser ended")
			return
		}
		if err := w.Close(); err != nil {
			return
		}
	}
}

// toBrowser reads the client's commands, in order, and forwards each as
// check allows, until the client goes, a fault closes it, or the browser
// cannot be written to.
func (r *relay) toBrowser(ctx context.Context, client, up *websocket.Conn) {
	for {
		typ, data, err := client.Read(ctx)
		if err != nil {
			if errors.Is(err, websocket.ErrMessageTooBig) {
				r.logf(logTooBig)
			}
			return
		}
		if typ != websocket.MessageText {
			r.logf(logBinary)
			_ = client.Close(websocket.StatusUnsupportedData, "CDP messages must be text")
			return
		}
		forward, reply, err := r.check(data)
		if err != nil {
			r.logf(logMalformed)
			_ = client.Close(websocket.StatusUnsupportedData, "not a well-formed CDP command")
			return
		}
		if reply != nil {
			// The library lets one message be written at a time: this
			// waits for any browser message toClient is streaming
			if err := client.Write(ctx, websocket.MessageText, reply); err != nil {
				return
			}
			continue
		}
		if err := up.Write(ctx, websocket.MessageText, forward); err != nil {
			return
		}
	}
}

// check reads one client message. It returns the message to forward, or
// the CDP error to answer the client with instead, or an error when the
// message is no well-formed command.
func (r *relay) check(data []byte) (forward, reply []byte, err error) {
	c, err := parseCommand(data)
	if err != nil {
		return nil, nil, err
	}
	if rf, ok := refusedMethods[c.method]; ok {
		return r.refuse(c, rf.log, rf.msg)
	}
	if !c.flattened() {
		return r.refuse(c, logNotFlattened, msgNotFlattened)
	}
	if c.method != createContext {
		// A method named for a proxy is refused whatever it carries: one
		// Chrome adds may set a proxy in a shape no key here names
		if namesProxy(c.method) || len(c.paramProxyKeys) > 0 || c.otherProxy {
			return r.refuse(c, logProxyElsewhere, msgProxyElsewhere)
		}
		return data, nil, nil
	}
	if len(c.paramProxyKeys) == 0 && !c.otherProxy {
		return data, nil, nil
	}
	if !c.proxyOnlyAsAsked() {
		return r.refuse(c, logProxyFields, msgProxyFields)
	}
	server, list, ok := c.proxyParams()
	if !ok {
		return r.refuse(c, logProxyFields, msgProxyFields)
	}
	upstream, err := parseProxyServer(server)
	if err != nil {
		return r.refuse(c, logProxyFields, msgProxyFields)
	}
	// With no list, the filter applies Chromium's implicit rules, as
	// Chromium would
	bypass, err := egress.ParseBypass(list)
	if err != nil {
		// The error quotes the client's own rule, back to the client alone
		return r.refuse(c, logBypass, msgBypassPrefix+err.Error())
	}
	addr, err := r.newFilter(upstream, bypass)
	switch {
	case errors.Is(err, ErrProxyNotPublic):
		return r.refuse(c, logProxyRefused, msgProxyRefused)
	case err != nil:
		return r.refuse(c, logFilterFailed, msgFilterFailed)
	}
	out, err := c.withProxy(addr)
	if err != nil {
		return nil, nil, err
	}
	return out, nil, nil
}

// refuse logs line, and answers c with the CDP error msg.
func (r *relay) refuse(c *command, line, msg string) (forward, reply []byte, err error) {
	r.logf(line)
	return nil, c.errorReply(msg), nil
}
