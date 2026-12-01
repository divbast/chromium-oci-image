// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Command divbast-pins writes the pnpm the build runs, and the Node majors
// Renovate may move the image to, from what the app's package.json names.
// Lifted from seerr-oci-image's, and generalised.
//
// Usage:
//
//	go run ./cmd/divbast-pins [-check] [-C DIR] [-package PATH|URL]
//
// It reads, in DIR, the repository's root by default, the app's
// package.json: app/package.json unless -package names another file in
// DIR, or an https URL, which may name the Containerfile's ARGs as
// ${NAME}, so that an app built from an upstream reads the upstream's at
// the commit its Containerfile pins, such as
//
//	https://raw.githubusercontent.com/<owner>/<app>/${APP_COMMIT}/package.json
//
// Its packageManager names the pnpm release the app builds with,
// pnpm@X.Y.Z, which the npm registry is asked for: its dist.integrity,
// the sha512 of the tarball, in hex, and that release's version go into
// the Containerfile's ARG PNPM_VERSION and ARG PNPM_SHA512, which must be
// adjacent and in that order. A corepack hash in packageManager
// (pnpm@X.Y.Z+sha512.<hex>) must be the registry's.
//
// Its engines.node gives renovate-bounds.json, in DIR, a Renovate preset
// an app's renovate.json extends: it holds DHI's Node images to the even
// (LTS) majors the range admits, so Renovate proposes a new Node major
// once the app admits it, and never before. The range must be
// alternatives joined by ||, each ^X.Y.Z, >=X.Y.Z or X.Y.Z, with X.x and
// X allowed; any other is an error.
//
// An app's Renovate runs it in each pull request that moves pnpm or its
// upstream, so pnpm and the Node bound move with the package.json that
// names them. With -check it writes nothing, prints what it would change,
// and exits 1 if anything would change, so CI holds both to package.json.
//
// Exit codes:
//
//	0  the files written, or, with -check, already current
//	1  with -check, the pin or the bounds file is stale; or package.json,
//	   its server or the registry refused what they need, engines.node
//	   could not be read, or a file could not be read, parsed or written
//	2  the command line is wrong
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const name = "divbast-pins"

// sources are where the command reads from outside the repository: the
// npm registry, and the client that reads it and an upstream's
// package.json.
type sources struct {
	registry string
	client   *http.Client
}

// upstream is where the command reads from outside its tests.
var upstream = sources{
	registry: "https://registry.npmjs.org",
	client:   &http.Client{Timeout: time.Minute},
}

var (
	pnpmARGs = regexp.MustCompile(`(?m)^ARG PNPM_VERSION=(.*)\nARG PNPM_SHA512=(.*)$`)
	// The forms test/packagejson reads, and no other: a release, and
	// corepack's sha512 of it.
	pnpmPM = regexp.MustCompile(`^pnpm@(\d+\.\d+\.\d+)(?:\+sha512\.([0-9a-f]{128}))?$`)
	// argRef is ${NAME}, an ARG named in a package.json URL.
	argRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
)

