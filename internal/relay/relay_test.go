// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/divbast/chromium-oci-image/internal/egress"
)

// waitFor bounds every wait in these tests, so a test that goes wrong
// fails instead of hanging. Nothing waits for it to pass.
const waitFor = 10 * time.Second

// filterAddr is the address the fake filter factory hands back.
const filterAddr = "127.0.0.1:4000"

// frame is one websocket message.
type frame struct {
	typ  websocket.MessageType
	data []byte
}

// fakeBrowser is a DevTools websocket server: it records what it is sent,
// and sends what the test gives it.
type fakeBrowser struct {
	srv  *httptest.Server
	got  chan frame
	send chan frame
	// gone, closed by the test, makes the browser drop the connection
	gone chan struct{}
}

func newFakeBrowser(t *testing.T) *fakeBrowser {
	t.Helper()
	b := &fakeBrowser{got: make(chan frame, 64), send: make(chan frame, 64), gone: make(chan struct{})}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		c.SetReadLimit(-1)
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go func() {
			for {
				typ, data, err := c.Read(ctx)
				if err != nil {
					cancel()
					return
				}
				b.got <- frame{typ, data}
			}
		}()
		for {
			select {
			case f := <-b.send:
				if err := c.Write(ctx, f.typ, f.data); err != nil {
					return
				}
			case <-b.gone:
				return
			case <-ctx.Done():
				return
			}
		}
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *fakeBrowser) url() string {
	return "ws" + strings.TrimPrefix(b.srv.URL, "http") + "/devtools/browser/x"
}

// dial opens a client's websocket to the relay at u.
func dial(t *testing.T, u string, opts *websocket.DialOptions) (*websocket.Conn, http.Header) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), waitFor)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, u, opts)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	c.SetReadLimit(-1)
	t.Cleanup(func() { _ = c.CloseNow() })
	return c, resp.Header
}

// next returns the next message the browser was sent.
func (b *fakeBrowser) next(t *testing.T) frame {
	t.Helper()
	select {
	case f := <-b.got:
		return f
	case <-time.After(waitFor):
		t.Fatal("the browser was sent nothing")
		return frame{}
	}
}

// nothing checks the browser is sent nothing for a short while.
func (b *fakeBrowser) nothing(t *testing.T) {
	t.Helper()
	select {
	case f := <-b.got:
		t.Fatalf("the browser was sent %s", f.data)
	case <-time.After(200 * time.Millisecond):
	}
}

// filters is a fake filter factory: it records each upstream it is
// asked for, and refuses one on a private address.
type filters struct {
	mu       sync.Mutex
	asks     []string
	bypasses []*egress.Bypass
}

func (f *filters) newFilter(upstream *url.URL, bypass *egress.Bypass) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asks = append(f.asks, upstream.String())
	f.bypasses = append(f.bypasses, bypass)
	switch {
	case strings.HasPrefix(upstream.Hostname(), "10."):
		return "", fmt.Errorf("the proxy %s: %w", upstream.Hostname(), ErrProxyNotPublic)
	case upstream.Hostname() == "broken.example":
		return "", errors.New("could not listen")
	}
	return filterAddr, nil
}

// bypass is the bypass list the filter for the nth context was given.
func (f *filters) bypass(t *testing.T, n int) *egress.Bypass {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if n >= len(f.bypasses) || f.bypasses[n] == nil {
		t.Fatalf("filter %d was given no bypass list", n)
	}
	return f.bypasses[n]
}

func (f *filters) asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asks...)
}

// logs records log lines.
type logs struct {
	mu    sync.Mutex
	lines []string
}

func (l *logs) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logs) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

// setup is one relay between a test client and a fake browser.
type setup struct {
	browser *fakeBrowser
	filters *filters
	logs    *logs
	front   string // the relay's URL
	client  *websocket.Conn
	header  http.Header // the relay's answer to the handshake
	done    chan error  // what serve returned
}

func start(t *testing.T, opts *websocket.DialOptions) *setup {
	t.Helper()
	return startLimited(t, opts, readLimit)
}

func startLimited(t *testing.T, opts *websocket.DialOptions, limit int64) *setup {
	t.Helper()
	s := &setup{browser: newFakeBrowser(t), filters: &filters{}, logs: &logs{}, done: make(chan error, 1)}
	r := &relay{devTools: s.browser.url(), newFilter: s.filters.newFilter, logf: s.logs.logf, limit: limit}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		c, err := Accept(w, req)
		if err != nil {
			return
		}
		// Only the test's own connection's result is kept
		err = r.serve(req.Context(), c)
		select {
		case s.done <- err:
		default:
		}
	}))
	t.Cleanup(front.Close)
	s.front = front.URL
	s.client, s.header = dial(t, front.URL, opts)
	return s
}

