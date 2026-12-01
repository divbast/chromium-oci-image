// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package options reads the query of a connection's URL: the token, and the
// few options of one Chromium that a client may choose. Anything else is
// refused. Its errors name an option, and never a value.
package options

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/divbast/chromium-oci-image/internal/settings"
)

// maxTimeout is the longest timeout= a connection may ask for.
const maxTimeout = time.Hour

// Options is what one connection chose for its Chromium.
type Options struct {
	// WindowW and WindowH are the window size; 0 when neither the
	// connection nor the settings give one.
	WindowW, WindowH int
	// UserAgent and Lang are empty when the connection sends none.
	UserAgent, Lang string
	// Proxy is the proxy the connection names, or nil.
	Proxy *url.URL
	// Timeout is the connection's timeout=, or 0 when it sends none.
	Timeout time.Duration
	// Headful is true when the settings or the connection ask for it.
	Headful bool
}

// lang is a BCP 47 language tag's shape: a language, then subtags of up to
// eight letters or digits, joined by hyphens.
var lang = regexp.MustCompile(`^[A-Za-z]{2,8}(-[A-Za-z0-9]{1,8})*$`)

// Parse reads the options in q, starting from the window size and headful
// setting in s. The token is not checked here: see TokenOK.
func Parse(q url.Values, s settings.Settings) (Options, error) {
	o := Options{WindowW: s.ScreenW, WindowH: s.ScreenH, Headful: s.Headful}
	for key, values := range q {
		if len(values) != 1 {
			return Options{}, fmt.Errorf("an option %s is given more than once", name(key, s.Token))
		}
		v := values[0]
		var err error
		switch key {
		case "token":
		case "--window-size":
			o.WindowW, o.WindowH, err = windowSize(v)
		case "--user-agent":
			o.UserAgent, err = userAgent(v)
		case "--lang":
			if !lang.MatchString(v) || len(v) > 35 {
				err = errors.New("it must be a BCP 47 language tag, such as de-DE")
			}
			o.Lang = v
		case "--proxy-server":
			o.Proxy, err = proxy(v)
		case "timeout":
			o.Timeout, err = timeout(v)
		case "headful":
			o.Headful = o.Headful || settings.IsTrue(v)
		default:
			return Options{}, fmt.Errorf("an option %s is not allowed", name(key, s.Token))
		}
		if err != nil {
			return Options{}, fmt.Errorf("the option %s is not valid: %w", name(key, s.Token), err)
		}
	}
	return o, nil
}

// name quotes an option's name for an error, cut short so that a long one
// does not fill a log line. A name that holds the token, or a run of 8 or
// more of its characters, is left out, since a client may put the token
// where a name belongs.
func name(key, token string) string {
	if holdsToken(key, token) {
		return "that holds the token"
	}
	const most = 40
	if len(key) > most {
		key = strings.ToValidUTF8(key[:most], "") + "..."
	}
	return strconv.Quote(key)
}

// holdsToken reports whether key holds token, or 8 or more of its
// characters in a row.
func holdsToken(key, token string) bool {
	const run = 8
	t := []rune(token)
	if len(t) < run {
		return token != "" && strings.Contains(key, token)
	}
	for i := 0; i+run <= len(t); i++ {
		if strings.Contains(key, string(t[i:i+run])) {
			return true
		}
	}
	return false
}

func windowSize(v string) (w, h int, err error) {
	ws, hs, ok := strings.Cut(v, ",")
	if ok {
		w, err = strconv.Atoi(ws)
		if err == nil {
			h, err = strconv.Atoi(hs)
		}
	}
	if !ok || err != nil || w < 1 || h < 1 || w > settings.MaxWindow || h > settings.MaxWindow {
		return 0, 0, fmt.Errorf("it must be width,height, each from 1 to %d", settings.MaxWindow)
	}
	return w, h, nil
}

func userAgent(v string) (string, error) {
	if v == "" || !utf8.ValidString(v) || strings.ContainsFunc(v, unicode.IsControl) {
		return "", errors.New("it must be UTF-8 text with no control character")
	}
	return v, nil
}

func timeout(v string) (time.Duration, error) {
	ms, err := strconv.Atoi(v)
	// Checked before the multiplication, which a huge value would overflow
	if err != nil || ms < 1 || ms > int(maxTimeout/time.Millisecond) {
		return 0, errors.New("it must be a whole number of milliseconds, from 1 to 3600000")
	}
	return time.Duration(ms) * time.Millisecond, nil
}

// proxy reads a proxy URL and keeps its scheme, host and port: whatever
// follows, such as the trailing slash changedetection.io leaves on the
// user's URL, is dropped. A user name or password is refused.
func proxy(v string) (*url.URL, error) {
	u, err := url.Parse(v)
	if err == nil && u.User != nil {
		return nil, errors.New("it must not carry a user name or password: give them in changedetection.io's proxy settings, which pass them to the browser when the proxy asks for them")
	}
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") ||
		u.Hostname() == "" || u.Opaque != "" {
		return nil, errors.New("it must be http://host:port, https://host:port or socks5://host:port")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return nil, errors.New("its port must be from 1 to 65535")
		}
	}
	host := u.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if p := u.Port(); p != "" {
		host += ":" + p
	}
	return &url.URL{Scheme: u.Scheme, Host: host}, nil
}

// TokenOK reports whether q holds exactly one token= and it equals want.
// The two are hashed first, so that the comparison takes the same time
// whatever the lengths are, and compared in constant time. An empty want
// matches nothing.
func TokenOK(q url.Values, want string) bool {
	got := q["token"]
	if want == "" || len(got) != 1 {
		return false
	}
	a, b := sha256.Sum256([]byte(got[0])), sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}
