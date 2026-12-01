// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package build

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// pnpmRefusals is, for each pnpm major the toolchain can pin, the
// environment that makes it refuse to switch to another pnpm when
// packageManager names one: pnpm 10's two settings, and pmOnFail, which
// replaced both in pnpm 11 and is read only from pnpm_config_ variables.
// A major not here has not been read: its settings go here first.
var pnpmRefusals = map[string][]string{
	"10": {"npm_config_manage_package_manager_versions=false", "npm_config_package_manager_strict_version=true"},
	"11": {"pnpm_config_pm_on_fail=error"},
}

var (
	pnpmVersion = regexp.MustCompile(`(?m)^ARG PNPM_VERSION=(\d+)\.\d+\.\d+$`)
	// The toolchain stage's FROM.
	toolchainFROM = regexp.MustCompile(`(?m)^FROM \S+ AS toolchain$`)
	// One ENV instruction, continuation lines and all.
	envInstruction = regexp.MustCompile(`(?m)^ENV (?:.*\\\n)*.*$`)
)

// toolchainEnv returns the variables the Containerfile's toolchain stage
// sets with ENV, each as NAME=VALUE.
func toolchainEnv(t *testing.T, containerfile string) []string {
	t.Helper()
	at := toolchainFROM.FindStringIndex(containerfile)
	if at == nil {
		t.Fatal("the Containerfile has no toolchain stage")
	}
	stage, _, found := strings.Cut(containerfile[at[1]:], "\nFROM ")
	if !found {
		t.Fatal("the Containerfile's toolchain stage is its last")
	}
	unfold := strings.NewReplacer("\\\n", " ")
	var vars []string
	for _, env := range envInstruction.FindAllString(stage, -1) {
		vars = slices.Concat(vars, strings.Fields(unfold.Replace(strings.TrimPrefix(env, "ENV "))))
	}
	return vars
}

// pnpmProblems says what the toolchain's environment lacks for the pnpm
// major the Containerfile pins.
func pnpmProblems(t *testing.T, containerfile string) []string {
	t.Helper()
	m := pnpmVersion.FindStringSubmatch(containerfile)
	if m == nil {
		return []string{"the Containerfile has no ARG PNPM_VERSION=X.Y.Z"}
	}
	want, ok := pnpmRefusals[m[1]]
	if !ok {
		return []string{"pnpm " + m[1] + " is pinned, whose settings for refusing another pnpm nobody has read: read its docs, set them in the toolchain's ENV, and add them to pnpmRefusals"}
	}
	env := toolchainEnv(t, containerfile)
	var problems []string
	for _, v := range want {
		found := false
		for _, e := range env {
			found = found || e == v
		}
		if !found {
			problems = append(problems, "the toolchain's ENV does not set "+v+", which pnpm "+m[1]+" needs to refuse running another pnpm")
		}
	}
	return problems
}

// TestToolchainRefusesAnotherPnpm checks the toolchain stage sets, for the
// pnpm major PNPM_VERSION pins, the settings that keep pnpm from fetching
// and running the pnpm packageManager names instead of itself.
func TestToolchainRefusesAnotherPnpm(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pnpmProblems(t, string(data)) {
		t.Error(p)
	}
}

// TestPnpmProblems checks each major's settings are demanded, and an
// unread major fails.
func TestPnpmProblems(t *testing.T) {
	t.Parallel()
	file := func(version string, env ...string) string {
		return "ARG PNPM_VERSION=" + version + "\nFROM dhi.io/node:22 AS toolchain\nRUN true\nENV A=1 \\\n    " +
			strings.Join(env, " \\\n    ") + "\n\nFROM toolchain AS fetch\nENV pnpm_config_pm_on_fail=error\n"
	}
	both := pnpmRefusals["10"]
	for _, c := range []struct {
		name, file, want string
	}{
		{"pnpm 10 set", file("10.24.0", both...), ""},
		{"pnpm 10 with one", file("10.24.0", both[0]), "does not set npm_config_package_manager_strict_version=true"},
		{"pnpm 11 set", file("11.29.0", append(both, "pnpm_config_pm_on_fail=error")...), ""},
		{"pnpm 11 with pnpm 10's alone", file("11.29.0", both...), "does not set pnpm_config_pm_on_fail=error, which pnpm 11 needs"},
		{"pnpm 11 set in another stage only", file("11.29.0", "B=2"), "does not set pnpm_config_pm_on_fail=error"},
		{"pnpm 11 warning only", file("11.29.0", "pnpm_config_pm_on_fail=warn"), "does not set pnpm_config_pm_on_fail=error"},
		{"pnpm 12, whose settings nobody has read", file("12.0.0", "pnpm_config_pm_on_fail=error"), "pnpm 12 is pinned"},
		{"pnpm 13", file("13.0.0", "pnpm_config_pm_on_fail=error"), "pnpm 13 is pinned"},
		{"no pin", "FROM dhi.io/node:22 AS toolchain\nFROM x\n", "no ARG PNPM_VERSION"},
	} {
		got := strings.Join(pnpmProblems(t, c.file), "\n")
		if c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%s: problems %q, want %q", c.name, got, c.want)
		}
	}
}

