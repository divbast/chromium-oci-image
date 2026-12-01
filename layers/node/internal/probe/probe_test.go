// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package probe

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// reply is one path's answer from the app: a status, a body, and, for a
// redirect, where it leads.
type reply struct {
	status         int
	body, location string
}

// answers are the app's replies to GET / and GET /healthz.
type answers struct {
	page, healthz reply
}

// healthy is what the demo answers.
var healthy = answers{
	page:    reply{status: http.StatusOK, body: Page},
	healthz: reply{status: http.StatusOK, body: "ok"},
}

// app is a server that answers GET / and GET /healthz as a says, and 404
// to every other path and method, so a probe that asks for the wrong one
// fails. It returns its origin.
func app(t *testing.T, a *answers) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rep reply
		switch {
		case r.Method != http.MethodGet:
			http.NotFound(w, r)
			return
		case r.URL.Path == "/":
			rep = a.page
		case r.URL.Path == "/healthz":
			rep = a.healthz
		default:
			http.NotFound(w, r)
			return
		}
		if rep.location != "" {
			w.Header().Set("Location", rep.location)
		}
		w.WriteHeader(rep.status)
		_, _ = w.Write([]byte(rep.body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// closed is an origin nothing listens on.
func closed(t *testing.T) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return "http://" + addr
}

// silent is an origin that accepts and never answers.
func silent(t *testing.T) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	return "http://" + l.Addr().String()
}

// TestHealthHalves: health is two halves, neither of which implies the
// other: /healthz answers 200, and / answers 200 with exactly the page.
// Each half that fails is one line, "healthz:" or "page:", that says what
// came back, in that order; a redirect is reported as the status it is,
// never followed.
func TestHealthHalves(t *testing.T) {
	t.Parallel()
	const within = 300 * time.Millisecond
	const pageWant = `, want 200 "Hello from oci-image-template"`
	with := func(edit func(*answers)) string {
		a := healthy
		edit(&a)
		return app(t, &a)
	}
	for _, tt := range []struct {
		name, origin string
		wantCode     int
		want         []string
	}{
		{"healthy", app(t, &healthy), 0, nil},
		{
			"page-wrong", with(func(a *answers) { a.page.body = "Hello from somewhere else" }), 1,
			[]string{`page: GET / answered 200 "Hello from somewhere else"` + pageWant},
		},
		{
			"page-with-more", with(func(a *answers) { a.page.body = Page + "\n" }), 1,
			[]string{`page: GET / answered 200 "Hello from oci-image-template\n"` + pageWant},
		},
		{
			"page-error", with(func(a *answers) { a.page.status = http.StatusInternalServerError }), 1,
			[]string{`page: GET / answered 500 "Hello from oci-image-template"` + pageWant},
		},
		{
			// A long answer, an HTML page say, is cut short in the line
			"page-long", with(func(a *answers) { a.page.body = strings.Repeat("x", 1000) }), 1,
			[]string{`page: GET / answered 200 "` + strings.Repeat("x", 128) + `"…` + pageWant},
		},
		{
			// Followed, the redirect would pass the page on whatever
			// answers where it leads
			"page-redirects", with(func(a *answers) { a.page = reply{status: http.StatusFound, location: "/healthz"} }), 1,
			[]string{`page: GET / answered 302 ""` + pageWant},
		},
		{
			"healthz-503", with(func(a *answers) { a.healthz.status = http.StatusServiceUnavailable }), 1,
			[]string{"healthz: GET /healthz answered 503, want 200"},
		},
		{
			"healthz-redirects", with(func(a *answers) { a.healthz = reply{status: http.StatusFound, location: "/"} }), 1,
			[]string{"healthz: GET /healthz answered 302, want 200"},
		},
		{
			"both-wrong", with(func(a *answers) { a.healthz.status, a.page.body = http.StatusNotFound, "" }), 1,
			[]string{"healthz: GET /healthz answered 404, want 200", `page: GET / answered 200 ""` + pageWant},
		},
		{"refused", closed(t), 1, []string{"healthz: ", "page: "}},
		{"silent", silent(t), 1, []string{"healthz: ", "page: "}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var stderr bytes.Buffer
			at := time.Now()
			code := Probe(t.Context(), Options{Origin: tt.origin, Within: within}, &stderr)
			took := time.Since(at)
			if code != tt.wantCode {
				t.Errorf("Probe() = %d, want %d; stderr %q", code, tt.wantCode, stderr.String())
			}
			if tt.wantCode == 0 {
				if stderr.Len() != 0 {
					t.Errorf("Probe() printed %q, want nothing when healthy", stderr.String())
				}
				return
			}
			lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
			if len(lines) != len(tt.want) {
				t.Fatalf("Probe() printed %q, want one line for each half that failed: %q", lines, tt.want)
			}
			for i, want := range tt.want {
				if !strings.HasPrefix(lines[i], want) {
					t.Errorf("line %d = %q, want it to start %q", i+1, lines[i], want)
				}
			}
			if took > 2*within+time.Second {
				t.Errorf("Probe() took %v, past its budget of %v for each half", took, within)
			}
		})
	}
}
