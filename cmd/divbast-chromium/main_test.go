// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/divbast/chromium-oci-image/internal/options"
	"github.com/divbast/chromium-oci-image/internal/pool"
	"github.com/divbast/chromium-oci-image/internal/relay"
	"github.com/divbast/chromium-oci-image/internal/settings"
	"github.com/divbast/chromium-oci-image/internal/status"
	"github.com/divbast/chromium-oci-image/internal/supervise"
)

// waitFor bounds every wait here, so a test that goes wrong fails rather
// than hangs.
const waitFor = 15 * time.Second

// token is the launcher's token in these tests.
const token = "a-token-of-the-tests-0123456789-abcdef"

// version is what the fake Chromium prints for --version.
const version = "156.0.8078.114"

// fakeBin is the browser package's fakechromium, which TestMain builds.
var fakeBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fakechromium-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fakeBin = filepath.Join(dir, "chromium")
	// Built before the reaper runs, which would collect go build's status
	build := exec.CommandContext(context.Background(), "go", "build", "-o", fakeBin, "../../internal/browser/testdata/fakechromium") //nolint:gosec // G204: go, building the repository's own fake into a folder of its own
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "building fakechromium:", err)
		os.Exit(1)
	}
	supervise.BecomeSubreaper()
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// fakeChromium makes a folder holding the fake, acting as mode says and
// printing version for --version, and returns the fake's path.
func fakeChromium(t *testing.T, mode string) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "chromium")
	if err := os.Link(fakeBin, bin); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"mode": mode, "version": "Chromium " + version + " \n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

// lockedBuffer is a buffer the launcher and a test can use at once.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// echoDevTools is a stand-in for a Chromium's DevTools websocket: it
// sends back every message.
func echoDevTools(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for {
			typ, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), typ, data); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/devtools/browser/fake"
}

// browsers is a fake start: it hands out a DevTools URL, or fails, and
// counts the browsers started and stopped.
type browsers struct {
	devTools string
	fail     error
	started  atomic.Int32
	stopped  atomic.Int32
}

func (b *browsers) start(_ context.Context, _ options.Options, _ settings.Settings, proxyAddr string) (devTools string, stop func(), err error) {
	if proxyAddr == "" {
		return "", nil, errors.New("no egress filter")
	}
	if b.fail != nil {
		return "", nil, b.fail
	}
	b.started.Add(1)
	var once sync.Once
	return b.devTools, func() { once.Do(func() { b.stopped.Add(1) }) }, nil
}

// testSettings are the launcher's settings here: one browser at most,
// and a connection past it refused at once.
func testSettings() settings.Settings {
	return settings.Settings{Token: token, MaxBrowsers: 1, StartTimeout: waitFor, QueueTimeout: waitFor, DropExcess: true}
}

// dial opens a websocket to the launcher at base with the query q, and
// returns the connection, or the HTTP answer that refused it.
func dial(t *testing.T, base, q string) (c *websocket.Conn, code int, body, retryAfter string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), waitFor)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/?"+q, nil)
	if err == nil {
		t.Cleanup(func() { _ = c.CloseNow() })
		return c, http.StatusSwitchingProtocols, "", ""
	}
	if resp == nil {
		t.Fatalf("no answer: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var b bytes.Buffer
	_, _ = b.ReadFrom(resp.Body)
	return nil, resp.StatusCode, b.String(), resp.Header.Get("Retry-After")
}

// echoes checks c is relayed to the DevTools stand-in and back.
func echoes(t *testing.T, c *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), waitFor)
	defer cancel()
	const m = `{"id":1,"method":"Browser.getVersion"}`
	if err := c.Write(ctx, websocket.MessageText, []byte(m)); err != nil {
		t.Fatal(err)
	}
	if _, got, err := c.Read(ctx); err != nil || string(got) != m {
		t.Fatalf("read %q, %v, want %q back", got, err, m)
	}
}

