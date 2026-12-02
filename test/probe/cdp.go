// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// launcherURL is the launcher's CDP port, from inside its container.
const launcherURL = "ws://127.0.0.1:3000/"

// Client styles: how each of the two clients changedetection.io uses
// speaks CDP. Both use flattened sessions, with sessionId at the top of
// each message.
//
// Playwright, as connect_over_cdp does, offers permessage-deflate with
// no client context takeover; asks Browser.getVersion, then
// Target.setAutoAttach with waitForDebuggerOnStart and flatten; opens
// each page in a browser context of its own, sending <-loopback> before
// any bypass list when the context has a proxy; attaches to each page
// through the Target.attachedToTarget event the auto-attach sends; and
// lets the page run with Runtime.runIfWaitingForDebugger once its
// domains are on.
//
// pyppeteer offers no extension, turns target discovery on, opens pages
// in the default context, and attaches to each with
// Target.attachToTarget.
const (
	stylePlaywright = "playwright"
	stylePyppeteer  = "pyppeteer"
)

// cdpError is an error answer to a CDP command.
type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *cdpError) Error() string { return fmt.Sprintf("CDP error %d: %s", e.Code, e.Message) }

// message is any message the browser sends: an answer, with an id, or an
// event, with a method.
type message struct {
	ID        int             `json:"id"`
	Method    string          `json:"method"`
	SessionID string          `json:"sessionId"`
	Params    json.RawMessage `json:"params"`
	Result    json.RawMessage `json:"result"`
	Error     *cdpError       `json:"error"`
}

// client is one CDP connection to the launcher.
type client struct {
	conn  *websocket.Conn
	style string
	// Extensions is the Sec-WebSocket-Extensions the launcher answered.
	Extensions string

	mu      sync.Mutex
	next    int
	pending map[int]chan message
	events  []message
	changed chan struct{} // closed and replaced on each new event
	done    chan struct{} // closed once reading ends
	readErr error
}

// handshakeError is a handshake the launcher refused: its status, its
// Retry-After and its body.
type handshakeError struct {
	Status     int
	RetryAfter string
	Body       string
}

func (e *handshakeError) Error() string {
	return fmt.Sprintf("the handshake was refused with %d: %s", e.Status, e.Body)
}

// dial connects to the launcher with query, in style. A handshake the
// launcher refuses is a *handshakeError.
func dial(ctx context.Context, style, query string) (*client, error) {
	opts := &websocket.DialOptions{CompressionMode: websocket.CompressionDisabled}
	if style == stylePlaywright {
		opts.CompressionMode = websocket.CompressionNoContextTakeover
	}
	conn, resp, err := websocket.Dial(ctx, launcherURL+"?"+query, opts)
	if err != nil {
		if resp != nil {
			he := &handshakeError{Status: resp.StatusCode, RetryAfter: resp.Header.Get("Retry-After")}
			if resp.Body != nil {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
				he.Body = strings.TrimSpace(string(body))
			}
			if he.Status != http.StatusSwitchingProtocols {
				return nil, he
			}
		}
		return nil, err
	}
	conn.SetReadLimit(256 << 20)
	c := &client{
		conn:       conn,
		style:      style,
		Extensions: resp.Header.Get("Sec-WebSocket-Extensions"),
		pending:    make(map[int]chan message),
		changed:    make(chan struct{}),
		done:       make(chan struct{}),
	}
	// The connection outlives the dial, so its reads do too
	go c.read(context.WithoutCancel(ctx))
	if style == stylePlaywright {
		for _, m := range []struct {
			method string
			params any
		}{
			{"Browser.getVersion", nil},
			{"Target.setAutoAttach", autoAttach},
		} {
			if _, err := c.Call(ctx, "", m.method, m.params); err != nil {
				c.Close()
				return nil, err
			}
		}
	}
	return c, nil
}

// autoAttach is Playwright's Target.setAutoAttach, on the browser and on
// each page.
var autoAttach = map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}

// tokenQuery is the query that carries token, then extra, if any.
func tokenQuery(token, extra string) string {
	q := "token=" + url.QueryEscape(token)
	if extra != "" {
		q += "&" + extra
	}
	return q
}

// read reads every message until the connection ends, handing answers to
// their callers and keeping events.
func (c *client) read(ctx context.Context) {
	defer close(c.done)
	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			c.mu.Lock()
			c.readErr = err
			for id, ch := range c.pending {
				close(ch)
				delete(c.pending, id)
			}
			c.mu.Unlock()
			return
		}
		var m message
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		c.mu.Lock()
		if m.ID != 0 {
			if ch, ok := c.pending[m.ID]; ok {
				ch <- m
				delete(c.pending, m.ID)
			}
		} else {
			c.events = append(c.events, m)
			close(c.changed)
			c.changed = make(chan struct{})
		}
		c.mu.Unlock()
	}
}

