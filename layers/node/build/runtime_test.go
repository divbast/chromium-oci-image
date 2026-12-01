// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// vendoredMod is a module whose libraries the image keeps in a folder of
// its own, vendored, as seerr-oci-image keeps the libvips carrier's.
const vendoredMod = "node_modules/.pnpm/vendored@1.0.0/node_modules/vendored/build/Release/vendored.node"

// The loader's listing for each of the two modules, by the module's path
// under /app: bcrypt's as the runtime's loader printed it in
// seerr-oci-image's tree, and the vendored module's of the same shape.
var listings = map[string]string{
	bcryptMod:   "list-bcrypt.txt",
	vendoredMod: "list-vendored.txt",
}

// vendored is the folder outside the runtime's own that the vendored
// module's listing loads libraries from, which check-runtime is told to
// allow.
const vendored = "/usr/local/lib/vendored"

// recorded is testdata/runtime's file name.
func recorded(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "runtime", name)) //nolint:gosec // G304: the test's own testdata
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// elfMagic is the first line of every module runtimeTree writes: ELF's
// magic, by which check-runtime knows a module, whatever its name.
const elfMagic = "\x7fELF\n"

// runtimeTree writes a tree as the image's filesystem holds it, for the
// stubs in testdata/runtime/stubs: /usr/bin/node holding what readelf
// -lW printed for DHI's node, and each module under /app, after ELF's
// magic, holding what the runtime's loader listed for it, with edit
// applied, by the module's path, and a script beside them, which is no
// module. It returns the tree's path.
func runtimeTree(t *testing.T, edit func(lists map[string]string)) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "app"), 0o750); err != nil {
		t.Fatal(err)
	}
	write(t, under(root, "usr/bin/node"), recorded(t, "node-lW.txt"))
	lists := map[string]string{}
	for mod, name := range listings {
		lists[mod] = recorded(t, name)
	}
	edit(lists)
	for mod, list := range lists {
		write(t, under(root, "app/"+mod), elfMagic+list)
	}
	write(t, under(root, "app/server.js"), "module.exports = {};\n")
	return root
}

// checkRuntime runs ./check-runtime.sh with args, with the stubs in
// testdata/runtime/stubs found as readelf and chroot before the host's
// own tools.
func checkRuntime(t *testing.T, args ...string) result {
	t.Helper()
	bin := t.TempDir()
	for _, tool := range []string{"readelf", "chroot"} {
		stub, err := filepath.Abs(filepath.Join("testdata", "runtime", "stubs", tool+".sh"))
		if err != nil {
			t.Fatal(err)
		}
		link(t, stub, filepath.Join(bin, tool))
	}
	return run(t, "check-runtime", bin+string(os.PathListSeparator)+os.Getenv("PATH"), args...)
}

// TestCheckRuntimePasses checks the image's tree passes, bcrypt loading
// the runtime's libraries and the vendored module its own too, from the
// folder it is told to allow; as it does with an empty line in a listing,
// which names nothing.
func TestCheckRuntimePasses(t *testing.T) {
	t.Parallel()
	r := checkRuntime(t, runtimeTree(t, func(l map[string]string) {
		l[bcryptMod] = strings.Replace(l[bcryptMod], "\n", "\n\n", 1)
	}), vendored)
	if r.code != 0 {
		t.Fatalf("exit %d, want 0; stderr:\n%s", r.code, r.stderr)
	}
	for _, want := range []string{
		"/app/" + bcryptMod + " loads 4 libraries, from /lib/aarch64-linux-gnu",
		"/app/" + vendoredMod + " loads 7 libraries, from /usr/local/lib/vendored /lib/aarch64-linux-gnu",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout does not say %q:\n%s", want, r.stdout)
		}
	}
}

