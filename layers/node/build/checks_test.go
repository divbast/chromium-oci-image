// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package build tests the scripts the Containerfile runs inside its build
// stages against fixture trees: check-native.sh and check-links.sh against
// trees shaped as the prune stage leaves /app, with no native module, as
// the demo's, and with two built from source, as an app's that enables
// the native blocks; and check-runtime.sh against stub readelf and chroot
// answering with what the runtime's own tools printed in
// seerr-oci-image's build. It sees every way each can fail fail. It also
// checks what the Containerfile itself must hold.
package build

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// result is how the script ended.
type result struct {
	code           int
	stdout, stderr string
}

// run runs ./<script>.sh with args, with path as its PATH and nothing else
// of the host's environment.
func run(t *testing.T, script, path string, args ...string) result {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "./"+script+".sh", args...) //nolint:gosec // G204: the script is one of this package's own
	cmd.Env = []string{"PATH=" + path}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if _, ok := errors.AsType[*exec.ExitError](err); !ok {
			t.Fatalf("%s.sh: %v", script, err)
		}
	}
	return result{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
}

// write writes data to the file at path, making its directory.
func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// link makes a symbolic link at path to target, making its directory.
func link(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// under is the path rel, written with slashes, under dir.
func under(dir, rel string) string {
	return filepath.Join(dir, filepath.FromSlash(rel))
}

// Two modules a native stage builds, where it builds them, under the /app
// it leaves: one at its package's root, and one in a folder of it.
const (
	bcryptDir = "node_modules/.pnpm/bcrypt@6.0.0/node_modules/bcrypt"
	sharpDir  = "node_modules/.pnpm/sharp@0.35.5_@types+node@22.19.0/node_modules/sharp"
	bcryptMod = bcryptDir + "/build/Release/bcrypt_lib.node"
	sharpMod  = sharpDir + "/src/build/Release/sharp-linux-arm64-0.35.5.node"
)

// elf is how every ELF file starts: its magic, then a 64-bit,
// little-endian, version 1 header.
const elf = "\x7fELF\x02\x01\x01\x00"

// demoApp writes a tree as the prune stage leaves the demo's /app: its
// own files, and the folder pnpm makes with nothing in it to link, and
// returns its path.
func demoApp(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range []string{"package.json", "pnpm-lock.yaml", "server.js", "node_modules/.pnpm-workspace-state-v1.json"} {
		write(t, under(dir, f), "")
	}
	return dir
}

// nativeApp writes a tree as the prune stage leaves an app's /app with
// two modules built: each package's sources beside its module, a pure
// package, pnpm's links from node_modules into the store, and a link
// from a build's own folder, as Turbopack's .next/node_modules, and
// returns its path.
func nativeApp(t *testing.T) string {
	t.Helper()
	dir := demoApp(t)
	for _, f := range []string{
		bcryptDir + "/binding.gyp", bcryptDir + "/bcrypt.js",
		sharpDir + "/src/binding.gyp", sharpDir + "/dist/sharp.cjs",
		"node_modules/.pnpm/axios@1.21.0/node_modules/axios/package.json",
		"public/logo.png",
	} {
		write(t, under(dir, f), "")
	}
	for _, f := range []string{bcryptMod, sharpMod} {
		write(t, under(dir, f), elf)
	}
	link(t, ".pnpm/bcrypt@6.0.0/node_modules/bcrypt", under(dir, "node_modules/bcrypt"))
	link(t, ".pnpm/sharp@0.35.5_@types+node@22.19.0/node_modules/sharp", under(dir, "node_modules/sharp"))
	link(t, "../../node_modules/.pnpm/axios@1.21.0/node_modules/axios", under(dir, ".next/node_modules/axios-f53bf7abae01b0ef"))
	return dir
}

// checkNative runs check-native.sh with args.
func checkNative(t *testing.T, args ...string) result {
	t.Helper()
	return run(t, "check-native", os.Getenv("PATH"), args...)
}

// TestCheckNativePasses checks the demo's tree passes with no module
// named, saying it holds no native code, and a tree with two modules
// built passes when both are named, naming them.
func TestCheckNativePasses(t *testing.T) {
	t.Parallel()
	r := checkNative(t, demoApp(t))
	if r.code != 0 || r.stdout != "check-native: no native code\n" {
		t.Errorf("the demo: exit %d, stdout %q, stderr:\n%s", r.code, r.stdout, r.stderr)
	}
	r = checkNative(t, nativeApp(t), bcryptMod, sharpMod)
	if r.code != 0 {
		t.Fatalf("two modules: exit %d, want 0; stderr:\n%s", r.code, r.stderr)
	}
	if want := "check-native: " + bcryptMod + " " + sharpMod + "\n"; r.stdout != want {
		t.Errorf("stdout %q, want %q", r.stdout, want)
	}
}

// TestCheckNativeFails checks each thing a native stage must not leave
// fails, naming it, as does a module named that is not one. Each case
// writes data to the file at add, links link[1] to link[0], or deletes
// remove, each a path under the tree with two modules, and names the
// modules in mods.
func TestCheckNativeFails(t *testing.T) {
	t.Parallel()
	both := []string{bcryptMod, sharpMod}
	for name, c := range map[string]struct {
		add, data, remove string
		link              [2]string
		mods              []string
		want              string
	}{
		"a module not named": {
			mods: []string{bcryptMod},
			want: "a native module not built here: " + sharpMod,
		},
		"no module named": {
			want: "a native module not built here: " + bcryptMod,
		},
		"a prebuilt module": {
			add: bcryptDir + "/prebuilds/linux-x64/x.node", mods: both,
			want: "a native module not built here: " + bcryptDir + "/prebuilds/linux-x64/x.node",
		},
		"a prebuilds directory": {
			add: bcryptDir + "/prebuilds/linux-x64/README", mods: both,
			want: "a prebuilds directory: " + bcryptDir + "/prebuilds",
		},
		"a link named .node": {
			link: [2]string{"../x.node", "node_modules/.pnpm/y@1.0.0/node_modules/y/y.node"}, mods: both,
			want: "a native module not built here: node_modules/.pnpm/y@1.0.0/node_modules/y/y.node",
		},
		"an ELF executable": {
			add: "node_modules/.pnpm/esbuild@0.25.0/node_modules/esbuild/bin/esbuild", data: elf, mods: both,
			want: "an ELF file not built here: node_modules/.pnpm/esbuild@0.25.0/node_modules/esbuild/bin/esbuild",
		},
		"an ELF shared library": {
			add: "node_modules/.pnpm/x@1.0.0/node_modules/x/lib/libx.so.1", data: elf, mods: both,
			want: "an ELF file not built here: node_modules/.pnpm/x@1.0.0/node_modules/x/lib/libx.so.1",
		},
		"an ELF file outside node_modules": {
			add: "public/tool", data: elf, mods: both,
			want: "an ELF file not built here: public/tool",
		},
		"an object file": {
			add: bcryptDir + "/build/Release/obj.target/bcrypt_lib/src/bcrypt.o", mods: both,
			want: "left by the build: " + bcryptDir + "/build/Release/obj.target",
		},
		"node-gyp's Makefile": {
			add: sharpDir + "/src/build/Makefile", mods: both,
			want: "left by the build: " + sharpDir + "/src/build/Makefile",
		},
		"node-gyp's output for node-addon-api": {
			add: sharpDir + "/src/node-addon-api@8.5.0/node_modules/node-addon-api/nothing.o", mods: both,
			want: "left by the build: " + sharpDir + "/src/node-addon-api@8.5.0",
		},
		"node-gyp's stamp for node-addon-api": {
			add: bcryptDir + "/node-addon-api@8.5.0/node_modules/node-addon-api/node_addon_api_except.stamp", mods: both,
			want: "left by the build: " + bcryptDir + "/node-addon-api@8.5.0",
		},
		"another package's binding.gyp": {
			add: "node_modules/.pnpm/y@2.0.0/node_modules/y/binding.gyp", mods: both,
			want: "a package with native sources not built here: node_modules/.pnpm/y@2.0.0/node_modules/y/binding.gyp",
		},
		"a module named that is not there": {
			remove: sharpMod, mods: both,
			want: "not a module built here: " + sharpMod,
		},
		"a module named outside a build's Release": {
			add: bcryptDir + "/lib/bcrypt_lib.node", data: elf, mods: []string{bcryptMod, sharpMod, bcryptDir + "/lib/bcrypt_lib.node"},
			want: "not a module built here: " + bcryptDir + "/lib/bcrypt_lib.node",
		},
		"a module named twice": {
			mods: []string{bcryptMod, sharpMod, bcryptMod},
			want: "named twice: " + bcryptMod,
		},
		"a module named up the tree": {
			mods: []string{bcryptMod, sharpMod, "../" + bcryptMod},
			want: "not a module built here: ../" + bcryptMod,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := nativeApp(t)
			if c.add != "" {
				write(t, under(dir, c.add), c.data)
			}
			if c.link[1] != "" {
				link(t, c.link[0], under(dir, c.link[1]))
			}
			if c.remove != "" {
				if err := os.Remove(under(dir, c.remove)); err != nil {
					t.Fatal(err)
				}
			}
			r := checkNative(t, append([]string{dir}, c.mods...)...)
			if r.code != 1 {
				t.Errorf("exit %d, want 1; stdout:\n%s", r.code, r.stdout)
			}
			if !strings.Contains(r.stderr, "ERROR: ") || !strings.Contains(r.stderr, c.want) {
				t.Errorf("stderr does not say %q:\n%s", c.want, r.stderr)
			}
		})
	}

	// The demo's tree, with what an install script or a package would
	// bring, fails as well
	dir := demoApp(t)
	write(t, under(dir, "node_modules/.pnpm/x@1.0.0/node_modules/x/build/Release/x.node"), elf)
	if r := checkNative(t, dir); r.code != 1 || !strings.Contains(r.stderr, "a native module not built here: node_modules/.pnpm/x@1.0.0/node_modules/x/build/Release/x.node") {
		t.Errorf("a module in the demo's tree: exit %d, stderr:\n%s", r.code, r.stderr)
	}
	if r := checkNative(t, filepath.Join(t.TempDir(), "none")); r.code != 1 || !strings.Contains(r.stderr, "is not a directory") {
		t.Errorf("no tree: exit %d, stderr:\n%s", r.code, r.stderr)
	}
	if r := checkNative(t); r.code != 2 {
		t.Errorf("no argument: exit %d, want 2", r.code)
	}
}