// TestHandshakeStatusCodes holds each outcome of the handshake to its
// answer, in the order token, options, slot, browser: a refusal never
// starts a browser, and never echoes the token or an option's value.
func TestHandshakeStatusCodes(t *testing.T) {
	t.Parallel()
	const secretValue = "s3cr3t-value"
	for _, c := range []struct {
		name     string
		query    string
		busy     bool  // a browser already holds the one slot
		fail     error // the browser's start fails
		want     int
		body     string
		logged   string
		starts   int32
		retry    string
		notFound string // a plain GET to this path instead
		allow    bool   // ALLOW_IANA_RESTRICTED_ADDRESSES
	}{
		{name: "plain GET", notFound: "/", want: http.StatusNotFound, body: "This port takes Chrome DevTools Protocol connections over a websocket only.\n"},
		{name: "discovery", notFound: "/json/version", want: http.StatusNotFound, body: "This port takes Chrome DevTools Protocol connections over a websocket only.\n"},
		{name: "no token", query: "--lang=de-DE", want: http.StatusUnauthorized, body: "The token is missing or wrong.\n", logged: "its token is missing or wrong"},
		{name: "wrong token", query: "token=" + secretValue + "-0123456789-0123456789", want: http.StatusUnauthorized, body: "The token is missing or wrong.\n", logged: "its token is missing or wrong"},
		{name: "token before options", query: "token=wrong&--no-sandbox=" + secretValue, want: http.StatusUnauthorized, body: "The token is missing or wrong.\n", logged: "its token is missing or wrong"},
		{name: "option not allowed", query: "token=" + token + "&--no-sandbox=" + secretValue, want: http.StatusBadRequest, body: "an option \"--no-sandbox\" is not allowed\n", logged: "an option \"--no-sandbox\" is not allowed"},
		{name: "bad value", query: "token=" + token + "&--window-size=" + secretValue, want: http.StatusBadRequest, body: "the option \"--window-size\" is not valid: it must be width,height, each from 1 to 16384\n", logged: "the option \"--window-size\" is not valid"},
		{name: "options before the slot", query: "token=" + token + "&foo=" + secretValue, busy: true, want: http.StatusBadRequest, body: "an option \"foo\" is not allowed\n", logged: "an option \"foo\" is not allowed", starts: 1},
		{name: "busy", query: "token=" + token, busy: true, want: http.StatusServiceUnavailable, body: "Every browser slot is taken. Try again later.\n", logged: "every browser slot is taken", starts: 1, retry: "10"},
		{name: "start fails", query: "token=" + token, fail: errors.New("browser: Chromium ended before it opened its DevTools port"), want: http.StatusBadGateway, body: "The browser could not be started.\n", logged: "its browser could not be started: browser: Chromium ended before it opened its DevTools port"},
		{name: "private URL proxy", query: "token=" + token + "&--proxy-server=http://10.0.0.1:3128", busy: true, want: http.StatusBadRequest, body: "The proxy server in the connection URL is not on the public internet.\n", logged: "its proxy server is not on the public internet", starts: 1},
		{name: "loopback URL proxy", query: "token=" + token + "&--proxy-server=socks5://[::1]:1080", want: http.StatusBadRequest, body: "The proxy server in the connection URL is not on the public internet.\n", logged: "its proxy server is not on the public internet"},
		{name: "URL proxy under .invalid", query: "token=" + token + "&--proxy-server=http://proxy.invalid:3128", allow: true, want: http.StatusBadRequest, body: "The proxy server in the connection URL is not on the public internet.\n", logged: "its proxy server is not on the public internet"},
		{name: "private URL proxy allowed", query: "token=" + token + "&--proxy-server=http://10.0.0.1:3128", allow: true, want: http.StatusSwitchingProtocols, starts: 1},
		{name: "public URL proxy", query: "token=" + token + "&--proxy-server=http://93.184.215.14:3128", want: http.StatusSwitchingProtocols, starts: 1},
		{name: "relayed", query: "token=" + token + "&--lang=de-DE&timeout=603000", want: http.StatusSwitchingProtocols, starts: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := &browsers{devTools: echoDevTools(t), fail: c.fail}
			s := testSettings()
			s.AllowRestricted = c.allow
			var log lockedBuffer
			st := status.New(version)
			h := newHandler(s, st, pool.NewPool(s), b.start, &log)
			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)
			if c.busy {
				held, code, _, _ := dial(t, srv.URL, "token="+token)
				if code != http.StatusSwitchingProtocols {
					t.Fatalf("the first connection got %d", code)
				}
				echoes(t, held)
			}
			var code int
			var body, retry string
			if c.notFound != "" {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+c.notFound, http.NoBody)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := srv.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				var buf bytes.Buffer
				_, _ = buf.ReadFrom(resp.Body)
				_ = resp.Body.Close()
				code, body = resp.StatusCode, buf.String()
			} else {
				var conn *websocket.Conn
				conn, code, body, retry = dial(t, srv.URL, c.query)
				if conn != nil {
					echoes(t, conn)
				}
			}
			if code != c.want || body != c.body {
				t.Errorf("answered %d %q, want %d %q", code, body, c.want, c.body)
			}
			if retry != c.retry {
				t.Errorf("Retry-After %q, want %q", retry, c.retry)
			}
			if got := b.started.Load(); got != c.starts {
				t.Errorf("%d browsers started, want %d", got, c.starts)
			}
			logged := log.String()
			if c.logged != "" && !strings.Contains(logged, c.logged) {
				t.Errorf("logged %q, want a line with %q", logged, c.logged)
			}
			for _, secret := range []string{token, secretValue} {
				if strings.Contains(logged, secret) || strings.Contains(body, secret) {
					t.Errorf("the log %q or the body %q holds what the client sent", logged, body)
				}
			}
			wantStatus := status.Report{Chromium: version, LastStart: "ok"}
			if c.fail != nil {
				wantStatus.LastStart, wantStatus.FailedInARow = "failed", 1
			}
			if got := st.Report(); got != wantStatus {
				t.Errorf("status %+v, want %+v", got, wantStatus)
			}
		})
	}
}

