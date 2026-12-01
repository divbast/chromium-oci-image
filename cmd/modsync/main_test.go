// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	rootMod = `module example.com/root

go 1.27

require (
	example.com/shared v1.2.0
	example.com/rootonly v0.1.0
)
`
	rootSum = `example.com/rootonly v0.1.0 h1:R=
example.com/rootonly v0.1.0/go.mod h1:RM=
example.com/shared v1.2.0 h1:NEW=
example.com/shared v1.2.0/go.mod h1:NEWM=
`
	testMod = `module example.com/root/test

go 1.27

require (
	example.com/shared v1.1.0
	example.com/testonly v0.3.0
)

replace example.com/testonly => ../elsewhere
`
	testSum = `example.com/shared v1.1.0 h1:OLD=
example.com/shared v1.1.0/go.mod h1:OLDM=
example.com/zzz v0.0.1/go.mod h1:Z=
`
	syncedSum = `example.com/shared v1.2.0 h1:NEW=
example.com/shared v1.2.0/go.mod h1:NEWM=
example.com/zzz v0.0.1/go.mod h1:Z=
`
)

// layout writes a repository with a root module and a test module.
func layout(t *testing.T, rootM, rootS, testM, testS string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, testDir), 0o750); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"go.mod": rootM, "go.sum": rootS,
		filepath.Join(testDir, "go.mod"): testM, filepath.Join(testDir, "go.sum"): testS,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // G304: the test's own files
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestSync has -check name both differences and write nothing, then
// brings the test module in step: the shared module at the root's
// version, the root's go.sum lines for it in place of its own, and
// everything else left as it was. A second -check passes.
func TestSync(t *testing.T) {
	t.Parallel()
	dir := layout(t, rootMod, rootSum, testMod, testSum)
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"-C", dir, "-check"}, &stdout, &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "requires example.com/shared v1.1.0, the root module v1.2.0") ||
		!strings.Contains(stderr.String(), "go.sum's lines") {
		t.Fatalf("-check: exit %d, %q", code, stderr.String())
	}
	if got := readFile(t, filepath.Join(dir, testDir, "go.sum")); got != testSum {
		t.Fatalf("-check wrote go.sum:\n%s", got)
	}

	stderr.Reset()
	if code := run(t.Context(), []string{"-C", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync: exit %d, %s", code, stderr.String())
	}
	if got := readFile(t, filepath.Join(dir, testDir, "go.sum")); got != syncedSum {
		t.Errorf("go.sum:\n%s\nwant:\n%s", got, syncedSum)
	}
	mod := readFile(t, filepath.Join(dir, testDir, "go.mod"))
	for _, want := range []string{"example.com/shared v1.2.0", "example.com/testonly v0.3.0", "replace example.com/testonly => ../elsewhere"} {
		if !strings.Contains(mod, want) {
			t.Errorf("go.mod does not hold %q:\n%s", want, mod)
		}
	}
	if strings.Contains(mod, "example.com/rootonly") {
		t.Errorf("go.mod took a module only the root requires:\n%s", mod)
	}

	stderr.Reset()
	if code := run(t.Context(), []string{"-C", dir, "-check"}, &stdout, &stderr); code != 0 {
		t.Errorf("-check after sync: exit %d, %s", code, stderr.String())
	}
}

// TestCheckSumOnly fails -check on go.sum alone, when the versions agree
// but a line for the shared module differs.
func TestCheckSumOnly(t *testing.T) {
	t.Parallel()
	mod := strings.Replace(testMod, "v1.1.0", "v1.2.0", 1)
	sum := strings.Replace(syncedSum, "h1:NEW=", "h1:OTHER=", 1)
	dir := layout(t, rootMod, rootSum, mod, sum)
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"-C", dir, "-check"}, &stdout, &stderr); code != 1 ||
		strings.Contains(stderr.String(), "requires") || !strings.Contains(stderr.String(), "go.sum's lines") {
		t.Errorf("-check: exit %d, %q", code, stderr.String())
	}
}

// TestFailures refuses a missing test module, an unreadable go.mod and a
// bad command line.
func TestFailures(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"-C", t.TempDir()}, &stdout, &stderr); code != 1 {
		t.Errorf("no modules: exit %d", code)
	}
	bad := layout(t, rootMod, rootSum, "not a go.mod", testSum)
	if code := run(t.Context(), []string{"-C", bad}, &stdout, &stderr); code != 1 {
		t.Errorf("a bad go.mod: exit %d", code)
	}
	for _, args := range [][]string{{"extra"}, {"-x"}} {
		if code := run(t.Context(), args, &stdout, &stderr); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

// TestRepositoryInStep holds this repository's own test module in step.
func TestRepositoryInStep(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"-C", "../..", "-check"}, &stdout, &stderr); code != 0 {
		t.Errorf("exit %d: %s", code, stderr.String())
	}
}