// TestCheckRuntime checks a module the loader cannot load, as one that
// needs a library the image does not ship, or that finds one outside the
// runtime's directories and those it is told to allow, or one the loader
// lists a line for that names no library found, fails; that an ELF file
// is a module whatever its name, and a file that is not ELF none,
// whatever its name; and that a tree with no module, or a node that names
// no loader, fails.
func TestCheckRuntime(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		edit func(map[string]string)
		dirs []string
		want string
	}{
		// What the loader prints for a library the image does not ship
		"a library not shipped": {
			edit: func(l map[string]string) {
				l[vendoredMod] = "exit 127\n/app/" + vendoredMod + ": error while loading shared libraries: libzstd.so.1: cannot open shared object file: No such file or directory\n"
			},
			dirs: []string{vendored},
			want: "the runtime's loader cannot load /app/" + vendoredMod + ": /app/" + vendoredMod + ": error while loading shared libraries: libzstd.so.1",
		},
		"a folder not allowed": {
			edit: func(map[string]string) {},
			want: "loads libvendored.so.1 from /usr/local/lib/vendored/libvendored.so.1, outside",
		},
		"a library from the build's /opt": {
			edit: func(l map[string]string) {
				l[vendoredMod] = strings.ReplaceAll(l[vendoredMod], "/usr/local/lib/vendored/libvendored-dep.so.2", "/opt/vendored/lib/libvendored-dep.so.2")
			},
			dirs: []string{vendored},
			want: "loads libvendored-dep.so.2 from /opt/vendored/lib/libvendored-dep.so.2, outside",
		},
		// An allowed folder is a folder, not a prefix of a name
		"a folder whose name begins as an allowed one": {
			edit: func(l map[string]string) {
				l[vendoredMod] = strings.ReplaceAll(l[vendoredMod], "/usr/local/lib/vendored/libvendored-dep.so.2", "/usr/local/lib/vendored2/libvendored-dep.so.2")
			},
			dirs: []string{vendored},
			want: "loads libvendored-dep.so.2 from /usr/local/lib/vendored2/libvendored-dep.so.2, outside",
		},
		"a library bundled under /app": {
			edit: func(l map[string]string) {
				l[bcryptMod] = strings.Replace(l[bcryptMod], "/lib/aarch64-linux-gnu/libstdc++.so.6", "/app/lib/libstdc++.so.6", 1)
			},
			dirs: []string{vendored},
			want: "bcrypt_lib.node loads libstdc++.so.6 from /app/lib/libstdc++.so.6, outside",
		},
		"no module": {
			edit: func(l map[string]string) { clear(l) },
			want: "holds no native module",
		},
		// An ELF file under /app is checked whatever its name.
		"a library not named .node": {
			edit: func(l map[string]string) {
				l["node_modules/x/lib/libx.so.1"] = "exit 127\n/app/node_modules/x/lib/libx.so.1: error while loading shared libraries: liby.so.1: cannot open shared object file: No such file or directory\n"
			},
			dirs: []string{vendored},
			want: "cannot load /app/node_modules/x/lib/libx.so.1",
		},
		// What glibc's loader prints for a symbol version a library lacks,
		// with no " => ".
		"a version not found": {
			edit: func(l map[string]string) {
				l[bcryptMod] += "\t/app/" + bcryptMod + ": /lib/aarch64-linux-gnu/libstdc++.so.6: version `GLIBCXX_3.4.34' not found (required by /app/" + bcryptMod + ")\n"
			},
			dirs: []string{vendored},
			want: "printed a line that names no library found: \t/app/" + bcryptMod + ": /lib/aarch64-linux-gnu/libstdc++.so.6: version `GLIBCXX_3.4.34' not found",
		},
		"a library not found": {
			edit: func(l map[string]string) {
				l[bcryptMod] = strings.Replace(l[bcryptMod], "=> /lib/aarch64-linux-gnu/libstdc++.so.6", "=> not found", 1)
			},
			dirs: []string{vendored},
			want: "loads libstdc++.so.6 from not found, outside",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := checkRuntime(t, append([]string{runtimeTree(t, c.edit)}, c.dirs...)...)
			if r.code != 1 {
				t.Errorf("exit %d, want 1; stdout:\n%s", r.code, r.stdout)
			}
			if !strings.Contains(r.stderr, "ERROR: ") || !strings.Contains(r.stderr, c.want) {
				t.Errorf("stderr does not say %q:\n%s", c.want, r.stderr)
			}
		})
	}

	root := runtimeTree(t, func(map[string]string) {})
	for mod := range listings {
		write(t, under(root, "app/"+mod), "not ELF\n")
	}
	if r := checkRuntime(t, root); r.code != 1 || !strings.Contains(r.stderr, "holds no native module") {
		t.Errorf("modules that are not ELF: exit %d, stderr:\n%s", r.code, r.stderr)
	}
	root = runtimeTree(t, func(map[string]string) {})
	if r := checkRuntime(t, root, "usr/local/lib/vendored"); r.code != 2 {
		t.Errorf("a relative folder to allow: exit %d, want 2; stderr:\n%s", r.code, r.stderr)
	}
	write(t, under(root, "usr/bin/node"), "Program Headers:\n  LOAD 0x000000\n")
	if r := checkRuntime(t, root); r.code != 1 || !strings.Contains(r.stderr, "names no program interpreter") {
		t.Errorf("a static node: exit %d, stderr:\n%s", r.code, r.stderr)
	}
	write(t, under(root, "usr/bin/node"), "")
	if r := checkRuntime(t, root); r.code != 1 || !strings.Contains(r.stderr, "readelf cannot read") {
		t.Errorf("node not ELF: exit %d, stderr:\n%s", r.code, r.stderr)
	}
	if r := checkRuntime(t); r.code != 2 {
		t.Errorf("no argument: exit %d, want 2", r.code)
	}
}
