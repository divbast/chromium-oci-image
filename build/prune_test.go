// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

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

// prune runs ./prune.sh with args, tracing through testdata/trace.sh.
func prune(t *testing.T, args ...string) result {
	t.Helper()
	tracer, err := filepath.Abs(filepath.Join("testdata", "trace.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "./prune.sh", args...) //nolint:gosec // G204: the script is this package's own, and the arguments the test's
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TRACE=" + tracer}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if _, ok := errors.AsType[*exec.ExitError](err); !ok {
			t.Fatalf("prune.sh: %v", err)
		}
	}
	return result{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
}

// image is a fixture for prune.sh: the trees and lists, and what each
// file loads.
type image struct {
	check, out, lists string
}

// layout lays out an image whose packages are:
//
//   - app: /usr/bin/app, which loads libfoo and the runtime's libc;
//   - libfoo1: libfoo, which loads libbar, and a plugin, which loads
//     libgpu;
//   - libbar0, loaded by libfoo; libgpu1, loaded only by the plugin;
//   - data: a data file nothing loads; tool: a binary nothing runs,
//     which loads libunused0's library;
//   - shared: a file tool lists too.
//
// /lib links to usr/lib, as on a merged-/usr system, and the tracer
// names libfoo by its /lib path.
func layout(t *testing.T) image {
	t.Helper()
	root := t.TempDir()
	img := image{filepath.Join(root, "check"), filepath.Join(root, "out"), filepath.Join(root, "lists")}
	pkgs := map[string][]string{
		"app":        {"/usr/bin/app", "/usr/share/app/shared"},
		"libfoo1":    {"/usr/lib/libfoo.so.1", "/usr/lib/foo/plugin.so"},
		"libbar0":    {"/usr/lib/libbar.so.0"},
		"libgpu1":    {"/usr/lib/libgpu.so.1"},
		"data":       {"/usr/share/data/file"},
		"tool":       {"/usr/bin/tool", "/usr/share/app/shared"},
		"libunused0": {"/usr/lib/libunused.so.0"},
	}
	for pkg, files := range pkgs {
		write(t, filepath.Join(img.lists, pkg), strings.Join(files, "\n")+"\n")
		write(t, filepath.Join(img.out, "var", "lib", "dpkg", "status.d", pkg), "Package: "+pkg+"\n")
		write(t, filepath.Join(img.out, "var", "lib", "dpkg", "status.d", pkg+".md5sums"), pkg+"\n")
		for _, f := range files {
			write(t, filepath.Join(img.out, f), pkg)
			write(t, filepath.Join(img.check, f), pkg)
		}
	}
	write(t, filepath.Join(img.check, "usr", "lib", "libc.so.6"), "runtime")
	if err := os.Symlink("usr/lib", filepath.Join(img.check, "lib")); err != nil {
		t.Fatal(err)
	}
	for file, libs := range map[string]string{
		"/usr/bin/app":           "/lib/libfoo.so.1\n/usr/lib/libc.so.6\n/usr/lib/libbar.so.0\n",
		"/usr/lib/libfoo.so.1":   "/usr/lib/libbar.so.0\n/usr/lib/libc.so.6\n",
		"/usr/lib/foo/plugin.so": "/usr/lib/libgpu.so.1\n",
		"/usr/bin/tool":          "/usr/lib/libunused.so.0\n",
	} {
		write(t, filepath.Join(img.check, ".trace", file), libs)
	}
	return img
}

// exists reports whether path is in the tree at root.
func exists(root, path string) bool {
	_, err := os.Lstat(filepath.Join(root, path))
	return err == nil
}

// TestPruneKeepsWhatLoads keeps app and the data, the libraries app
// loads, and the one the plugin loads, and drops the rest, files and
// status.d entries alike, but for a file a kept package lists too.
func TestPruneKeepsWhatLoads(t *testing.T) {
	t.Parallel()
	img := layout(t)
	r := prune(t, img.check, img.out, img.lists, "app", "data")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	want := "keep app\nkeep data\ndrop libunused0\nkeep libbar0\nkeep libfoo1\nkeep libgpu1\ndrop tool\n"
	if got := sortedLines(r.stdout); got != sortedLines(want) {
		t.Errorf("stdout:\n%s\nwant:\n%s", got, sortedLines(want))
	}
	for path, want := range map[string]bool{
		"/usr/bin/app":                              true,
		"/usr/share/app/shared":                     true,
		"/usr/lib/libfoo.so.1":                      true,
		"/usr/lib/foo/plugin.so":                    true,
		"/usr/lib/libgpu.so.1":                      true,
		"/usr/share/data/file":                      true,
		"/var/lib/dpkg/status.d/libgpu1":            true,
		"/usr/bin/tool":                             false,
		"/usr/lib/libunused.so.0":                   false,
		"/var/lib/dpkg/status.d/tool":               false,
		"/var/lib/dpkg/status.d/libunused0":         false,
		"/var/lib/dpkg/status.d/app":                true,
		"/var/lib/dpkg/status.d/app.md5sums":        true,
		"/var/lib/dpkg/status.d/libgpu1.md5sums":    true,
		"/var/lib/dpkg/status.d/tool.md5sums":       false,
		"/var/lib/dpkg/status.d/libunused0.md5sums": false,
		"/usr/share/data":                           true,
		"/usr/bin":                                  true,
	} {
		if got := exists(img.out, path); got != want {
			t.Errorf("%s there: %v, want %v", path, got, want)
		}
	}
}

// TestPruneWithout deletes a file named after -x, and follows none of
// its libraries.
func TestPruneWithout(t *testing.T) {
	t.Parallel()
	img := layout(t)
	r := prune(t, img.check, img.out, img.lists, "-x", "/usr/lib/foo/plugin.so", "app")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if !strings.Contains(r.stdout, "drop libgpu1\n") || !strings.Contains(r.stdout, "keep libfoo1\n") {
		t.Errorf("stdout %q, want libgpu1 dropped and libfoo1 kept", r.stdout)
	}
	if exists(img.out, "/usr/lib/foo/plugin.so") || exists(img.out, "/usr/lib/libgpu.so.1") {
		t.Error("the plugin or libgpu is still there")
	}
	if !exists(img.out, "/usr/lib/libfoo.so.1") {
		t.Error("libfoo went with its plugin")
	}
}

// TestPruneFails sees each fault fail the run, with its ERROR line, and
// nothing deleted.
func TestPruneFails(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, img image)
		args  []string
		want  string
	}{
		{name: "a package with no list", args: []string{"app", "nope"}, want: "nope is not a package"},
		{name: "a library the loader cannot find", setup: func(t *testing.T, img image) {
			t.Helper()
			write(t, filepath.Join(img.check, ".trace", "usr", "bin", "app"), "libgone.so.2 not found\n")
		}, args: []string{"app"}, want: "/usr/bin/app, of app, needs libgone.so.2, which the loader cannot find"},
		{name: "a library no package lists", setup: func(t *testing.T, img image) {
			t.Helper()
			write(t, filepath.Join(img.out, "usr", "lib", "libstray.so"), "stray")
			write(t, filepath.Join(img.check, ".trace", "usr", "bin", "app"), "/usr/lib/libstray.so\n")
		}, args: []string{"app"}, want: "loads /usr/lib/libstray.so, which no package lists"},
		{name: "a file the loader fails on", setup: func(t *testing.T, img image) {
			t.Helper()
			write(t, filepath.Join(img.check, ".trace-fails"), "/usr/bin/app\n")
		}, args: []string{"app"}, want: "/usr/bin/app, of app: the loader failed on it"},
		{name: "-x of a file no package lists", args: []string{"-x", "/usr/lib/none.so", "app"}, want: "/usr/lib/none.so, after -x, is not a file any package lists"},
		{name: "-x of a file of a dropped package", args: []string{"-x", "/usr/bin/tool", "app"}, want: "/usr/bin/tool, after -x, belongs to no package kept"},
		{name: "-x of a library a kept file loads", args: []string{"-x", "/usr/lib/libbar.so.0", "app"}, want: "loads /usr/lib/libbar.so.0, which -x deletes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			img := layout(t)
			if c.setup != nil {
				c.setup(t, img)
			}
			r := prune(t, slices.Concat([]string{img.check, img.out, img.lists}, c.args)...)
			lines := r.errorLines()
			if r.code != 1 || len(lines) == 0 || !strings.Contains(strings.Join(lines, "\n"), c.want) {
				t.Errorf("exit %d, ERROR lines %q, want one naming %q", r.code, lines, c.want)
			}
			if r.stdout != "" {
				t.Errorf("stdout %q, want none", r.stdout)
			}
			for _, path := range []string{"/usr/bin/tool", "/usr/lib/libunused.so.0", "/usr/lib/libbar.so.0", "/var/lib/dpkg/status.d/tool"} {
				if !exists(img.out, path) {
					t.Errorf("%s was deleted", path)
				}
			}
		})
	}
}

