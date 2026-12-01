// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package relay

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The method that may carry proxy settings, and the two of its params
// that may.
const (
	createContext   = "Target.createBrowserContext"
	proxyServer     = "proxyServer"
	proxyBypassList = "proxyBypassList"
	// forcedBypass is the bypass list Chromium is given: it sends
	// loopback through the proxy too, as Playwright asks, and bypasses
	// nothing, so every request reaches the filter, which applies the
	// client's own list.
	forcedBypass = "<-loopback>"
)

// maxDepth is how deeply a command's arrays and objects may nest. Chrome
// refuses far less.
const maxDepth = 1000

// errMalformed is a client message that is no well-formed CDP command.
var errMalformed = errors.New("not a well-formed CDP command")

// command is one CDP command from the client: a JSON object with an
// integer id, a method, and, for a flattened session, its sessionId.
type command struct {
	id        json.RawMessage
	sessionID json.RawMessage // nil for the browser's own session
	method    string
	fields    map[string]json.RawMessage
	// paramProxyKeys are the keys directly in params that name a proxy,
	// in order
	paramProxyKeys []string
	// otherProxy is a key that names a proxy anywhere else, but in a
	// header map
	otherProxy bool
	// proxyUnder are the params, by key, that hold a key naming a proxy
	// somewhere inside them
	proxyUnder map[string]bool
}

// headerFields are, for each command that carries HTTP headers, the
// params that hold them: a map from name to value, or an array of
// {name, value}. Their keys are header names, which are data, never
// settings.
var headerFields = map[string]map[string]bool{
	"Network.setExtraHTTPHeaders": {"headers": true},
	"Fetch.continueRequest":       {"headers": true},
	"Fetch.fulfillRequest":        {"responseHeaders": true},
	"Fetch.continueResponse":      {"responseHeaders": true},
}

// namesProxy is the rule for a key that may set a proxy: one that has
// "proxy" in it, in any case.
func namesProxy(key string) bool { return strings.Contains(strings.ToLower(key), "proxy") }

// parseCommand reads a client message. Beyond JSON, it refuses invalid
// UTF-8, a key twice in one object, and nesting past maxDepth, since a
// parser that reads such a message another way than Chrome's could be
// shown one command and Chrome another.
func parseCommand(data []byte) (*command, error) {
	if !utf8.Valid(data) {
		return nil, errMalformed
	}
	c := &command{}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := c.walk(dec, 0, false, ""); err != nil {
		return nil, errMalformed
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errMalformed
	}
	if err := json.Unmarshal(data, &c.fields); err != nil || c.fields == nil {
		return nil, errMalformed
	}
	c.id = c.fields["id"]
	if _, err := strconv.ParseInt(string(c.id), 10, 64); err != nil {
		return nil, errMalformed
	}
	if json.Unmarshal(c.fields["method"], &c.method) != nil || c.fields["method"] == nil {
		return nil, errMalformed
	}
	if s, ok := c.fields["sessionId"]; ok {
		var v string
		if json.Unmarshal(s, &v) != nil {
			return nil, errMalformed
		}
		c.sessionID = s
	}
	for k := range c.proxyUnder {
		if !headerFields[c.method][k] {
			c.otherProxy = true
		}
	}
	return c, nil
}

// walk reads one JSON value, noting each key that names a proxy and
// failing on a key twice in one object. isParams says the value is the
// command's params; under, when not empty, is the key of the param the
// value is inside.
func (c *command) walk(dec *json.Decoder, depth int, isParams bool, under string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	if depth >= maxDepth {
		return errMalformed
	}
	switch d {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			kt, kerr := dec.Token()
			if kerr != nil {
				return kerr
			}
			key, _ := kt.(string)
			if seen[key] {
				return errMalformed
			}
			seen[key] = true
			if namesProxy(key) {
				switch {
				case isParams:
					c.paramProxyKeys = append(c.paramProxyKeys, key)
				case under != "":
					if c.proxyUnder == nil {
						c.proxyUnder = map[string]bool{}
					}
					c.proxyUnder[under] = true
				default:
					c.otherProxy = true
				}
			}
			childUnder := under
			if isParams {
				childUnder = key
			}
			if werr := c.walk(dec, depth+1, depth == 0 && key == "params", childUnder); werr != nil {
				return werr
			}
		}
	case '[':
		for dec.More() {
			if werr := c.walk(dec, depth+1, false, under); werr != nil {
				return werr
			}
		}
	default:
		return errMalformed
	}
	_, err = dec.Token() // the closing delimiter
	return err
}

