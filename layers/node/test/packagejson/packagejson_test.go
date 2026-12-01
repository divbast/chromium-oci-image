// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package packagejson checks, at lint time, what the Containerfile
// assumes of the app's package.json and the files beside it: the Node its
// engines.node admits, the pnpm its packageManager names, the packages
// whose install scripts pnpm would run, which the build runs none of, and
// that nothing makes pnpm load or run code of its own. Lifted from
// seerr-oci-image's test/upstream, which reads Seerr's files from GitHub
// at the commit its Containerfile pins: an app built from an upstream
// reads them there in the same way, in appFile.
package packagejson

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	// containerfile is the Containerfile, from this package's directory.
	containerfile = "../../Containerfile"
	// appDir is the app's tree, which holds its package.json.
	appDir = "../../app"
)

// builtByApp is every package the app's package.json lets run an install
// script: those the build builds from source itself in the Containerfile's
// native blocks, or needs nothing of. The demo has no dependencies, so
// none. Seerr's lists bcrypt, sharp and sqlite3, which its build builds,
// and @swc/core and cypress, whose scripts it needs nothing of.
var builtByApp = []string{}

var (
	pnpmARG    = regexp.MustCompile(`(?m)^ARG PNPM_VERSION=(\S+)$`)
	nodeFROM   = regexp.MustCompile(`(?m)^FROM dhi\.io/node:(\d+\.\d+\.\d+)-debian13-dev@sha256:[0-9a-f]{64} AS toolchain$`)
	semverRe   = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)
	comparator = regexp.MustCompile(`^(\^|>=)?v?(\d+)\.(\d+)\.(\d+)$`)
	// The forms cmd/divbast-pins reads, and no other: a release, and
	// corepack's sha512 of it.
	pnpmPM = regexp.MustCompile(`^pnpm@(\d+\.\d+\.\d+)(?:\+sha512\.([0-9a-f]{128}))?$`)
)

// pnpmfiles are the hook files pnpm loads from a project's root.
var pnpmfiles = []string{".pnpmfile.cjs", ".pnpmfile.mjs"}

// errNotFound is a file the app does not have.
var errNotFound = errors.New("not found")

// read returns the Containerfile's text.
func read(t *testing.T) string {
	t.Helper()

	b, err := os.ReadFile(containerfile)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

// capture returns the one group re matches in text, which source names,
// or fails the test.
func capture(t *testing.T, re *regexp.Regexp, source, text, what string) string {
	t.Helper()

	m := re.FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("%s has no %s matching %s", source, what, re)
	}

	return m[1]
}

// packageJSON is what the tests read of the app's package.json.
type packageJSON struct {
	PackageManager string            `json:"packageManager"`
	Engines        map[string]string `json:"engines"`
	Pnpm           *struct {
		OnlyBuiltDependencies *[]string `json:"onlyBuiltDependencies"`
	} `json:"pnpm"`
}

// readPackageJSON returns the app's package.json.
func readPackageJSON(t *testing.T) packageJSON {
	t.Helper()

	body, err := appFile(t, "package.json")
	if err != nil {
		t.Fatal(err)
	}

	var p packageJSON
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatalf("package.json: %v", err)
	}

	return p
}

// appFile returns the app's file at path, or errNotFound when it has no
// such file.
func appFile(t *testing.T, path string) (string, error) {
	t.Helper()

	b, err := os.ReadFile(filepath.Join(appDir, filepath.FromSlash(path)))
	if errors.Is(err, fs.ErrNotExist) {
		return "", errNotFound
	}

	if err != nil {
		t.Fatal(err)
	}

	return string(b), nil
}

// version is a release's three numbers.
type version [3]int

// parseVersion reads the numbers m holds from index 1 on.
func parseVersion(t *testing.T, m []string) version {
	t.Helper()

	var v version

	for i := range v {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			t.Fatal(err)
		}

		v[i] = n
	}

	return v
}

// less reports whether a sorts before b.
func (a version) less(b version) bool {
	return slices.Compare(a[:], b[:]) < 0
}

