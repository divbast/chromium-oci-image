// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package secret

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRead is each way Docker and Kubernetes hand a container a
// secret: in the variable, or in a file the _FILE variable names, written
// with or without a newline at its end. Every refusal names the variable
// or the path, and never the secret.
func TestRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	missing := filepath.Join(dir, "missing")
	for _, tt := range []struct {
		name string
		env  map[string]string
		want string
		// each must be in the error; none is wanted when this is empty
		errHas []string
	}{
		{name: "in the variable", env: map[string]string{"PW": "s3cret value"}, want: "s3cret value"},
		{name: "a newline in the variable is kept", env: map[string]string{"PW": "s3cret\n"}, want: "s3cret\n"},
		{name: "in a file", env: map[string]string{"PW_FILE": file("plain", "s3cret")}, want: "s3cret"},
		{name: "a file's newline is stripped", env: map[string]string{"PW_FILE": file("lf", "s3cret\n")}, want: "s3cret"},
		{name: "a file's CRLF is stripped", env: map[string]string{"PW_FILE": file("crlf", "s3cret\r\n")}, want: "s3cret"},
		{name: "only one newline is stripped", env: map[string]string{"PW_FILE": file("lflf", "s3cret\n\n")}, want: "s3cret\n"},
		{name: "a lone CR is kept", env: map[string]string{"PW_FILE": file("cr", "s3cret\r")}, want: "s3cret\r"},
		{name: "spaces are kept", env: map[string]string{"PW_FILE": file("spaces", " s3cret \n")}, want: " s3cret "},
		{
			name:   "both set",
			env:    map[string]string{"PW": "s3cret-var", "PW_FILE": file("both", "s3cret-file")},
			errHas: []string{"PW", "PW_FILE", "both"},
		},
		{name: "neither set", env: map[string]string{}, errHas: []string{"PW", "PW_FILE"}},
		{name: "an empty variable", env: map[string]string{"PW": ""}, errHas: []string{"PW", "PW_FILE"}},
		{name: "an empty file", env: map[string]string{"PW_FILE": file("empty", "")}, errHas: []string{"PW_FILE", filepath.Join(dir, "empty"), "empty"}},
		{name: "a file of one newline", env: map[string]string{"PW_FILE": file("newline", "\n")}, errHas: []string{filepath.Join(dir, "newline"), "empty"}},
		{name: "a file that is not there", env: map[string]string{"PW_FILE": missing}, errHas: []string{"PW_FILE", missing}},
		{name: "a directory", env: map[string]string{"PW_FILE": dir}, errHas: []string{"PW_FILE", dir}},
		{name: "a file that is not UTF-8", env: map[string]string{"PW_FILE": file("latin1", "s3cret\xe9")}, errHas: []string{filepath.Join(dir, "latin1"), "UTF-8"}},
		{name: "a variable that is not UTF-8", env: map[string]string{"PW": "s3cret\xe9"}, errHas: []string{"PW", "UTF-8"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Read(func(k string) string { return tt.env[k] }, "PW")
			if len(tt.errHas) == 0 {
				if err != nil || got != tt.want {
					t.Errorf("Read() = %q, %v; want %q", got, err, tt.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("Read() = %q, nil; want an error", got)
			}
			if got != "" {
				t.Errorf("Read() returned %q with its error; want nothing", got)
			}
			for _, s := range tt.errHas {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("Read() error %q does not name %q", err, s)
				}
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Errorf("Read() error %q holds the secret", err)
			}
		})
	}
}

// TestReadUnreadable is a _FILE the running user may not read: it is
// refused, naming the path and never what the file holds.
func TestReadUnreadable(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads past every mode")
	}
	path := filepath.Join(t.TempDir(), "unreadable")
	if err := os.WriteFile(path, []byte("s3cret"), 0o000); err != nil {
		t.Fatal(err)
	}
	got, err := Read(func(k string) string { return map[string]string{"PW_FILE": path}[k] }, "PW")
	if err == nil || got != "" || !strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("Read() = %q, %v; want an error naming %s, and not the secret", got, err, path)
	}
}

// TestCheckHidden refuses what an editor can leave in a secret file
// without it showing: a byte-order mark anywhere, its start included, and
// a carriage return that Read left, since it takes off only one \n
// or \r\n at the end. The error is one line that names the variable and
// what the secret holds, and never the secret.
func TestCheckHidden(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, value string
		reason      string // what the error says; none is wanted when this is empty
	}{
		{name: "neither", value: "Abcdefg1!"},
		{name: "a byte-order mark at the start", value: "\uFEFFAbcdefg1!", reason: "starts with a byte-order mark"},
		{name: "a byte-order mark inside", value: "Abcd\uFEFFefg1!", reason: "holds a byte-order mark"},
		{name: "a byte-order mark at the end", value: "Abcdefg1!\uFEFF", reason: "holds a byte-order mark"},
		{name: "a byte-order mark twice", value: "\uFEFF\uFEFFAbcdefg1!", reason: "starts with a byte-order mark"},
		{name: "a carriage return at the end", value: "Abcdefg1!\r", reason: "holds a carriage return"},
		{name: "a carriage return inside", value: "Abcd\refg1!", reason: "holds a carriage return"},
		{name: "a line end left from two", value: "Abcdefg1!\r\n", reason: "holds a carriage return"},
		{name: "a byte-order mark and a carriage return", value: "\uFEFFAbcdefg1!\r", reason: "starts with a byte-order mark"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := CheckHidden("PW_VAR", tt.value)
			if tt.reason == "" {
				if err != nil {
					t.Errorf("CheckHidden() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("CheckHidden() = nil, want an error that says the secret %s", tt.reason)
			}
			msg := err.Error()
			if !strings.HasPrefix(msg, "PW_VAR: the secret "+tt.reason) {
				t.Errorf("CheckHidden() = %q, want it to begin %q", msg, "PW_VAR: the secret "+tt.reason)
			}
			if strings.Contains(msg, "Abcd") || strings.Contains(msg, "\n") || strings.ContainsRune(msg, '\r') || strings.ContainsRune(msg, '\uFEFF') {
				t.Errorf("CheckHidden() = %q, want one line without the secret, or what it holds", msg)
			}
		})
	}
}

// TestCheckHiddenLineEnd is a carriage return in a secret from each
// source. For one from a _FILE, the error says that only the one \n or
// \r\n that may end the file is taken off. For one from the variable
// itself, where nothing is taken off, it says nothing of that.
func TestCheckHiddenLineEnd(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		variable string
		file     bool
	}{
		{"PW_VAR", false},
		{"PW_VAR_FILE", true},
	} {
		t.Run(tt.variable, func(t *testing.T) {
			t.Parallel()
			err := CheckHidden(tt.variable, "Abcd\refg1!")
			if err == nil {
				t.Fatal("CheckHidden() = nil, want an error")
			}
			msg := err.Error()
			if want := tt.variable + ": the secret holds a carriage return"; !strings.HasPrefix(msg, want) {
				t.Errorf("CheckHidden() = %q, want it to begin %q", msg, want)
			}
			if got := strings.Contains(msg, "taken off"); got != tt.file {
				t.Errorf("CheckHidden() = %q; it says what is taken off: %t, want %t", msg, got, tt.file)
			}
		})
	}
}