// TestStopAfterClose: when the client goes, its browser is stopped and
// its slot freed for the next.
func TestStopAfterClose(t *testing.T) {
	t.Parallel()
	b := &browsers{devTools: echoDevTools(t)}
	s := testSettings()
	srv := httptest.NewServer(newHandler(s, status.New(version), pool.NewPool(s), b.start, &lockedBuffer{}))
	t.Cleanup(srv.Close)
	for i := range 3 {
		c, code, _, _ := dial(t, srv.URL, "token="+token)
		if code != http.StatusSwitchingProtocols {
			t.Fatalf("connection %d got %d", i, code)
		}
		echoes(t, c)
		_ = c.Close(websocket.StatusNormalClosure, "")
		deadline := time.Now().Add(waitFor)
		for b.stopped.Load() != int32(i+1) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if got := b.stopped.Load(); got != int32(i+1) {
			t.Fatalf("%d browsers stopped after %d connections closed", got, i+1)
		}
	}
}

// serveConfig is a launcher on loopback at ports the system picks, with
// the fake Chromium in mode and a fake start, telling up its addresses.
func serveConfig(t *testing.T, mode string, b *browsers, up chan<- [2]string) config {
	t.Helper()
	env := map[string]string{"CHROMIUM_TOKEN": token, "CHROME_START_TIMEOUT": "10"}
	return config{
		getenv:     func(k string) string { return env[k] },
		chromium:   fakeChromium(t, mode),
		appAddr:    "127.0.0.1:0",
		statusAddr: "127.0.0.1:0",
		start:      b.start,
		stopWithin: stopWithin,
		listening:  func(app, st string) { up <- [2]string{app, st} },
	}
}

// bootLine is the one line the launcher stops on when Chromium's
// sandbox cannot start.
const bootLine = "divbast-chromium: Chromium's sandbox cannot start: run the container with --security-opt seccomp=chromium-seccomp.json (print it with: divbast-chromium seccomp-profile)"

