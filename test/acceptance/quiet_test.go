// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/divbast/ci/harness"
)

// idleSeconds is how long the idle session holds its connection.
const idleSeconds = "30"

// TestIdleSessionStaysQuiet runs the launcher on a network with no route
// out, holds one session open on a blank page, and reads the launcher's
// log: every connection Chromium tries goes to the egress filter, which
// logs each it cannot make, so a browser left alone, its boot check's
// included, must leave no such line. Chromium's own background traffic,
// to Google's update, metrics or safe-browsing hosts, would.
func TestIdleSessionStaysQuiet(t *testing.T) {
	t.Parallel()
	idleSession(t, nil)
}

// TestIdleSessionStaysQuietThroughProxy is the same with a proxy named in
// the connection's URL, which the probe listens as, on loopback, with
// ALLOW_IANA_RESTRICTED_ADDRESSES on so that the launcher takes it: no
// connection may reach it, so the checks the filter drops, under
// .invalid, never go to a client's proxy either.
func TestIdleSessionStaysQuietThroughProxy(t *testing.T) {
	t.Parallel()
	idleSession(t, map[string]string{"ALLOW_IANA_RESTRICTED_ADDRESSES": "true"}, "proxy")
}

// idleSession runs the probe's idle-session in a launcher with env set
// beside the token, and checks its records and the launcher's log.
func idleSession(t *testing.T, env map[string]string, probeArgs ...string) {
	t.Helper()
	e, image := underTest(t)
	abs, err := filepath.Abs(profile)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	network, err := e.Network(ctx, t, "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]string{"CHROMIUM_TOKEN": testToken}
	maps.Copy(all, env)
	c, err := e.Start(ctx, t, &harness.RunSpec{
		Image:   image,
		Network: network,
		Confine: harness.Contract(tmpfsSize),
		Env:     all,
		Extra:   []string{"--security-opt", "seccomp=" + abs},
		Probe:   &harness.ProbeSpec{AppPackage: "./test/probe"},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := harness.AttachProbe(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.WaitHTTP(ctx, fmt.Sprintf("http://127.0.0.1:%d/", appPort), 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	records, err := p.RunApp(ctx, "idle-session", append([]string{testToken, idleSeconds}, probeArgs...)...)
	if err != nil {
		t.Fatal(err)
	}
	checks := harness.NewChecks(t)
	for _, r := range records {
		checks.True(r.What, r.OK, r.Found)
	}
	logs, err := c.Logs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var tried []string
	for line := range strings.Lines(logs) {
		if strings.HasPrefix(line, "divbast-chromium: could not reach ") ||
			strings.HasPrefix(line, "divbast-chromium: refused a connection to ") {
			tried = append(tried, strings.TrimSpace(line))
		}
	}
	checks.True("no connection out while the session is idle", len(tried) == 0, fmt.Sprintf("%d lines: %q", len(tried), tried))
}
