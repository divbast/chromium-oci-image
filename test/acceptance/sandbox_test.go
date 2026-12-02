// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/divbast/ci/harness"
)

// tmpfsSize is the size of /tmp every container here gets, the size the
// contract asks for: Chromium's profiles, with their disk caches, live
// there.
const tmpfsSize = "2g"

// chromium is Debian's Chromium binary, as the image ships it.
const chromium = "/usr/lib/chromium/chromium"

// profile is the seccomp profile the image ships, at the repository's
// root, relative to this package.
const profile = "../../chromium-seccomp.json"

// dumpArgs has Chromium load one page with no network and print its DOM,
// logging to stderr at verbosity 1, which is where each process's sandbox
// reports itself.
var dumpArgs = []string{
	"--headless", "--disable-gpu", "--disable-dev-shm-usage", "--disable-crash-reporter",
	"--user-data-dir=/tmp/p", "--enable-logging=stderr", "--v=1",
	"--dump-dom", "data:text/html,<p>hi</p>",
}

// What Chromium prints: the page's DOM on stdout, each renderer's line
// once its seccomp-bpf sandbox is on, and the line it stops on when it
// finds no sandbox at all.
const (
	dom             = "<html><head></head><body><p>hi</p></body></html>"
	rendererSandbox = "Activated seccomp-bpf sandbox for process type: renderer"
	noSandbox       = "No usable sandbox"
)

// home is HOME for Chromium: its crash handler keeps its database under
// it, and stops Chromium at start when it cannot, so it must be under the
// one writable directory, /tmp, as the launcher puts it under each
// Chromium's profile.
const home = "/tmp"

// dump runs Chromium once in the image under the contract's confinement,
// with extra flags before the image, and returns what it printed and how
// it ended.
func dump(t *testing.T, e harness.Engine, image string, extra ...string) harness.Result {
	t.Helper()
	res, err := e.Run(t.Context(), t, &harness.RunSpec{
		Image:      image,
		Confine:    harness.Contract(tmpfsSize),
		Env:        map[string]string{"HOME": home},
		Entrypoint: []string{chromium},
		Args:       dumpArgs,
		Extra:      extra,
	})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// TestSandboxUnderProfile runs Chromium under the image's seccomp profile
// at zero capabilities, with no new privileges, on a read-only root as uid
// 65532: it loads the page, and each renderer runs inside its seccomp-bpf
// sandbox, which Chromium starts only inside its namespace sandbox.
func TestSandboxUnderProfile(t *testing.T) {
	t.Parallel()
	abs, err := filepath.Abs(profile)
	if err != nil {
		t.Fatal(err)
	}
	e, image := underTest(t)
	res := dump(t, e, image, "--security-opt", "seccomp="+abs)
	stdout, stderr := string(res.Stdout), string(res.Stderr)
	checks := harness.NewChecks(t)
	harness.Equal(checks, "chromium exits 0 under the profile", 0, res.Code)
	checks.True("chromium prints the page's DOM", strings.Contains(stdout, dom), fmt.Sprintf("stdout %q", stdout))
	n := strings.Count(stderr, rendererSandbox)
	checks.True("each renderer starts its seccomp-bpf sandbox", n > 0, fmt.Sprintf("%d renderer lines", n))
	checks.True("chromium finds a usable sandbox", !strings.Contains(stderr, noSandbox), "no "+noSandbox+" line")
	if t.Failed() {
		t.Logf("chromium's stderr:\n%s", stderr)
	}
}

// TestNoSandboxWithoutProfile runs the same under the engine's default
// seccomp filter, which refuses what Chromium's namespace sandbox needs:
// Chromium stops, and never falls back to running without a sandbox. Each
// engine's filter stops it at a different point, with a different line,
// so the test holds to what both share: a failed exit, no page and no
// renderer.
func TestNoSandboxWithoutProfile(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	res := dump(t, e, image)
	stdout, stderr := string(res.Stdout), string(res.Stderr)
	checks := harness.NewChecks(t)
	checks.True("chromium exits non-zero without the profile", res.Code != 0, fmt.Sprintf("exit %d", res.Code))
	checks.True("chromium prints no page", !strings.Contains(stdout, dom), fmt.Sprintf("stdout %q", stdout))
	checks.True("no renderer runs", !strings.Contains(stderr, rendererSandbox), "no renderer line")
	if t.Failed() {
		t.Logf("chromium's stderr:\n%s", stderr)
	}
}

// readProfile reads the repository's seccomp profile.
func readProfile() ([]byte, error) {
	return os.ReadFile(profile)
}
