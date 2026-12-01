// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/divbast/ci/contract"
)

// repoRoot is the repository's root, from this package's directory.
const repoRoot = "../../.."

// TestProfileIsCurrent holds chromium-seccomp.json to what the command
// writes from the copy of Docker's default profile in .ci.
func TestProfileIsCurrent(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-C", repoRoot, "-check"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
}

// TestContractAcceptsProfile has divbast/ci's contract check the profile
// as it checks a Config.SeccompProfile: Docker's default, every field and
// rule unchanged, with rules added that allow only syscalls in
// contract.AllowedSeccompAdditions.
func TestContractAcceptsProfile(t *testing.T) {
	t.Parallel()
	profile := read(t, filepath.Join(repoRoot, profileFile))
	base := read(t, filepath.Join(repoRoot, dockerDefault))
	if err := contract.CheckSeccompProfile(profile, base, contract.AllowedSeccompAdditions); err != nil {
		t.Fatal(err)
	}
	for _, n := range additions {
		if !slices.Contains(contract.AllowedSeccompAdditions, n) {
			t.Errorf("the additions name %s, which the contract does not allow", n)
		}
	}
}

// TestGenerate writes a small profile from a small base: the base's
// fields in its order, its rules, then the added rule, indented by two
// spaces, with a final newline.
func TestGenerate(t *testing.T) {
	t.Parallel()
	base := `{"defaultAction":"SCMP_ACT_ERRNO","defaultErrnoRet":1,` +
		`"syscalls":[{"names":["read"],"action":"SCMP_ACT_ALLOW"}],"archMap":[]}`
	want := `{
  "defaultAction": "SCMP_ACT_ERRNO",
  "defaultErrnoRet": 1,
  "syscalls": [
    {
      "names": [
        "read"
      ],
      "action": "SCMP_ACT_ALLOW"
    },
    {
      "names": [
        "unshare",
        "chroot"
      ],
      "action": "SCMP_ACT_ALLOW"
    }
  ],
  "archMap": []
}
`
	got, err := generate([]byte(base), []string{"unshare", "chroot"})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if err := contract.CheckSeccompProfile(got, []byte(base), contract.AllowedSeccompAdditions); err != nil {
		t.Errorf("the contract refuses what generate wrote: %v", err)
	}
}

// TestGenerateRefuses sees each base generate cannot read refused.
func TestGenerateRefuses(t *testing.T) {
	t.Parallel()
	for _, base := range []string{
		`[]`,
		`{"defaultAction":"SCMP_ACT_ERRNO"}`,
		`{"syscalls":{}}`,
		`{"syscalls":[],"syscalls":[]}`,
		`{"syscalls":[]} {}`,
		`{"syscalls":[`,
	} {
		if _, err := generate([]byte(base), additions); err == nil {
			t.Errorf("generate(%s) took it", base)
		}
	}
}

// TestRun writes the profile into a repository laid out with the pinned
// copy, then sees -check pass on it and fail on a stale one, and the
// command refuse a copy that is not the pinned one.
func TestRun(t *testing.T) {
	t.Parallel()
	pinned := read(t, filepath.Join(repoRoot, dockerDefault))

	dir := repo(t, pinned)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-C", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("writing: exit %d: %s", code, stderr.String())
	}
	if !bytes.Equal(read(t, filepath.Join(dir, profileFile)), read(t, filepath.Join(repoRoot, profileFile))) {
		t.Error("the profile written is not the repository's")
	}
	if code := run([]string{"-C", dir, "-check"}, &stdout, &stderr); code != 0 {
		t.Errorf("-check on what it wrote: exit %d: %s", code, stderr.String())
	}

	stale := bytes.Replace(read(t, filepath.Join(dir, profileFile)), []byte(`"chroot"`), []byte(`"chown"`), 1)
	write(t, filepath.Join(dir, profileFile), stale)
	stderr.Reset()
	if code := run([]string{"-C", dir, "-check"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "go -C test run ./cmd/"+name) {
		t.Errorf("-check on a stale profile: exit %d, %q", code, stderr.String())
	}

	other := repo(t, append(slices.Clone(pinned), ' '))
	stderr.Reset()
	if code := run([]string{"-C", other}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "which divbast/ci pins") {
		t.Errorf("a copy that is not the pinned one: exit %d, %q", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(other, profileFile)); err == nil {
		t.Error("it wrote a profile from a copy that is not the pinned one")
	}

	stderr.Reset()
	if code := run([]string{"-C", t.TempDir(), "-check"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "just setup") {
		t.Errorf("no .ci: exit %d, %q", code, stderr.String())
	}
	if code := run([]string{"extra"}, &stdout, &stderr); code != 2 {
		t.Errorf("an argument: exit %d", code)
	}
}

// repo lays out a repository whose .ci holds base as Docker's default
// profile, and returns its root.
func repo(t *testing.T, base []byte) string {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, dockerDefault), base)
	return dir
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // G304: the test's own files
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func write(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}
