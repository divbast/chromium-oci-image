// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package build tests closure.sh, which the Containerfile's closure stage
// runs, against image trees laid out as fixtures, and sees each way it can
// fail fail.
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

// result is how the script ended.
type result struct {
	code           int
	stdout, stderr string
}

// errorLines returns the ERROR lines the script printed.
func (r result) errorLines() []string {
	var lines []string
	for line := range strings.Lines(r.stderr) {
		if strings.HasPrefix(line, "ERROR: ") {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines
}

// closure runs ./closure.sh with args, with the host's PATH alone.
func closure(t *testing.T, args ...string) result {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "./closure.sh", args...) //nolint:gosec // G204: the script is this package's own, and the arguments the test's
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if _, ok := errors.AsType[*exec.ExitError](err); !ok {
			t.Fatalf("closure.sh: %v", err)
		}
	}
	return result{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
}

// pkg is one package in a fixture tree: its status.d entry's fields, and
// the files its list names, each with its content, "/" for a directory
// and "-> target" for a link. A file whose content is "missing" is
// listed but not in the tree.
type pkg struct {
	name, entry string
	files       map[string]string
	listName    string
}

// tree lays out an image tree under root: each package's status.d entry
// and info list, and its files.
func tree(t *testing.T, root string, pkgs ...pkg) {
	t.Helper()
	for _, p := range pkgs {
		write(t, filepath.Join(root, "var", "lib", "dpkg", "status.d", p.name), p.entry)
		paths := slicesSorted(p.files)
		var list strings.Builder
		for _, path := range paths {
			list.WriteString(path + "\n")
			content := p.files[path]
			full := filepath.Join(root, path)
			switch {
			case content == "missing":
			case content == "/":
				if err := os.MkdirAll(full, 0o750); err != nil {
					t.Fatal(err)
				}
			case strings.HasPrefix(content, "-> "):
				if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(strings.TrimPrefix(content, "-> "), full); err != nil {
					t.Fatal(err)
				}
			default:
				write(t, full, content)
			}
		}
		listName := p.listName
		if listName == "" {
			listName = p.name + ".list"
		}
		write(t, filepath.Join(root, "var", "lib", "dpkg", "info", listName), list.String())
	}
	if err := os.MkdirAll(filepath.Join(root, "var", "lib", "dpkg", "info"), 0o750); err != nil {
		t.Fatal(err)
	}
}

func slicesSorted(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// base lays out a base image's status.d holding libc6, which provides
// libc-virtual, and returns the directory.
func base(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "status.d")
	write(t, filepath.Join(dir, "libc6"), "Package: libc6\nVersion: 2.41-1\nProvides: libc-virtual\n")
	return dir
}

// fixture is a source tree with a browser package that needs, by
// Pre-Depends and Depends, libc6 from the base, a choice whose first
// half neither has, a virtual package another provides, and a library
// with an arch-qualified list. The top-level /lib links to usr/lib.
func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "usr", "lib"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("usr/lib", filepath.Join(root, "lib")); err != nil {
		t.Fatal(err)
	}
	tree(t, root,
		pkg{name: "browser", entry: "Package: browser\nVersion: 1.0-1\nPre-Depends: libc6 (>= 2.38)\n" +
			"Depends: absent | libfoo1 (>= 1),\n libbar-virtual, libc-virtual\n", files: map[string]string{
			"/.":                                "/",
			"/usr":                              "/",
			"/usr/lib/browser":                  "/",
			"/usr/lib/browser/browser":          "binary",
			"/usr/bin/browser":                  "-> ../lib/browser/browser",
			"/usr/share/doc/browser/copyright":  "licence",
			"/usr/share/doc/browser/changelog":  "missing",
			"/usr/share/locale/de/browser.mo":   "missing",
			"/usr/share/man/man1/browser.1.gz":  "manual",
			"/usr/share/lintian/overrides/brow": "override",
		}},
		pkg{name: "libfoo1", entry: "Package: libfoo1\nVersion: 2.0-1\nDepends: libc6\n", listName: "libfoo1:arm64.list", files: map[string]string{
			"/lib/libfoo.so.1": "foo",
		}},
		pkg{name: "libbar", entry: "Package: libbar\nVersion: 3.0-1\nProvides: libbar-virtual (= 3.0)\n", files: map[string]string{
			"/usr/lib/libbar.so.3": "bar",
		}},
		pkg{name: "unrelated", entry: "Package: unrelated\nVersion: 9\n", files: map[string]string{
			"/usr/lib/unrelated.so": "no",
		}},
	)
	write(t, filepath.Join(root, "var", "lib", "dpkg", "info", "browser.md5sums"), "abc  usr/lib/browser/browser\n")
	write(t, filepath.Join(root, "var", "lib", "dpkg", "info", "browser.postinst"), "#!/bin/sh\n")
	write(t, filepath.Join(root, "var", "lib", "dpkg", "info", "libfoo1:arm64.md5sums"), "def  usr/lib/libfoo.so.1\n")
	write(t, filepath.Join(root, "var", "lib", "dpkg", "info", "unrelated.md5sums"), "no\n")
	return root
}

