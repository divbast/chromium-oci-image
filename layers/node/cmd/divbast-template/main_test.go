// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// recorder is a run function that records what serve gave it, and
// returns code. made records, for each folder in check, its mode when
// Node would have started, or an error.
type recorder struct {
	dir       string
	argv, env []string
	calls     int
	code      int
	check     []string
	made      map[string]string
}

func (r *recorder) run(_ context.Context, dir string, argv, env []string) (int, error) {
	r.calls++
	r.dir, r.argv, r.env = dir, argv, env
	r.made = make(map[string]string, len(r.check))
	for _, path := range r.check {
		fi, err := os.Stat(path)
		switch {
		case err != nil:
			r.made[path] = err.Error()
		case !fi.IsDir():
			r.made[path] = "not a folder"
		default:
			r.made[path] = fmt.Sprintf("%#o", fi.Mode().Perm())
		}
	}
	return r.code, nil
}

// skipRoot skips a test that needs a folder or file this user cannot
// write: root writes to them all.
func skipRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root writes to read-only files and folders")
	}
}

// refusal is serve's line for path, in dir, which this user is denied
// writing.
func refusal(path, dir string) string {
	return fmt.Sprintf("divbast-template: %s cannot be written by uid %d (permission denied). "+
		"The app writes everything in %s, so give it, and everything in it, to uid 65532: "+
		"chown -R 65532:65532 <dir> as root, where <dir> is the folder mounted at %s\n",
		path, os.Getuid(), dir, dir)
}

// TestServeRefusesUnwritableConfig: a /config the image's user cannot
// write to, as a folder another image left, owned by its own user, stops
// serve before Node starts, with one line that says so and what to run.
func TestServeRefusesUnwritableConfig(t *testing.T) {
	t.Parallel()
	skipRoot(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // G302: read-only on purpose
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // G302: so t.TempDir can remove it
	var r recorder
	var stderr bytes.Buffer
	code := serve(t.Context(), dir, mounted, nil, r.run, &stderr)
	if want := refusal(dir, dir); code != 1 || stderr.String() != want {
		t.Errorf("serve() = %d, %q; want 1, %q", code, stderr.String(), want)
	}
	if r.calls != 0 {
		t.Errorf("serve started Node %d times, want none", r.calls)
	}
}

// TestServeRefusesForeignConfig: a /config whose top folder the image's
// user can write, but where something the app writes cannot be written,
// or a folder of them entered, as a /config chowned at its top alone
// leaves it, stops serve before Node starts, with one line that names it
// and gives the chown to run: not the app's own errors later, and not
// again at each restart. An entry the app does not write, such as a
// read-only file a user keeps in /config, stops nothing.
func TestServeRefusesForeignConfig(t *testing.T) {
	t.Parallel()
	skipRoot(t)
	for _, tt := range []struct {
		lock string
		mode os.FileMode
	}{
		{"tmp", 0o500},
		{"tmp", 0o600},
	} {
		t.Run(fmt.Sprintf("%s %#o", tt.lock, tt.mode), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			locked := filepath.Join(dir, tt.lock)
			if err := os.Mkdir(locked, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(locked, tt.mode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(locked, 0o700) }) //nolint:gosec // G302: so t.TempDir can remove it
			var r recorder
			var stderr bytes.Buffer
			code := serve(t.Context(), dir, mounted, nil, r.run, &stderr)
			if want := refusal(locked, dir); code != 1 || stderr.String() != want {
				t.Errorf("serve() = %d, %q; want 1, %q", code, stderr.String(), want)
			}
			if r.calls != 0 {
				t.Errorf("serve started Node %d times, want none", r.calls)
			}
		})
	}

	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "notes.txt"), nil, 0o400); err != nil {
		t.Fatal(err)
	}
	var r recorder
	var stderr bytes.Buffer
	if code := serve(t.Context(), other, mounted, nil, r.run, &stderr); code != 0 || r.calls != 1 {
		t.Errorf("serve() beside a read-only file of the user's own = %d, %d starts, %q; want 0, one", code, r.calls, stderr.String())
	}
}

