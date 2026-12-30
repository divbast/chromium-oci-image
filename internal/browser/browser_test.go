// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/divbast/chromium-oci-image/internal/options"
	"github.com/divbast/chromium-oci-image/internal/pool"
	"github.com/divbast/chromium-oci-image/internal/settings"
	"github.com/divbast/ci/supervise"
)

// waitFor bounds, in real time, every wait in these tests, so a test that
// goes wrong fails instead of hanging. Nothing waits for it to pass.
const waitFor = 10 * time.Second

// proxyAddr is the egress filter's address the tests hand Start.
const proxyAddr = "127.0.0.1:4567"

// fakeBin is fakechromium, which TestMain builds.
var fakeBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fakechromium-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fakeBin = filepath.Join(dir, "chromium")
	// Built before the first Start, so before the reaper runs: it would
	// collect go build's status before os/exec could
	build := exec.CommandContext(context.Background(), "go", "build", "-o", fakeBin, "./testdata/fakechromium") //nolint:gosec // G204: go, building the package's own fake into a folder of its own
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

// fake makes a folder of the test's own holding fakechromium, as the
// launcher's Chromium, set to act as mode says, and returns the folder.
func fake(t *testing.T, mode string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"chromium", "Xvfb"} {
		if err := os.Link(fakeBin, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "mode"), []byte(mode), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// testSettings are the settings the tests start with.
func testSettings() settings.Settings {
	return settings.Settings{
		Token:        "a-token-of-the-tests-0123456789-abcdef",
		MaxBrowsers:  1,
		StartTimeout: waitFor,
		QueueTimeout: waitFor,
	}
}

// launch starts the fake in dir with the stop grace given, and stops it
// when the test ends.
func launch(t *testing.T, ctx context.Context, dir string, grace time.Duration,
	o options.Options, s settings.Settings,
) (*Browser, error) {
	t.Helper()
	b, err := newLauncher(t, dir, grace).start(ctx, o, s, proxyAddr)
	if b != nil {
		t.Cleanup(b.Stop)
	}
	return b, err
}

// xkbexecPath is the preload library the tests' launchers name. Nothing
// loads it: the fake Xvfb records it.
const xkbexecPath = "/usr/lib/divbast-chromium/xkbcomp-exec.so"

// newLauncher is a launcher for the fakes in dir, with the stop grace
// given, its profiles in dir/tmp and its displays' files in dir/x.
func newLauncher(t *testing.T, dir string, grace time.Duration) *launcher {
	t.Helper()
	l := &launcher{
		bin:      filepath.Join(dir, "chromium"),
		xvfb:     filepath.Join(dir, "Xvfb"),
		xkbexec:  xkbexecPath,
		grace:    grace,
		tmp:      filepath.Join(dir, "tmp"),
		displays: newDisplays(filepath.Join(dir, "x")),
	}
	for _, d := range []string{l.tmp, l.displays.dir} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

// record is what the fake recorded of itself.
type record struct {
	Pid  int      `json:"pid"`
	Argv []string `json:"argv"`
	Env  []string `json:"env"`
}

// recorded waits for the fake in dir to record itself, and reads it.
func recorded(t *testing.T, dir string) record {
	t.Helper()
	return recordedAs(t, dir, "record.json")
}

// recordedAs waits for the fake in dir to record itself in name, and
// reads it.
func recordedAs(t *testing.T, dir, name string) record {
	t.Helper()
	path := filepath.Join(dir, name)
	deadline := time.Now().Add(waitFor)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(path) //nolint:gosec // G304: a file in the test's own temporary folder
		if err == nil {
			var r record
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatal(err)
			}
			return r
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the fake recorded nothing")
	return record{}
}

// profileOf is the --user-data-dir in argv.
func profileOf(t *testing.T, argv []string) string {
	t.Helper()
	for _, a := range argv {
		if d, ok := strings.CutPrefix(a, "--user-data-dir="); ok {
			return d
		}
	}
	t.Fatalf("no --user-data-dir in %q", argv)
	return ""
}

// waitGone waits until pid names no process, not even a zombie: it has
// ended and been collected.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(waitFor)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("process %d is still there", pid)
}

// noProfile checks the profile folder is gone, and nothing else is left
// in the temporary folder it was made in.
func noProfile(t *testing.T, profile string) {
	t.Helper()
	if _, err := os.Stat(profile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the profile %s is still there: %v", profile, err)
	}
	if left, err := os.ReadDir(filepath.Dir(profile)); err != nil || len(left) != 0 {
		t.Errorf("left in the temporary folder: %v %v", left, err)
	}
}

// waitDone waits for b to end.
func waitDone(t *testing.T, b *Browser) {
	t.Helper()
	select {
	case <-b.Done():
	case <-time.After(waitFor):
		t.Fatal("the browser did not end")
	}
}

func TestArgvHeadless(t *testing.T) {
	t.Parallel()
	dir := fake(t, "port")
	o := options.Options{WindowW: 1280, WindowH: 720, UserAgent: "Mozilla/5.0 (X11) Test", Lang: "de-DE"}
	s := testSettings()
	s.HideWebdriver = true
	b, err := launch(t, t.Context(), dir, StopGrace, o, s)
	if err != nil {
		t.Fatal(err)
	}
	r := recorded(t, dir)
	p := profileOf(t, r.Argv)
	want := []string{
		filepath.Join(dir, "chromium"),
		"--headless",
		"--disable-gpu",
		"--disable-dev-shm-usage",
		"--disk-cache-size=33554432",
		"--disable-crash-reporter",
		"--no-first-run",
		"--disable-quic",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-component-extensions-with-background-pages",
		"--disable-default-apps",
		"--disable-domain-reliability",
		"--disable-sync",
		"--disable-client-side-phishing-detection",
		"--disable-field-trial-config",
		"--disable-breakpad",
		"--no-pings",
		"--no-default-browser-check",
		"--no-service-autorun",
		"--metrics-recording-only",
		"--disable-search-engine-choice-screen",
		"--disable-features=Translate,MediaRouter,DialMediaRouteProvider,OptimizationHints,NetworkTimeServiceQuerying,AimEnabled,PreconnectToSearch",
		"--gaia-url=https://gaia.invalid",
		"--component-updater=url-source=https://components.invalid",
		"--remote-debugging-address=127.0.0.1",
		"--remote-debugging-port=0",
		"--user-data-dir=" + p,
		"--proxy-server=http://" + proxyAddr,
		"--proxy-bypass-list=<-loopback>",
		"--disable-blink-features=AutomationControlled",
		"--window-size=1280,720",
		"--user-agent=Mozilla/5.0 (X11) Test",
		"--lang=de-DE",
		"about:blank",
	}
	if !slices.Equal(r.Argv, want) {
		t.Errorf("argv\n got %q\nwant %q", r.Argv, want)
	}
	wantEnv := []string{
		"HOME=" + filepath.Join(p, "home"),
		"XDG_CONFIG_HOME=" + filepath.Join(p, "home", ".config"),
		"XDG_CACHE_HOME=" + filepath.Join(p, "home", ".cache"),
	}
	if !slices.Equal(r.Env, wantEnv) {
		t.Errorf("env\n got %q\nwant %q", r.Env, wantEnv)
	}
	if filepath.Dir(p) != filepath.Join(dir, "tmp") {
		t.Errorf("the profile %s is not in the launcher's temporary folder", p)
	}
	if fi, err := os.Stat(filepath.Join(p, "home")); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Errorf("HOME is not a folder only its owner can enter: %v %v", fi, err)
	}
	const url = "ws://127.0.0.1:40123/devtools/browser/0b5e3f4a-7c1d-4e2f-9a6b-8c7d6e5f4a3b"
	if b.DevToolsURL != url {
		t.Errorf("DevToolsURL %q, want %q", b.DevToolsURL, url)
	}
}

