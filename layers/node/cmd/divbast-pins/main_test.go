// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	commit = "18a90b4ed962cc56abc9087e305da5c18a3c7275"
	// pnpm 10.24.0's dist.integrity on the npm registry, and its hex.
	integrity = "sha512-Af+K5xtEGZA7ZcYPstydNM+LtuBtA73hEu8496NNaQTEJLpmvqXNzxKJAjC/OflYBHMUDtnJRv7zKLblI4o0Wg=="
	sum       = "01ff8ae71b4419903b65c60fb2dc9d34cf8bb6e06d03bde112ef38f7a34d6904c424ba66bea5cdcf12890230bf39f9580473140ed9c946fef328b6e5238a345a"
	// packageJSON names pnpm 10.24.0 and admits Node 22, as the demo's does.
	packageJSON = `{"name": "template", "private": true, "engines": {"node": "^22.0.0"}, "packageManager": "pnpm@10.24.0"}`
)

// containerfile is a Containerfile with the lines the command reads, its
// pnpm pair set to version and hash.
func containerfile(version, hash string) string {
	return "# a comment\nARG APP_VERSION=1.0.0\nARG APP_COMMIT=" + commit + "\n" +
		"ARG PNPM_VERSION=" + version + "\nARG PNPM_SHA512=" + hash + "\nFROM scratch\n"
}

// registry answers for pnpm 10.24.0 with integ as its dist.integrity,
// serves upstream as an upstream's package.json at the commit, and 404s
// anything else, over TLS. It returns the sources that read it, whose
// origin is its own.
func registry(t *testing.T, integ, upstream string) sources {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /registry/pnpm/10.24.0", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"name":"pnpm","version":"10.24.0","dist":{"integrity":"` + integ +
			`","tarball":"https://registry.npmjs.org/pnpm/-/pnpm-10.24.0.tgz"}}`))
	})
	mux.HandleFunc("GET /upstream/"+commit+"/package.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(upstream))
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	return sources{registry: srv.URL + "/registry", client: srv.Client()}
}

// origin is the stub's own scheme and host.
func origin(src sources) string {
	return strings.TrimSuffix(src.registry, "/registry")
}