// TestBootFailsWithoutSandbox: a Chromium that finds no sandbox stops
// the launcher at boot, exit 1, with the one line naming the profile,
// then what Chromium logged last, and nothing ever listens.
func TestBootFailsWithoutSandbox(t *testing.T) {
	t.Parallel()
	up := make(chan [2]string, 1)
	cfg := serveConfig(t, "nosandbox", &browsers{}, up)
	var stdout, stderr lockedBuffer
	code := run(t.Context(), []string{"serve"}, &stdout, &stderr, &cfg)
	if code != 1 {
		t.Errorf("serve exited %d, want 1", code)
	}
	lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
	if len(lines) != 2 || lines[0] != bootLine || !strings.Contains(lines[1], "No usable sandbox!") {
		t.Errorf("the launcher said %q, want %q then Chromium's last line", lines, bootLine)
	}
	select {
	case <-up:
		t.Error("the launcher listened, with no sandbox")
	default:
	}
}

// TestSIGTERMStopsAll: SIGTERM closes every open connection, stops
// every browser, closes the listeners, and the launcher exits 0.
func TestSIGTERMStopsAll(t *testing.T) { //nolint:paralleltest // it sends SIGTERM to the test process, which another test's launcher would take
	b := &browsers{devTools: echoDevTools(t)}
	up := make(chan [2]string, 1)
	cfg := serveConfig(t, "sandbox", b, up)
	env := cfg.getenv
	cfg.getenv = func(k string) string {
		if k == "MAX_CONCURRENT_CHROME_PROCESSES" {
			return "2"
		}
		return env(k)
	}
	var stdout, stderr lockedBuffer
	done := make(chan int, 1)
	go func() { done <- run(t.Context(), []string{"serve"}, &stdout, &stderr, &cfg) }()
	var addrs [2]string
	select {
	case addrs = <-up:
	case code := <-done:
		t.Fatalf("serve exited %d before listening: %s", code, stderr.String())
	case <-time.After(waitFor):
		t.Fatal("serve never listened")
	}
	base := "http://" + addrs[0]
	conns := make([]*websocket.Conn, 0, 2)
	for range 2 {
		c, code, _, _ := dial(t, base, "token="+token)
		if code != http.StatusSwitchingProtocols {
			t.Fatalf("got %d", code)
		}
		echoes(t, c)
		conns = append(conns, c)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("serve exited %d, want 0: %s", code, stderr.String())
		}
	case <-time.After(stopWithin + 5*time.Second):
		t.Fatal("serve did not stop")
	}
	if got := b.stopped.Load(); got != 2 {
		t.Errorf("%d browsers stopped, want 2", got)
	}
	for i, c := range conns {
		ctx, cancel := context.WithTimeout(t.Context(), waitFor)
		if _, _, err := c.Read(ctx); err == nil {
			t.Errorf("connection %d is still open", i)
		}
		cancel()
	}
	for _, a := range addrs {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+a+"/", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
			t.Errorf("%s still answers", a)
		}
		cancel()
	}
}

// TestHealthLines: health is silent and exits 0 when the launcher is
// healthy, as it still is after status.FailuresBeforeUnhealthy-1 starts
// failed in a row, or once a start goes well after more; and prints one
// line and exits 1 when it is not, as after that many failed in a row.
func TestHealthLines(t *testing.T) {
	t.Parallel()
	serve := func(failed int, thenOK bool) string {
		st := status.New(version)
		for range failed {
			st.Started(errors.New("start timed out"))
		}
		if thenOK {
			st.Started(nil)
		}
		srv := httptest.NewServer(st.Handler())
		t.Cleanup(srv.Close)
		return srv.URL + "/healthz"
	}
	proc := t.TempDir()
	if err := os.Mkdir(filepath.Join(proc, "net"), 0o700); err != nil {
		t.Fatal(err)
	}
	const tcp6 = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		"   0: 00000000000000000000000000000000:0BB8 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000 65532        0 1 1 0000000000000000 100 0 0 10 0\n"
	if err := os.WriteFile(filepath.Join(proc, "net", "tcp6"), []byte(tcp6), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, url, want string
		code            int
	}{
		{"healthy", serve(0, false), "", 0},
		{"2 starts failed", serve(status.FailuresBeforeUnhealthy-1, false), "", 0},
		{
			"3 starts failed", serve(status.FailuresBeforeUnhealthy, false),
			"divbast-chromium: unhealthy: the last 3 Chromium starts failed: the container's log says why", 1,
		},
		{"a start after 3 failed", serve(status.FailuresBeforeUnhealthy, true), "", 0},
		{"no launcher", "http://127.0.0.1:1/healthz", "divbast-chromium: unhealthy: the launcher's status endpoint did not answer: ", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cfg := config{chromium: fakeChromium(t, "port"), statusURL: c.url, proc: proc, appPort: 3000}
			var stdout, stderr lockedBuffer
			code := run(t.Context(), []string{"health"}, &stdout, &stderr, &cfg)
			out := stdout.String() + stderr.String()
			if code != c.code {
				t.Errorf("health exited %d, want %d", code, c.code)
			}
			if c.want == "" && out != "" {
				t.Errorf("health printed %q, want nothing", out)
			}
			if c.want != "" && (!strings.HasPrefix(out, c.want) || strings.Count(out, "\n") != 1) {
				t.Errorf("health printed %q, want one line starting %q", out, c.want)
			}
		})
	}
}