// TestServeIgnoresStaleCheckFile: a write-check file another user left
// behind, which this one cannot write, does not make a writable /config
// look unwritable, and is left alone; serve's own leaves nothing.
func TestServeIgnoresStaleCheckFile(t *testing.T) {
	t.Parallel()
	skipRoot(t)
	dir := t.TempDir()
	stale := filepath.Join(dir, ".divbast-write-check")
	if err := os.WriteFile(stale, []byte("someone else's"), 0o400); err != nil {
		t.Fatal(err)
	}
	var r recorder
	var stderr bytes.Buffer
	if code := serve(t.Context(), dir, mounted, nil, r.run, &stderr); code != 0 || r.calls != 1 || stderr.Len() != 0 {
		t.Errorf("serve() beside a stale check file = %d, %d starts, %q; want 0, one, nothing", code, r.calls, stderr.String())
	}
	left, err := filepath.Glob(filepath.Join(dir, ".divbast-write-check*"))
	if err != nil || !slices.Equal(left, []string{stale}) {
		t.Errorf("write-check files left: %q, %v; want the stale one alone", left, err)
	}
}

// TestServeRefusesOtherPort: a PORT other than 8080, as a compose file
// copied from an upstream's docs may set, stops serve before Node starts,
// saying so: the image serves on 8080, which its health check and
// contract name. 8080 itself, and PORT unset or empty, start.
func TestServeRefusesOtherPort(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		environ []string
		want    string
	}{
		{"5055", []string{"PORT=5055"}, "divbast-template: PORT is 5055; this image serves on 8080, so leave PORT unset\n"},
		{"not a number", []string{"PORT=http"}, "divbast-template: PORT is http; this image serves on 8080, so leave PORT unset\n"},
		{"8080", []string{"PORT=8080"}, ""},
		{"unset", nil, ""},
		{"empty", []string{"PORT="}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var r recorder
			var stderr bytes.Buffer
			code := serve(t.Context(), t.TempDir(), mounted, tt.environ, r.run, &stderr)
			switch {
			case tt.want != "" && (code != 1 || r.calls != 0 || stderr.String() != tt.want):
				t.Errorf("serve() = %d, %d starts, %q; want 1, none, %q", code, r.calls, stderr.String(), tt.want)
			case tt.want == "" && (code != 0 || r.calls != 1 || stderr.Len() != 0):
				t.Errorf("serve() = %d, %d starts, %q; want 0, one, nothing", code, r.calls, stderr.String())
			}
		})
	}
}

// TestServeEnvironment: serve runs the app's server with the image's
// Node, in /app, never through npm or a shell, with the environment it
// was given and the three settings the image fixes, in place of any the
// environment holds; TZ and NODE_OPTIONS pass through as they are. It
// passes on the code Node ends with.
func TestServeEnvironment(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r := recorder{code: 143}
	var stderr bytes.Buffer
	environ := []string{
		"HOME=/", "NODE_ENV=development", "TZ=Australia/Melbourne", "PORT=8080",
		"NODE_OPTIONS=--max-old-space-size=512", "TMPDIR=/tmp",
	}
	code := serve(t.Context(), dir, mounted, environ, r.run, &stderr)
	if code != 143 || stderr.Len() != 0 {
		t.Errorf("serve() = %d, %q; want 143, nothing", code, stderr.String())
	}
	if want := []string{"/usr/bin/node", "/app/server.js"}; !slices.Equal(r.argv, want) {
		t.Errorf("argv = %q, want %q", r.argv, want)
	}
	if r.dir != "/app" {
		t.Errorf("working directory = %q, want /app", r.dir)
	}
	want := []string{
		"HOME=/", "TZ=Australia/Melbourne", "NODE_OPTIONS=--max-old-space-size=512",
		"NODE_ENV=production", "PORT=8080", "TMPDIR=" + filepath.Join(dir, "tmp"),
	}
	if !slices.Equal(r.env, want) {
		t.Errorf("env = %q, want %q", r.env, want)
	}
}

// TestServeMakesTmp: /config/tmp, which TMPDIR names, exists before Node
// starts, on a fresh /config and on one that has it.
func TestServeMakesTmp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tmp := filepath.Join(dir, "tmp")
	for range 2 {
		r := recorder{check: []string{tmp}}
		var stderr bytes.Buffer
		if code := serve(t.Context(), dir, mounted, nil, r.run, &stderr); code != 0 || r.calls != 1 || stderr.Len() != 0 {
			t.Fatalf("serve() = %d, %d starts, %q; want 0, one, nothing", code, r.calls, stderr.String())
		}
		if want := map[string]string{tmp: "0700"}; !maps.Equal(r.made, want) {
			t.Errorf("when Node started: %v, want %v", r.made, want)
		}
	}
}