// proxyOnlyAsAsked reports whether a createBrowserContext names a proxy
// only in params' proxyServer and proxyBypassList.
func (c *command) proxyOnlyAsAsked() bool {
	if c.otherProxy {
		return false
	}
	for _, k := range c.paramProxyKeys {
		if k != proxyServer && k != proxyBypassList {
			return false
		}
	}
	return true
}

// flattened reports whether c, if it attaches to targets, attaches in
// flattened mode, where each session's commands come as messages of
// their own, with a sessionId, which the relay reads. Without flatten:
// true, Target.attachToTarget and Target.setAutoAttach make sessions
// whose commands travel as strings inside Target.sendMessageToTarget.
// Turning auto-attach off attaches nothing.
func (c *command) flattened() bool {
	if c.method != "Target.attachToTarget" && c.method != "Target.setAutoAttach" {
		return true
	}
	var params map[string]json.RawMessage
	if json.Unmarshal(c.fields["params"], &params) != nil {
		return false
	}
	if c.method == "Target.setAutoAttach" && string(params["autoAttach"]) == "false" {
		return true
	}
	return string(params["flatten"]) == "true"
}

// cdpError is CDP's code for a server error.
const cdpError = -32000

// errorReply is the CDP error answering c, in c's session.
func (c *command) errorReply(message string) []byte {
	type cdpErr struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	out, err := json.Marshal(struct {
		ID        json.RawMessage `json:"id"`
		SessionID json.RawMessage `json:"sessionId,omitempty"`
		Error     cdpErr          `json:"error"`
	}{c.id, c.sessionID, cdpErr{cdpError, message}})
	if err != nil {
		// id and sessionId were read as JSON already
		panic(err)
	}
	return out
}

// proxyParams reads params' proxyServer and proxyBypassList, "" when
// there is no list. ok is false when there is no proxyServer, or when
// either is not a string.
func (c *command) proxyParams() (server, bypass string, ok bool) {
	var params map[string]json.RawMessage
	if json.Unmarshal(c.fields["params"], &params) != nil {
		return "", "", false
	}
	if b, has := params[proxyBypassList]; has && json.Unmarshal(b, &bypass) != nil {
		return "", "", false
	}
	raw, has := params[proxyServer]
	if !has || json.Unmarshal(raw, &server) != nil {
		return "", "", false
	}
	return server, bypass, true
}

// withProxy is c with params' proxyServer the filter at addr, and
// proxyBypassList forcedBypass. The rest of c keeps the client's values,
// though not their order or spacing.
func (c *command) withProxy(addr string) ([]byte, error) {
	var params map[string]json.RawMessage
	if err := json.Unmarshal(c.fields["params"], &params); err != nil {
		return nil, err
	}
	var err error
	if params[proxyServer], err = marshal("http://" + addr); err != nil {
		return nil, err
	}
	if params[proxyBypassList], err = marshal(forcedBypass); err != nil {
		return nil, err
	}
	p, err := marshal(params)
	if err != nil {
		return nil, err
	}
	fields := maps.Clone(c.fields)
	fields["params"] = p
	return marshal(fields)
}

// marshal is json.Marshal without its escaping of <, > and &, so that
// <-loopback>, and the client's own values, reach Chromium as written.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// parseProxyServer reads a proxyServer as Playwright writes it, one
// scheme://host[:port], the scheme http, https or socks5, and nothing
// else: no credentials, path, query or fragment, and none of Chrome's
// other proxy rule forms.
func parseProxyServer(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil {
		return nil, fmt.Errorf("proxyServer: %w", err)
	}
	switch u.Scheme {
	case "http", "https", "socks5":
	default:
		return nil, errors.New("proxyServer must be http://, https:// or socks5://")
	}
	if u.Opaque != "" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return nil, errors.New("proxyServer must be scheme://host[:port] alone")
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}