// TestSeccompProfileMatchesRepoFile: seccomp-profile prints the profile
// the binary carries, which is the repository's, byte for byte.
func TestSeccompProfileMatchesRepoFile(t *testing.T) {
	t.Parallel()
	want, err := os.ReadFile("../../chromium-seccomp.json")
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr lockedBuffer
	if code := run(t.Context(), []string{"seccomp-profile"}, &stdout, &stderr, &config{}); code != 0 {
		t.Fatalf("seccomp-profile exited %d: %s", code, stderr.String())
	}
	if got := stdout.String(); got != string(want) {
		t.Errorf("seccomp-profile printed %d bytes that are not the repository's %d", len(got), len(want))
	}
}

// TestVersionCommand: version prints Chromium's dotted version alone.
func TestVersionCommand(t *testing.T) {
	t.Parallel()
	cfg := config{chromium: fakeChromium(t, "port")}
	var stdout, stderr lockedBuffer
	if code := run(t.Context(), []string{"version"}, &stdout, &stderr, &cfg); code != 0 || stdout.String() != version+"\n" || stderr.String() != "" {
		t.Errorf("version exited %d, printed %q and %q, want 0 and %q", code, stdout.String(), stderr.String(), version+"\n")
	}
}

// TestUsage: anything but one known command is a usage error, exit 2.
func TestUsage(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"start"}, {"version", "extra"}} {
		var stdout, stderr lockedBuffer
		if code := run(t.Context(), args, &stdout, &stderr, &config{}); code != 2 ||
			stderr.String() != "usage: divbast-chromium serve|health|version|seccomp-profile\n" {
			t.Errorf("%q: exited %d, printed %q", args, code, stderr.String())
		}
	}
}

// TestBootQuietOnSuccess: what the boot check's Chromium logs stays out
// of the log when its sandbox starts: the launcher says so in its one
// line, and serves.
func TestBootQuietOnSuccess(t *testing.T) {
	t.Parallel()
	up := make(chan [2]string, 1)
	cfg := serveConfig(t, "sandbox", &browsers{}, up)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var stdout, stderr lockedBuffer
	done := make(chan int, 1)
	go func() { done <- run(ctx, []string{"serve"}, &stdout, &stderr, &cfg) }()
	select {
	case <-up:
	case code := <-done:
		t.Fatalf("serve exited %d: %s", code, stderr.String())
	case <-time.After(waitFor):
		t.Fatal("serve never listened")
	}
	cancel()
	if code := <-done; code != 0 {
		t.Errorf("serve exited %d, want 0", code)
	}
	want := "divbast-chromium: Chromium " + version + " starts with its sandbox; serving the Chrome DevTools Protocol on 127.0.0.1:"
	lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
	if len(lines) != 1 || !strings.HasPrefix(lines[0], want) {
		t.Errorf("serve logged %q, want only %q…", lines, want)
	}
}