// TestClosureCopies copies the browser's closure, and checks what it
// copied, where, and what it left out.
func TestClosureCopies(t *testing.T) {
	t.Parallel()
	src := fixture(t)
	out := filepath.Join(t.TempDir(), "out")
	lists := filepath.Join(t.TempDir(), "lists")
	r := closure(t, src, base(t), out, lists, "browser")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if want := "browser 1.0-1\nlibbar 3.0-1\nlibfoo1 2.0-1\n"; r.stdout != want {
		t.Errorf("stdout %q, want %q", r.stdout, want)
	}
	for path, want := range map[string]string{
		"usr/lib/browser/browser":                 "binary",
		"usr/share/doc/browser/copyright":         "licence",
		"usr/lib/libfoo.so.1":                     "foo",
		"usr/lib/libbar.so.3":                     "bar",
		"var/lib/dpkg/status.d/browser":           "Package: browser\nVersion: 1.0-1\nPre-Depends: libc6 (>= 2.38)\nDepends: absent | libfoo1 (>= 1),\n libbar-virtual, libc-virtual\n",
		"var/lib/dpkg/status.d/libfoo1":           "Package: libfoo1\nVersion: 2.0-1\nDepends: libc6\n",
		"var/lib/dpkg/status.d/libbar":            "Package: libbar\nVersion: 3.0-1\nProvides: libbar-virtual (= 3.0)\n",
		"usr/share/man/man1/browser.1.gz":         "",
		"usr/share/lintian/overrides/brow":        "",
		"usr/lib/unrelated.so":                    "",
		"var/lib/dpkg/status.d/browser.md5sums":   "abc  usr/lib/browser/browser\n",
		"var/lib/dpkg/status.d/libfoo1.md5sums":   "def  usr/lib/libfoo.so.1\n",
		"var/lib/dpkg/status.d/libbar.md5sums":    "",
		"var/lib/dpkg/status.d/unrelated.md5sums": "",
		"var/lib/dpkg/info/browser.md5sums":       "",
		"var/lib/dpkg/info/browser.postinst":      "",
		"var/lib/dpkg/status.d/libc6":             "",
		"var/lib/dpkg/status.d/unrelated":         "",
		"lib":                                     "",
	} {
		got, err := os.ReadFile(filepath.Join(out, path)) //nolint:gosec // G304: a path under the test's own temporary directory
		switch {
		case want == "" && err == nil:
			t.Errorf("%s was copied, and should not be", path)
		case want == "" && errors.Is(err, os.ErrNotExist):
		case err != nil:
			t.Errorf("%s: %v", path, err)
		case string(got) != want:
			t.Errorf("%s holds %q, want %q", path, got, want)
		}
	}
	if target, err := os.Readlink(filepath.Join(out, "usr", "bin", "browser")); err != nil || target != "../lib/browser/browser" {
		t.Errorf("usr/bin/browser: link to %q, %v", target, err)
	}
	if fi, err := os.Lstat(filepath.Join(out, "lib")); err == nil {
		t.Errorf("out holds /lib, as %s, where the base has a link", fi.Mode())
	}
	for name, want := range map[string]string{
		"browser": "/usr/bin/browser\n/usr/lib/browser/browser\n/usr/share/doc/browser/copyright\n",
		"libfoo1": "/usr/lib/libfoo.so.1\n",
		"libbar":  "/usr/lib/libbar.so.3\n",
	} {
		got, err := os.ReadFile(filepath.Join(lists, name)) //nolint:gosec // G304: a path under the test's own temporary directory
		if err != nil || string(got) != want {
			t.Errorf("lists/%s holds %q, %v; want %q", name, got, err, want)
		}
	}
	if entries, err := os.ReadDir(lists); err != nil || len(entries) != 3 {
		t.Errorf("lists holds %d entries, %v; want one per package copied", len(entries), err)
	}
}

