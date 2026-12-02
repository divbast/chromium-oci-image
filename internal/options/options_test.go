// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package options

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/divbast/chromium-oci-image/internal/settings"
)

const token = "0123456789abcdef0123456789abcdef"

func query(t *testing.T, raw string) url.Values {
	t.Helper()
	q, err := url.ParseQuery(raw)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

// TestParseAllowed is each option the launcher accepts, with a good value.
func TestParseAllowed(t *testing.T) {
	t.Parallel()
	s := settings.Settings{Token: token}
	got, err := Parse(query(t, "token="+token+
		"&--window-size=1280,1024&--user-agent=Mozilla/5.0+(X11%3B+Linux)&--lang=de-DE"+
		"&--proxy-server=socks5://h:1080&timeout=603000&headful=true"), s)
	if err != nil {
		t.Fatal(err)
	}
	if got.WindowW != 1280 || got.WindowH != 1024 || got.UserAgent != "Mozilla/5.0 (X11; Linux)" ||
		got.Lang != "de-DE" || got.Timeout != 603*time.Second || !got.Headful ||
		got.Proxy == nil || got.Proxy.String() != "socks5://h:1080" {
		t.Errorf("Parse() = %+v", got)
	}
}

// TestParseDefaults is a connection that sends only its token: the
// settings' window size and headful stand, and nothing else is set.
func TestParseDefaults(t *testing.T) {
	t.Parallel()
	got, err := Parse(query(t, "token="+token), settings.Settings{ScreenW: 800, ScreenH: 600, Headful: true})
	if err != nil {
		t.Fatal(err)
	}
	want := Options{WindowW: 800, WindowH: 600, Headful: true}
	if got != want {
		t.Errorf("Parse() = %+v, want %+v", got, want)
	}
	// A window size in the URL beats the setting; headful=false does not turn the setting off
	got, err = Parse(query(t, "--window-size=1,2&headful=false"), settings.Settings{ScreenW: 800, ScreenH: 600, Headful: true})
	if err != nil || got.WindowW != 1 || got.WindowH != 2 || !got.Headful {
		t.Errorf("Parse() = %+v, %v", got, err)
	}
}

func TestParseHeadful(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]bool{"true": true, "1": true, "TRUE": true, "false": false, "0": false, "yes": false, "": false} {
		got, err := Parse(url.Values{"headful": {v}}, settings.Settings{})
		if err != nil || got.Headful != want {
			t.Errorf("headful=%q: %v, %v; want %v", v, got.Headful, err, want)
		}
	}
}

// TestParseRefusesOther is every option that is not on the list: refused,
// naming the option and not its value.
func TestParseRefusesOther(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ key, value string }{
		{"--no-sandbox", "SECRETVALUE"},
		{"--disable-web-security", "SECRETVALUE"},
		{"--remote-debugging-address", "0.0.0.0"},
		{"log-cdp", "/tmp/SECRETVALUE"},
		{"foo", "SECRETVALUE"},
		{"dumpio", "SECRETVALUE"},
	} {
		_, err := Parse(url.Values{"token": {token}, tt.key: {tt.value}}, settings.Settings{})
		if err == nil || !strings.Contains(err.Error(), tt.key) || strings.Contains(err.Error(), tt.value) || strings.Contains(err.Error(), token) {
			t.Errorf("%s: error = %v, want one naming the option and not its value", tt.key, err)
		}
	}
}

// TestParseBadValues is each allowed option with a value outside its range.
func TestParseBadValues(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ key, value string }{
		{"--window-size", "0,100"},
		{"--window-size", "100,0"},
		{"--window-size", "16385,100"},
		{"--window-size", "100,16385"},
		{"--window-size", "-1,100"},
		{"--window-size", "100"},
		{"--window-size", "100,200,300"},
		{"--window-size", "100x200"},
		{"--window-size", "a,b"},
		{"--window-size", ""},
		{"timeout", "0"},
		{"timeout", "-1"},
		{"timeout", "3600001"},
		{"timeout", "1.5"},
		{"timeout", "soon"},
		{"timeout", "18446744073711"},
		{"timeout", "9223372036854775807"},
		{"timeout", ""},
		{"--proxy-server", "ftp://h:21"},
		{"--proxy-server", "http://u:p@h:3128"},
		{"--proxy-server", "http://:3128"},
		{"--proxy-server", "http://h:0"},
		{"--proxy-server", "http://h:70000"},
		{"--proxy-server", "h:3128"},
		{"--proxy-server", ""},
		{"--lang", "de_DE"},
		{"--lang", "de DE"},
		{"--lang", "1"},
		{"--lang", "de-"},
		{"--lang", "de,en"},
		{"--lang", ""},
		{"--user-agent", "Mozilla\r\nX: y"},
		{"--user-agent", "Mozilla\x00"},
		{"--user-agent", "Mozilla\x7f"},
		{"--user-agent", "\xff"},
		{"--user-agent", ""},
	} {
		_, err := Parse(url.Values{tt.key: {tt.value}}, settings.Settings{})
		if err == nil {
			t.Errorf("%s=%q was accepted", tt.key, tt.value)
			continue
		}
		if !strings.Contains(err.Error(), tt.key) || (len(tt.value) > 3 && strings.Contains(err.Error(), tt.value)) {
			t.Errorf("%s=%q: error %q should name the option and not the value", tt.key, tt.value, err)
		}
	}
	for _, v := range []string{"http://h:3128", "https://h", "socks5://[::1]:1080"} {
		if _, err := Parse(url.Values{"--proxy-server": {v}}, settings.Settings{}); err != nil {
			t.Errorf("proxy %q refused: %v", v, err)
		}
	}
	for _, v := range []string{"en", "de-DE", "zh-Hant-TW", "sr-Latn"} {
		if _, err := Parse(url.Values{"--lang": {v}}, settings.Settings{}); err != nil {
			t.Errorf("lang %q refused: %v", v, err)
		}
	}
	for _, v := range []string{"1,1", "16384,16384"} {
		if _, err := Parse(url.Values{"--window-size": {v}}, settings.Settings{}); err != nil {
			t.Errorf("window %q refused: %v", v, err)
		}
	}
	for _, v := range []string{"1", "3600000"} {
		if _, err := Parse(url.Values{"timeout": {v}}, settings.Settings{}); err != nil {
			t.Errorf("timeout %q refused: %v", v, err)
		}
	}
}

