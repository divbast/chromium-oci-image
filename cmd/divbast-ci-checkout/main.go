// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Command divbast-ci-checkout checks divbast/ci out into .ci at the one
// commit the workflows call it at, as `just ci-checkout` does, for where
// just is not installed: Renovate's pull request that moves the pin of
// divbast/ci runs it before divbast-seccomp-profile, which reads .ci, so
// the profile is written from Docker's default profile at the new pin.
// It imports nothing from divbast/ci, so it builds before .ci exists.
//
// Usage:
//
//	divbast-ci-checkout [-C DIR]
//
// It runs from the repository's root, or the one -C names. It reads
// every workflow in .github/workflows, takes the ref of each `uses:` of
// one of divbast/ci's workflows, and requires one ref in all, a full
// commit SHA. When .ci is a checkout at that commit already, it does
// nothing more. Otherwise it fetches that one commit with git, at depth
// 1, into .ci, and deletes .ci/bin, which holds tools built from the
// commit before. It refuses a .ci with changes of its own.
//
// Exit codes:
//
//	0  .ci is at the pinned commit; or -h or -help asked for the usage,
//	   which goes to stderr
//	1  the workflows do not call divbast/ci at one full commit SHA; .ci
//	   holds changes of its own; or git failed
//	2  the command line is wrong
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const name = "divbast-ci-checkout"

// ciURL is where divbast/ci is fetched from.
var ciURL = "https://github.com/divbast/ci"

// ciDir is the checkout, relative to the repository's root.
const ciDir = ".ci"

// usesRE matches a `uses:` of one of divbast/ci's workflows, in any case,
// as the justfile's ci-checkout does, and captures its ref.
var usesRE = regexp.MustCompile(`(?im)^[ \t]*(?:-[ \t]+)?uses:[ \t]*["']?divbast/ci/[^@\s"']+@([^\s"'#]+)`)

// shaRE is a full commit SHA, as git writes one.
var shaRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("C", ".", "the repository's `directory`")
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

	sha, err := pin(*dir)
	if err != nil {
		complain(stderr, "%v", err)
		return 1
	}
	ci := filepath.Join(*dir, ciDir)
	if head, err := git(ctx, ci, "rev-parse", "HEAD"); err == nil && head == sha {
		return say(stdout, stderr, "%s is already at %s\n", ciDir, sha)
	}
	if _, err := os.Stat(filepath.Join(ci, ".git")); err == nil {
		changed, err := git(ctx, ci, "status", "--porcelain")
		if err != nil {
			complain(stderr, "%v", err)
			return 1
		}
		if changed != "" {
			complain(stderr, "moving %s to %s would carry its own changes across, or stop on them; save or discard them first:\n%s",
				ciDir, sha, changed)
			return 1
		}
	}
	for _, step := range [][]string{
		{"init", "-q", ci},
		{"-C", ci, "fetch", "-q", "--depth", "1", ciURL, sha},
		{"-C", ci, "checkout", "-q", "FETCH_HEAD"},
	} {
		if _, err := git(ctx, "", step...); err != nil {
			complain(stderr, "%v", err)
			return 1
		}
	}
	if err := os.RemoveAll(filepath.Join(ci, "bin")); err != nil {
		complain(stderr, "%v", err)
		return 1
	}
	return say(stdout, stderr, "checked divbast/ci out into %s at %s\n", ciDir, sha)
}

// pin returns the one ref the workflows under dir call divbast/ci at,
// which must be a full commit SHA.
func pin(dir string) (string, error) {
	var refs []string
	for _, pattern := range []string{"*.yml", "*.yaml"} {
		files, err := filepath.Glob(filepath.Join(dir, ".github", "workflows", pattern))
		if err != nil {
			return "", err
		}
		for _, f := range files {
			b, err := os.ReadFile(f) //nolint:gosec // G304: the repository's own workflows
			if err != nil {
				return "", err
			}
			for _, m := range usesRE.FindAllStringSubmatch(string(b), -1) {
				refs = append(refs, m[1])
			}
		}
	}
	slices.Sort(refs)
	refs = slices.Compact(refs)
	if len(refs) != 1 || !shaRE.MatchString(refs[0]) {
		found := strings.Join(refs, " ")
		if found == "" {
			found = "none"
		}
		return "", fmt.Errorf("the workflows must call divbast/ci at one full commit SHA, not at: %s", found)
	}
	return refs[0], nil
}

// git runs git with args, in dir when it is not empty, and returns its
// output, trimmed. Its error holds what git wrote to stderr.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // G204: git alone, with the arguments run builds from the pinned SHA and fixed paths
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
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
