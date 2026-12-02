// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package secret reads a secret the way Docker and Kubernetes hand one to a
// container: in a variable, or in a file the variable's _FILE twin names.
package secret

import (
	"fmt"
	"os"
	"strings"
	"unicode/utf8"
)

// Read returns the secret that the variable name holds, or that the
// file the variable name_FILE names holds, the two ways Docker and
// Kubernetes give a container a secret. env looks a variable up, and an
// empty value counts as not set. One newline at the file's end, \n or
// \r\n, is not part of the secret; everything else is. It refuses both
// variables set, neither set, an empty file, a file it cannot read, and a
// secret that is not UTF-8 text. Its errors name the variable or the
// path, never the secret.
func Read(env func(string) string, name string) (string, error) {
	fileVar := name + "_FILE"
	value, path := env(name), env(fileVar)
	switch {
	case value != "" && path != "":
		return "", fmt.Errorf("both %s and %s are set: set only one of them", name, fileVar)
	case value != "":
		if !utf8.ValidString(value) {
			return "", fmt.Errorf("%s does not hold UTF-8 text", name)
		}
		return value, nil
	case path == "":
		return "", fmt.Errorf("%s is not set: set it to the secret, or set %s to the path of a file that holds the secret (an empty value counts as not set)", name, fileVar)
	}
	data, err := os.ReadFile(path) //nolint:gosec // G304: the file the operator names to hold the secret
	if err != nil {
		return "", fmt.Errorf("%s names a file that cannot be read: %w", fileVar, err)
	}
	s, ok := strings.CutSuffix(string(data), "\r\n")
	if !ok {
		s = strings.TrimSuffix(s, "\n")
	}
	switch {
	case s == "":
		return "", fmt.Errorf("%s names %s, which is empty", fileVar, path)
	case !utf8.ValidString(s):
		return "", fmt.Errorf("%s names %s, which does not hold UTF-8 text", fileVar, path)
	}
	return s, nil
}

// byteOrderMark is U+FEFF, which some editors write at the start of a
// text file, to mark it as UTF-8.
const byteOrderMark = '\uFEFF'

// CheckHidden refuses what an editor can leave in a secret file without
// it showing, which the launcher applies to its token: a byte-order mark, anywhere, the start included; and a
// carriage return, \r, which Read leaves when a file ends in a lone
// \r, or in more than one line end, since it takes off only one \n or
// \r\n. Nothing is taken off quietly, so that a secret is never one
// the user did not mean. variable names where the secret came from: a
// name that ends in _FILE is a file's, from which Read takes off
// one line end, and only then does the error say so. The error is one line that
// names variable and what the secret holds, and never the secret.
func CheckHidden(variable, value string) error {
	switch {
	case strings.HasPrefix(value, string(byteOrderMark)):
		return fmt.Errorf("%s: the secret starts with a byte-order mark (U+FEFF), which some editors write at the start of a file: save the secret without it", variable)
	case strings.ContainsRune(value, byteOrderMark):
		return fmt.Errorf("%s: the secret holds a byte-order mark (U+FEFF), which no secret may hold", variable)
	case strings.ContainsRune(value, '\r') && strings.HasSuffix(variable, "_FILE"):
		return fmt.Errorf("%s: the secret holds a carriage return (\\r): only the one \\n or \\r\\n that may end the file is taken off, and no secret may hold one", variable)
	case strings.ContainsRune(value, '\r'):
		return fmt.Errorf("%s: the secret holds a carriage return (\\r), which no secret may hold", variable)
	}
	return nil
}