// repo writes a Containerfile with text, and app/package.json with pkg
// unless it is empty, into a new directory, and returns the directory.
func repo(t *testing.T, text, pkg string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Containerfile"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if pkg != "" {
		if err := os.Mkdir(filepath.Join(dir, "app"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "app", "package.json"), []byte(pkg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// runIn runs the command in dir with args, reading src, and returns its
// exit code, output, and the Containerfile afterwards.
func runIn(t *testing.T, src sources, dir string, args ...string) (code int, stdout, stderr, after string) {
	t.Helper()
	var out, errs strings.Builder
	code = run(t.Context(), append([]string{"-C", dir}, args...), src, &out, &errs)
	b, err := os.ReadFile(filepath.Join(dir, "Containerfile")) //nolint:gosec // G304: the test's own temporary directory
	if err != nil {
		t.Fatal(err)
	}
	return code, out.String(), errs.String(), string(b)
}

// TestWritesPnpmPin checks a stale pair is replaced by the version the
// app's package.json names and the registry's sha512 of it, and nothing
// else in the Containerfile changes.
func TestWritesPnpmPin(t *testing.T) {
	t.Parallel()
	src := registry(t, integrity, "")
	dir := repo(t, containerfile("10.23.0", "00"), packageJSON)
	code, stdout, stderr, after := runIn(t, src, dir)
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr:\n%s", code, stderr)
	}
	if want := containerfile("10.24.0", sum); after != want {
		t.Errorf("the Containerfile is\n%s\nwant\n%s", after, want)
	}
	if !strings.HasPrefix(stdout, "wrote Containerfile:\nARG PNPM_VERSION=10.24.0\n") {
		t.Errorf("stdout:\n%s", stdout)
	}
	// Run again: nothing left to change, and -check agrees.
	if code, _, stderr, _ = runIn(t, src, dir, "-check"); code != 0 {
		t.Errorf("-check after writing: exit %d, want 0; stderr:\n%s", code, stderr)
	}
}

// TestReadsUpstreamPackage checks -package takes an https URL, with the
// Containerfile's ARGs written as ${NAME} in it, and reads the
// package.json there, as an app built from an upstream reads the
// upstream's at the commit it pins.
func TestReadsUpstreamPackage(t *testing.T) {
	t.Parallel()
	src := registry(t, integrity, packageJSON)
	dir := repo(t, containerfile("10.23.0", "00"), "")
	code, _, stderr, after := runIn(t, src, dir, "-package", origin(src)+"/upstream/${APP_COMMIT}/package.json")
	if code != 0 || after != containerfile("10.24.0", sum) {
		t.Errorf("exit %d, Containerfile:\n%s\nstderr:\n%s", code, after, stderr)
	}
}

// TestCheckFailsOnMismatch checks -check exits 1 on a stale pair, names
// both pairs, and writes nothing.
func TestCheckFailsOnMismatch(t *testing.T) {
	t.Parallel()
	src := registry(t, integrity, "")
	for name, text := range map[string]string{
		"version": containerfile("10.23.0", sum),
		"hash":    containerfile("10.24.0", strings.Repeat("0", 128)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := repo(t, text, packageJSON)
			code, stdout, _, after := runIn(t, src, dir, "-check")
			if code != 1 {
				t.Errorf("exit %d, want 1", code)
			}
			if after != text {
				t.Errorf("-check wrote the Containerfile:\n%s", after)
			}
			if !strings.Contains(stdout, "+ARG PNPM_SHA512="+sum) || !strings.Contains(stdout, "+ARG PNPM_VERSION=10.24.0") {
				t.Errorf("stdout does not show the pair it wants:\n%s", stdout)
			}
		})
	}
}

// TestRefuses checks each input the pin cannot be made from fails, exit 1,
// with the Containerfile left as it was.
func TestRefuses(t *testing.T) {
	t.Parallel()
	good := containerfile("10.23.0", "00")
	for name, c := range map[string]struct {
		pkg, integrity, containerfile, want string
		args                                []string
	}{
		"pair apart": {
			pkg: packageJSON, integrity: integrity,
			containerfile: strings.Replace(good, "\nARG PNPM_SHA512", "\n# between\nARG PNPM_SHA512", 1), want: "0 pairs",
		},
		"no package.json":   {integrity: integrity, containerfile: good, want: "package.json"},
		"not json":          {pkg: "packageManager: pnpm", integrity: integrity, containerfile: good, want: "app/package.json"},
		"not pnpm":          {pkg: `{"packageManager":"yarn@4.0.0","engines":{"node":"^22.0.0"}}`, integrity: integrity, containerfile: good, want: "not of the form pnpm@X.Y.Z"},
		"no packageManager": {pkg: `{"name":"x"}`, integrity: integrity, containerfile: good, want: `packageManager ""`},
		"sha256 hash": {
			pkg: `{"packageManager":"pnpm@10.24.0+sha256.` + strings.Repeat("a", 64) + `"}`, integrity: integrity,
			containerfile: good, want: "not of the form pnpm@X.Y.Z",
		},
		"no release":     {pkg: `{"packageManager":"pnpm@10.99.0"}`, integrity: integrity, containerfile: good, want: "404"},
		"sha1 integrity": {pkg: packageJSON, integrity: "sha1-AAAAAAAAAAAAAAAAAAAAAAAAAAA=", containerfile: good, want: "not one sha512"},
		"corepack hash differs": {
			pkg:       `{"packageManager":"pnpm@10.24.0+sha512.` + strings.Repeat("a", 128) + `"}`,
			integrity: integrity, containerfile: good, want: "hashes pnpm 10.24.0 as",
		},
		"no engines.node":     {pkg: `{"packageManager":"pnpm@10.24.0"}`, integrity: integrity, containerfile: good, want: "no engines.node"},
		"engines.node unread": {pkg: `{"packageManager":"pnpm@10.24.0","engines":{"node":"~22.19.0"}}`, integrity: integrity, containerfile: good, want: "cannot read"},
		"an ARG the Containerfile lacks": {
			integrity: integrity, containerfile: good, want: "ARG OTHER_COMMIT",
			args: []string{"-package", "https://example.invalid/${OTHER_COMMIT}/package.json"},
		},
		"plain http": {
			integrity: integrity, containerfile: good, want: "neither a path in the repository nor an https URL",
			args: []string{"-package", "http://example.invalid/package.json"},
		},
		"a path outside": {
			integrity: integrity, containerfile: good, want: "package.json",
			args: []string{"-package", "../package.json"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := repo(t, c.containerfile, c.pkg)
			code, _, stderr, after := runIn(t, registry(t, c.integrity, ""), dir, c.args...)
			if code != 1 {
				t.Errorf("exit %d, want 1", code)
			}
			if !strings.Contains(stderr, c.want) {
				t.Errorf("stderr does not say %q:\n%s", c.want, stderr)
			}
			if after != c.containerfile {
				t.Errorf("the Containerfile changed:\n%s", after)
			}
			if _, err := os.Stat(filepath.Join(dir, boundsFile)); err == nil {
				t.Errorf("%s was written", boundsFile)
			}
		})
	}
}

// TestCorepackHashMatches checks a packageManager with the registry's own
// sha512 appended, as corepack writes it, gives the same pin.
func TestCorepackHashMatches(t *testing.T) {
	t.Parallel()
	dir := repo(t, containerfile("10.23.0", "00"), `{"packageManager":"pnpm@10.24.0+sha512.`+sum+`","engines":{"node":"^22.0.0"}}`)
	if code, _, stderr, after := runIn(t, registry(t, integrity, ""), dir); code != 0 || after != containerfile("10.24.0", sum) {
		t.Errorf("exit %d, Containerfile:\n%s\nstderr:\n%s", code, after, stderr)
	}
}

// TestUsage checks a stray argument is exit 2.
func TestUsage(t *testing.T) {
	t.Parallel()
	var out, errs strings.Builder
	if code := run(t.Context(), []string{"extra"}, sources{}, &out, &errs); code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
}

// nodeRule reads the bounds file in dir, which must hold one rule, and
// returns it.
func nodeRule(t *testing.T, dir string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, boundsFile)) //nolint:gosec // G304: the test's own temporary directory
	if err != nil {
		t.Fatal(err)
	}
	var preset struct {
		Schema       string           `json:"$schema"`
		PackageRules []map[string]any `json:"packageRules"`
	}
	if err := json.Unmarshal(b, &preset); err != nil {
		t.Fatalf("%s: %v\n%s", boundsFile, err, b)
	}
	if preset.Schema != "https://docs.renovatebot.com/renovate-schema.json" || len(preset.PackageRules) != 1 {
		t.Fatalf("%s is not a preset of one rule:\n%s", boundsFile, b)
	}
	return preset.PackageRules[0]
}