// TestClosureFails sees each fault fail the run, with its ERROR line,
// and nothing copied.
func TestClosureFails(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		extra []pkg
		roots []string
		want  string
	}{
		{name: "a root the base ships", roots: []string{"libc6"}, want: "libc6 is one the base image already ships"},
		{name: "a root the source does not have", roots: []string{"nope"}, want: "nope is not a package"},
		{name: "a need neither has", roots: []string{"needy"}, extra: []pkg{{
			name: "needy", entry: "Package: needy\nVersion: 1\nDepends: ghost | phantom (>= 2)\n",
			files: map[string]string{"/usr/lib/needy": "x"},
		}}, want: "needy needs ghost | phantom (>= 2), which neither"},
		{name: "a listed file the source does not have", roots: []string{"gone"}, extra: []pkg{{
			name: "gone", entry: "Package: gone\nVersion: 1\n",
			files: map[string]string{"/usr/lib/gone.so": "missing"},
		}}, want: "gone lists /usr/lib/gone.so, which"},
		{name: "a path that climbs", roots: []string{"climb"}, extra: []pkg{{
			name: "climb", entry: "Package: climb\nVersion: 1\n",
			files: map[string]string{"/usr/../etc/passwd": "missing"},
		}}, want: "climb lists /usr/../etc/passwd, which is not a plain absolute path"},
		{name: "a relative path", roots: []string{"rel"}, extra: []pkg{{
			name: "rel", entry: "Package: rel\nVersion: 1\n",
			files: map[string]string{"usr/lib/rel": "missing"},
		}}, want: "rel lists usr/lib/rel, which is not a plain absolute path"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			src := fixture(t)
			tree(t, src, c.extra...)
			out := filepath.Join(t.TempDir(), "out")
			r := closure(t, slices.Concat([]string{src, base(t), out, filepath.Join(t.TempDir(), "lists")}, c.roots)...)
			lines := r.errorLines()
			if r.code != 1 || len(lines) != 1 || !strings.Contains(lines[0], c.want) {
				t.Errorf("exit %d, ERROR lines %q, want one naming %q", r.code, lines, c.want)
			}
			if r.stdout != "" {
				t.Errorf("stdout %q, want none", r.stdout)
			}
			if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("out was made: %v", err)
			}
		})
	}
}

// TestClosureNoList fails a package the source lists no files for.
func TestClosureNoList(t *testing.T) {
	t.Parallel()
	src := fixture(t)
	if err := os.Remove(filepath.Join(src, "var", "lib", "dpkg", "info", "libbar.list")); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	r := closure(t, src, base(t), out, filepath.Join(t.TempDir(), "lists"), "browser")
	lines := r.errorLines()
	if r.code != 1 || len(lines) != 1 || !strings.Contains(lines[0], "lists no files for libbar") {
		t.Errorf("exit %d, ERROR lines %q", r.code, lines)
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("out was made: %v", err)
	}
}

// TestClosureUsage refuses too few arguments, and a source that is no
// image tree.
func TestClosureUsage(t *testing.T) {
	t.Parallel()
	if r := closure(t, "a", "b", "c", "d"); r.code != 2 || !strings.Contains(r.stderr, "usage") {
		t.Errorf("four arguments: exit %d, %q", r.code, r.stderr)
	}
	empty := t.TempDir()
	if r := closure(t, empty, base(t), filepath.Join(empty, "out"), filepath.Join(empty, "lists"), "browser"); r.code != 1 || len(r.errorLines()) != 1 {
		t.Errorf("no image tree: exit %d, %q", r.code, r.stderr)
	}
}