// TestCheckLinksPasses checks a tree whose links all resolve inside it
// passes, counting them, and one with none, as the demo's.
func TestCheckLinksPasses(t *testing.T) {
	t.Parallel()
	r := run(t, "check-links", os.Getenv("PATH"), nativeApp(t))
	if r.code != 0 || !strings.HasPrefix(r.stdout, "check-links: 3 links") {
		t.Errorf("exit %d, stdout %q, stderr:\n%s", r.code, r.stdout, r.stderr)
	}
	r = run(t, "check-links", os.Getenv("PATH"), demoApp(t))
	if r.code != 0 || !strings.HasPrefix(r.stdout, "check-links: 0 links") {
		t.Errorf("the demo: exit %d, stdout %q, stderr:\n%s", r.code, r.stdout, r.stderr)
	}
}

// TestCheckLinksFails checks a link that resolves to nothing, or to
// something outside the tree, fails, naming it, wherever in the tree it
// is.
func TestCheckLinksFails(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	for name, c := range map[string]struct {
		target, path, want string
	}{
		"dangling in node_modules": {
			"../../../@img+sharp-linux-arm64@0.35.5/node_modules/@img/sharp-linux-arm64",
			sharpDir + "/../@img/sharp-linux-arm64",
			"resolves to nothing: node_modules/.pnpm/sharp@0.35.5_@types+node@22.19.0/node_modules/@img/sharp-linux-arm64",
		},
		"dangling in a build's folder": {
			"../../node_modules/.pnpm/typescript@5.4.5/node_modules/typescript",
			".next/node_modules/typescript-1a2b3c4d5e6f7a8b",
			"resolves to nothing: .next/node_modules/typescript-1a2b3c4d5e6f7a8b",
		},
		"absolute, outside": {outside, "node_modules/outside", "resolves outside"},
		"relative, outside": {"../../..", ".next/node_modules/up", "resolves outside"},
		"at the top":        {outside, "data", "resolves outside"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := nativeApp(t)
			link(t, c.target, under(dir, c.path))
			r := run(t, "check-links", os.Getenv("PATH"), dir)
			if r.code != 1 {
				t.Errorf("exit %d, want 1; stdout:\n%s", r.code, r.stdout)
			}
			if !strings.Contains(r.stderr, "ERROR: ") || !strings.Contains(r.stderr, c.want) {
				t.Errorf("stderr does not say %q:\n%s", c.want, r.stderr)
			}
		})
	}
	if r := run(t, "check-links", os.Getenv("PATH"), filepath.Join(t.TempDir(), "none")); r.code != 1 || !strings.Contains(r.stderr, "is not a directory") {
		t.Errorf("no tree: exit %d, stderr:\n%s", r.code, r.stderr)
	}
	if r := run(t, "check-links", os.Getenv("PATH")); r.code != 2 {
		t.Errorf("no argument: exit %d, want 2", r.code)
	}
}