// TestServeEmptiesTmp: serve empties /config/tmp before Node starts,
// so that the temporary files of a run that was killed do not pile up
// there; it keeps the folder itself, and removes a link in it without
// following it.
func TestServeEmptiesTmp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tmp := filepath.Join(dir, "tmp")
	if err := os.MkdirAll(filepath.Join(tmp, "sub", "deeper"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"left.part", "sub/part", "sub/deeper/more"} {
		if err := os.WriteFile(filepath.Join(tmp, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	kept := filepath.Join(t.TempDir(), "kept")
	if err := os.WriteFile(kept, []byte("elsewhere"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(kept), filepath.Join(tmp, "link")); err != nil {
		t.Fatal(err)
	}
	var r recorder
	var stderr bytes.Buffer
	if code := serve(t.Context(), dir, mounted, nil, r.run, &stderr); code != 0 || r.calls != 1 || stderr.Len() != 0 {
		t.Fatalf("serve() = %d, %d starts, %q; want 0, one, nothing", code, r.calls, stderr.String())
	}
	left, err := os.ReadDir(tmp)
	if err != nil || len(left) != 0 {
		t.Errorf("%s holds %v, %v; want it there, and empty", tmp, left, err)
	}
	if b, err := os.ReadFile(kept); err != nil || string(b) != "elsewhere" { //nolint:gosec // G304: the test's own file
		t.Errorf("the file the link led to is now %q, %v; want it untouched", b, err)
	}
}

// TestServeReplacesLinkedTmp: a /config/tmp that is a link, to a folder
// outside /config, or anything else but a folder, is removed itself,
// never what it leads to, and a real folder of mode 0700 made in its
// place, which serve then empties: emptying the link would empty the
// folder it leads to.
func TestServeReplacesLinkedTmp(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		make func(t *testing.T, tmp string) (check func(t *testing.T))
	}{
		{"link to a folder", func(t *testing.T, tmp string) func(t *testing.T) {
			t.Helper()
			outside := t.TempDir()
			kept := filepath.Join(outside, "kept")
			if err := os.WriteFile(kept, []byte("elsewhere"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, tmp); err != nil {
				t.Fatal(err)
			}
			return func(t *testing.T) {
				t.Helper()
				if b, err := os.ReadFile(kept); err != nil || string(b) != "elsewhere" { //nolint:gosec // G304: the test's own file
					t.Errorf("the file in the folder tmp led to is now %q, %v; want it untouched", b, err)
				}
			}
		}},
		{"link to nothing", func(t *testing.T, tmp string) func(t *testing.T) {
			t.Helper()
			if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), tmp); err != nil {
				t.Fatal(err)
			}
			return func(*testing.T) {}
		}},
		{"a file", func(t *testing.T, tmp string) func(t *testing.T) {
			t.Helper()
			if err := os.WriteFile(tmp, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			return func(*testing.T) {}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tmp := filepath.Join(dir, "tmp")
			check := tt.make(t, tmp)
			var r recorder
			var stderr bytes.Buffer
			if code := serve(t.Context(), dir, mounted, nil, r.run, &stderr); code != 0 || r.calls != 1 || stderr.Len() != 0 {
				t.Fatalf("serve() = %d, %d starts, %q; want 0, one, nothing", code, r.calls, stderr.String())
			}
			check(t)
			fi, err := os.Lstat(tmp)
			if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
				t.Errorf("%s: %v, %v; want a real folder of mode 0700", tmp, fi, err)
			}
			if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
				t.Errorf("%s holds %v, %v; want it empty", tmp, left, err)
			}
		})
	}
}

// TestServeNeedsConfigThere: with no /config at all, the line says the
// image needs one mounted there, not a chown of a folder that is not
// there.
func TestServeNeedsConfigThere(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "config")
	var r recorder
	var stderr bytes.Buffer
	want := "divbast-template: " + dir + " does not exist. The app keeps all its state there, so mount a volume or a folder at " + dir + "\n"
	if code := serve(t.Context(), dir, mounted, nil, r.run, &stderr); code != 1 || r.calls != 0 || stderr.String() != want {
		t.Errorf("serve() with no %s = %d, %d starts, %q; want 1, none, %q", dir, code, r.calls, stderr.String(), want)
	}
}

