// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/divbast/ci/harness"
)

// probePackage is the suite's own probe, which the harness builds and
// mounts in each container: the CDP client, the fixture and the checks
// made from inside the launcher's container.
const probePackage = "./probe"

// The fixture's ports, as the probe's fixture listens: its pages, its
// proxies, and its proxies that want a login.
const (
	fixturePort        = 8080
	httpProxyPort      = 8081
	socksPort          = 1080
	httpLoginProxyPort = 8082
	socksLoginPort     = 1081
)

// fixtureTitle is the title of the fixture's page, and privateTitle of
// the probe's private listener's, as the probe serves them.
const (
	fixtureTitle = "divbast fixture"
	privateTitle = "divbast private page"
)

// startWithin bounds the launcher's boot and the fixture's start.
const startWithin = 2 * time.Minute

// subnetBase and subnets make each launcher's network a subnet of its
// own, inside 11.0.0.0/8: an address there is on the public internet as
// the egress filter judges it, so the fixture on that network passes the
// filter as a public site would. The networks are internal, so nothing
// on them is routed anywhere. The second octet is drawn once per run, so
// that two runs on one host, which sweep only what is labelled theirs,
// seldom ask for the same subnet.
var (
	subnetBase = drawOctet()
	subnets    atomic.Int32
)

// drawOctet is a number from 1 to 250.
func drawOctet() int {
	b := make([]byte, 1)
	_, _ = rand.Read(b)
	return 1 + int(b[0])%250
}

// publicSubnet is the next subnet for a launcher's network.
func publicSubnet() string {
	n := subnets.Add(1)
	return fmt.Sprintf("11.%d.%d.0/24", subnetBase, n)
}

// launchSpec is a launcher to start: its environment beside the token,
// its mounts, and whether a fixture runs beside it.
type launchSpec struct {
	env     map[string]string
	mounts  []harness.Mount
	fixture bool
}

// launched is a running launcher: its container, the probe in it, and,
// with a fixture, the fixture's container and the name it answers to.
type launched struct {
	c, fixtureC *harness.Container
	p           *harness.Probe
	fixture     string
}

// fixtureURL is the fixture's page server's URL for path.
func (l *launched) fixtureURL(path string) string {
	return fmt.Sprintf("http://%s:%d%s", l.fixture, fixturePort, path)
}

// launch starts a launcher, under the contract's confinement and the
// image's seccomp profile, on an internal network of a public subnet of
// its own, and, when spec asks, the fixture beside it: the probe's
// fixture as PID 1 of a container of the same image, named so the
// launcher's resolver finds it. It returns once the launcher listens on
// 3000 and the fixture answers.
func launch(t *testing.T, spec launchSpec) *launched {
	t.Helper()
	e, image := underTest(t)
	abs, err := filepath.Abs(profile)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	network, err := e.Network(ctx, t, "", publicSubnet(), true)
	if err != nil {
		t.Fatal(err)
	}
	l := &launched{}
	if spec.fixture {
		l.fixture = "fixture-" + randomHex(t)
		l.fixtureC, err = e.Start(ctx, t, &harness.RunSpec{
			Image:      image,
			Name:       l.fixture,
			Network:    network,
			Confine:    harness.Contract(tmpfsSize),
			Entrypoint: []string{harness.AppProbePath},
			Args:       []string{"fixture"},
			Probe:      &harness.ProbeSpec{AppPackage: probePackage},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{"CHROMIUM_TOKEN": testToken}
	maps.Copy(env, spec.env)
	l.c, err = e.Start(ctx, t, &harness.RunSpec{
		Image:   image,
		Network: network,
		Confine: harness.Contract(tmpfsSize),
		Env:     env,
		Mounts:  spec.mounts,
		Extra:   []string{"--security-opt", "seccomp=" + abs},
		Probe:   &harness.ProbeSpec{AppPackage: probePackage},
	})
	if err != nil {
		t.Fatal(err)
	}
	if l.p, err = harness.AttachProbe(ctx, l.c); err != nil {
		t.Fatal(err)
	}
	if _, err = l.p.WaitHTTP(ctx, fmt.Sprintf("http://127.0.0.1:%d/", appPort), startWithin); err != nil {
		t.Fatal(harness.WithLog(ctx, l.c, err))
	}
	if spec.fixture {
		if _, err = l.p.WaitHTTP(ctx, l.fixtureURL("/"), startWithin); err != nil {
			t.Fatal(harness.WithLog(ctx, l.fixtureC, err))
		}
	}
	return l
}

// randomHex is 8 random hex digits, for a name of this run's own.
func randomHex(t *testing.T) string {
	t.Helper()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// session runs the probe's session subcommand with the test token, in
// style, with query ("-" for none), and checks every record.
func (l *launched) session(t *testing.T, style, query string, steps ...string) {
	t.Helper()
	harness.RunAppRecords(t, l.p, "session", append([]string{testToken, style, query}, steps...)...)
}

// logWithin is how long linesOf waits for the lines a check expects.
const logWithin = 5 * time.Second

// logLines is linesOf for the launcher's own log lines, whose prefix
// comes after "divbast-chromium: ".
func (l *launched) logLines(t *testing.T, prefix string, n int, wants ...string) []string {
	t.Helper()
	return linesOf(t, l.c, "divbast-chromium: "+prefix, n, wants...)
}

// linesOf is c's log lines that start with prefix. The engine puts what a
// container writes into its log a moment later, so it reads the log again
// until there are at least n of them and each of wants is in one, for up
// to logWithin, then returns what there is, for the caller to check. With
// n zero and no wants, as for a check that expects no line, it reads once.
func linesOf(t *testing.T, c *harness.Container, prefix string, n int, wants ...string) []string {
	t.Helper()
	ctx := t.Context()
	var lines []string
	notYet := harness.NotYet(errors.New("not logged yet"))
	err := harness.Poll(ctx, logWithin, 100*time.Millisecond, func(context.Context) error {
		logs, err := c.Logs(ctx)
		if err != nil {
			return err
		}
		lines = nil
		for line := range strings.Lines(logs) {
			if strings.HasPrefix(line, prefix) {
				lines = append(lines, strings.TrimSuffix(line, "\n"))
			}
		}
		if len(lines) < n || slices.ContainsFunc(wants, func(w string) bool { return !anyHolds(lines, w) }) {
			return notYet
		}
		return nil
	})
	if err != nil && !errors.Is(err, notYet) {
		t.Fatal(err)
	}
	return lines
}

// anyHolds reports whether one of lines holds every one of parts.
func anyHolds(lines []string, parts ...string) bool {
	for _, line := range lines {
		all := true
		for _, p := range parts {
			all = all && strings.Contains(line, p)
		}
		if all {
			return true
		}
	}
	return false
}
