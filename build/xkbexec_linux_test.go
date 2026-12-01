// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// The library is an ELF preload for glibc's loader: it is built, checked
// and loaded on Linux alone.

package build

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// buildXkbexec runs ./xkbexec.sh, as the build stage does, but with the
// library's xkbcomp at fake, and returns the library.
func buildXkbexec(t *testing.T, fake string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "xkbcomp-exec.so")
	cmd := exec.CommandContext(t.Context(), "./xkbexec.sh", "xkbexec", out) //nolint:gosec // G204: the script is this package's own, and the output path the test's
	cmd.Env = append(os.Environ(), "XKBCOMP="+fake)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("xkbexec.sh: %v\n%s", err, b)
	}
	return out
}

// popen runs cmd as the X server's Popen does, with lib preloaded, and
// returns the code and what the child printed.
func popen(t *testing.T, driver, lib, record, cmd string) (code int, stderr string) {
	t.Helper()
	c := exec.CommandContext(t.Context(), driver, cmd) //nolint:gosec // G204: the test's own fixture, given the test's own commands
	c.Env = []string{"LD_PRELOAD=" + lib, "FAKE_OUT=" + record}
	var b strings.Builder
	c.Stderr = &b
	err := c.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, b.String()
	case errors.As(err, &exit):
		return exit.ExitCode(), b.String()
	}
	t.Fatal(err)
	return 0, ""
}

// TestXkbexecRunsXkbcomp: preloaded into a process that runs the X
// server's keymap command through execl("/bin/sh", ...), the library
// runs xkbcomp itself, with the argv a shell would have given it, and no
// shell runs.
func TestXkbexecRunsXkbcomp(t *testing.T) {
	t.Parallel()
	fake := cc(t, "fakexkbcomp", nil, "testdata/fakexkbcomp.c")
	lib := buildXkbexec(t, fake)
	driver := cc(t, "popen", nil, "testdata/popen.c")
	record := filepath.Join(t.TempDir(), "argv")
	code, stderr := popen(t, driver, lib, record, strings.Replace(serverCommand, xkbcomp, fake, 1))
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	b, err := os.ReadFile(record) //nolint:gosec // G304: a file in the test's own temporary folder
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		fake, "-w", "1", "-R/usr/share/X11/xkb", "-xkm", "-",
		"-em1", "The XKEYBOARD keymap compiler (xkbcomp) reports:",
		"-emp", "> ",
		"-eml", "Errors from xkbcomp are not fatal to the X server",
		"/tmp/server-99.xkm",
	}
	if got := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n"); !slices.Equal(got, want) {
		t.Errorf("xkbcomp got\n %q\nwant %q", got, want)
	}
}

// TestXkbexecRefuses: any other command, and any other execl, is refused
// with EACCES, and the child exits 127, as the server's Popen has it do;
// nothing runs.
func TestXkbexecRefuses(t *testing.T) {
	t.Parallel()
	fake := cc(t, "fakexkbcomp", nil, "testdata/fakexkbcomp.c")
	lib := buildXkbexec(t, fake)
	driver := cc(t, "popen", nil, "testdata/popen.c")
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	for name, cmd := range map[string]string{
		"a shell command":          "touch " + marker,
		"xkbcomp the wrong shape":  `"` + fake + `" -w 1`,
		"the image's xkbcomp path": serverCommand, // built with fake, so /usr/bin/xkbcomp is not its binary
		"a shell inside the shape": strings.Replace(strings.Replace(serverCommand, xkbcomp, fake, 1), `"> "`, `"$(touch `+marker+`)"`, 1),
	} {
		record := filepath.Join(dir, name)
		code, stderr := popen(t, driver, lib, record, cmd)
		if code != 127 || !strings.Contains(stderr, "execl: EACCES") {
			t.Errorf("%s: exit %d, stderr %q; want 127 and EACCES", name, code, stderr)
		}
		if _, err := os.Stat(record); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: xkbcomp ran", name)
		}
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Error("a shell ran")
	}
}

// checkHardening runs ./check-hardening.sh on lib.
func checkHardening(t *testing.T, lib string) result {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "./check-hardening.sh", lib) //nolint:gosec // G204: the script is this package's own, and the library the test's
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// TestHardeningPasses: the library as xkbexec.sh builds it passes.
func TestHardeningPasses(t *testing.T) {
	t.Parallel()
	r := checkHardening(t, buildXkbexec(t, xkbcomp))
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
}

// TestHardeningFails: each hardening the library must have, taken away
// in turn, fails the check with a line naming it.
func TestHardeningFails(t *testing.T) {
	t.Parallel()
	good := []string{
		"-O2", "-fPIC", "-shared", "-fvisibility=hidden", "-fstack-protector-strong",
		"-Wl,-z,relro", "-Wl,-z,now", "-Wl,-z,noexecstack",
	}
	without := func(flag string, add ...string) []string {
		return append(slices.DeleteFunc(slices.Clone(good), func(f string) bool { return f == flag }), add...)
	}
	sources := []string{"xkbexec/preload.c", "xkbexec/xkbcmd.c"}
	for _, c := range []struct {
		name  string
		flags []string
		want  string
	}{
		{"lazy binding", without("-Wl,-z,now", "-Wl,-z,lazy"), "BIND_NOW"},
		{"no RELRO", without("-Wl,-z,relro", "-Wl,-z,norelro"), "RELRO"},
		{"executable stack", without("-Wl,-z,noexecstack", "-Wl,-z,execstack"), "stack"},
		{"no stack protector", without("-fstack-protector-strong", "-fno-stack-protector"), "stack protector"},
		{"more exported", without("-fvisibility=hidden"), "exports"},
	} {
		lib := cc(t, "lib.so", c.flags, sources...)
		r := checkHardening(t, lib)
		if r.code == 0 || !strings.Contains(r.stderr, c.want) {
			t.Errorf("%s: exit %d, stderr %q; want a failure naming %s", c.name, r.code, r.stderr, c.want)
		}
	}
	// Not a shared library at all
	prog := cc(t, "prog", nil, "testdata/fakexkbcomp.c")
	if r := checkHardening(t, prog); r.code == 0 || !strings.Contains(r.stderr, "shared library") {
		t.Errorf("a program: exit %d, stderr %q", r.code, r.stderr)
	}
}

func TestHardeningUsage(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(t.Context(), "./check-hardening.sh")
	if b, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(b), "usage") {
		t.Errorf("no argument: %v %q", err, b)
	}
}