// TestParseProxyNormalised is a proxy URL with more than scheme, host and
// port, as changedetection.io keeps the user's: the rest is dropped.
func TestParseProxyNormalised(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"http://h:3128":                      "http://h:3128",
		"http://h:3128/":                     "http://h:3128",
		"http://h:3128/path/x":               "http://h:3128",
		"http://h:3128?x=1":                  "http://h:3128",
		"http://h:3128/p?x=1&--no-sandbox=1": "http://h:3128",
		"http://h:":                          "http://h",
		"socks5://[::1]/":                    "socks5://[::1]",
		"https://h/#frag":                    "https://h",
		"socks5://[::1]:1080/":               "socks5://[::1]:1080",
	} {
		got, err := Parse(url.Values{"--proxy-server": {in}}, settings.Settings{})
		if err != nil || got.Proxy == nil || got.Proxy.String() != want || got.Proxy.Path != "" || got.Proxy.RawQuery != "" || got.Proxy.Fragment != "" {
			t.Errorf("proxy %q = %v, %v; want %s", in, got.Proxy, err, want)
		}
	}
}

// TestParseProxyUserinfo is a user name or password in the proxy URL:
// refused, with a message that says where to give them instead.
func TestParseProxyUserinfo(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"http://user:SECRETPW@h:3128", "http://user@h:3128/"} {
		_, err := Parse(url.Values{"--proxy-server": {in}}, settings.Settings{})
		if err == nil || !strings.Contains(err.Error(), "--proxy-server") ||
			!strings.Contains(err.Error(), "must not carry a user name or password") ||
			!strings.Contains(err.Error(), "changedetection.io's proxy settings, which pass them to the browser when the proxy asks") ||
			strings.Contains(err.Error(), "SECRETPW") || strings.Contains(err.Error(), "user:") {
			t.Errorf("proxy %q: error = %v", in, err)
		}
	}
}

// TestParseTokenInName is the token where an option name belongs: refused,
// and no part of the token, 8 characters or more, is in the error.
func TestParseTokenInName(t *testing.T) {
	t.Parallel()
	s := settings.Settings{Token: token}
	for _, key := range []string{token, "token=" + token, "x" + token[5:20] + "y", token[10:18], "--" + token + "=1"} {
		for _, q := range []url.Values{{key: {""}}, {key: {"a", "b"}}} {
			_, err := Parse(q, s)
			if err == nil {
				t.Errorf("key %q accepted", key)
				continue
			}
			for i := 0; i+8 <= len(token); i++ {
				if strings.Contains(err.Error(), token[i:i+8]) {
					t.Errorf("key %q: error %q holds part of the token", key, err)
					break
				}
			}
		}
	}
	// A name that has nothing of the token in it is still named
	_, err := Parse(url.Values{"foo": {"1"}}, s)
	if err == nil || !strings.Contains(err.Error(), "foo") {
		t.Errorf("error = %v, want one naming foo", err)
	}
}

// TestParseRepeated is an option given twice: refused, since which one
// counts would otherwise be a guess.
func TestParseRepeated(t *testing.T) {
	t.Parallel()
	_, err := Parse(url.Values{"--lang": {"de", "en"}}, settings.Settings{})
	if err == nil || !strings.Contains(err.Error(), "--lang") {
		t.Errorf("error = %v, want one naming --lang", err)
	}
}

// TestParseLongName keeps a long option name from filling a log line.
func TestParseLongName(t *testing.T) {
	t.Parallel()
	_, err := Parse(url.Values{strings.Repeat("a", 5000): {"1"}}, settings.Settings{})
	if err == nil || len(err.Error()) > 200 {
		t.Errorf("error = %v, want a short one", err)
	}
}

func TestTokenConstantTime(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		q    url.Values
		want string
		ok   bool
	}{
		{"right", url.Values{"token": {token}}, token, true},
		{"wrong", url.Values{"token": {token[:31] + "x"}}, token, false},
		{"shorter", url.Values{"token": {token[:31]}}, token, false},
		{"longer", url.Values{"token": {token + "x"}}, token, false},
		{"missing", url.Values{}, token, false},
		{"empty", url.Values{"token": {""}}, token, false},
		{"twice", url.Values{"token": {token, token}}, token, false},
		{"nothing wanted, nothing sent", url.Values{"token": {""}}, "", false},
		{"nothing wanted", url.Values{}, "", false},
	} {
		if got := TokenOK(tt.q, tt.want); got != tt.ok {
			t.Errorf("%s: TokenOK() = %t, want %t", tt.name, got, tt.ok)
		}
	}
}
