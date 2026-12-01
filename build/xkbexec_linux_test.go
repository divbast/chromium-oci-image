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

// popen runs cmd as the X server's Popen does, or with the execl call
// mode names (see testdata/popen.c), with lib preloaded, and returns the
// code and what the child printed.
func popen(t *testing.T, driver, lib, mode, cmd string) (code int, stderr string) {
	t.Helper()
	c := exec.CommandContext(t.Context(), driver, mode, cmd) //nolint:gosec // G204: the test's own fixture, given the test's own commands
	c.Env = []string{"LD_PRELOAD=" + lib, "DIVBAST_TEST=1"}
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

// preloadFixtures builds the fake xkbcomp, the library running it, and
// the Popen stand-in, and returns them with the file the fake records
// itself in.
func preloadFixtures(t *testing.T) (fake, lib, driver, record string) {
	t.Helper()
	fake = cc(t, "fakexkbcomp", nil, "testdata/fakexkbcomp.c")
	return fake, buildXkbexec(t, fake), cc(t, "popen", nil, "testdata/popen.c"), fake + ".out"
}

// TestXkbexecRunsXkbcomp: preloaded into a process that runs the X
// server's keymap command through execl("/bin/sh", ...), the library
// runs xkbcomp itself, with the argv a shell would have given it and an
// empty environment, so LD_PRELOAD goes no further; and no shell runs.
func TestXkbexecRunsXkbcomp(t *testing.T) {
	t.Parallel()
	fake, lib, driver, record := preloadFixtures(t)
	code, stderr := popen(t, driver, lib, "sh", strings.Replace(serverCommand, xkbcomp, fake, 1))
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
		"--env--",
	}
	if got := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n"); !slices.Equal(got, want) {
		t.Errorf("xkbcomp got\n %q\nwant %q (its argv, then its environment, empty)", got, want)
	}
}

// TestXkbexecRefuses: any other command, and any other execl, is refused
// with EACCES, and the child exits 127, as the server's Popen has it do;
// nothing runs.
func TestXkbexecRefuses(t *testing.T) {
	t.Parallel()
	fake, lib, driver, record := preloadFixtures(t)
	marker := filepath.Join(t.TempDir(), "ran")
	valid := strings.Replace(serverCommand, xkbcomp, fake, 1)
	for _, c := range []struct{ name, mode, cmd string }{
		{"a shell command", "sh", "touch " + marker},
		{"xkbcomp the wrong shape", "sh", `"` + fake + `" -w 1`},
		{"the image's xkbcomp path", "sh", serverCommand}, // built with fake, so /usr/bin/xkbcomp is not its binary
		{"a shell inside the shape", "sh", strings.Replace(valid, `"> "`, `"$(touch `+marker+`)"`, 1)},
		{"another path, a valid command", "path", valid},
		{"another argv[0], a valid command", "argv0", valid},
		{"another flag, a valid command", "flag", valid},
		{"five arguments, a valid command", "five", valid},
	} {
		code, stderr := popen(t, driver, lib, c.mode, c.cmd)
		if code != 127 || !strings.Contains(stderr, "execl: EACCES") {
			t.Errorf("%s: exit %d, stderr %q; want 127 and EACCES", c.name, code, stderr)
		}
		if _, err := os.Stat(record); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: xkbcomp ran", c.name)
		}
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Error("a shell ran")
	}
	// The same valid command, called as the server calls it, runs
	if code, stderr := popen(t, driver, lib, "sh", valid); code != 0 {
		t.Errorf("the valid command: exit %d, stderr %q", code, stderr)
	}
	if _, err := os.Stat(record); err != nil {
		t.Errorf("the valid command did not run xkbcomp: %v", err)
	}
}

// checkExecl runs ./check-execl.sh on xvfb.
func checkExecl(t *testing.T, xvfb string) result {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "./check-execl.sh", xvfb) //nolint:gosec // G204: the script is this package's own, and the binary the test's
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// TestCheckExecl: a binary that imports execl from the C library passes;
// one that does not fails, with a line saying the keymap library would be
// bypassed.
func TestCheckExecl(t *testing.T) {
	t.Parallel()
	if r := checkExecl(t, cc(t, "uses", nil, "testdata/popen.c")); r.code != 0 {
		t.Errorf("a binary calling execl: exit %d, stderr %q", r.code, r.stderr)
	}
	r := checkExecl(t, cc(t, "unused", nil, "testdata/fakexkbcomp.c"))
	if r.code == 0 || !strings.Contains(r.stderr, "bypassed") {
		t.Errorf("a binary not calling execl: exit %d, stderr %q", r.code, r.stderr)
	}
	if b, err := exec.CommandContext(t.Context(), "./check-execl.sh").CombinedOutput(); err == nil || !strings.Contains(string(b), "usage") {
		t.Errorf("no argument: %v %q", err, b)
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
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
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
