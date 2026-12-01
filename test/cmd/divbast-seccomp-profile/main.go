// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Command divbast-seccomp-profile writes chromium-seccomp.json, the
// seccomp profile the image needs: Docker's default profile, from the copy
// divbast/ci carries at the commit the workflows pin, with one rule added
// that allows the syscalls Chromium's namespace sandbox needs to start
// with no capability at all.
//
// Usage:
//
//	divbast-seccomp-profile [-C DIR] [-check]
//
// It lives in the test module, which imports divbast/ci, and runs as
// `go -C test run ./cmd/divbast-seccomp-profile`: it works on the
// repository's root, by default the test module's parent, or the
// directory -C names, after `just setup` has checked divbast/ci out
// into .ci. It refuses a copy of
// Docker's default profile whose sha256 is not the one ci pins beside it.
// The profile is written as JSON indented by two spaces, with Docker's
// fields in Docker's order, and ends in a newline, so the same copy
// always gives the same bytes. With -check, it writes nothing, and fails
// unless the profile is already what it would write.
//
// Exit codes:
//
//	0  the profile was written, or with -check it is already what it
//	   would write; or -h or -help asked for the usage, which goes to
//	   stderr
//	1  the copy could not be read, or is not the one ci pins; the profile
//	   could not be written or read; or with -check it is not what it
//	   would write
//	2  the command line is wrong
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/divbast/ci/contract"
)

const name = "divbast-seccomp-profile"

// The files it reads and writes, relative to the repository's root.
const (
	// dockerDefault is divbast/ci's copy of Docker's default profile.
	dockerDefault = ".ci/contract/seccomp/docker-default.json"
	// profileFile is the profile the image needs.
	profileFile = "chromium-seccomp.json"
)

// additions are the syscalls the profile allows beyond Docker's default:
// clone with the namespace flags and unshare, which Chromium's namespace
// sandbox makes its user, PID and network namespaces with, and chroot,
// which it moves each sandboxed process into an empty directory with.
// Each must be one of contract.AllowedSeccompAdditions. The contract also
// allows clone3 and setns, which Chromium was shown not to need, under
// Docker and rootless Podman on amd64 and arm64, so the profile leaves
// them out.
var additions = []string{"clone", "unshare", "chroot"}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("C", "..", "the repository's `directory`")
	check := flags.Bool("check", false, "write nothing, and fail unless the profile is what it would write")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		complain(stderr, "unexpected argument %q", flags.Arg(0))
		return 2
	}

	root, err := os.OpenRoot(*dir)
	if err != nil {
		complain(stderr, "%v", err)
		return 1
	}
	defer func() { _ = root.Close() }()

	base, err := root.ReadFile(dockerDefault)
	if err != nil {
		complain(stderr, "%v: just setup checks divbast/ci out into .ci", err)
		return 1
	}
	if sum := sha256.Sum256(base); hex.EncodeToString(sum[:]) != contract.DockerDefaultSeccompSHA256 {
		complain(stderr, "%s has sha256 %s, not %s, which divbast/ci pins: just setup moves .ci to the workflows' pin",
			dockerDefault, hex.EncodeToString(sum[:]), contract.DockerDefaultSeccompSHA256)
		return 1
	}
	want, err := generate(base, additions)
	if err != nil {
		complain(stderr, "%s: %v", dockerDefault, err)
		return 1
	}

	if *check {
		got, err := root.ReadFile(profileFile)
		if err != nil {
			complain(stderr, "%v", err)
			return 1
		}
		if !bytes.Equal(got, want) {
			complain(stderr, "%s is not what Docker's default profile at the ci pin, %s, and the additions give: go -C test run ./cmd/%s writes it",
				profileFile, contract.DockerDefaultSeccompTag, name)
			return 1
		}
		return say(stdout, stderr, "%s is Docker's default profile at %s with its additions\n", profileFile, contract.DockerDefaultSeccompTag)
	}
	if err := root.WriteFile(profileFile, want, 0o644); err != nil {
		complain(stderr, "%v", err)
		return 1
	}
	return say(stdout, stderr, "wrote %s from Docker's default profile at %s\n", profileFile, contract.DockerDefaultSeccompTag)
}

// generate returns base, a seccomp profile in JSON, with one rule added
// after its own that allows names, every top-level field in base's
// order, indented by two spaces and ending in a newline.
func generate(base []byte, names []string) ([]byte, error) {
	keys, fields, err := topLevel(base)
	if err != nil {
		return nil, err
	}
	raw, ok := fields["syscalls"]
	if !ok {
		return nil, errors.New("it has no syscalls")
	}
	var rules []json.RawMessage
	if err = json.Unmarshal(raw, &rules); err != nil {
		return nil, fmt.Errorf("its syscalls are not a list of rules: %w", err)
	}
	rule, err := marshal(struct {
		Names  []string `json:"names"`
		Action string   `json:"action"`
	}{names, "SCMP_ACT_ALLOW"})
	if err != nil {
		return nil, err
	}
	if fields["syscalls"], err = marshal(append(rules, rule)); err != nil {
		return nil, err
	}

	var compact bytes.Buffer
	compact.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			compact.WriteByte(',')
		}
		key, err := marshal(k)
		if err != nil {
			return nil, err
		}
		compact.Write(key)
		compact.WriteByte(':')
		compact.Write(fields[k])
	}
	compact.WriteByte('}')
	var out bytes.Buffer
	if err := json.Indent(&out, compact.Bytes(), "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// topLevel returns the keys of the JSON object in b, in its order, and
// each one's value.
func topLevel(b []byte) (keys []string, fields map[string]json.RawMessage, err error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, nil, errors.New("it is not a JSON object")
	}
	fields = map[string]json.RawMessage{}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return nil, nil, err
		}
		k, _ := t.(string) // an object's next token is always its key
		if _, seen := fields[k]; seen {
			return nil, nil, fmt.Errorf("it holds the field %q twice", k)
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return nil, nil, fmt.Errorf("its field %q: %w", k, err)
		}
		keys = append(keys, k)
		fields[k] = v
	}
	if _, err := d.Token(); err != nil {
		return nil, nil, err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, nil, errors.New("it holds more than one JSON value")
	}
	return keys, fields, nil
}

// marshal is json.Marshal with no HTML escaping, so a value goes out as
// it was written.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// say writes one line to stdout after the command's name, and returns 0,
// or 1 when the write fails.
func say(stdout, stderr io.Writer, format string, args ...any) int {
	if _, err := fmt.Fprintf(stdout, name+": "+format, args...); err != nil {
		complain(stderr, "%v", err)
		return 1
	}
	return 0
}

// complain writes one line to stderr, after the command's name. A failed
// write has nowhere better to go.
func complain(stderr io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(stderr, name+": "+format+"\n", args...)
}
