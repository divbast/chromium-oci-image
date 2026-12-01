// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	shaA = "1c947f6094da13ce5ed4e26122ed2e010cd6fb45"
	shaB = "2c947f6094da13ce5ed4e26122ed2e010cd6fb45"
)

// workflows writes each of files into a new repository's
// .github/workflows, and returns the repository.
func workflows(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	wf := filepath.Join(dir, ".github", "workflows")
	if err := os.MkdirAll(wf, 0o750); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(wf, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestPin takes the one SHA the workflows call divbast/ci at, in any
// case and either YAML extension, and refuses none, two, or a ref that
// is not a full SHA.
func TestPin(t *testing.T) {
	t.Parallel()
	good := map[string]map[string]string{
		"one file": {"build.yml": "jobs:\n  check:\n    uses: divbast/ci/.github/workflows/app-check.yml@" + shaA + " # v5.13.0\n"},
		"several, both extensions, quoted, in a list, any case": {
			"build.yml":  "    uses: divbast/ci/.github/workflows/app-check.yml@" + shaA + "\n",
			"stall.yaml": "  - uses: 'DivBast/CI/.github/workflows/stall.yml@" + shaA + "'\n",
			"other.yml":  "    uses: actions/checkout@" + shaB + "\n",
		},
	}
	for name, files := range good {
		got, err := pin(workflows(t, files))
		if err != nil || got != shaA {
			t.Errorf("%s: pin = %q, %v; want %s", name, got, err, shaA)
		}
	}
	bad := map[string]map[string]string{
		"none":         {"build.yml": "    uses: actions/checkout@" + shaA + "\n"},
		"two":          {"a.yml": "uses: divbast/ci/x.yml@" + shaA + "\n", "b.yml": "uses: divbast/ci/x.yml@" + shaB + "\n"},
		"a tag":        {"a.yml": "uses: divbast/ci/x.yml@v5.13.0\n"},
		"a short SHA":  {"a.yml": "uses: divbast/ci/x.yml@1c947f6\n"},
		"upper case":   {"a.yml": "uses: divbast/ci/x.yml@" + strings.ToUpper(shaA) + "\n"},
		"no workflows": {},
	}
	for name, files := range bad {
		if got, err := pin(workflows(t, files)); err == nil {
			t.Errorf("%s: pin = %q, want an error", name, got)
		}
	}
}

// gitIn runs git in dir, failing the test on an error.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...) //nolint:gosec // G204: git, with the test's own arguments
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestCheckout fetches the pinned commit of a stand-in for divbast/ci
// into .ci and deletes .ci/bin; does nothing more when .ci is there
// already; moves .ci when the pin moves; and refuses a .ci with changes
// of its own.
//
//nolint:paralleltest // it sets ciURL, which run reads
func TestCheckout(t *testing.T) {
	upstream := t.TempDir()
	gitIn(t, upstream, "init", "-q")
	commit := func(file string) string {
		if err := os.WriteFile(filepath.Join(upstream, file), []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
		gitIn(t, upstream, "add", file)
		gitIn(t, upstream, "-c", "commit.gpgsign=false", "commit", "-q", "-m", file)
		return gitIn(t, upstream, "rev-parse", "HEAD")
	}
	first := commit("first")
	second := commit("second")
	old := ciURL
	ciURL = "file://" + upstream
	t.Cleanup(func() { ciURL = old })

	repo := workflows(t, map[string]string{"build.yml": "    uses: divbast/ci/.github/workflows/app-check.yml@" + first + "\n"})
	checkout := func(want int, wantOut string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"-C", repo}, &stdout, &stderr)
		if code != want || !strings.Contains(stdout.String()+stderr.String(), wantOut) {
			t.Fatalf("exit %d, want %d; output %q, want it to hold %q", code, want, stdout.String()+stderr.String(), wantOut)
		}
	}
	ci := filepath.Join(repo, ciDir)

	checkout(0, "checked divbast/ci out into .ci at "+first)
	if got := gitIn(t, ci, "rev-parse", "HEAD"); got != first {
		t.Fatalf(".ci is at %s, want %s", got, first)
	}
	if _, err := os.Stat(filepath.Join(ci, "second")); !os.IsNotExist(err) {
		t.Fatalf(".ci holds a file of the later commit: %v", err)
	}
	checkout(0, ".ci is already at "+first)

	if err := os.MkdirAll(filepath.Join(ci, "bin"), 0o750); err != nil {
		t.Fatal(err)
	}
	repoWF := filepath.Join(repo, ".github", "workflows", "build.yml")
	if err := os.WriteFile(repoWF, []byte("    uses: divbast/ci/.github/workflows/app-check.yml@"+second+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkout(0, "checked divbast/ci out into .ci at "+second)
	if got := gitIn(t, ci, "rev-parse", "HEAD"); got != second {
		t.Fatalf(".ci is at %s, want %s", got, second)
	}
	if _, err := os.Stat(filepath.Join(ci, "bin")); !os.IsNotExist(err) {
		t.Fatalf(".ci/bin is still there: %v", err)
	}

	if err := os.WriteFile(filepath.Join(ci, "first"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(repoWF, []byte("    uses: divbast/ci/.github/workflows/app-check.yml@"+first+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkout(1, "would carry its own changes across")
}

// TestUsage refuses an argument, and an unknown flag.
func TestUsage(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"extra"}, {"-x"}} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), args, &stdout, &stderr); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}