// errClosed is a call or a wait the connection's end cut short.
var errClosed = errors.New("the connection ended")

// Call sends method with params, in session ("" for the browser), and
// returns its result, or its CDP error as a *cdpError.
func (c *client) Call(ctx context.Context, session, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	if c.readErr != nil {
		err := c.readErr
		c.mu.Unlock()
		return nil, fmt.Errorf("%w: %w", errClosed, err)
	}
	c.next++
	id := c.next
	ch := make(chan message, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	if params == nil {
		params = struct{}{}
	}
	req := map[string]any{"id": id, "method": method, "params": params}
	if session != "" {
		req["sessionId"] = session
	}
	data, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if err := c.conn.Write(ctx, websocket.MessageText, data); err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	select {
	case m, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("%s: %w", method, errClosed)
		}
		if m.Error != nil {
			return nil, m.Error
		}
		return m.Result, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("%s: %w", method, ctx.Err())
	}
}

// Mark is where the events kept so far end, for WaitEvent.
func (c *client) Mark() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.events)
}

// WaitEvent waits for an event at or past from that match says is the
// one, and returns it.
func (c *client) WaitEvent(ctx context.Context, from int, match func(message) bool) (message, error) {
	m, _, err := c.waitEventAt(ctx, from, match)
	return m, err
}

// waitEventAt is WaitEvent, and also returns where the event is among
// the events kept.
func (c *client) waitEventAt(ctx context.Context, from int, match func(message) bool) (message, int, error) {
	for {
		c.mu.Lock()
		if i := slices.IndexFunc(c.events[from:], match); i >= 0 {
			m := c.events[from+i]
			c.mu.Unlock()
			return m, from + i, nil
		}
		from = len(c.events)
		changed, err := c.changed, c.readErr
		c.mu.Unlock()
		if err != nil {
			return message{}, 0, fmt.Errorf("%w: %w", errClosed, err)
		}
		select {
		case <-changed:
		case <-c.done:
		case <-ctx.Done():
			return message{}, 0, ctx.Err()
		}
	}
}

// Ended waits for the connection to end, and returns the close status
// the launcher sent, -1 for none, and its reason.
func (c *client) Ended(ctx context.Context) (status websocket.StatusCode, reason string, err error) {
	select {
	case <-c.done:
		c.mu.Lock()
		defer c.mu.Unlock()
		if ce, ok := errors.AsType[websocket.CloseError](c.readErr); ok {
			return ce.Code, ce.Reason, nil
		}
		return -1, "", nil
	case <-ctx.Done():
		return 0, "", ctx.Err()
	}
}

// Close closes the connection normally.
func (c *client) Close() {
	_ = c.conn.Close(websocket.StatusNormalClosure, "")
	_ = c.conn.CloseNow()
}

// page is one page a client has open, in its flattened session.
type page struct {
	c       *client
	Target  string
	Session string
}

