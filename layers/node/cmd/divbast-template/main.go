// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Command divbast-template is the Node layer's PID 1, which runs the
// app's server on the image's Node, and its health check and version.
// Lifted from seerr-oci-image's divbast-seerr, and generalised.
//
// Usage:
//
//	divbast-template serve    run the app, and stop it when told
//	divbast-template health   check the app answers, on every address
//	divbast-template version  print the version
//
// serve refuses a PORT other than 8080, which the image serves on; checks
// /config is there, that a volume or folder is mounted at it, as the
// kernel's mount table says, and that it can write it, and each of the
// files and folders in it that the app writes, where they already exist;
// creates /config/tmp, which TMPDIR names for the app, and empties it of
// what a run that was killed left there; and runs the app's server
// unchanged, in /app:
//
//	/usr/bin/node /app/server.js
//
// with its environment, and NODE_ENV=production, PORT=8080 and
// TMPDIR=/config/tmp in place of any it holds. A SIGTERM or SIGINT it
// gets becomes one SIGTERM to Node; such a stop exits 0 when Node ends on
// it, as does one that comes before Node starts, or after it ends. When
// Node ends on its own, serve exits with its code.
//
// health prints nothing when the app answers GET /healthz with 200 and
// GET / with exactly the page, and listens on 8080 on every address, and
// a "healthz: <reason>" or "page: <reason>" line for each half that does
// not, or one "listen: <reason>" line.
//
// Exit codes:
//
//	0    healthy, the version printed, or a stop serve was sent that
//	     Node ended on
//	1    PORT is not 8080, /config could not be prepared, Node could not
//	     be started, or health did not hold
//	2    the command line is wrong
//	137  Node did not stop within the bound, and was killed
//	*    any other: the code Node exited with on its own
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/divbast/oci-image-template/layers/node/internal/probe"
	"github.com/divbast/oci-image-template/layers/node/internal/supervise"
)

// version is set at build time, with -ldflags "-X main.version=…": the
// app's version.
var version = "dev"

const (
	// configDir is where the app keeps all its state, and the image's one
	// writable mount.
	configDir = "/config"
	// appDir is the app's tree, and its working directory.
	appDir = "/app"
	// port is the one port the image serves on.
	port = 8080
	// owner is the image's user and group, whom /config must belong to.
	owner = "65532:65532"
)

// node is the app's server, on the image's Node: never npm, never a
// shell. An app names its own entry point here, as Seerr's
// /app/dist/index.js.
var node = []string{"/usr/bin/node", "/app/server.js"}

// writeCheck names the file serve creates and removes in /config, to
// learn whether the app can write there before the app finds out halfway
// through its start. CreateTemp puts a random part where the * is, and
// creates the file only if no file has that name, so a check file another
// user left behind can never make a writable /config look unwritable.
const writeCheck = ".divbast-write-check-*"

// written are the files and folders in /config that the app writes: here
// tmp alone, the folder TMPDIR names, since the demo writes nothing of
// its own. An app lists every one it writes, as Seerr's lists its
// settings, its database, its logs and its caches, read from its every
// write under its own directory. A /config carried over from another
// image, owned by that image's user and given to uid 65532 at its top
// alone, would otherwise start the app, which then stops on the first of
// these it cannot write, and again at each restart.
var written = []string{
	"tmp",
}

// The modes access(2) checks, as Linux and macOS number them.
const (
	mayWrite = 0o2
	mayEnter = 0o1
)

// within bounds each of health's two exchanges, inside the HEALTHCHECK's
// timeout, which clears both, one after the other.
const within = 4 * time.Second

