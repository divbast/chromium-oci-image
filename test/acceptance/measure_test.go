// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"cmp"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/divbast/ci/harness"
)

// measureTmpfs is /tmp's size while measuring: the size the contract
// asks for.
const measureTmpfs = "2g"

// measureLog logs one measurement line, to the test log and stderr, so
// the CI log of each acceptance job carries it.
func measureLog(t *testing.T, format string, args ...any) {
	t.Helper()
	msg := fmt.Sprintf("MEASURE %s %s %s", os.Getenv("ENGINE"), runtime.GOARCH, fmt.Sprintf(format, args...))
	t.Log(msg)
	fmt.Fprintln(os.Stderr, msg)
}

// TestMeasure measures /tmp's high-water mark and the container's
// memory for 1 and 10 sessions on a heavy page, headless and headful;
// the stop time with 1 and 10 sessions open; and the image's size. It
// records, and never fails on a number: a throwaway probe, not a check.
// It is not parallel, so it runs alone.
//
//nolint:paralleltest // it runs alone, so other tests do not change what it measures
func TestMeasure(t *testing.T) {
	e, image := underTest(t)
	measureImage(t, e, image)
	styles := []string{"playwright", "pyppeteer"}
	if s := os.Getenv("MEASURE_STYLE"); s != "" {
		styles = []string{s}
	}
	for _, mode := range []string{"headless", "headful"} {
		for _, style := range styles {
			for _, n := range []int{1, 10} {
				measurePeak(t, style, mode, n)
			}
		}
		for _, n := range []int{1, 10} {
			measureStop(t, e, mode, n)
		}
	}
}

// query is the connection query for mode.
func modeQuery(mode string) string {
	if mode == "headful" {
		return "headful=true"
	}
	return "-"
}

// measurePeak runs n sessions at once, as style's client connects, each opening the heavy page and
// taking two full-page screenshots, while the probe samples /tmp and the
// memory cgroup.
func measurePeak(t *testing.T, style, mode string, n int) {
	t.Helper()
	l := launch(t, launchSpec{fixture: true, tmpfs: cmp.Or(os.Getenv("MEASURE_TMPFS"), measureTmpfs)})
	defer removeNow(t, l)
	// Warm the fixture's images, so their making is not timed
	if _, err := l.p.OutputApp(t.Context(), "session", testToken, "playwright", "-", "page", "goto:"+l.fixtureURL("/heavy")); err != nil {
		t.Fatal(err)
	}
	var watchOut harness.Result
	var watchErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchOut, watchErr = l.p.OutputApp(t.Context(), "watch", "stop-watch")
	}()
	harness.RunAppRecords(t, l.p, "waitfile", "stop-watch.watching", "60")
	start := time.Now()
	var wg sync.WaitGroup
	var mu sync.Mutex
	fails := 0
	for range n {
		wg.Go(func() {
			res, err := l.p.OutputApp(t.Context(), "session", testToken, style, modeQuery(mode),
				"page", "goto:"+l.fixtureURL("/heavy"), "shot", "shot")
			mu.Lock()
			defer mu.Unlock()
			if err != nil || res.Code != 0 {
				fails++
				t.Logf("session: %v %s", err, res.Stdout)
			}
		})
	}
	wg.Wait()
	took := time.Since(start)
	// Let what the sessions leave go before the watch ends
	time.Sleep(2 * time.Second)
	harness.RunAppRecords(t, l.p, "mkfile", "stop-watch")
	<-done
	if watchErr != nil {
		t.Fatal(watchErr)
	}
	fields := map[string]string{}
	for line := range strings.Lines(string(watchOut.Stdout)) {
		f := strings.Split(strings.TrimSpace(line), "\t")
		if len(f) == 4 {
			fields[f[1]] = f[2] + "->" + f[3]
		}
	}
	measureLog(t, "peak style=%s mode=%s sessions=%d failed=%d took=%s tmp=%s memcur=%s anon=%s shmem=%s mempeak=%s samples=%s",
		style, mode, n, fails, took.Round(time.Millisecond), fields["tmp"], fields["memory.current"], fields["anon"], fields["shmem"],
		fields["memory.peak"], fields["watch"])
	measureStops(t, l, "peak mode="+mode+" sessions="+strconv.Itoa(n))
}

