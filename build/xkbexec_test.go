// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package build

import (
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// xkbcomp is the binary the X server names, as the image ships it.
const xkbcomp = "/usr/bin/xkbcomp"

// serverCommand is the command the X server's keymap compile hands
// /bin/sh, exactly as xkb/ddxLoad.c's RunXkbComp builds it for display 99.
const serverCommand = `"/usr/bin/xkbcomp" -w 1 "-R/usr/share/X11/xkb" -xkm "-" ` +
	`-em1 "The XKEYBOARD keymap compiler (xkbcomp) reports:" -emp "> " ` +
	`-eml "Errors from xkbcomp are not fatal to the X server" "/tmp/server-99.xkm"`

// cc compiles sources, relative to this package, into a binary in a
// folder of the test's own, with the flags given first.
func cc(t *testing.T, name string, flags []string, sources ...string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), name)
	args := slices.Concat([]string{"-std=c11", "-Wall", "-Wextra", "-Werror", "-o", out}, flags, sources)
	if b, err := exec.CommandContext(t.Context(), "cc", args...).CombinedOutput(); err != nil { //nolint:gosec // G204: cc, on the package's own sources and the test's own flags
		t.Fatalf("cc %q: %v\n%s", args, err, b)
	}
	return out
}

// parse runs the parser on cmd, through the test driver, and returns the
// argv it gives, or ok false when it refuses cmd.
func parse(t *testing.T, driver, cmd string) (argv []string, ok bool) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), driver, xkbcomp, cmd).Output() //nolint:gosec // G204: the test's own driver, given the test's own commands
	var exit *exec.ExitError
	switch {
	case err == nil:
		return strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"), true
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return nil, false
	}
	t.Fatalf("the driver failed on %q: %v", cmd, err)
	return nil, false
}

func xkbDriver(t *testing.T) string {
	t.Helper()
	return cc(t, "driver", nil, "testdata/xkbcmd_driver.c", "xkbexec/xkbcmd.c")
}

// TestXkbcmdParsesServerCommand: the server's own command splits as
// /bin/sh would split it, into the argv xkbcomp gets.
func TestXkbcmdParsesServerCommand(t *testing.T) {
	t.Parallel()
	driver := xkbDriver(t)
	want := []string{
		xkbcomp, "-w", "1", "-R/usr/share/X11/xkb", "-xkm", "-",
		"-em1", "The XKEYBOARD keymap compiler (xkbcomp) reports:",
		"-emp", "> ",
		"-eml", "Errors from xkbcomp are not fatal to the X server",
		"/tmp/server-99.xkm",
	}
	for _, c := range []struct{ name, cmd string }{
		{"as built", serverCommand},
		{"warning level 10", strings.Replace(serverCommand, "-w 1 ", "-w 10 ", 1)},
		{"output in XKM_OUTPUT_DIR", strings.Replace(serverCommand, `"/tmp/server-99.xkm"`, `"/var/lib/xkb/server-99.xkm"`, 1)},
		{"another -xkbdir", strings.Replace(serverCommand, `"-R/usr/share/X11/xkb"`, `"-R/opt/xkb"`, 1)},
	} {
		got, ok := parse(t, driver, c.cmd)
		if !ok {
			t.Errorf("%s: refused %q", c.name, c.cmd)
			continue
		}
		w := slices.Clone(want)
		switch c.name {
		case "warning level 10":
			w[2] = "10"
		case "output in XKM_OUTPUT_DIR":
			w[12] = "/var/lib/xkb/server-99.xkm"
		case "another -xkbdir":
			w[3] = "-R/opt/xkb"
		}
		if !slices.Equal(got, w) {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, w)
		}
	}
}

// TestXkbcmdRefuses: anything but that command's exact shape is refused,
// whatever a shell would have made of it.
func TestXkbcmdRefuses(t *testing.T) {
	t.Parallel()
	driver := xkbDriver(t)
	r := func(old, replacement string) string { return strings.Replace(serverCommand, old, replacement, 1) }
	for name, cmd := range map[string]string{
		"empty":                  "",
		"another command":        "rm -rf /tmp",
		"a shell":                `"/bin/sh" -c "id"`,
		"another binary":         r(`"/usr/bin/xkbcomp"`, `"/usr/bin/xkbcompx"`),
		"binary unquoted":        r(`"/usr/bin/xkbcomp"`, `/tmp/xkbcomp`),
		"warning level 0":        r("-w 1 ", "-w 0 "),
		"warning level 11":       r("-w 1 ", "-w 11 "),
		"warning level not a nr": r("-w 1 ", "-w x "),
		"no -R":                  r(`"-R/usr/share/X11/xkb"`, `"/usr/share/X11/xkb"`),
		"relative -R":            r(`"-R/usr/share/X11/xkb"`, `"-Rxkb"`),
		"xkm not stdin":          r(`-xkm "-"`, `-xkm "/etc/passwd"`),
		"flag moved":             r("-em1 ", "-emq "),
		"output elsewhere":       r(`"/tmp/server-99.xkm"`, `"/etc/server-99.xkm"`),
		"output climbs":          r(`"/tmp/server-99.xkm"`, `"/tmp/../etc/server-99.xkm"`),
		"output not a display":   r(`"/tmp/server-99.xkm"`, `"/tmp/server-x.xkm"`),
		"output not .xkm":        r(`"/tmp/server-99.xkm"`, `"/tmp/server-99.xkb"`),
		"one word more":          serverCommand + ` "x"`,
		"one word fewer":         strings.TrimSuffix(serverCommand, ` "/tmp/server-99.xkm"`),
		"two spaces":             r("-w 1", "-w  1"),
		"leading space":          " " + serverCommand,
		"trailing space":         serverCommand + " ",
		"a tab":                  r("-w 1", "-w\t1"),
		"a newline":              r("-w 1", "-w\n1"),
		"unterminated quote":     strings.TrimSuffix(serverCommand, `"`),
		"quote mid-word":         r(`"-R/usr/share/X11/xkb"`, `-R"/usr/share/X11/xkb"`),
		"word after a quote":     r(`"> " `, `"> "x `),
		"command substitution":   r(`"> "`, `"$(id)"`),
		"variable":               r(`"> "`, `"$HOME"`),
		"backquote":              r(`"> "`, "\"`id`\""),
		"backslash":              r(`"> "`, `"\" "`),
		"single quote bare":      r("-w 1", "-w '1'"),
		"semicolon bare":         r("-w 1", "-w 1;id"),
		"pipe bare":              r("-xkm", "-xkm|id"),
		"redirection bare":       r("-xkm", "-xkm>x"),
		"too long":               r(`"> "`, `"`+strings.Repeat("a", 9000)+`"`),
	} {
		if got, ok := parse(t, driver, cmd); ok {
			t.Errorf("%s: accepted %q as %q", name, cmd, got)
		}
	}
}
