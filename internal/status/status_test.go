// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package status

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const version = "156.0.8078.114"

// get asks h for path, and returns the status and body.
func get(t *testing.T, h http.Handler, method, path string) (code int, body string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, path, http.NoBody))
	b, err := io.ReadAll(rec.Result().Body)
	if err != nil {
		t.Fatal(err)
	}
	return rec.Code, string(b)
}

// TestHandler: /healthz reports the version, how the last start went and
// how many failed in a row: 200 until FailuresBeforeUnhealthy have
// failed in a row, 503 from then on, and 200 again once one starts;
// anything else is an empty 404.
func TestHandler(t *testing.T) {
	t.Parallel()
	s := New(version)
	want := func(what string, code int, r Report) {
		t.Helper()
		gotCode, body := get(t, s.Handler(), http.MethodGet, "/healthz")
		var got Report
		if err := json.Unmarshal([]byte(body), &got); err != nil || gotCode != code || got != r {
			t.Errorf("%s: GET /healthz = %d %q, want %d %+v", what, gotCode, body, code, r)
		}
		if strings.Contains(body, "DevTools") {
			t.Errorf("%s: the status carries the error: %q", what, body)
		}
	}
	want("at boot", http.StatusOK, Report{Chromium: version, LastStart: "ok"})
	fail := func() { s.Started(errors.New("Chromium ended before it opened its DevTools port")) }
	fail()
	want("after 1 failure", http.StatusOK, Report{Chromium: version, LastStart: "failed", FailedInARow: 1})
	fail()
	want("after 2 failures", http.StatusOK, Report{Chromium: version, LastStart: "failed", FailedInARow: 2})
	fail()
	want("after 3 failures", http.StatusServiceUnavailable, Report{Chromium: version, LastStart: "failed", FailedInARow: 3})
	s.Started(nil)
	want("after a start, once 3 failed", http.StatusOK, Report{Chromium: version, LastStart: "ok"})
	fail()
	fail()
	want("2 failures after the reset", http.StatusOK, Report{Chromium: version, LastStart: "failed", FailedInARow: 2})
	if code, _ := get(t, s.Handler(), http.MethodHead, "/healthz"); code != http.StatusOK {
		t.Errorf("HEAD /healthz = %d, want 200", code)
	}
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/"},
		{http.MethodGet, "/json/version"},
		{http.MethodGet, "/healthz/"},
		{http.MethodPost, "/healthz"},
	} {
		if code, body := get(t, s.Handler(), c.method, c.path); code != http.StatusNotFound || body != "" {
			t.Errorf("%s %s = %d %q, want an empty 404", c.method, c.path, code, body)
		}
	}
}

// procWith writes a /proc whose net/tcp6 and net/tcp hold the lines
// given after their headers; "-" leaves the file out.
func procWith(t *testing.T, tcp6, tcp string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "net"), 0o700); err != nil {
		t.Fatal(err)
	}
	const head = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	for name, lines := range map[string]string{"tcp6": tcp6, "tcp": tcp} {
		if lines == "-" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, "net", name), []byte(head+lines), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const (
	// anyV6 is a socket listening on [::]:3000, anyV4 on 0.0.0.0:3000,
	// loopV4 on 127.0.0.1:3000, and other on [::]:3001.
	anyV6  = "   0: 00000000000000000000000000000000:0BB8 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000 65532        0 1 1 0000000000000000 100 0 0 10 0\n"
	anyV4  = "   0: 00000000:0BB8 00000000:0000 0A 00000000:00000000 00:00000000 00000000 65532        0 2 1 0000000000000000 100 0 0 10 0\n"
	loopV4 = "   0: 0100007F:0BB8 00000000:0000 0A 00000000:00000000 00:00000000 00000000 65532        0 3 1 0000000000000000 100 0 0 10 0\n"
	other  = "   0: 00000000000000000000000000000000:0BB9 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000 65532        0 4 1 0000000000000000 100 0 0 10 0\n"
)

// probe is what Check is given in a test: a status endpoint serving s,
// or none, the image's version, and a /proc.
func probe(t *testing.T, s *Status, imageVersion, proc string) Probe {
	t.Helper()
	url := "http://127.0.0.1:1/healthz" // nothing listens on port 1
	if s != nil {
		srv := httptest.NewServer(s.Handler())
		t.Cleanup(srv.Close)
		url = srv.URL + "/healthz"
	}
	return Probe{
		StatusURL: url,
		Version: func(context.Context) (string, error) {
			if imageVersion == "" {
				return "", errors.New("chromium --version printed nothing")
			}
			return imageVersion, nil
		},
		Proc: proc,
		Port: 3000,
	}
}

// TestCheck holds each health failure to its one line, and a healthy
// launcher to none.
func TestCheck(t *testing.T) {
	t.Parallel()
	failedTimes := func(n int) *Status {
		st := New(version)
		for range n {
			st.Started(errors.New("start timed out"))
		}
		return st
	}
	reset := failedTimes(FailuresBeforeUnhealthy)
	reset.Started(nil)
	reset.Started(errors.New("start timed out"))
	const prefix = "divbast-chromium: unhealthy: "
	for _, c := range []struct {
		name    string
		status  *Status
		version string
		proc    string
		want    string // "" for healthy; else what the line starts with
	}{
		{"healthy on both families", New(version), version, procWith(t, anyV6, ""), ""},
		{"healthy on IPv4 alone", New(version), version, procWith(t, "-", anyV4), ""},
		{"no status endpoint", nil, version, procWith(t, anyV6, ""), prefix + "the launcher's status endpoint did not answer: "},
		{"2 starts failed", failedTimes(FailuresBeforeUnhealthy - 1), version, procWith(t, anyV6, ""), ""},
		{"3 starts failed", failedTimes(FailuresBeforeUnhealthy), version, procWith(t, anyV6, ""), prefix + "the last 3 Chromium starts failed: the container's log says why"},
		{"a start after 3 failed resets", reset, version, procWith(t, anyV6, ""), ""},
		{"version unread", New(version), "", procWith(t, anyV6, ""), prefix + "Chromium's version could not be read: chromium --version printed nothing"},
		{"version differs", New(version), "157.0.1.2", procWith(t, anyV6, ""), prefix + "the launcher runs Chromium 156.0.8078.114, but the image holds Chromium 157.0.1.2: restart the container"},
		{"nothing on 3000", New(version), version, procWith(t, other, ""), prefix + "nothing listens on port 3000"},
		{"3000 on loopback alone", New(version), version, procWith(t, "", loopV4), prefix + "port 3000 is listened on only at 127.0.0.1, not on every address"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := Check(t.Context(), probe(t, c.status, c.version, c.proc))
			switch {
			case c.want == "" && err != nil:
				t.Errorf("Check = %q, want healthy", err)
			case c.want != "" && err == nil:
				t.Errorf("Check passed, want %q", c.want)
			case c.want != "" && (!strings.HasPrefix(err.Error(), c.want) || strings.Contains(err.Error(), "\n")):
				t.Errorf("Check = %q, want one line starting %q", err, c.want)
			}
		})
	}
}
