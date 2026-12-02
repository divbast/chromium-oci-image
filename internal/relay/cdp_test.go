// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package relay

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestParseCommandMalformed(t *testing.T) {
	t.Parallel()
	deep := strings.Repeat(`[`, maxDepth+1) + strings.Repeat(`]`, maxDepth+1)
	for name, msg := range map[string]string{
		"not JSON":             `{"id":1,"method":`,
		"not an object":        `[1,"Page.enable"]`,
		"no id":                `{"method":"Page.enable"}`,
		"id a string":          `{"id":"1","method":"Page.enable"}`,
		"id a fraction":        `{"id":1.5,"method":"Page.enable"}`,
		"no method":            `{"id":1}`,
		"method a number":      `{"id":1,"method":7}`,
		"sessionId a number":   `{"id":1,"method":"Page.enable","sessionId":7}`,
		"two methods":          `{"id":1,"method":"Page.enable","method":"Target.createBrowserContext"}`,
		"two params":           `{"id":1,"method":"Page.enable","params":{},"params":{"proxyServer":"x"}}`,
		"a key twice, nested":  `{"id":1,"method":"Page.enable","params":{"a":{"b":1,"b":2}}}`,
		"a key twice, escaped": `{"id":1,"method":"Page.enable","params":{"a":1,"a":2}}`,
		"trailing data":        `{"id":1,"method":"Page.enable"} {"id":2,"method":"Page.enable"}`,
		"invalid UTF-8":        "{\"id\":1,\"method\":\"Page.enable\",\"params\":{\"a\":\"\xff\"}}",
		"too deep":             `{"id":1,"method":"Page.enable","params":{"a":` + deep + `}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := parseCommand([]byte(msg)); !errors.Is(err, errMalformed) {
				t.Fatalf("parseCommand = %v, want errMalformed", err)
			}
		})
	}
}

func TestParseCommandFields(t *testing.T) {
	t.Parallel()
	c, err := parseCommand([]byte(`{"id":42,"sessionId":"S1","method":"Page.navigate","params":{"url":"https://example.com/"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(c.id) != "42" || string(c.sessionID) != `"S1"` || c.method != "Page.navigate" {
		t.Fatalf("got id %s, sessionId %s, method %q", c.id, c.sessionID, c.method)
	}
	if len(c.paramProxyKeys) != 0 || c.otherProxy {
		t.Fatalf("found proxy keys where there are none: %v, %v", c.paramProxyKeys, c.otherProxy)
	}
}

func TestParseCommandProxyKeys(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		msg       string
		params    []string
		elsewhere bool
	}{
		"Playwright's context": {
			msg:    `{"id":3,"method":"Target.createBrowserContext","params":{"disposeOnDetach":true,"proxyServer":"http://p.example:3128","proxyBypassList":"<-loopback>"}}`,
			params: []string{"proxyServer", "proxyBypassList"},
		},
		"any case": {
			msg:    `{"id":3,"method":"Page.enable","params":{"PROXYserver":"x"}}`,
			params: []string{"PROXYserver"},
		},
		"escaped": {
			msg:    `{"id":3,"method":"Page.enable","params":{"proxy":"x"}}`,
			params: []string{"proxy"},
		},
		"nested in an object": {
			msg:       `{"id":3,"method":"Page.enable","params":{"a":{"b":{"httpProxy":"x"}}}}`,
			elsewhere: true,
		},
		"nested in an array": {
			msg:       `{"id":3,"method":"Page.enable","params":{"a":[1,{"proxy":"x"}]}}`,
			elsewhere: true,
		},
		"outside params": {
			msg:       `{"id":3,"method":"Page.enable","proxyServer":"x"}`,
			elsewhere: true,
		},
		"a value, not a key": {
			msg: `{"id":3,"method":"Runtime.evaluate","params":{"expression":"proxyServer","source":"Proxy"}}`,
		},
		"a header map": {
			msg: `{"id":3,"method":"Network.setExtraHTTPHeaders","params":{"headers":{"X-Proxy-Token":"t"}}}`,
		},
		"a header array": {
			msg: `{"id":3,"method":"Fetch.continueRequest","params":{"requestId":"r","headers":[{"name":"X-Proxy-Token","value":"t"}]}}`,
		},
		"a header map in another method": {
			msg:       `{"id":3,"method":"Page.navigate","params":{"headers":{"X-Proxy-Token":"t"}}}`,
			elsewhere: true,
		},
		"Fetch's proxy credentials": {
			msg: `{"id":9,"sessionId":"S","method":"Fetch.continueWithAuth","params":{"requestId":"r","authChallengeResponse":{"response":"ProvideCredentials","username":"u","password":"p"}}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, err := parseCommand([]byte(tc.msg))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(c.paramProxyKeys, tc.params) || c.otherProxy != tc.elsewhere {
				t.Fatalf("got params %q, elsewhere %v; want %q, %v", c.paramProxyKeys, c.otherProxy, tc.params, tc.elsewhere)
			}
		})
	}
}

func TestErrorReply(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ msg, want string }{
		"root session": {
			msg:  `{"id":7,"method":"Page.enable"}`,
			want: `{"id":7,"error":{"code":-32000,"message":"m"}}`,
		},
		// A flattened session's client routes an answer by its sessionId
		"flattened session": {
			msg:  `{"id":7,"sessionId":"S1","method":"Page.enable"}`,
			want: `{"id":7,"sessionId":"S1","error":{"code":-32000,"message":"m"}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, err := parseCommand([]byte(tc.msg))
			if err != nil {
				t.Fatal(err)
			}
			if got := string(c.errorReply("m")); got != tc.want {
				t.Fatalf("errorReply = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestParseProxyServer(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"http://p.example:3128":  "http://p.example:3128",
		"https://p.example":      "https://p.example",
		"socks5://203.0.113.9:1": "socks5://203.0.113.9:1",
		"http://p.example:3128/": "http://p.example:3128",
		"HTTP://p.example:3128":  "http://p.example:3128",
	} {
		u, err := parseProxyServer(in)
		if err != nil {
			t.Errorf("parseProxyServer(%q) = %v", in, err)
			continue
		}
		if u.String() != want {
			t.Errorf("parseProxyServer(%q) = %s, want %s", in, u, want)
		}
	}
	for _, in := range []string{
		"",
		"p.example:3128",
		"socks4://p.example:1080",
		"ftp://p.example",
		"http://user:pass@p.example:3128",
		"http://p.example:3128/path",
		"http://p.example:3128?q=1",
		"http://p.example:3128#f",
		"http://",
		"http:p.example",
		"http=p.example:80;https=q.example:80",
		"direct://",
	} {
		if u, err := parseProxyServer(in); err == nil {
			t.Errorf("parseProxyServer(%q) = %s, want an error", in, u)
		}
	}
}

// TestRewriteContext holds the forwarded createBrowserContext to the
// client's params, with the proxy fields alone replaced.
func TestRewriteContext(t *testing.T) {
	t.Parallel()
	c, err := parseCommand([]byte(`{"id":3,"method":"Target.createBrowserContext","params":{"disposeOnDetach":true,"proxyServer":"http://p.example:3128","proxyBypassList":"<-loopback>,*.internal"}}`))
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.withProxy("127.0.0.1:4000")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		ID     int            `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"disposeOnDetach": true, "proxyServer": "http://127.0.0.1:4000", "proxyBypassList": "<-loopback>"}
	if got.ID != 3 || got.Method != "Target.createBrowserContext" || len(got.Params) != len(want) {
		t.Fatalf("got %s", out)
	}
	for k, v := range want {
		if got.Params[k] != v {
			t.Fatalf("params[%s] = %v, want %v, in %s", k, got.Params[k], v, out)
		}
	}
}