// TestServeJudgesLinkedEntryByTarget: the check on what the app writes
// follows a link, since it only reads, and so judges the place the app
// would write to: a tmp linked to a folder that uid 65532 can write
// passes, and one it cannot write is refused, named by its path in
// /config.
func TestServeJudgesLinkedEntryByTarget(t *testing.T) {
	t.Parallel()
	skipRoot(t)
	for _, tt := range []struct {
		name string
		mode fs.FileMode
		want int
	}{
		{"writable target", 0o700, 0},
		{"target another's", 0o500, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir, target := t.TempDir(), t.TempDir()
			if err := os.Chmod(target, tt.mode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(target, 0o700) }) //nolint:gosec // G302: so t.TempDir can remove it
			link := filepath.Join(dir, "tmp")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			var r recorder
			var stderr bytes.Buffer
			code := serve(t.Context(), dir, mounted, nil, r.run, &stderr)
			if code != tt.want || (tt.want == 0) != (r.calls == 1) {
				t.Errorf("serve() = %d, %d starts, %q; want %d", code, r.calls, stderr.String(), tt.want)
			}
			if tt.want == 1 && stderr.String() != refusal(link, dir) {
				t.Errorf("stderr = %q, want %q", stderr.String(), refusal(link, dir))
			}
		})
	}
}

// mounted is the mount check every serve test but the mount's own takes:
// something is mounted at every dir.
func mounted(string) (bool, error) { return true, nil }

// TestServeNeedsConfigMounted: with nothing mounted at /config, the
// image's own empty folder on its read-only root, serve says to mount a
// volume or a folder there, and starts nothing; with a mount table it
// cannot read, it goes on to its other checks.
func TestServeNeedsConfigMounted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var r recorder
	var stderr bytes.Buffer
	none := func(string) (bool, error) { return false, nil }
	want := "divbast-template: nothing is mounted at " + dir + ". The app keeps all its state there, so mount a volume or a folder at " + dir + "\n"
	if code := serve(t.Context(), dir, none, nil, r.run, &stderr); code != 1 || r.calls != 0 || stderr.String() != want {
		t.Errorf("serve() with nothing mounted = %d, %d starts, %q; want 1, none, %q", code, r.calls, stderr.String(), want)
	}
	stderr.Reset()
	unreadable := func(string) (bool, error) { return false, fs.ErrNotExist }
	if code := serve(t.Context(), dir, unreadable, nil, r.run, &stderr); code != 0 || r.calls != 1 {
		t.Errorf("serve() with no mount table = %d, %d starts, %q; want 0, one", code, r.calls, stderr.String())
	}
}

// TestMountedIn reads mount tables as /proc/self/mountinfo writes them:
// a volume at /config, one at a path the kernel escapes, and none.
func TestMountedIn(t *testing.T) {
	t.Parallel()
	const root = "36 35 0:31 / / ro,relatime master:1 - overlay overlay rw\n"
	for _, tt := range []struct {
		name, table, dir string
		want             bool
	}{
		{"a volume at /config", root + "40 36 254:1 /volumes/x/_data /config rw,relatime - ext4 /dev/vda1 rw\n", "/config", true},
		{"nothing at /config", root + "40 36 0:40 / /tmp rw - tmpfs tmpfs rw\n", "/config", false},
		{"a path with a space", root + "40 36 254:1 / /my\\040config rw - ext4 /dev/vda1 rw\n", "/my config", true},
		{"not a prefix", root + "40 36 254:1 / /config2 rw - ext4 /dev/vda1 rw\n", "/config", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "mountinfo")
			if err := os.WriteFile(path, []byte(tt.table), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := mountedIn(path, tt.dir)
			if err != nil || got != tt.want {
				t.Errorf("mountedIn(%q) = %t, %v; want %t", tt.dir, got, err, tt.want)
			}
		})
	}
	if _, err := mountedIn(filepath.Join(t.TempDir(), "none"), "/config"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("mountedIn() with no table: %v, want fs.ErrNotExist", err)
	}
	bad := filepath.Join(t.TempDir(), "mountinfo")
	if err := os.WriteFile(bad, []byte("40 36 254:1 / /x\\04\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mountedIn(bad, "/config"); err == nil {
		t.Error("mountedIn() of a cut escape: no error")
	}
	if !strings.HasPrefix(mountInfo, "/proc/") {
		t.Errorf("mountInfo = %q, want the kernel's own table", mountInfo)
	}
}