// NewPage opens a blank page as the client's style does, in the browser
// context browserContext names ("" for the default one; Playwright makes
// one of its own when it is ""), on a flattened session.
func (c *client) NewPage(ctx context.Context, browserContext string) (*page, error) {
	if browserContext == "" && c.style == stylePlaywright {
		id, err := c.NewContext(ctx, "", "")
		if err != nil {
			return nil, err
		}
		browserContext = id
	}
	if c.style == stylePyppeteer {
		if _, err := c.Call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}); err != nil {
			return nil, err
		}
	}
	params := map[string]any{"url": "about:blank"}
	if browserContext != "" {
		params["browserContextId"] = browserContext
	}
	mark := c.Mark()
	res, err := c.Call(ctx, "", "Target.createTarget", params)
	if err != nil {
		return nil, err
	}
	var t struct{ TargetID string }
	err = json.Unmarshal(res, &t)
	if err != nil {
		return nil, err
	}
	p := &page{c: c, Target: t.TargetID}
	if c.style == stylePlaywright {
		err = p.attached(ctx, mark)
	} else {
		err = p.attach(ctx)
	}
	if err != nil {
		return nil, err
	}
	for _, m := range []string{"Page.enable", "Runtime.enable"} {
		if _, err := c.Call(ctx, p.Session, m, nil); err != nil {
			return nil, err
		}
	}
	if _, err := c.Call(ctx, p.Session, "Page.setLifecycleEventsEnabled", map[string]any{"enabled": true}); err != nil {
		return nil, err
	}
	if c.style == stylePlaywright {
		// As Playwright does, the page's own targets are auto-attached too,
		// and only then is the page let run
		if _, err := c.Call(ctx, p.Session, "Target.setAutoAttach", autoAttach); err != nil {
			return nil, err
		}
		if _, err := c.Call(ctx, p.Session, "Runtime.runIfWaitingForDebugger", nil); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// attach attaches to the page as pyppeteer does: with
// Target.attachToTarget, flattened.
func (p *page) attach(ctx context.Context) error {
	res, err := p.c.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": p.Target, "flatten": true})
	if err != nil {
		return err
	}
	var s struct{ SessionID string }
	if err := json.Unmarshal(res, &s); err != nil {
		return err
	}
	p.Session = s.SessionID
	return nil
}

// attached takes the page's session as Playwright does: from the
// Target.attachedToTarget event the browser's auto-attach sends, at or
// past mark, which must find the page waiting for the debugger.
func (p *page) attached(ctx context.Context, mark int) error {
	m, err := p.c.WaitEvent(ctx, mark, func(m message) bool {
		if m.SessionID != "" || m.Method != "Target.attachedToTarget" {
			return false
		}
		var e struct {
			TargetInfo struct{ TargetID string } `json:"targetInfo"`
		}
		return json.Unmarshal(m.Params, &e) == nil && e.TargetInfo.TargetID == p.Target
	})
	if err != nil {
		return fmt.Errorf("Target.attachedToTarget for the new page: %w", err)
	}
	var e struct {
		SessionID          string `json:"sessionId"`
		WaitingForDebugger bool   `json:"waitingForDebugger"`
	}
	if err := json.Unmarshal(m.Params, &e); err != nil {
		return err
	}
	if !e.WaitingForDebugger {
		return errors.New("the auto-attached page is not waiting for the debugger")
	}
	p.Session = e.SessionID
	return nil
}

// NewContext makes a browser context with proxy, when not empty, as its
// proxyServer, and bypass, when not empty, as its proxyBypassList. A
// Playwright client sends <-loopback> before bypass when there is a
// proxy, as Playwright does, so that loopback goes to the proxy too.
func (c *client) NewContext(ctx context.Context, proxy, bypass string) (string, error) {
	params := map[string]any{"disposeOnDetach": true}
	if proxy != "" {
		params["proxyServer"] = proxy
		if c.style == stylePlaywright {
			bypass = strings.TrimSuffix("<-loopback>,"+bypass, ",")
		}
		if bypass != "" {
			params["proxyBypassList"] = bypass
		}
	}
	res, err := c.Call(ctx, "", "Target.createBrowserContext", params)
	if err != nil {
		return "", err
	}
	var r struct{ BrowserContextID string }
	if err := json.Unmarshal(res, &r); err != nil {
		return "", err
	}
	return r.BrowserContextID, nil
}

// AnswerLogins has the page's requests paused, as Playwright's and
// pyppeteer's authenticate do, through Fetch.enable with
// handleAuthRequests, and answers each Fetch.authRequired with user and
// pass, and lets every other paused request go on, until ctx ends. It
// returns how many logins it has given so far.
func (p *page) AnswerLogins(ctx context.Context, user, pass string) (func() int64, error) {
	mark := p.c.Mark()
	if _, err := p.c.Call(ctx, p.Session, "Fetch.enable", map[string]any{
		"handleAuthRequests": true,
		"patterns":           []map[string]any{{"urlPattern": "*"}},
	}); err != nil {
		return nil, err
	}
	var given atomic.Int64
	go func() {
		for from := mark; ; {
			m, at, err := p.c.waitEventAt(ctx, from, func(m message) bool {
				return m.SessionID == p.Session && (m.Method == "Fetch.requestPaused" || m.Method == "Fetch.authRequired")
			})
			if err != nil {
				return
			}
			from = at + 1
			var e struct{ RequestID string }
			if json.Unmarshal(m.Params, &e) != nil {
				continue
			}
			if m.Method == "Fetch.authRequired" {
				given.Add(1)
				_, _ = p.c.Call(ctx, p.Session, "Fetch.continueWithAuth", map[string]any{
					"requestId": e.RequestID,
					"authChallengeResponse": map[string]any{
						"response": "ProvideCredentials", "username": user, "password": pass,
					},
				})
				continue
			}
			_, _ = p.c.Call(ctx, p.Session, "Fetch.continueRequest", map[string]any{"requestId": e.RequestID})
		}
	}()
	return given.Load, nil
}

// Goto navigates the page to u and waits for its load event. It returns
// the error text Chromium gave, empty when the page committed. When
// Chromium refuses the navigation, it answers with the error text at
// once, and loads its error page in the frame afterwards: Goto waits
// for that page's load too, so that what the test reads next is the
// error page, and never the document before it.
func (p *page) Goto(ctx context.Context, u string) (string, error) {
	mark := p.c.Mark()
	res, err := p.c.Call(ctx, p.Session, "Page.navigate", map[string]any{"url": u})
	if err != nil {
		return "", err
	}
	var r struct{ LoaderID, ErrorText string }
	err = json.Unmarshal(res, &r)
	if err != nil {
		return "", err
	}
	wctx := ctx
	if r.ErrorText != "" {
		var cancel context.CancelFunc
		wctx, cancel = context.WithTimeout(ctx, errorPageWithin)
		defer cancel()
	}
	_, err = p.c.WaitEvent(wctx, mark, func(m message) bool {
		if m.SessionID != p.Session || m.Method != "Page.lifecycleEvent" {
			return false
		}
		var e struct{ Name, LoaderID string }
		if json.Unmarshal(m.Params, &e) != nil || e.Name != "load" {
			return false
		}
		// The error page comes under a loader of its own
		return r.ErrorText != "" || e.LoaderID == r.LoaderID
	})
	if err != nil && r.ErrorText != "" {
		return r.ErrorText, fmt.Errorf("the error page Chromium loads in its place did not load within %s: %w", errorPageWithin, err)
	}
	return r.ErrorText, err
}

// errorPageWithin bounds the wait for the error page Chromium loads in
// place of a page it refused.
const errorPageWithin = 30 * time.Second

// Eval evaluates expression in the page and returns its value as JSON.
func (p *page) Eval(ctx context.Context, expression string) (json.RawMessage, error) {
	res, err := p.c.Call(ctx, p.Session, "Runtime.evaluate", map[string]any{
		"expression": expression, "returnByValue": true, "awaitPromise": true,
	})
	if err != nil {
		return nil, err
	}
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(res, &r); err != nil {
		return nil, err
	}
	if r.ExceptionDetails != nil {
		return nil, fmt.Errorf("the expression threw: %s", r.ExceptionDetails.Text)
	}
	return r.Result.Value, nil
}

// EvalString evaluates expression and returns its value as a string.
func (p *page) EvalString(ctx context.Context, expression string) (string, error) {
	v, err := p.Eval(ctx, expression)
	if err != nil {
		return "", err
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return "", fmt.Errorf("the value %s is not a string", v)
	}
	return s, nil
}

// Screenshot takes a PNG of the whole page, past the viewport, as
// Playwright's and pyppeteer's full-page screenshots do, and returns it
// with the page's content height in CSS pixels.
func (p *page) Screenshot(ctx context.Context) (png []byte, height float64, err error) {
	res, err := p.c.Call(ctx, p.Session, "Page.getLayoutMetrics", nil)
	if err != nil {
		return nil, 0, err
	}
	var m struct {
		CSSContentSize struct{ Width, Height float64 } `json:"cssContentSize"`
	}
	err = json.Unmarshal(res, &m)
	if err != nil {
		return nil, 0, err
	}
	w, h := m.CSSContentSize.Width, m.CSSContentSize.Height
	res, err = p.c.Call(ctx, p.Session, "Page.captureScreenshot", map[string]any{
		"format": "png", "captureBeyondViewport": true,
		"clip": map[string]any{"x": 0, "y": 0, "width": w, "height": h, "scale": 1},
	})
	if err != nil {
		return nil, 0, err
	}
	var s struct{ Data []byte }
	err = json.Unmarshal(res, &s)
	if err != nil {
		return nil, 0, err
	}
	return s.Data, h, nil
}

// PDF prints the page to PDF, as Page.printToPDF does for a client's
// print, and returns the document.
func (p *page) PDF(ctx context.Context) ([]byte, error) {
	res, err := p.c.Call(ctx, p.Session, "Page.printToPDF", map[string]any{"printBackground": true})
	if err != nil {
		return nil, err
	}
	var r struct{ Data []byte }
	if err := json.Unmarshal(res, &r); err != nil {
		return nil, err
	}
	return r.Data, nil
}
