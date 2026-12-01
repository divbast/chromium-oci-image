// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// mountInfo is the kernel's list of this process's mounts.
const mountInfo = "/proc/self/mountinfo"

// mountFunc reports whether something is mounted at dir.
type mountFunc func(dir string) (bool, error)

// mountedHere reports whether something is mounted at dir, as this
// process's mount table says. Without the table, as outside Linux, it
// cannot tell, and says so, so that serve goes on as if it were.
func mountedHere(dir string) (bool, error) {
	return mountedIn(mountInfo, dir)
}

// mountedIn reports whether the mount table at path, in the format of
// proc(5)'s mountinfo, has a mount at dir: its fifth field, with the
// kernel's octal escapes for space, tab, newline and backslash undone. A
// table that is not there is an error that wraps fs.ErrNotExist.
func mountedIn(path, dir string) (bool, error) {
	f, err := os.Open(path) //nolint:gosec // G304: path is mountInfo, or a test's own file
	if err != nil {
		return false, err
	}
	defer f.Close() //nolint:errcheck // read only: a failed close loses nothing
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 {
			return false, fmt.Errorf("%s: a line with %d fields: %q", path, len(fields), sc.Text())
		}
		at, err := unescape(fields[4])
		if err != nil {
			return false, fmt.Errorf("%s: %w", path, err)
		}
		if at == dir {
			return true, nil
		}
	}
	return false, sc.Err()
}

// unescape undoes the kernel's \ooo escapes in a mountinfo field.
func unescape(field string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(field); i++ {
		if field[i] != '\\' {
			b.WriteByte(field[i])
			continue
		}
		if i+4 > len(field) {
			return "", fmt.Errorf("a cut escape in %q", field)
		}
		n, err := strconv.ParseUint(field[i+1:i+4], 8, 8)
		if err != nil {
			return "", fmt.Errorf("a bad escape in %q", field)
		}
		b.WriteByte(byte(n))
		i += 3
	}
	return b.String(), nil
}

// unmounted reports whether mounted says, for sure, that nothing is
// mounted at dir. A table it cannot read is no proof either way: the
// check that dir can be written still stands behind it.
func unmounted(mounted mountFunc, dir string) bool {
	ok, err := mounted(dir)
	return err == nil && !ok
}