func (s *setup) write(t *testing.T, msg string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), waitFor)
	defer cancel()
	if err := s.client.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
		t.Fatal(err)
	}
}

func (s *setup) read(t *testing.T) (websocket.MessageType, []byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), waitFor)
	defer cancel()
	return s.client.Read(ctx)
}

func (s *setup) readText(t *testing.T) string {
	t.Helper()
	typ, data, err := s.read(t)
	if err != nil {
		t.Fatal(err)
	}
	if typ != websocket.MessageText {
		t.Fatalf("the client was sent a %v message", typ)
	}
	return string(data)
}

func TestFramesPassThrough(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	up := []string{
		`{"id":1,"method":"Browser.getVersion"}`,
		`{"id":2,"method":"Target.setAutoAttach","params":{"autoAttach":true,"waitForDebuggerOnStart":true,"flatten":true}}`,
		`{ "id" : 3 , "sessionId" : "S1", "method" : "Page.navigate", "params" : {"url":"https://example.com/"} }`,
		`{"id":4,"sessionId":"S1","method":"Runtime.evaluate","params":{"expression":"1+1"}}`,
	}
	for _, m := range up {
		s.write(t, m)
	}
	for _, m := range up {
		if f := s.browser.next(t); f.typ != websocket.MessageText || string(f.data) != m {
			t.Fatalf("the browser was sent %s, want %s", f.data, m)
		}
	}
	// A screenshot well past the library's 32 KiB default
	shot := `{"id":5,"sessionId":"S1","result":{"data":"` + strings.Repeat("A", 4<<20) + `"}}`
	down := []frame{
		{websocket.MessageText, []byte(`{"method":"Target.attachedToTarget","params":{"sessionId":"S1"}}`)},
		{websocket.MessageText, []byte(shot)},
		{websocket.MessageBinary, []byte{0, 1, 2, 255}},
		{websocket.MessageText, []byte(`{"id":4,"sessionId":"S1","result":{}}`)},
	}
	for _, f := range down {
		s.browser.send <- f
	}
	for _, want := range down {
		typ, data, err := s.read(t)
		if err != nil {
			t.Fatal(err)
		}
		if typ != want.typ || !bytes.Equal(data, want.data) {
			t.Fatalf("the client was sent a %v message of %d bytes, want %v of %d", typ, len(data), want.typ, len(want.data))
		}
	}
}

