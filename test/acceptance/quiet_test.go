// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"fmt"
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
	c, err := e.Start(ctx, t, &harness.RunSpec{
		Image:   image,
		Network: network,
		Confine: harness.Contract(tmpfsSize),
		Env:     map[string]string{"CHROMIUM_TOKEN": testToken},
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
	records, err := p.RunApp(ctx, "idle-session", testToken, idleSeconds)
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