// measureStop holds n sessions open on the heavy page, then sends the
// launcher SIGTERM and times its exit.
func measureStop(t *testing.T, e harness.Engine, mode string, n int) {
	t.Helper()
	l := launch(t, launchSpec{fixture: true, tmpfs: cmp.Or(os.Getenv("MEASURE_TMPFS"), measureTmpfs)})
	defer removeNow(t, l)
	var wg sync.WaitGroup
	for i := range n {
		name := fmt.Sprintf("held-%d", i)
		wg.Go(func() {
			_, _ = l.p.OutputApp(t.Context(), "session", testToken, "playwright", modeQuery(mode),
				"page", "goto:"+l.fixtureURL("/heavy"), "hold:"+name)
		})
	}
	for i := range n {
		harness.RunAppRecords(t, l.p, "waitfile", fmt.Sprintf("held-%d.held", i), "300")
	}
	sent := time.Now()
	kill := exec.CommandContext(t.Context(), e.Name(), "kill", "--signal", "TERM", l.c.ID) //nolint:gosec // G204: the engine and the test's container
	if out, err := kill.CombinedOutput(); err != nil {
		t.Fatalf("%s kill: %v: %s", e.Name(), err, out)
	}
	code, err := l.c.WaitExit(t.Context(), 2*time.Minute)
	took := time.Since(sent)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	tooLong := len(l.logLines(t, "stopping took longer"))
	measureLog(t, "stop mode=%s sessions=%d exit=%d took=%s toolong=%d", mode, n, code, took.Round(time.Millisecond), tooLong)
	measureStops(t, l, "stop mode="+mode+" sessions="+strconv.Itoa(n))
}

// removeNow removes l's launcher and fixture at once, so a later
// measurement runs beside no earlier one.
func removeNow(t *testing.T, l *launched) {
	t.Helper()
	e, _ := underTest(t)
	for _, c := range []*harness.Container{l.c, l.fixtureC} {
		if c != nil {
			_ = exec.CommandContext(t.Context(), e.Name(), "rm", "-f", c.ID).Run() //nolint:gosec // G204: the engine and the test's container
		}
	}
}

// measureStops logs the longest browser stop the launcher logged, and
// how many needed SIGKILL.
func measureStops(t *testing.T, l *launched, what string) {
	t.Helper()
	var longest time.Duration
	count, killed := 0, 0
	for _, line := range l.logLines(t, "MEASURE browser stop took ") {
		f := strings.Fields(strings.TrimPrefix(line, "divbast-chromium: MEASURE browser stop took "))
		if len(f) < 2 {
			continue
		}
		d, err := time.ParseDuration(f[0])
		if err != nil {
			continue
		}
		count++
		longest = max(longest, d)
		if f[1] == "killed=true" {
			killed++
		}
	}
	measureLog(t, "browserstop %s count=%d longest=%s killed=%d", what, count, longest.Round(time.Millisecond), killed)
}

// measureImage logs the image's size as the engine reports it, and the
// size of its saved archive compressed with gzip at the default level.
func measureImage(t *testing.T, e harness.Engine, image string) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), e.Name(), "image", "inspect", "--format", "{{.Size}}", image).Output() //nolint:gosec // G204: the engine and the image under test
	if err != nil {
		t.Fatal(err)
	}
	save := exec.CommandContext(t.Context(), e.Name(), "image", "save", image) //nolint:gosec // G204: the engine and the image under test
	r, err := save.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := save.Start(); err != nil {
		t.Fatal(err)
	}
	var raw, gz countWriter
	zw := gzip.NewWriter(&gz)
	if _, err := io.Copy(io.MultiWriter(&raw, zw), r); err != nil {
		t.Fatal(err)
	}
	_ = zw.Close()
	if err := save.Wait(); err != nil {
		t.Fatal(err)
	}
	measureLog(t, "image size=%s saved=%d gzipped=%d", strings.TrimSpace(string(out)), raw.n, gz.n)
}

// countWriter counts what is written to it.
type countWriter struct{ n int64 }

func (w *countWriter) Write(p []byte) (int, error) {
	w.n += int64(len(p))
	return len(p), nil
}