// TestArgvWithoutOptions: a connection that chooses nothing gets no
// window size, user agent or language flag; and with the settings as they
// are by default, navigator.webdriver is not hidden.
func TestArgvWithoutOptions(t *testing.T) {
	t.Parallel()
	dir := fake(t, "port")
	if _, err := launch(t, t.Context(), dir, StopGrace, options.Options{}, testSettings()); err != nil {
		t.Fatal(err)
	}
	for _, a := range recorded(t, dir).Argv {
		for _, f := range []string{"--window-size", "--user-agent", "--lang", "--disable-blink-features"} {
			if strings.HasPrefix(a, f) {
				t.Errorf("argv has %q", a)
			}
		}
	}
}

func TestNeverForbiddenFlags(t *testing.T) {
	t.Parallel()
	forbidden := []string{"--no-sandbox", "--disable-namespace-sandbox", "--disable-setuid-sandbox", "--disable-web-security"}
	for i, o := range []options.Options{
		{},
		{WindowW: 1, WindowH: 1, UserAgent: "--no-sandbox", Lang: "en"},
		{UserAgent: "x --disable-web-security", Lang: "zh-Hant-TW"},
	} {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			dir := fake(t, "port")
			if _, err := launch(t, t.Context(), dir, StopGrace, o, testSettings()); err != nil {
				t.Fatal(err)
			}
			for _, a := range recorded(t, dir).Argv {
				for _, f := range forbidden {
					if a == f || strings.HasPrefix(a, f+"=") {
						t.Errorf("argv has %q", a)
					}
				}
			}
		})
	}
}