func TestCreateContextProxyRewritten(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	s.write(t, `{"id":3,"method":"Target.createBrowserContext","params":{"disposeOnDetach":true,"proxyServer":"http://proxy.example:3128","proxyBypassList":"<-loopback>,*.lan"}}`)
	f := s.browser.next(t)
	var got struct {
		ID     int            `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal(f.data, &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != 3 || got.Method != "Target.createBrowserContext" ||
		got.Params["proxyServer"] != "http://"+filterAddr || got.Params["proxyBypassList"] != "<-loopback>" ||
		got.Params["disposeOnDetach"] != true {
		t.Fatalf("the browser was sent %s", f.data)
	}
	if a := s.filters.asked(); len(a) != 1 || a[0] != "http://proxy.example:3128" {
		t.Fatalf("filters were asked for %q", a)
	}
	// The client's bypass list reaches the filter, which decides by it
	b := s.filters.bypass(t, 0)
	for host, want := range map[string]bool{"printer.lan": true, "example.com": false, "localhost": false} {
		if got := b.Matches(host, 443, true); got != want {
			t.Errorf("the filter's bypass list: Matches(%q) = %v, want %v", host, got, want)
		}
	}
}

// TestCreateContextNoBypassList is a proxy with no bypass list: the
// filter gets Chromium's implicit rules, as Chromium would apply them,
// and Chromium still sees exactly <-loopback>.
func TestCreateContextNoBypassList(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	s.write(t, `{"id":3,"method":"Target.createBrowserContext","params":{"proxyServer":"http://proxy.example:3128"}}`)
	f := s.browser.next(t)
	if !strings.Contains(string(f.data), `"proxyBypassList":"<-loopback>"`) {
		t.Fatalf("the browser was sent %s", f.data)
	}
	b := s.filters.bypass(t, 0)
	if !b.Matches("localhost", 80, false) || b.Matches("example.com", 80, false) {
		t.Fatal("the filter's bypass list is not Chromium's implicit rules")
	}
}

func TestCreateContextBadBypassRefused(t *testing.T) {
	t.Parallel()
	for name, list := range map[string]string{
		"a ws:// scheme":       "<-loopback>,ws://a.example",
		"the ? wildcard":       "a?.example",
		"a short IPv4 address": "127.1",
		"a bracketed range":    "[fefe::]/40",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := start(t, nil)
			s.write(t, `{"id":7,"method":"Target.createBrowserContext","params":{"proxyServer":"http://proxy.example:3128","proxyBypassList":`+strconvQuote(list)+`}}`)
			got := s.readText(t)
			var reply struct {
				ID    int `json:"id"`
				Error struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(got), &reply); err != nil {
				t.Fatal(err)
			}
			if reply.ID != 7 || reply.Error.Code != -32000 || !strings.HasPrefix(reply.Error.Message, msgBypassPrefix+"the rule ") {
				t.Fatalf("the client was sent %s", got)
			}
			s.browser.nothing(t)
			if a := s.filters.asked(); len(a) != 0 {
				t.Fatalf("filters were asked for %q", a)
			}
			lines := s.logs.all()
			if len(lines) != 1 || lines[0] != logBypass {
				t.Fatalf("logged %q", lines)
			}
		})
	}
}

func TestCreateContextFilterFailed(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	s.write(t, `{"id":7,"method":"Target.createBrowserContext","params":{"proxyServer":"http://broken.example:3128"}}`)
	s.refused(t, msgFilterFailed)
	if lines := s.logs.all(); len(lines) != 1 || lines[0] != logFilterFailed {
		t.Fatalf("logged %q", lines)
	}
}

func TestCreateContextWithoutProxyPassed(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	m := `{"id":3,"method":"Target.createBrowserContext","params":{"disposeOnDetach":true}}`
	s.write(t, m)
	if f := s.browser.next(t); string(f.data) != m {
		t.Fatalf("the browser was sent %s", f.data)
	}
	if a := s.filters.asked(); len(a) != 0 {
		t.Fatalf("filters were asked for %q", a)
	}
}

// refused checks the client is answered with the CDP error msg for id 7,
// and the browser is sent nothing.
func (s *setup) refused(t *testing.T, msg string) {
	t.Helper()
	want := `{"id":7,"error":{"code":-32000,"message":` + strconvQuote(msg) + `}}`
	if got := s.readText(t); got != want {
		t.Fatalf("the client was sent %s, want %s", got, want)
	}
	s.browser.nothing(t)
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestCreateContextPrivateProxyRefused(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	s.write(t, `{"id":7,"method":"Target.createBrowserContext","params":{"proxyServer":"http://10.0.0.5:3128","proxyBypassList":"<-loopback>"}}`)
	s.refused(t, msgProxyRefused)
	if a := s.filters.asked(); len(a) != 1 || a[0] != "http://10.0.0.5:3128" {
		t.Fatalf("filters were asked for %q", a)
	}
	if lines := s.logs.all(); len(lines) != 1 || lines[0] != logProxyRefused {
		t.Fatalf("logged %q", lines)
	}
	// The connection goes on
	s.write(t, `{"id":8,"method":"Browser.getVersion"}`)
	if f := s.browser.next(t); string(f.data) != `{"id":8,"method":"Browser.getVersion"}` {
		t.Fatalf("the browser was sent %s", f.data)
	}
}

func TestCreateContextBadProxyRefused(t *testing.T) {
	t.Parallel()
	withUserinfo := (&url.URL{Scheme: "http", User: url.UserPassword("u", "p"), Host: "proxy.example:3128"}).String()
	for name, params := range map[string]string{
		"no scheme":         `{"proxyServer":"proxy.example:3128"}`,
		"empty":             `{"proxyServer":""}`,
		"userinfo":          `{"proxyServer":"` + withUserinfo + `"}`,
		"rules":             `{"proxyServer":"http=a.example:80;https=b.example:80"}`,
		"not a string":      `{"proxyServer":{"url":"http://proxy.example"}}`,
		"a list alone":      `{"proxyBypassList":"<-loopback>"}`,
		"the list a number": `{"proxyServer":"http://proxy.example","proxyBypassList":1}`,
		"an unknown field":  `{"proxyServer":"http://proxy.example","proxyPacUrl":"http://pac.example/p.pac"}`,
		"a nested field":    `{"proxyServer":"http://proxy.example","x":{"proxy":"http://other.example"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := start(t, nil)
			s.write(t, `{"id":7,"method":"Target.createBrowserContext","params":`+params+`}`)
			s.refused(t, msgProxyFields)
			if a := s.filters.asked(); len(a) != 0 {
				t.Fatalf("filters were asked for %q", a)
			}
		})
	}
}