// admits reports whether the npm range r, a list of ^X.Y.Z, >=X.Y.Z or
// X.Y.Z alternatives joined by ||, takes v. Any other form fails the test,
// so a range it cannot read is never taken for one that admits v.
func admits(t *testing.T, r string, v version) bool {
	t.Helper()

	for alt := range strings.SplitSeq(r, "||") {
		alt = strings.TrimSpace(alt)

		m := comparator.FindStringSubmatch(alt)
		if m == nil {
			t.Fatalf("engines.node %q: cannot read %q; this test reads ^X.Y.Z, >=X.Y.Z and X.Y.Z, joined by ||", r, alt)
		}

		floor := parseVersion(t, m[1:])

		switch m[1] {
		case "^":
			if v[0] == floor[0] && !v.less(floor) {
				return true
			}
		case ">=":
			if !v.less(floor) {
				return true
			}
		default:
			if v == floor {
				return true
			}
		}
	}

	return false
}

// TestAdmits checks the range reader on the forms it reads, and on Node
// releases each takes and refuses.
func TestAdmits(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		r    string
		v    version
		want bool
	}{
		{"^22.0.0", version{22, 23, 5}, true},
		{"^22.0.0", version{24, 0, 0}, false},
		{"^22.12.0", version{22, 11, 9}, false},
		{">=22.0.0", version{26, 13, 1}, true},
		{">=22.0.0", version{20, 0, 0}, false},
		{"22.23.5", version{22, 23, 5}, true},
		{"22.23.5", version{22, 23, 6}, false},
		{"^20.19.0 || ^22.12.0", version{22, 23, 5}, true},
	} {
		if got := admits(t, c.r, c.v); got != c.want {
			t.Errorf("admits(%q, %v) = %t, want %t", c.r, c.v, got, c.want)
		}
	}
}

// TestNodeMajorInEngines checks the toolchain's Node, whose release the
// runtime shares, is one package.json's engines.node admits: pnpm refuses
// to install on any other under engine-strict, as Seerr's .npmrc sets
// it, and the app was never run on it otherwise.
func TestNodeMajorInEngines(t *testing.T) {
	t.Parallel()

	image := capture(t, nodeFROM, "the Containerfile", read(t), "toolchain stage on dhi.io/node, pinned by digest")
	v := parseVersion(t, semverRe.FindStringSubmatch(image))

	r, ok := readPackageJSON(t).Engines["node"]
	if !ok {
		t.Fatal("package.json has no engines.node")
	}

	if !admits(t, r, v) {
		t.Errorf("the toolchain runs Node %s, major %d; package.json's engines.node is %q", image, v[0], r)
	}
}

// TestPnpmPinMatchesPackageManager checks the pnpm the build runs is the
// one package.json names in packageManager.
func TestPnpmPinMatchesPackageManager(t *testing.T) {
	t.Parallel()

	pinned := capture(t, pnpmARG, "the Containerfile", read(t), "ARG PNPM_VERSION")
	pm := readPackageJSON(t).PackageManager
	want := capture(t, pnpmPM, "package.json", pm, "packageManager of the form pnpm@X.Y.Z or pnpm@X.Y.Z+sha512.<hex>")

	if pinned != want {
		t.Errorf("the Containerfile pins pnpm %s; package.json's packageManager is %q: run go run ./cmd/divbast-pins", pinned, pm)
	}
}

// TestNoNewLifecycleNeeds checks the packages whose install scripts pnpm
// would run are still the ones the build knows, and that the app has no
// file that makes pnpm run code of its own. The build installs with
// --ignore-scripts and builds what it needs itself, so a package newly
// let build would be installed with nothing built: pnpm runs a
// dependency's install script only for the packages its build list
// allows, so that list is what the app needs built. pnpm 10 reads it from
// package.json's pnpm.onlyBuiltDependencies, and pnpm 11 from
// pnpm-workspace.yaml's allowBuilds; pnpmProblems reads both, and the
// rest of pnpm-workspace.yaml. A .pnpmfile.cjs holds hooks pnpm runs,
// which the build turns off with --ignore-pnpmfile: one arriving fails,
// so that it is read first.
func TestNoNewLifecycleNeeds(t *testing.T) {
	t.Parallel()

	var pkg *[]string
	if p := readPackageJSON(t); p.Pnpm != nil {
		pkg = p.Pnpm.OnlyBuiltDependencies
	}

	for _, name := range pnpmfiles {
		if _, err := appFile(t, name); !errors.Is(err, errNotFound) {
			t.Errorf("the app now has %s, whose hooks pnpm runs unless told not to: read it, check the build's --ignore-pnpmfile leaves nothing it needs undone, then let it through here", name)
		}
	}

	var workspace *string
	if ws, err := appFile(t, "pnpm-workspace.yaml"); err == nil {
		workspace = &ws
	}

	for _, p := range pnpmProblems(builtByApp, pkg, workspace) {
		t.Error(p)
	}
}