// TestTokenNeverInArgvOrEnv: the token reaches neither Chromium's argv nor
// its environment, even when it is in the launcher's own.
// Not parallel: t.Setenv sets this process's environment.
func TestTokenNeverInArgvOrEnv(t *testing.T) {
	s := testSettings()
	t.Setenv("CHROMIUM_TOKEN", s.Token)
	dir := fake(t, "port")
	o := options.Options{UserAgent: "UA", Lang: "en"}
	if _, err := launch(t, t.Context(), dir, StopGrace, o, s); err != nil {
		t.Fatal(err)
	}
	r := recorded(t, dir)
	for _, a := range slices.Concat(r.Argv, r.Env) {
		if strings.Contains(a, s.Token) || strings.Contains(a, "CHROMIUM_TOKEN") {
			t.Errorf("Chromium was given %q", a)
		}
	}
}

func TestStartTimeout(t *testing.T) {
	t.Parallel()
	dir := fake(t, "noport")
	s := testSettings()
	s.StartTimeout = 300 * time.Millisecond
	began := time.Now()
	b, err := launch(t, t.Context(), dir, StopGrace, options.Options{}, s)
	if err == nil || b != nil {
		t.Fatalf("got %v, %v; want an error", b, err)
	}
	if !strings.Contains(err.Error(), "DevTools port") {
		t.Errorf("error %q does not say what Chromium did not do", err)
	}
	if took := time.Since(began); took > waitFor/2 {
		t.Errorf("the start took %s", took)
	}
	r := recorded(t, dir)
	waitGone(t, r.Pid)
	noProfile(t, profileOf(t, r.Argv))
}

// TestStartEndsEarly: a Chromium that ends before it opens its port fails
// the start at once, not at the timeout.
func TestStartEndsEarly(t *testing.T) {
	t.Parallel()
	dir := fake(t, "exit")
	b, err := launch(t, t.Context(), dir, StopGrace, options.Options{}, testSettings())
	if err == nil || b != nil {
		t.Fatalf("got %v, %v; want an error", b, err)
	}
	r := recorded(t, dir)
	waitGone(t, r.Pid)
	noProfile(t, profileOf(t, r.Argv))
}

func TestStopRemovesProfile(t *testing.T) {
	t.Parallel()
	dir := fake(t, "port")
	b, err := launch(t, t.Context(), dir, StopGrace, options.Options{}, testSettings())
	if err != nil {
		t.Fatal(err)
	}
	r := recorded(t, dir)
	p := profileOf(t, r.Argv)
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("no profile while Chromium runs: %v", err)
	}
	b.Stop()
	waitDone(t, b)
	waitGone(t, r.Pid)
	noProfile(t, p)
	b.Stop() // a second Stop does nothing
}