func main() {
	if len(os.Args) != 2 {
		usage()
	}
	switch os.Args[1] {
	case "serve":
		s, ctx := catchStops()
		os.Exit(s.exit(serve(ctx, configDir, mountedHere, os.Environ(), s.running(runIn), os.Stderr)))
	case "health":
		os.Exit(health(context.Background(), os.Stderr))
	case "version":
		fmt.Println(version)
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: divbast-template serve | health | version")
	os.Exit(2)
}

// runFunc runs Node in dir until it ends, as runIn does.
type runFunc func(ctx context.Context, dir string, argv, env []string) (int, error)

// runIn is supervise.Run, in dir.
func runIn(ctx context.Context, dir string, argv, env []string) (int, error) {
	if err := os.Chdir(dir); err != nil {
		return 1, err
	}
	return supervise.Run(ctx, argv, env)
}

// serve prepares dir for the app and runs the app's server through run,
// in appDir, with environ less what the image fixes, and plus it, unless
// ctx has ended first: a stop, which it returns 0 for. It returns the
// exit code, after one line to stderr when something failed.
func serve(ctx context.Context, dir string, mounted mountFunc, environ []string, run runFunc, stderr io.Writer) int {
	want := strconv.Itoa(port)
	for _, kv := range environ {
		if v, ok := strings.CutPrefix(kv, "PORT="); ok && v != "" && v != want {
			complain(stderr, "PORT is %s; this image serves on %s, so leave PORT unset", v, want)
			return 1
		}
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		complain(stderr, "%s does not exist. The app keeps all its state there, so mount a volume or a folder at %s", dir, dir)
		return 1
	}
	if unmounted(mounted, dir) {
		complain(stderr, "nothing is mounted at %s. The app keeps all its state there, so mount a volume or a folder at %s", dir, dir)
		return 1
	}
	if err := writable(dir); err != nil {
		complain(stderr, "%s cannot be written by uid %d (%v). %s", dir, os.Getuid(), reason(err), giveAll(dir))
		return 1
	}
	if path, err := foreign(dir); err != nil {
		complain(stderr, "%s cannot be written by uid %d (%v). %s", path, os.Getuid(), err, giveAll(dir))
		return 1
	}
	tmp := filepath.Join(dir, "tmp")
	if err := unlink(tmp); err != nil {
		complain(stderr, "could not replace %s with a folder: %v. %s", tmp, reason(err), giveAll(dir))
		return 1
	}
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		complain(stderr, "could not create %s: %v", tmp, reason(err))
		return 1
	}
	if err := empty(tmp); err != nil {
		complain(stderr, "could not empty %s: %v. %s", tmp, reason(err), giveAll(dir))
		return 1
	}
	fixed := []string{"NODE_ENV=production", "PORT=" + want, "TMPDIR=" + tmp}
	env := make([]string, 0, len(environ)+len(fixed))
	for _, kv := range environ {
		if !slices.ContainsFunc(fixed, func(f string) bool { return sameName(kv, f) }) {
			env = append(env, kv)
		}
	}
	env = append(env, fixed...)
	if ctx.Err() != nil {
		return 0 // stopped before Node started
	}
	code, err := run(ctx, appDir, node, env)
	if err != nil {
		complain(stderr, "%v", err)
	}
	return code
}

// sameName reports whether the environment entries a and b set the same
// variable.
func sameName(a, b string) bool {
	an, _, _ := strings.Cut(a, "=")
	bn, _, _ := strings.Cut(b, "=")
	return an == bn
}

// writable creates a file in dir no other has the name of, and removes
// it.
func writable(dir string) error {
	f, err := os.CreateTemp(dir, writeCheck)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name()) // the close's error says more
		return err
	}
	return os.Remove(f.Name())
}

// foreign returns the first of written, in dir, that exists and that this
// user cannot write, or, for a folder, cannot write or enter, with what
// access(2) said of it. It follows a link on purpose: it only reads, and
// so judges the place the app would write to, as a folder linked to one
// on another volume, which passes when that folder is this user's to
// write, and is refused, named by its path in dir, when it is not.
func foreign(dir string) (string, error) {
	for _, name := range written {
		path := filepath.Join(dir, name)
		fi, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			// The app makes it; or a file stands where its folder should,
			// which serve's own folders, or the app's, then fail on, saying
			// so
			continue
		}
		if err != nil {
			return path, reason(err)
		}
		mode := uint32(mayWrite)
		if fi.IsDir() {
			mode |= mayEnter
		}
		if err := syscall.Access(path, mode); err != nil {
			return path, err
		}
	}
	return "", nil
}

// reason is err without the operation and path a PathError adds, which
// the line names already.
func reason(err error) error {
	if pe := (*fs.PathError)(nil); errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// unlink removes what is at path when it is not a real folder: a link,
// which is removed itself, never what it leads to, or a file. MkdirAll
// then makes a real folder there, and empty never empties a folder
// outside /config through a link.
func unlink(path string) error {
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil // MkdirAll makes it
	case err != nil:
		return err
	case fi.IsDir():
		return nil
	}
	return os.Remove(path)
}

// empty removes everything in dir, a real folder, and keeps dir. A link
// in it is removed, never followed.
func empty(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// giveAll says what to do when something in dir is not this user's to
// write.
func giveAll(dir string) string {
	return fmt.Sprintf("The app writes everything in %s, so give it, and everything in it, to uid 65532: "+
		"chown -R %s <dir> as root, where <dir> is the folder mounted at %s", dir, owner, dir)
}

// health checks the app, as package probe does.
func health(ctx context.Context, stderr io.Writer) int {
	return probe.Probe(ctx, probe.Options{
		Origin: "http://127.0.0.1:" + strconv.Itoa(port), Within: within, Port: port, Proc: "/proc",
	}, stderr)
}

// complain writes one line to stderr, after the command's name.
func complain(stderr io.Writer, format string, args ...any) {
	// A failed write to stderr leaves nowhere better to report it.
	_, _ = fmt.Fprintln(stderr, "divbast-template:", fmt.Sprintf(format, args...))
}