var (
	runtimeNode   = regexp.MustCompile(`(?m)^ARG RUNTIME_IMAGE=dhi\.io/node:(\S+)-debian13@sha256:[0-9a-f]{64}$`)
	toolchainNode = regexp.MustCompile(`(?m)^FROM dhi\.io/node:(\S+)-debian13-dev@sha256:[0-9a-f]{64} AS toolchain$`)
)

// nodeProblem says why the runtime's Node is not the toolchain's, or ""
// when it is.
func nodeProblem(containerfile string) string {
	runtime := runtimeNode.FindStringSubmatch(containerfile)
	toolchain := toolchainNode.FindStringSubmatch(containerfile)
	switch {
	case runtime == nil:
		return "the Containerfile has no ARG RUNTIME_IMAGE=dhi.io/node:<version>-debian13@sha256:<digest>"
	case toolchain == nil:
		return "the Containerfile's toolchain stage is not FROM dhi.io/node:<version>-debian13-dev@sha256:<digest>"
	case runtime[1] != toolchain[1]:
		return "the runtime runs Node " + runtime[1] + " and the toolchain " + toolchain[1] +
			": an app's native modules are built against the toolchain's headers and loaded by the runtime's Node, so move the two images together"
	}
	return ""
}

// TestRuntimeIsToolchainsNode checks the runtime image is the same Node
// release as the toolchain's, whose headers an app's native modules are
// built against. Renovate moves the two in one pull request, which a
// release DHI publishes for one image before the other would split.
func TestRuntimeIsToolchainsNode(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	if p := nodeProblem(string(data)); p != "" {
		t.Error(p)
	}
}

// TestNodeProblem checks a runtime on another Node release, or either
// image unpinned, fails.
func TestNodeProblem(t *testing.T) {
	t.Parallel()
	digest := "@sha256:" + strings.Repeat("a", 64)
	file := func(runtime, toolchain string) string {
		return "ARG RUNTIME_IMAGE=dhi.io/node:" + runtime + "\nFROM dhi.io/node:" + toolchain + " AS toolchain\n"
	}
	for _, c := range []struct {
		name, file, want string
	}{
		{"the same", file("22.23.5-debian13"+digest, "22.23.5-debian13-dev"+digest), ""},
		{"another patch", file("22.23.6-debian13"+digest, "22.23.5-debian13-dev"+digest), "the runtime runs Node 22.23.6 and the toolchain 22.23.5"},
		{"runtime by tag alone", file("22.23.5-debian13", "22.23.5-debian13-dev"+digest), "no ARG RUNTIME_IMAGE"},
		{"toolchain by tag alone", file("22.23.5-debian13"+digest, "22.23.5-debian13-dev"), "toolchain stage is not FROM"},
	} {
		got := nodeProblem(c.file)
		if c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%s: problem %q, want %q", c.name, got, c.want)
		}
	}
}

// activeLines are the Containerfile's lines that are not comments.
func activeLines(containerfile string) []string {
	var lines []string
	for line := range strings.Lines(containerfile) {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines
}

// checkProblems says which of the build-stage checks every build must run
// the Containerfile's active lines do not: check-links and check-native
// over /app, each copied in from build/. The native blocks, commented out
// until an app enables them, add check-runtime and the modules
// check-native is told of.
func checkProblems(containerfile string) []string {
	lines := activeLines(containerfile)
	var problems []string
	for _, c := range []struct{ copied, ran string }{
		{"COPY build/check-links.sh /usr/local/bin/check-links", "check-links /app"},
		{"COPY build/check-native.sh /usr/local/bin/check-native", "check-native /app"},
	} {
		if !slices.Contains(lines, c.copied) {
			problems = append(problems, "the Containerfile has no active line "+c.copied)
		}
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, c.ran) }) {
			problems = append(problems, "the Containerfile runs no "+c.ran+" outside a comment")
		}
	}
	return problems
}

// TestContainerfileRunsChecks checks every build runs check-links and
// check-native over the tree the image ships.
func TestContainerfileRunsChecks(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range checkProblems(string(data)) {
		t.Error(p)
	}
}

// TestCheckProblems checks a check left out, or only in a comment, fails.
func TestCheckProblems(t *testing.T) {
	t.Parallel()
	good := "COPY build/check-links.sh /usr/local/bin/check-links\nCOPY build/check-native.sh /usr/local/bin/check-native\n" +
		"RUN --network=none check-links /app; \\\n    check-native /app\n"
	if p := checkProblems(good); p != nil {
		t.Errorf("both run: %q", p)
	}
	for _, c := range []struct{ name, file, want string }{
		{"check-native in a comment", strings.Replace(good, "    check-native /app", "#    check-native /app", 1), "runs no check-native /app"},
		{"check-links not copied", strings.Replace(good, "COPY build/check-links.sh", "# COPY build/check-links.sh", 1), "no active line COPY build/check-links.sh"},
	} {
		if got := strings.Join(checkProblems(c.file), "\n"); !strings.Contains(got, c.want) {
			t.Errorf("%s: problems %q, want %q", c.name, got, c.want)
		}
	}
}