// errStatus is a reply other than 200.
var errStatus = errors.New("unexpected status")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], upstream, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run is the command, reading the registry from src.
func run(ctx context.Context, args []string, src sources, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	check := flags.Bool("check", false, "write nothing; say what is stale, and exit 1 if anything is")
	dir := flags.String("C", ".", "the repository's root `DIR`")
	pkgAt := flags.String("package", "app/package.json", "the app's package.json: a `PATH` in DIR, or an https URL naming the Containerfile's ARGs as ${NAME}")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		complain(stderr, "unexpected argument %q", flags.Arg(0))
		flags.Usage()
		return 2
	}
	root, err := os.OpenRoot(*dir)
	if err != nil {
		complain(stderr, "%v", err)
		return 1
	}
	defer func() { _ = root.Close() }() // each write is checked where it is made
	old, err := root.ReadFile("Containerfile")
	if err != nil {
		complain(stderr, "%v", err)
		return 1
	}
	oldBounds, err := root.ReadFile(boundsFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		complain(stderr, "%v", err)
		return 1
	}
	pkg, err := readPackage(ctx, src.client, root, old, *pkgAt)
	if err != nil {
		complain(stderr, "%v", err)
		return 1
	}
	updated, err := pin(ctx, src, old, pkg)
	if err != nil {
		complain(stderr, "%v", err)
		return 1
	}
	engines, ok := pkg.Engines["node"]
	if !ok {
		complain(stderr, "%s has no engines.node", pkg.from)
		return 1
	}
	bounds, err := nodeBounds(engines)
	if err != nil {
		complain(stderr, "%s: %v", pkg.from, err)
		return 1
	}
	if *check {
		return checked(stdout, stderr, old, updated, oldBounds, bounds)
	}
	for _, f := range []struct {
		name     string
		was, now []byte
		summary  []byte
	}{
		{"Containerfile", old, updated, append(pnpmARGs.Find(updated), '\n')},
		{boundsFile, oldBounds, bounds, bounds},
	} {
		if bytes.Equal(f.was, f.now) {
			continue
		}
		if err := root.WriteFile(f.name, f.now, 0o644); err != nil {
			complain(stderr, "%v", err)
			return 1
		}
		if _, err := fmt.Fprintf(stdout, "wrote %s:\n%s", f.name, f.summary); err != nil {
			complain(stderr, "write the summary: %v", err)
			return 1
		}
	}
	return 0
}

// checked is -check's answer: it prints what is stale, the Containerfile's
// pnpm pair or the bounds file, and returns the exit code, 1 if either is.
func checked(stdout, stderr io.Writer, old, updated, oldBounds, bounds []byte) int {
	code := 0
	if !bytes.Equal(old, updated) {
		code = 1
		was, now := pnpmARGs.Find(old), pnpmARGs.Find(updated)
		if _, err := fmt.Fprintf(stdout, "Containerfile is stale:\n-%s\n+%s\n",
			bytes.ReplaceAll(was, []byte("\n"), []byte("\n-")),
			bytes.ReplaceAll(now, []byte("\n"), []byte("\n+"))); err != nil {
			complain(stderr, "write the difference: %v", err)
		}
	}
	if !bytes.Equal(oldBounds, bounds) {
		code = 1
		if _, err := fmt.Fprintf(stdout, "%s is stale; it should read:\n%s", boundsFile, bounds); err != nil {
			complain(stderr, "write the difference: %v", err)
		}
	}
	return code
}

// appPackage is what the command reads of the app's package.json, with
// where it was read from.
type appPackage struct {
	from           string
	PackageManager string            `json:"packageManager"`
	Engines        map[string]string `json:"engines"`
}

// readPackage reads the package.json at, a path in root or an https URL
// whose ${NAME}s are containerfile's ARGs.
func readPackage(ctx context.Context, client *http.Client, root *os.Root, containerfile []byte, at string) (appPackage, error) {
	var body []byte
	var err error
	switch {
	case strings.HasPrefix(at, "https://"):
		if at, err = expand(containerfile, at); err != nil {
			return appPackage{}, err
		}
		body, err = getRetried(ctx, client, at)
	case strings.Contains(at, "://"):
		return appPackage{}, fmt.Errorf("-package %s is neither a path in the repository nor an https URL", at)
	default:
		body, err = root.ReadFile(at)
	}
	if err != nil {
		return appPackage{}, err
	}
	pkg := appPackage{from: at}
	if err := json.Unmarshal(body, &pkg); err != nil {
		return appPackage{}, fmt.Errorf("%s: %w", at, err)
	}
	return pkg, nil
}