// withEngines is packageJSON with engines.node set to engines.
func withEngines(engines string) string {
	return `{"name": "template", "private": true, "engines": {"node": "` + engines + `"}, "packageManager": "pnpm@10.24.0"}`
}

// TestWritesNodeBounds checks the bounds file holds DHI's Node images to
// the even majors engines.node admits, and that -check then finds
// nothing stale.
func TestWritesNodeBounds(t *testing.T) {
	t.Parallel()
	src := registry(t, integrity, "")
	for engines, want := range map[string]string{
		"^22.0.0":            `/^22\./`,
		"^22.0.0 || ^24.0.0": `/^(22|24)\./`,
	} {
		t.Run(engines, func(t *testing.T) {
			t.Parallel()
			dir := repo(t, containerfile("10.24.0", sum), withEngines(engines))
			if code, _, stderr, _ := runIn(t, src, dir); code != 0 {
				t.Fatalf("exit %d, want 0; stderr:\n%s", code, stderr)
			}
			rule := nodeRule(t, dir)
			if got := rule["allowedVersions"]; got != want {
				t.Errorf("allowedVersions %v, want %s", got, want)
			}
			names, _ := json.Marshal(rule["matchPackageNames"])
			if string(names) != `["dhi.io/node"]` {
				t.Errorf("matchPackageNames %s", names)
			}
			if d, _ := rule["description"].(string); !strings.Contains(d, engines) {
				t.Errorf("the description does not name engines.node %q: %q", engines, d)
			}
			if code, stdout, stderr, _ := runIn(t, src, dir, "-check"); code != 0 {
				t.Errorf("-check after writing: exit %d, want 0; stdout:\n%s\nstderr:\n%s", code, stdout, stderr)
			}
		})
	}
}

// TestCheckFailsOnStaleBounds checks -check exits 1 when the bounds file
// is missing or holds another bound, while the Containerfile is current,
// and writes nothing.
func TestCheckFailsOnStaleBounds(t *testing.T) {
	t.Parallel()
	src := registry(t, integrity, "")
	pkg := withEngines("^22.0.0 || ^24.0.0")
	written := repo(t, containerfile("10.24.0", sum), pkg)
	if code, _, stderr, _ := runIn(t, src, written); code != 0 {
		t.Fatalf("exit %d; stderr:\n%s", code, stderr)
	}
	current, err := os.ReadFile(filepath.Join(written, boundsFile)) //nolint:gosec // G304: the test's own temporary directory
	if err != nil {
		t.Fatal(err)
	}
	stale := strings.Replace(string(current), `/^(22|24)\\./`, `/^22\\./`, 1)
	if stale == string(current) {
		t.Fatalf("the bound to replace is not in:\n%s", current)
	}
	for name, text := range map[string]*string{"missing": nil, "another bound": &stale} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := repo(t, containerfile("10.24.0", sum), pkg)
			path := filepath.Join(dir, boundsFile)
			if text != nil {
				if err := os.WriteFile(path, []byte(*text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			code, stdout, _, after := runIn(t, src, dir, "-check")
			if code != 1 {
				t.Errorf("exit %d, want 1", code)
			}
			if !strings.Contains(stdout, boundsFile+" is stale") || !strings.Contains(stdout, `/^(22|24)\\./`) {
				t.Errorf("stdout does not show the bound it wants:\n%s", stdout)
			}
			if after != containerfile("10.24.0", sum) {
				t.Errorf("the Containerfile changed:\n%s", after)
			}
			b, err := os.ReadFile(path) //nolint:gosec // G304: the test's own temporary directory
			switch {
			case text == nil && err == nil:
				t.Errorf("-check wrote %s", boundsFile)
			case text != nil && string(b) != *text:
				t.Errorf("-check rewrote %s:\n%s", boundsFile, b)
			}
		})
	}
}