func TestUnknownProxyFieldRefused(t *testing.T) {
	t.Parallel()
	for name, m := range map[string]string{
		"a CDP method":       `{"id":7,"method":"Network.setProxy","params":{"proxyServer":"http://p.example"}}`,
		"an unknown method":  `{"id":7,"method":"Divbast.anything","params":{"PROXY":"x"}}`,
		"another key":        `{"id":7,"method":"Browser.setDownloadBehavior","params":{"behavior":"deny","proxyPacUrl":"x"}}`,
		"outside params":     `{"id":7,"method":"Page.enable","proxyServer":"http://p.example"}`,
		"in a page session":  `{"id":7,"sessionId":"S","method":"Target.createBrowserContext","params":{"proxyServer":"http://p.example"},"proxy":1}`,
		"an escaped key":     `{"id":7,"method":"Page.enable","params":{"Proxy":"x"}}`,
		"before the context": `{"id":7,"method":"Target.createTarget","params":{"url":"about:blank","proxyServer":"http://p.example"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := start(t, nil)
			s.write(t, m)
			if name == "in a page session" {
				// The answer goes to the session that asked
				want := `{"id":7,"sessionId":"S","error":{"code":-32000,"message":` + strconvQuote(msgProxyFields) + `}}`
				if got := s.readText(t); got != want {
					t.Fatalf("the client was sent %s, want %s", got, want)
				}
				s.browser.nothing(t)
				return
			}
			s.refused(t, msgProxyElsewhere)
		})
	}
}

// TestProxyNamedMethodRefused: a method whose name holds "proxy", in any
// case, is refused as one that sets a proxy outside
// Target.createBrowserContext, whatever its params hold, so a method
// Chrome may add that sets a proxy in a shape the relay cannot read
// never reaches the browser.
func TestProxyNamedMethodRefused(t *testing.T) {
	t.Parallel()
	for _, m := range []string{
		`{"id":7,"method":"X.setProxyConfig","params":{"config":{}}}`,
		`{"id":7,"method":"Network.PROXY","params":{}}`,
		`{"id":7,"method":"Browser.clearproxysettings"}`,
	} {
		t.Run(m, func(t *testing.T) {
			t.Parallel()
			s := start(t, nil)
			s.write(t, m)
			s.refused(t, msgProxyElsewhere)
		})
	}
}

func TestNestedProxyFieldRefused(t *testing.T) {
	t.Parallel()
	for name, m := range map[string]string{
		"in an object": `{"id":7,"method":"Emulation.setUserAgentOverride","params":{"userAgent":"x","userAgentMetadata":{"brands":[],"proxy":{"server":"x"}}}}`,
		"in an array":  `{"id":7,"method":"Network.setCookies","params":{"cookies":[{"name":"a","value":"b"},{"httpProxy":"x"}]}}`,
		"deep":         `{"id":7,"method":"Runtime.callFunctionOn","params":{"arguments":[{"value":{"a":{"b":[[{"socksProxy":1}]]}}}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := start(t, nil)
			s.write(t, m)
			s.refused(t, msgProxyElsewhere)
		})
	}
}

// TestHeaderMapsPassed holds header names to be data: a header named with
// "proxy" in it passes in each command that carries headers.
func TestHeaderMapsPassed(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	msgs := []string{
		`{"id":21,"sessionId":"S1","method":"Network.setExtraHTTPHeaders","params":{"headers":{"X-Proxy-Token":"t","Accept-Language":"en"}}}`,
		`{"id":22,"sessionId":"S1","method":"Fetch.continueRequest","params":{"requestId":"r","headers":[{"name":"X-Proxy-Token","value":"t"}]}}`,
		`{"id":23,"sessionId":"S1","method":"Fetch.fulfillRequest","params":{"requestId":"r","responseCode":204,"responseHeaders":[{"name":"Proxy-Status","value":"x"}],"body":""}}`,
		`{"id":24,"sessionId":"S1","method":"Fetch.continueResponse","params":{"requestId":"r","responseHeaders":[{"name":"Proxy-Status","value":"x"}]}}`,
		// A map's keys are data however they are written
		`{"id":25,"sessionId":"S1","method":"Network.setExtraHTTPHeaders","params":{"headers":{"proxyServer":"x"}}}`,
	}
	for _, m := range msgs {
		s.write(t, m)
	}
	for _, m := range msgs {
		if f := s.browser.next(t); string(f.data) != m {
			t.Fatalf("the browser was sent %s, want %s", f.data, m)
		}
	}
}

// TestProxyBesideHeadersRefused holds that only the header map itself is
// data: a proxy key elsewhere in the same command, or a headers field in
// a command that has no such map, is refused.
func TestProxyBesideHeadersRefused(t *testing.T) {
	t.Parallel()
	for name, m := range map[string]string{
		"beside the map":       `{"id":7,"method":"Network.setExtraHTTPHeaders","params":{"headers":{},"proxyServer":"http://p.example"}}`,
		"nested beside it":     `{"id":7,"method":"Fetch.continueRequest","params":{"requestId":"r","x":{"proxyServer":"http://p.example"},"headers":[]}}`,
		"another method":       `{"id":7,"method":"Page.navigate","params":{"url":"https://example.com/","headers":{"proxyServer":"http://p.example"}}}`,
		"another field":        `{"id":7,"method":"Fetch.fulfillRequest","params":{"requestId":"r","headers":[{"proxy":"x"}]}}`,
		"outside params":       `{"id":7,"method":"Network.setExtraHTTPHeaders","params":{"headers":{}},"headers":{"proxy":"x"}}`,
		"a nested headers key": `{"id":7,"method":"Network.setExtraHTTPHeaders","params":{"x":{"headers":{"proxyServer":"x"}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := start(t, nil)
			s.write(t, m)
			s.refused(t, msgProxyElsewhere)
		})
	}
}

// TestCreateContextInSessionRewritten is a createBrowserContext sent on
// the browser session Target.attachToBrowserTarget opens: rewritten
// alike, its sessionId kept.
func TestCreateContextInSessionRewritten(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	s.write(t, `{"id":3,"sessionId":"B1","method":"Target.createBrowserContext","params":{"proxyServer":"http://proxy.example:3128","proxyBypassList":"<-loopback>"}}`)
	f := s.browser.next(t)
	var got struct {
		ID        int            `json:"id"`
		SessionID string         `json:"sessionId"`
		Method    string         `json:"method"`
		Params    map[string]any `json:"params"`
	}
	if err := json.Unmarshal(f.data, &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != 3 || got.SessionID != "B1" || got.Method != "Target.createBrowserContext" ||
		got.Params["proxyServer"] != "http://"+filterAddr || got.Params["proxyBypassList"] != "<-loopback>" {
		t.Fatalf("the browser was sent %s", f.data)
	}
}

// TestFlattenedSessionsPassed is each client's real session commands, all
// flattened, which pass untouched.
func TestFlattenedSessionsPassed(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	msgs := []string{
		// Playwright's
		`{"id":1,"method":"Target.attachToBrowserTarget"}`,
		`{"id":2,"method":"Target.setAutoAttach","params":{"autoAttach":true,"waitForDebuggerOnStart":true,"flatten":true}}`,
		`{"id":3,"sessionId":"S1","method":"Target.setAutoAttach","params":{"autoAttach":true,"waitForDebuggerOnStart":true,"flatten":true}}`,
		`{"id":4,"method":"Target.attachToTarget","params":{"targetId":"T1","flatten":true}}`,
		// pyppeteer's
		`{"id":5,"method":"Target.attachToTarget","params":{"targetId":"T2","flatten":true}}`,
		`{"id":6,"sessionId":"S2","method":"Target.setAutoAttach","params":{"autoAttach":true,"waitForDebuggerOnStart":false,"flatten":true}}`,
		// Turning auto-attach off attaches nothing
		`{"id":7,"method":"Target.setAutoAttach","params":{"autoAttach":false,"waitForDebuggerOnStart":false}}`,
	}
	for _, m := range msgs {
		s.write(t, m)
	}
	for _, m := range msgs {
		if f := s.browser.next(t); string(f.data) != m {
			t.Fatalf("the browser was sent %s, want %s", f.data, m)
		}
	}
}

// TestHiddenChannelsRefused is each command that would carry commands the
// relay cannot read, or open a way out it cannot see: answered with its
// CDP error, logged once, and never forwarded.
func TestHiddenChannelsRefused(t *testing.T) {
	t.Parallel()
	inner := strconvQuote(`{"id":1,"method":"Target.createBrowserContext","params":{"proxyServer":"http://p.example"}}`)
	for name, tc := range map[string]struct{ msg, reply, log string }{
		"sendMessageToTarget": {
			`{"id":7,"method":"Target.sendMessageToTarget","params":{"sessionId":"S","message":` + inner + `}}`,
			msgMessageToTarget, logMessageToTarget,
		},
		"attachToTarget, no flatten": {
			`{"id":7,"method":"Target.attachToTarget","params":{"targetId":"T"}}`, msgNotFlattened, logNotFlattened,
		},
		"attachToTarget, flatten false": {
			`{"id":7,"method":"Target.attachToTarget","params":{"targetId":"T","flatten":false}}`, msgNotFlattened, logNotFlattened,
		},
		"attachToTarget, flatten a string": {
			`{"id":7,"method":"Target.attachToTarget","params":{"targetId":"T","flatten":"true"}}`, msgNotFlattened, logNotFlattened,
		},
		"attachToTarget, no params": {
			`{"id":7,"method":"Target.attachToTarget"}`, msgNotFlattened, logNotFlattened,
		},
		"setAutoAttach, no flatten": {
			`{"id":7,"method":"Target.setAutoAttach","params":{"autoAttach":true,"waitForDebuggerOnStart":false}}`, msgNotFlattened, logNotFlattened,
		},
		"setAutoAttach, flatten false": {
			`{"id":7,"method":"Target.setAutoAttach","params":{"autoAttach":true,"waitForDebuggerOnStart":true,"flatten":false}}`, msgNotFlattened, logNotFlattened,
		},
		"exposeDevToolsProtocol": {
			`{"id":7,"method":"Target.exposeDevToolsProtocol","params":{"targetId":"T","bindingName":"cdp"}}`, msgExpose, logExpose,
		},
		"autoAttachRelated": {
			`{"id":7,"method":"Target.autoAttachRelated","params":{"targetId":"T","waitForDebuggerOnStart":false}}`, msgAutoAttachRelated, logAutoAttachRelated,
		},
		"setRemoteLocations": {
			`{"id":7,"method":"Target.setRemoteLocations","params":{"locations":[{"host":"10.0.0.1","port":9222}]}}`, msgRemoteLocations, logRemoteLocations,
		},
		"openDevTools": {
			`{"id":7,"method":"Target.openDevTools","params":{"targetId":"T"}}`, msgOpenDevTools, logOpenDevTools,
		},
		"Tethering.bind": {
			`{"id":7,"method":"Tethering.bind","params":{"port":9999}}`, msgTethering, logTethering,
		},
		"Extensions.loadUnpacked": {
			`{"id":7,"method":"Extensions.loadUnpacked","params":{"path":"/tmp/x"}}`, msgExtensions, logExtensions,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := start(t, nil)
			s.write(t, tc.msg)
			s.refused(t, tc.reply)
			if lines := s.logs.all(); len(lines) != 1 || lines[0] != tc.log {
				t.Fatalf("logged %q, want %q", lines, tc.log)
			}
		})
	}
}

func TestFetchAuthPassed(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	msgs := []string{
		// Playwright's, for a context's proxy credentials
		`{"id":11,"sessionId":"S1","method":"Fetch.enable","params":{"handleAuthRequests":true,"patterns":[{"urlPattern":"*","requestStage":"Request"}]}}`,
		`{"id":12,"sessionId":"S1","method":"Fetch.continueWithAuth","params":{"requestId":"interception-job-1.0","authChallengeResponse":{"response":"ProvideCredentials","username":"user","password":"secret"}}}`,
		// pyppeteer's, then the app's own
		`{"id":13,"sessionId":"S2","method":"Fetch.enable","params":{"handleAuthRequests":true,"patterns":[{"urlPattern":"*"}]}}`,
		`{"id":14,"sessionId":"S2","method":"Fetch.enable","params":{"handleAuthRequests":true,"patterns":[{"resourceType":"Document","requestStage":"Response"},{"urlPattern":"*","requestStage":"Request"}]}}`,
		`{"id":15,"sessionId":"S2","method":"Fetch.continueWithAuth","params":{"requestId":"r2","authChallengeResponse":{"response":"ProvideCredentials","username":"u","password":"p"}}}`,
	}
	for _, m := range msgs {
		s.write(t, m)
	}
	for _, m := range msgs {
		if f := s.browser.next(t); string(f.data) != m {
			t.Fatalf("the browser was sent %s, want %s", f.data, m)
		}
	}
	// And the browser's challenge reaches the client, its "Proxy" a value
	ev := `{"method":"Fetch.authRequired","sessionId":"S1","params":{"requestId":"r","request":{"url":"https://example.com/"},"authChallenge":{"source":"Proxy","origin":"http://p.example:3128","scheme":"basic","realm":""}}}`
	s.browser.send <- frame{websocket.MessageText, []byte(ev)}
	if got := s.readText(t); got != ev {
		t.Fatalf("the client was sent %s", got)
	}
}

// closedWith checks the client's connection was closed with code, and
// that serve logged exactly one line, which carries none of secret.
func (s *setup) closedWith(t *testing.T, code websocket.StatusCode, secret string) {
	t.Helper()
	for {
		_, _, err := s.read(t)
		if err == nil {
			continue
		}
		if got := websocket.CloseStatus(err); got != code {
			t.Fatalf("the client's connection ended with %v (%v), want %v", got, err, code)
		}
		break
	}
	select {
	case err := <-s.done:
		if err != nil {
			t.Fatalf("serve = %v", err)
		}
	case <-time.After(waitFor):
		t.Fatal("serve did not return")
	}
	lines := s.logs.all()
	if len(lines) != 1 {
		t.Fatalf("logged %q, want one line", lines)
	}
	if strings.Contains(lines[0], secret) {
		t.Fatalf("the log line %q carries the message", lines[0])
	}
}

func TestMalformedJSONClosed(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	s.write(t, `{"id":1,"method":"Page.navigate","params":{"url":"https://secret.example/?token=abc"`)
	s.closedWith(t, websocket.StatusUnsupportedData, "secret.example")
	s.browser.nothing(t)
}

func TestBinaryRefused(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), waitFor)
	defer cancel()
	if err := s.client.Write(ctx, websocket.MessageBinary, []byte(`{"id":1,"method":"Page.enable"}`)); err != nil {
		t.Fatal(err)
	}
	s.closedWith(t, websocket.StatusUnsupportedData, "Page.enable")
	s.browser.nothing(t)
}

// TestReadLimit holds the limit to Playwright's, and the log line to it.
func TestReadLimit(t *testing.T) {
	t.Parallel()
	if readLimit != 256*1024*1024 || tooBig != "256 MiB" {
		t.Fatalf("readLimit is %d, which the log calls %s", readLimit, tooBig)
	}
}

// TestTooLargeClosed sends a message past a small limit: one past 256 MiB
// takes seconds under the race detector.
func TestTooLargeClosed(t *testing.T) {
	t.Parallel()
	const limit = 64 << 10
	s := startLimited(t, nil, limit)
	ctx, cancel := context.WithTimeout(t.Context(), waitFor)
	defer cancel()
	s.write(t, `{"id":1,"method":"Runtime.evaluate","params":{"expression":"`+strings.Repeat("x", limit-64)+`"}}`)
	if f := s.browser.next(t); len(f.data) <= limit-64 {
		t.Fatalf("the browser was sent %d bytes", len(f.data))
	}
	big := `{"id":2,"method":"Runtime.evaluate","params":{"expression":"` + strings.Repeat("x", limit) + `"}}`
	// The relay may close before the whole message is written
	_ = s.client.Write(ctx, websocket.MessageText, []byte(big))
	s.closedWith(t, websocket.StatusMessageTooBig, "Runtime.evaluate")
}

func TestBrowserGoneClosesClient(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	s.write(t, `{"id":1,"method":"Browser.getVersion"}`)
	s.browser.next(t)
	close(s.browser.gone)
	for {
		_, _, err := s.read(t)
		if err == nil {
			continue
		}
		if got := websocket.CloseStatus(err); got != websocket.StatusGoingAway {
			t.Fatalf("the client's connection ended with %v (%v), want %v", got, err, websocket.StatusGoingAway)
		}
		break
	}
	select {
	case err := <-s.done:
		if !errors.Is(err, ErrBrowserEnded) {
			t.Fatalf("serve = %v, want ErrBrowserEnded", err)
		}
	case <-time.After(waitFor):
		t.Fatal("serve did not return")
	}
}

func TestClientGoneClosesBrowser(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	s.write(t, `{"id":1,"method":"Browser.getVersion"}`)
	s.browser.next(t)
	if err := s.client.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-s.done:
		if err != nil {
			t.Fatalf("serve = %v", err)
		}
	case <-time.After(waitFor):
		t.Fatal("serve did not return")
	}
	if lines := s.logs.all(); len(lines) != 0 {
		t.Fatalf("logged %q", lines)
	}
}

func TestDeflateNegotiated(t *testing.T) {
	t.Parallel()
	s := start(t, &websocket.DialOptions{CompressionMode: websocket.CompressionNoContextTakeover})
	if ext := s.header.Get("Sec-Websocket-Extensions"); !strings.HasPrefix(ext, "permessage-deflate") {
		t.Fatalf("the relay answered the extensions %q", ext)
	}
	// Messages pass both ways, compressed
	m := `{"id":1,"method":"Runtime.evaluate","params":{"expression":"` + strings.Repeat("a", 4096) + `"}}`
	s.write(t, m)
	if f := s.browser.next(t); string(f.data) != m {
		t.Fatalf("the browser was sent %d bytes, want %d", len(f.data), len(m))
	}
	back := `{"id":1,"result":{"result":{"type":"string","value":"` + strings.Repeat("b", 4096) + `"}}}`
	s.browser.send <- frame{websocket.MessageText, []byte(back)}
	if got := s.readText(t); got != back {
		t.Fatalf("the client was sent %d bytes, want %d", len(got), len(back))
	}

	// Playwright's own offer, as the ws library writes it with
	// clientNoContextTakeover, which this library's client cannot send
	ctx, cancel := context.WithTimeout(t.Context(), waitFor)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.front, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = http.Header{
		"Connection":               {"Upgrade"},
		"Upgrade":                  {"websocket"},
		"Sec-Websocket-Version":    {"13"},
		"Sec-Websocket-Key":        {"dGhlIHNhbXBsZSBub25jZQ=="},
		"Sec-Websocket-Extensions": {"permessage-deflate; client_no_context_takeover; client_max_window_bits"},
		"User-Agent":               {"Playwright/1.56.1"},
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	ext := resp.Header.Get("Sec-Websocket-Extensions")
	if resp.StatusCode != http.StatusSwitchingProtocols || !strings.HasPrefix(ext, "permessage-deflate") || !strings.Contains(ext, "client_no_context_takeover") {
		t.Fatalf("the relay answered %d with the extensions %q", resp.StatusCode, ext)
	}
}

// TestServe drives the exported Serve, on a browser's DevTools URL.
func TestServe(t *testing.T) {
	t.Parallel()
	b := newFakeBrowser(t)
	f := &filters{}
	done := make(chan error, 1)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		c, err := Accept(w, req)
		if err != nil {
			return
		}
		done <- Serve(req.Context(), c, b.url(), f.newFilter)
	}))
	t.Cleanup(front.Close)
	ctx, cancel := context.WithTimeout(t.Context(), waitFor)
	defer cancel()
	c, _ := dial(t, front.URL, nil)
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"id":1,"method":"Target.createBrowserContext","params":{"proxyServer":"socks5://proxy.example:1080"}}`)); err != nil {
		t.Fatal(err)
	}
	got := b.next(t)
	if !strings.Contains(string(got.data), `"proxyServer":"http://`+filterAddr+`"`) {
		t.Fatalf("the browser was sent %s", got.data)
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve = %v", err)
		}
	case <-time.After(waitFor):
		t.Fatal("Serve did not return")
	}
}

func TestServeBrowserUnreachable(t *testing.T) {
	t.Parallel()
	done := make(chan error, 1)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		c, err := Accept(w, req)
		if err != nil {
			return
		}
		r := &relay{devTools: "ws://127.0.0.1:1/devtools/browser/x", newFilter: (&filters{}).newFilter, logf: (&logs{}).logf, limit: readLimit}
		done <- r.serve(req.Context(), c)
	}))
	t.Cleanup(front.Close)
	ctx, cancel := context.WithTimeout(t.Context(), waitFor)
	defer cancel()
	c, _ := dial(t, front.URL, nil)
	_, _, err := c.Read(ctx)
	if got := websocket.CloseStatus(err); got != websocket.StatusInternalError {
		t.Fatalf("the client's connection ended with %v (%v)", got, err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("serve = nil, want the dial's error")
		}
	case <-time.After(waitFor):
		t.Fatal("serve did not return")
	}
}
