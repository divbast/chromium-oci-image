// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"strings"
	"testing"
)

// TestNodeAllowed checks the regex each engines.node gives: the even
// majors the range admits, every one of them, and no odd one.
func TestNodeAllowed(t *testing.T) {
	t.Parallel()
	for engines, want := range map[string]string{
		"^22.19.0":                 `/^22\./`,
		"^22.19.0 || ^24.22.1":     `/^(22|24)\./`,
		"^24.22.1||^22.19.0":       `/^(22|24)\./`,
		"22.x":                     `/^22\./`,
		"22":                       `/^22\./`,
		"22.19.0":                  `/^22\./`,
		"v22.19.0":                 `/^22\./`,
		"^22 || ^23 || ^24":        `/^(22|24)\./`,
		"^23.1.0 || ^24.0.0":       `/^24\./`,
		"^22.19.0 || ^22.20.0":     `/^22\./`,
		">=22":                     `/^\d*[02468]\./`,
		">=22.19.0":                `/^\d*[02468]\./`,
		"^20.0.0 || >=23":          `/^\d*[02468]\./`,
		" ^22.19.0 ":               `/^22\./`,
		"^22.19.0 ||   ^24.22.1  ": `/^(22|24)\./`,
	} {
		t.Run(engines, func(t *testing.T) {
			t.Parallel()
			got, err := nodeAllowed(engines)
			if err != nil {
				t.Fatalf("nodeAllowed(%q): %v", engines, err)
			}
			if got != want {
				t.Errorf("nodeAllowed(%q) = %s, want %s", engines, got, want)
			}
		})
	}
}

// TestNodeAllowedRefuses checks a range the command cannot read, or one
// that admits no even major, is an error, never a guess.
func TestNodeAllowedRefuses(t *testing.T) {
	t.Parallel()
	for engines, want := range map[string]string{
		"":                 "cannot read",
		"latest":           "cannot read",
		"~22.19.0":         "cannot read",
		">=22 <25":         "cannot read",
		"<25":              "cannot read",
		"^22.19.0 ||":      "cannot read",
		"22.19.0 - 24.0.0": "cannot read",
		"^x":               "cannot read",
		"^23.1.0":          "no even",
		"23.x || ^25.0.0":  "no even",
	} {
		t.Run(engines, func(t *testing.T) {
			t.Parallel()
			got, err := nodeAllowed(engines)
			if err == nil {
				t.Fatalf("nodeAllowed(%q) = %s, want an error", engines, got)
			}
			if !strings.Contains(err.Error(), want) {
				t.Errorf("nodeAllowed(%q): %v, want it to say %q", engines, err, want)
			}
		})
	}
}