// TestPruneReadsAllOfReadelf runs prune.sh's own trace, through a
// stand-in readelf that writes far more than a pipe holds after a file's
// NEEDED entry, and a stand-in chroot. A check that stopped reading at
// the first match would leave readelf to die writing, the pipeline would
// fail under pipefail, and the file, taken for one that needs nothing,
// would keep none of its libraries.
func TestPruneReadsAllOfReadelf(t *testing.T) {
	t.Parallel()
	img := layout(t)
	// app alone is an ELF file
	write(t, filepath.Join(img.check, "usr", "bin", "app"), "\x7fELF app")
	stubs, err := filepath.Abs(filepath.Join("testdata", "stubs"))
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		cmd := exec.CommandContext(t.Context(), "./prune.sh", img.check, img.out, img.lists, "app") //nolint:gosec // G204: the script is this package's own, and the arguments the test's
		cmd.Env = []string{"PATH=" + stubs + string(os.PathListSeparator) + os.Getenv("PATH")}
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("prune.sh: %v\n%s", err, stderr.String())
		}
		if !strings.Contains(stdout.String(), "keep libfoo1\n") {
			t.Fatalf("app's library was not kept:\n%s", stdout.String())
		}
		// A second run would find libfoo gone, so the next starts afresh
		img = layout(t)
		write(t, filepath.Join(img.check, "usr", "bin", "app"), "\x7fELF app")
	}
}

// TestPruneUsage refuses too few arguments, a -x with no file, and a run
// with no package.
func TestPruneUsage(t *testing.T) {
	t.Parallel()
	img := layout(t)
	for _, args := range [][]string{
		{img.check, img.out, img.lists},
		{img.check, img.out, img.lists, "-x"},
		{img.check, img.out, img.lists, "-x", "/usr/bin/tool"},
	} {
		if r := prune(t, args...); r.code != 2 || !strings.Contains(r.stderr, "usage") {
			t.Errorf("%q: exit %d, %q", args[3:], r.code, r.stderr)
		}
	}
	if r := prune(t, img.check, filepath.Join(img.out, "nope"), img.lists, "app"); r.code != 1 || len(r.errorLines()) != 1 {
		t.Errorf("no OUT: exit %d, %q", r.code, r.stderr)
	}
}

// sortedLines returns s's lines sorted.
func sortedLines(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}
