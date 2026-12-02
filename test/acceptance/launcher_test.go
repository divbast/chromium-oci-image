// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"bytes"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/divbast/ci/harness"
)

// versionLine is one Chromium version, alone on its line.
var versionLine = regexp.MustCompile(`\A\d+\.\d+\.\d+\.\d+\n\z`)

// TestVersionAsPublishRunsIt runs version exactly as divbast/ci's
// app-publish runs the version-command, which tags the image: no
// network, a read-only root with no tmpfs, no capability, no new
// privileges, uid 65532, and the engine's default seccomp filter, not
// the image's profile. It prints one Chromium version and nothing else.
// The line is ci's own, so it runs as written rather than through the
// harness, which would add the contract's tmpfs; --rm removes it.
func TestVersionAsPublishRunsIt(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	cmd := exec.CommandContext(t.Context(), e.Name(), "run", "--rm", "--pull", "never", "--network", "none", //nolint:gosec // G204: the engine ENGINE names, and the image IMAGE names
		"--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--user", "65532:65532",
		"--entrypoint", binary, image, "version")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	checks := harness.NewChecks(t)
	checks.True("version exits 0", err == nil, fmt.Sprintf("%v; stderr %q", err, stderr.String()))
	checks.True("version prints one Chromium version, alone", versionLine.MatchString(stdout.String()),
		fmt.Sprintf("stdout %q", stdout.String()))
}

// noSandboxLine is the one line the launcher stops on without the
// profile.
const noSandboxLine = "divbast-chromium: Chromium's sandbox cannot start: run the container with " +
	"--security-opt seccomp=chromium-seccomp.json (print it with: divbast-chromium seccomp-profile)"

// TestBootFailsWithoutProfile starts the launcher under the engine's
// default seccomp filter, which refuses what Chromium's namespace sandbox
// needs: it exits 1, with the one line naming the profile, and nothing
// else of its own, then the last lines its boot Chromium logged.
func TestBootFailsWithoutProfile(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	res, err := e.Run(t.Context(), t, &harness.RunSpec{
		Image:   image,
		Confine: harness.Contract(tmpfsSize),
		Env:     map[string]string{"CHROMIUM_TOKEN": testToken},
	})
	if err != nil {
		t.Fatal(err)
	}
	var own []string
	for line := range strings.Lines(string(res.Stdout) + string(res.Stderr)) {
		if strings.HasPrefix(line, "divbast-chromium:") {
			own = append(own, strings.TrimSuffix(line, "\n"))
		}
	}
	checks := harness.NewChecks(t)
	harness.Equal(checks, "the launcher exits 1 without the profile", 1, res.Code)
	checks.True("the launcher says only that the sandbox cannot start, and how to start it",
		len(own) == 1 && own[0] == noSandboxLine, fmt.Sprintf("its lines %q", own))
	out := string(res.Stdout) + string(res.Stderr)
	_, after, _ := strings.Cut(out, noSandboxLine+"\n")
	n := strings.Count(after, "\n")
	checks.True("Chromium's last lines follow, at most 20, and nothing of Chromium's comes before",
		strings.HasPrefix(out, noSandboxLine) && n >= 1 && n <= 20, fmt.Sprintf("%d lines after it; the log starts %.80q", n, out))
}

// TestSeccompProfileInImage: the image's seccomp-profile prints the
// repository's profile, byte for byte.
func TestSeccompProfileInImage(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	res, err := e.Run(t.Context(), t, &harness.RunSpec{
		Image:      image,
		Network:    "none",
		Confine:    harness.Contract(tmpfsSize),
		Entrypoint: []string{binary},
		Args:       []string{"seccomp-profile"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want, err := readProfile()
	if err != nil {
		t.Fatal(err)
	}
	checks := harness.NewChecks(t)
	harness.Equal(checks, "seccomp-profile exits 0", 0, res.Code)
	checks.True("seccomp-profile prints the repository's chromium-seccomp.json", bytes.Equal(res.Stdout, want),
		fmt.Sprintf("%d bytes printed, %d in the repository", len(res.Stdout), len(want)))
}