// TestStopKillsAfterGrace: a Chromium that does not end on SIGTERM is
// killed once the grace has passed.
func TestStopKillsAfterGrace(t *testing.T) {
	t.Parallel()
	dir := fake(t, "ignoreterm")
	const grace = 300 * time.Millisecond
	b, err := launch(t, t.Context(), dir, grace, options.Options{}, testSettings())
	if err != nil {
		t.Fatal(err)
	}
	r := recorded(t, dir)
	began := time.Now()
	b.Stop()
	if took := time.Since(began); took < grace || took > waitFor/2 {
		t.Errorf("Stop took %s, want a little over %s", took, grace)
	}
	waitGone(t, r.Pid)
	noProfile(t, profileOf(t, r.Argv))
}

func TestStopGraceIsThreeSeconds(t *testing.T) {
	t.Parallel()
	if StopGrace != 3*time.Second {
		t.Errorf("StopGrace is %s", StopGrace)
	}
}

// TestBrowserCrashFreesSlot: a Chromium that crashes ends its Done, and
// once the connection stops it and gives its slot back, as the server
// does, nothing is left: no process it started, no zombie, no profile,
// and the slot serves the next connection.
func TestBrowserCrashFreesSlot(t *testing.T) {
	t.Parallel()
	s := testSettings()
	p := pool.NewPool(s)
	release, err := p.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	dir := fake(t, "crash")
	b, err := launch(t, t.Context(), dir, StopGrace, options.Options{}, s)
	if err != nil {
		t.Fatal(err)
	}
	r := recorded(t, dir)
	child := childPID(t, dir)
	if err = os.WriteFile(filepath.Join(dir, "crash"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitDone(t, b)
	b.Stop()
	release()
	waitGone(t, r.Pid)
	waitGone(t, child)
	noProfile(t, profileOf(t, r.Argv))
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	next, err := p.Acquire(ctx)
	if err != nil {
		t.Fatalf("the slot was not freed: %v", err)
	}
	next()
}

// childPID waits for the PID of the child the crash fake starts.
func childPID(t *testing.T, dir string) int {
	t.Helper()
	deadline := time.Now().Add(waitFor)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(filepath.Join(dir, "child")); err == nil { //nolint:gosec // G304: a file in the test's own temporary folder
			pid, err := strconv.Atoi(string(b))
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the fake wrote no child PID")
	return 0
}

// TestClientGoneDuringStart: a client that leaves while its Chromium is
// starting ends the start at once: Chromium killed and collected, and its
// profile removed.
func TestClientGoneDuringStart(t *testing.T) {
	t.Parallel()
	dir := fake(t, "noport")
	ctx, cancel := context.WithCancel(t.Context())
	type result struct {
		b   *Browser
		err error
	}
	got := make(chan result, 1)
	go func() {
		b, err := launch(t, ctx, dir, StopGrace, options.Options{}, testSettings())
		got <- result{b, err}
	}()
	r := recorded(t, dir)
	cancel()
	select {
	case res := <-got:
		if res.b != nil || !errors.Is(res.err, context.Canceled) {
			t.Fatalf("got %v, %v; want context.Canceled", res.b, res.err)
		}
	case <-time.After(waitFor):
		t.Fatal("the start did not end when the client left")
	}
	waitGone(t, r.Pid)
	noProfile(t, profileOf(t, r.Argv))
}

// TestStartFailsCleanly: a Chromium that cannot be started at all leaves
// no profile behind.
func TestStartFailsCleanly(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	l := launcher{bin: filepath.Join(t.TempDir(), "missing"), grace: StopGrace, tmp: tmp}
	if b, err := l.start(t.Context(), options.Options{}, testSettings(), proxyAddr); err == nil || b != nil {
		t.Fatalf("got %v, %v; want an error", b, err)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v %v", left, err)
	}
}