// expand returns s with each ${NAME} in it the value of containerfile's
// one ARG NAME=<value> line.
func expand(containerfile []byte, s string) (string, error) {
	var errs []error
	out := argRef.ReplaceAllStringFunc(s, func(ref string) string {
		arg := argRef.FindStringSubmatch(ref)[1]
		m := regexp.MustCompile(`(?m)^ARG `+regexp.QuoteMeta(arg)+`=(\S+)$`).FindAllSubmatch(containerfile, -1)
		if len(m) != 1 {
			errs = append(errs, fmt.Errorf("the Containerfile must hold one ARG %s=<value> line for %s, not %d", arg, s, len(m)))
			return ref
		}
		return string(m[0][1])
	})
	if err := errors.Join(errs...); err != nil {
		return "", err
	}
	if strings.Contains(out, "${") {
		return "", fmt.Errorf("%s holds a ${ with no ARG name and } after it", s)
	}
	return out, nil
}

// pin returns containerfile with its pnpm ARGs set to the release pkg
// names.
func pin(ctx context.Context, src sources, containerfile []byte, pkg appPackage) ([]byte, error) {
	if n := len(pnpmARGs.FindAllIndex(containerfile, -1)); n != 1 {
		return nil, fmt.Errorf("the Containerfile has %d pairs of lines matching %s, not 1", n, pnpmARGs)
	}
	pm := pnpmPM.FindStringSubmatch(pkg.PackageManager)
	if pm == nil {
		return nil, fmt.Errorf("%s has packageManager %q, not of the form pnpm@X.Y.Z or pnpm@X.Y.Z+sha512.<hex>", pkg.from, pkg.PackageManager)
	}
	version, corepack := pm[1], pm[2]

	var release struct {
		Version string `json:"version"`
		Dist    struct {
			Integrity string `json:"integrity"`
			Tarball   string `json:"tarball"`
		} `json:"dist"`
	}
	body, err := getRetried(ctx, src.client, src.registry+"/pnpm/"+version)
	if err == nil {
		err = json.Unmarshal(body, &release)
	}
	if err != nil {
		return nil, fmt.Errorf("pnpm %s on the registry: %w", version, err)
	}
	if release.Version != version {
		return nil, fmt.Errorf("the registry answered for pnpm %s with version %q", version, release.Version)
	}
	// The Containerfile downloads the tarball from the registry's own path.
	if want := "/pnpm/-/pnpm-" + version + ".tgz"; !strings.HasSuffix(release.Dist.Tarball, want) {
		return nil, fmt.Errorf("pnpm %s's tarball is %q, not at %s", version, release.Dist.Tarball, want)
	}
	sum, err := sha512Hex(release.Dist.Integrity)
	if err != nil {
		return nil, fmt.Errorf("pnpm %s: %w", version, err)
	}
	if corepack != "" && corepack != sum {
		return nil, fmt.Errorf("packageManager in %s hashes pnpm %s as %s; the registry gives %s", pkg.from, version, corepack, sum)
	}

	pair := "ARG PNPM_VERSION=" + version + "\nARG PNPM_SHA512=" + sum
	return pnpmARGs.ReplaceAllLiteral(containerfile, []byte(pair)), nil
}

// sha512Hex returns the hex digest of a Subresource Integrity value,
// which must be one sha512.
func sha512Hex(integrity string) (string, error) {
	b64, ok := strings.CutPrefix(integrity, "sha512-")
	if !ok || strings.ContainsAny(b64, " \t") {
		return "", fmt.Errorf("dist.integrity %q is not one sha512", integrity)
	}
	sum, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(sum) != 64 {
		return "", fmt.Errorf("dist.integrity %q is not one sha512", integrity)
	}
	return hex.EncodeToString(sum), nil
}

// getRetried downloads url, with three tries.
func getRetried(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	var last error
	for try := range 3 {
		if try > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(try) * 5 * time.Second):
			}
		}
		body, err := get(ctx, client, url)
		if err == nil {
			return body, nil
		}
		last = err
		if errors.Is(err, errStatus) {
			break // the server answers the same again
		}
	}
	return nil, last
}

// get downloads url, and fails on any status but 200.
func get(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }() // a read error is returned below
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %w %s", url, errStatus, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", url, err)
	}
	return body, nil
}

// complain writes one line to w, prefixed with the command's name.
func complain(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, name+": "+format+"\n", args...) // stderr is the last resort
}
