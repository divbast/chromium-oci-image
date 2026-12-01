// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package egress

import (
	"errors"
	"net/http"
	"net/url"
	"testing"
)

// TestCheckProxy holds CheckProxy to the rule every connection to the
// proxy is held to: refused when the proxy is only at addresses not on
// the public internet, unless those are allowed; and to nothing more.
func TestCheckProxy(t *testing.T) {
	t.Parallel()
	answers := map[string][]string{
		"private.example": {"10.0.0.1", "fd00::1"},
		"mixed.example":   {"10.0.0.1", publicIP},
		"public.example":  {publicIP},
	}
	for _, c := range []struct {
		name     string
		upstream string // "" for none
		allow    bool
		refused  bool
	}{
		{"no proxy", "", false, false},
		{"private name", "http://private.example:3128", false, true},
		{"private address", "socks5://192.168.1.1:1080", false, true},
		{"loopback address", "http://[::1]:3128", false, true},
		{"mixed name", "https://mixed.example", false, false},
		{"public name", "http://public.example:3128", false, false},
		{"public address", "http://" + publicIP + ":3128", false, false},
		{"private name allowed", "http://private.example:3128", true, false},
		// The filter logs and fails each connection to it instead
		{"name that does not resolve", "http://nowhere.example:3128", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var upstream *url.URL
			if c.upstream != "" {
				var err error
				if upstream, err = url.Parse(c.upstream); err != nil {
					t.Fatal(err)
				}
			}
			f, err := New(c.allow, upstream, resolver(answers))
			if err != nil {
				t.Fatal(err)
			}
			err = f.CheckProxy(t.Context())
			if refused := errors.Is(err, ErrProxyRestricted); refused != c.refused || (err != nil && !refused) {
				t.Errorf("CheckProxy = %v, want refused %v", err, c.refused)
			}
		})
	}
}

// TestInvalidNamesRefusedQuietly: a name under .invalid, which RFC 6761
// says never resolves, is refused at once, with no lookup and no log
// line: the browser's own sign-in and component checks are pointed
// there, and retry on their own.
func TestInvalidNamesRefusedQuietly(t *testing.T) {
	t.Parallel()
	r := resolver(map[string][]string{"gaia.invalid": {publicIP}})
	d := &testDialer{}
	var l logLines
	addr := start(t, false, "", r, d, &l)
	_, _, status := connect(t, addr, "gaia.invalid:443")
	if status != http.StatusBadGateway {
		t.Errorf("CONNECT gaia.invalid answered %d, want 502", status)
	}
	if st, _ := plainGet(t, addr, "http://components.INVALID./service", ""); st != http.StatusBadGateway {
		t.Errorf("GET components.INVALID. answered %d, want 502", st)
	}
	if q := r.questions(); len(q) != 0 {
		t.Errorf("looked up %q, want nothing", q)
	}
	if got := d.addresses(); len(got) != 0 {
		t.Errorf("dialed %v, want nothing", got)
	}
	if got := l.all(); len(got) != 0 {
		t.Errorf("logged %q, want nothing", got)
	}
}