// TestTimeoutClosesConnection: once a connection's timeout= passes, its
// websocket is closed, normally, saying why, its browser is stopped, and
// the launcher logs one line.
func TestTimeoutClosesConnection(t *testing.T) {
	t.Parallel()
	b := &browsers{devTools: echoDevTools(t)}
	s := testSettings()
	var log lockedBuffer
	srv := httptest.NewServer(newHandler(s, status.New(version), pool.NewPool(s), b.start, &log))
	t.Cleanup(srv.Close)
	c, code, _, _ := dial(t, srv.URL, "token="+token+"&timeout=300")
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("got %d", code)
	}
	echoes(t, c)
	opened := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), waitFor)
	defer cancel()
	_, _, err := c.Read(ctx)
	if took := time.Since(opened); took < 250*time.Millisecond {
		t.Errorf("closed after %s, before the timeout", took)
	}
	var ce websocket.CloseError
	if !errors.As(err, &ce) || ce.Code != websocket.StatusNormalClosure || ce.Reason != "the connection's timeout of 300 ms passed" {
		t.Errorf("read ended with %v, want a normal close saying the timeout passed", err)
	}
	deadline := time.Now().Add(waitFor)
	for b.stopped.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := b.stopped.Load(); got != 1 {
		t.Errorf("%d browsers stopped, want 1", got)
	}
	want := "divbast-chromium: closed a connection from 127.0.0.1: its timeout of 300 ms passed\n"
	for time.Now().Before(deadline) && !strings.Contains(log.String(), want) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := log.String(); got != want {
		t.Errorf("logged %q, want %q", got, want)
	}
}

// TestContextProxyUnderInvalid: a browser context's proxy under .invalid
// is refused as one off the public internet, whatever is allowed, so the
// client is told, rather than every page through it failing quietly.
func TestContextProxyUnderInvalid(t *testing.T) {
	t.Parallel()
	s := testSettings()
	s.AllowRestricted = true
	h := newHandler(s, status.New(version), pool.NewPool(s), (&browsers{}).start, &lockedBuffer{})
	u, err := url.Parse("socks5://proxy.invalid:1080")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.listenFilter(t.Context(), u, nil); !errors.Is(err, relay.ErrProxyNotPublic) {
		t.Errorf("listenFilter = %v, want relay.ErrProxyNotPublic", err)
	}
}

// TestNoConnectionOnceStopping: once a stop has begun waiting for the
// connections, a new one is refused before it is counted, so the wait
// never races a connection that starts after it.
func TestNoConnectionOnceStopping(t *testing.T) {
	t.Parallel()
	b := &browsers{devTools: echoDevTools(t)}
	s := testSettings()
	h := newHandler(s, status.New(version), pool.NewPool(s), b.start, &lockedBuffer{})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	if !h.wait(t.Context()) {
		t.Fatal("wait with no connection did not return at once")
	}
	_, code, body, retry := dial(t, srv.URL, "token="+token)
	if code != http.StatusServiceUnavailable || body != "Every browser slot is taken. Try again later.\n" || retry != "10" {
		t.Errorf("answered %d %q, Retry-After %q, want 503, the busy text and 10", code, body, retry)
	}
	if got := b.started.Load(); got != 0 {
		t.Errorf("%d browsers started, want none", got)
	}
}

// TestTimeoutEndedOnlyWhenItClosed: the timeout ended the session only
// when it fired and its close was the first: not when it was stopped
// before firing, nor when the connection was closed already, by a crash
// or by the client, as the close's net.ErrClosed says.
func TestTimeoutEndedOnlyWhenItClosed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		after time.Duration
		err   error
		fires bool
		want  bool
	}{
		{"fired and closed", time.Millisecond, nil, true, true},
		{"fired and the close failed otherwise", time.Millisecond, errors.New("peer gone"), true, true},
		{"fired after another close", time.Millisecond, fmt.Errorf("failed to close WebSocket: %w", net.ErrClosed), true, false},
		{"stopped first", time.Hour, nil, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var closes atomic.Int32
			st := startTimeout(c.after, func() error {
				closes.Add(1)
				return c.err
			})
			if c.fires {
				deadline := time.Now().Add(waitFor)
				for closes.Load() == 0 && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
			}
			if got := st.ended(); got != c.want {
				t.Errorf("ended() = %v, want %v", got, c.want)
			}
			if got, want := closes.Load(), map[bool]int32{true: 1, false: 0}[c.fires]; got != want {
				t.Errorf("closed %d times, want %d", got, want)
			}
		})
	}
}
