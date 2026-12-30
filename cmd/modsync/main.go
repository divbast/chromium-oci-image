// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Command modsync keeps the test module in step with the root module:
// for every module both require, test/go.mod gets the root's version,
// and test/go.sum the root go.sum's lines for it, in place of its own.
// The test module imports divbast/ci through a replace of ../.ci, the
// checkout just setup makes. Renovate's clone has no .ci, so Renovate
// leaves it alone and runs this after each Go update of the root
// module but a major instead. It reads and writes the four files alone, and runs go
// mod edit, which reads one go.mod and needs neither .ci nor the
// network.
//
// Usage:
//
//	modsync [-C DIR] [-check]
//
// It runs from the repository's root, or the one -C names. With -check,
// it writes nothing, and fails naming each difference.
//
// Exit codes:
//
//	0  in step, or brought in step; or -h or -help asked for the usage,
//	   which goes to stderr
//	1  out of step, under -check; or a file could not be read or written,
//	   or go mod edit failed
//	2  the command line is wrong
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

const name = "modsync"

// testDir is the test module, relative to the repository's root.
const testDir = "test"

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("C", ".", "the repository's `directory`")
	check := flags.Bool("check", false, "write nothing, and fail naming each difference")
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

	diffs, err := syncModules(ctx, *dir, *check)
	if err != nil {
		complain(stderr, "%v", err)
		return 1
	}
	if *check {
		if len(diffs) > 0 {
			for _, d := range diffs {
				complain(stderr, "%s", d)
			}
			complain(stderr, "%s is out of step with the root module: go run ./cmd/%s brings it in step", testDir, name)
			return 1
		}
		return say(stdout, stderr, "%s is in step with the root module\n", testDir)
	}
	return say(stdout, stderr, "%s is in step with the root module, after %d change(s)\n", testDir, len(diffs))
}

// syncModules finds each difference between the test module and the
// root module in the modules both require, and, unless check is set,
// writes the test module's go.mod and go.sum so there is none.
func syncModules(ctx context.Context, dir string, check bool) ([]string, error) {
	rootReq, err := requires(ctx, dir)
	if err != nil {
		return nil, err
	}
	testPath := filepath.Join(dir, testDir)
	testReq, err := requires(ctx, testPath)
	if err != nil {
		return nil, err
	}
	var diffs, edits []string
	shared := map[string]bool{}
	for _, p := range slices.Sorted(maps.Keys(testReq)) {
		rv, ok := rootReq[p]
		if !ok {
			continue
		}
		shared[p] = true
		if tv := testReq[p]; tv != rv {
			diffs = append(diffs, fmt.Sprintf("%s/go.mod requires %s %s, the root module %s", testDir, p, tv, rv))
			edits = append(edits, "-require="+p+"@"+rv)
		}
	}

	rootSum, err := readSum(filepath.Join(dir, "go.sum"))
	if err != nil {
		return nil, err
	}
	testSumFile := filepath.Join(testPath, "go.sum")
	testSum, err := readSum(testSumFile)
	if err != nil {
		return nil, err
	}
	var kept []string
	for _, line := range testSum {
		if !shared[sumModule(line)] {
			kept = append(kept, line)
		}
	}
	for _, line := range rootSum {
		if shared[sumModule(line)] {
			kept = append(kept, line)
		}
	}
	slices.SortFunc(kept, compareSum)
	kept = slices.Compact(kept)
	if !slices.Equal(kept, testSum) {
		diffs = append(diffs, testDir+"/go.sum's lines for the modules both require are not the root go.sum's")
	}
	if check || len(diffs) == 0 {
		return diffs, nil
	}

	if len(edits) > 0 {
		if _, err := goCmd(ctx, testPath, append([]string{"mod", "edit"}, edits...)...); err != nil {
			return nil, err
		}
	}
	var out bytes.Buffer
	for _, line := range kept {
		out.WriteString(line)
		out.WriteByte('\n')
	}
	if err := os.WriteFile(testSumFile, out.Bytes(), 0o644); err != nil { //nolint:gosec // G306: go.sum is a tracked file, read by all
		return nil, err
	}
	return diffs, nil
}

// requires returns the version of each module the go.mod in dir
// requires, as go mod edit -json reads it.
func requires(ctx context.Context, dir string) (map[string]string, error) {
	out, err := goCmd(ctx, dir, "mod", "edit", "-json")
	if err != nil {
		return nil, err
	}
	var mod struct {
		Require []struct{ Path, Version string }
	}
	if err := json.Unmarshal(out, &mod); err != nil {
		return nil, fmt.Errorf("%s/go.mod: %w", dir, err)
	}
	req := map[string]string{}
	for _, r := range mod.Require {
		req[r.Path] = r.Version
	}
	return req, nil
}

// readSum returns a go.sum's lines, with no empty ones.
func readSum(path string) ([]string, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: the repository's own go.sum
	if err != nil {
		return nil, err
	}
	var lines []string
	for line := range strings.Lines(string(b)) {
		if line = strings.TrimRight(line, "\r\n"); line != "" {
			lines = append(lines, line)
		}
	}
	return lines, nil
}

// sumModule is the module path a go.sum line is for.
func sumModule(line string) string {
	p, _, _ := strings.Cut(line, " ")
	return p
}

// compareSum orders go.sum lines as go writes them: by module path, then
// by the rest of the line, so a version's go.mod line follows its own.
func compareSum(a, b string) int {
	if c := strings.Compare(sumModule(a), sumModule(b)); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

// goCmd runs the go command PATH names in dir, and returns its stdout.
// Its error holds what go wrote to stderr.
func goCmd(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "go", args...) //nolint:gosec // G204: go alone, with modsync's own fixed arguments and the versions go.mod names
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go %s in %s: %w: %s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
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
