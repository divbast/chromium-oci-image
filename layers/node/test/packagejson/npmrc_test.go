// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package packagejson

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// npmrcSafe are the keys of the app's .npmrc that are let through as they
// are, each harmless for the build's install, pnpm fetch and pnpm install
// --offline --frozen-lockfile --ignore-scripts --ignore-pnpmfile, with
// why. They are the ones projects' own files commonly have:
//   - engine-strict makes pnpm refuse a Node that a package's engines.node
//     does not admit, which can only stop the install.
var npmrcSafe = map[string]bool{"engine-strict": true}

// npmrcDangerous are keys that would make pnpm run code, fetch from
// elsewhere, or run another pnpm, each with what to say about it. The
// build's own flags and environment override most of them, but a key
// here is still read before it is let through.
var npmrcDangerous = map[string]string{
	"ignore-scripts":                  "which decides whether install scripts run",
	"enable-pre-post-scripts":         "which runs pre and post scripts",
	"registry":                        "which fetches the packages from another registry",
	"pnpmfile":                        "whose hooks pnpm runs",
	"global-pnpmfile":                 "whose hooks pnpm runs",
	"manage-package-manager-versions": "which lets pnpm fetch and run another pnpm",
	"package-manager-strict":          "which decides whether pnpm runs on as another release",
	"package-manager-strict-version":  "which decides whether pnpm runs on as another release",
	"pm-on-fail":                      "which lets pnpm fetch and run another pnpm",
	"side-effects-cache":              "which reuses what an install script built before",
	"unsafe-perm":                     "which changes who install scripts run as",
}

// npmrcProblems says, one line each, what in the text of the app's .npmrc
// could change what the build installs and has not been read; nil when
// nothing could. The file is npm's ini: key=value lines, with ; and #
// comments. A section, or a line it cannot read, fails, so text it
// cannot read is never taken for text it read; so does a key twice.
func npmrcProblems(text string) []string {
	var problems []string

	seen := map[string]bool{}

	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}

		key, _, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)

		if !ok || key == "" || strings.HasPrefix(line, "[") {
			problems = append(problems, fmt.Sprintf(".npmrc has a line it cannot read, line %d: %q: read it, and teach this test the form", i+1, line))

			continue
		}

		if seen[key] {
			problems = append(problems, ".npmrc: "+key+" appears twice")

			continue
		}

		seen[key] = true

		switch {
		case npmrcSafe[key]:
		case npmrcDangerous[key] != "":
			problems = append(problems, ".npmrc sets "+key+", "+npmrcDangerous[key]+": read what it does to the build's install, then let it through here")
		case strings.HasSuffix(key, ":registry") || strings.HasPrefix(key, "//"):
			problems = append(problems, ".npmrc sets "+key+", which sends a fetch elsewhere, or with credentials: read it, then let it through here")
		default:
			problems = append(problems, ".npmrc sets "+key+", which this test does not know: read what it does to the build's install, then add it to npmrcSafe, saying why it is harmless")
		}
	}

	return problems
}

// TestNpmrc checks the app's .npmrc, which pnpm fetch reads with the
// network on: every setting in it must be one this test knows to be safe.
// The demo has none.
func TestNpmrc(t *testing.T) {
	t.Parallel()

	text, err := appFile(t, ".npmrc")
	if errors.Is(err, errNotFound) {
		return
	}

	if err != nil {
		t.Fatal(err)
	}

	for _, p := range npmrcProblems(text) {
		t.Error(p)
	}
}

// TestNpmrcPass checks a common .npmrc passes: engine-strict alone, and the
// same with comments and blank lines.
func TestNpmrcPass(t *testing.T) {
	t.Parallel()

	for name, text := range map[string]string{
		"engine-strict alone":   "engine-strict=true\n",
		"comments and spaces":   "# pnpm\n; npm's comment\n\n  engine-strict = true  \n",
		"no final newline":      "engine-strict=true",
		"engine-strict off too": "engine-strict=false\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if p := npmrcProblems(text); p != nil {
				t.Errorf("problems:\n%s", strings.Join(p, "\n"))
			}
		})
	}
}

// TestNpmrcFail checks each setting that could change what the build
// installs fails, naming it.
func TestNpmrcFail(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct{ text, want string }{
		"scripts on":           {"engine-strict=true\nignore-scripts=false\n", ".npmrc sets ignore-scripts"},
		"pre and post scripts": {"enable-pre-post-scripts=true\n", ".npmrc sets enable-pre-post-scripts"},
		"another registry":     {"registry=https://example.test/\n", ".npmrc sets registry"},
		"a scope's registry":   {"@acme:registry=https://example.test/\n", ".npmrc sets @acme:registry"},
		"a registry's token":   {"//example.test/:_authToken=x\n", ".npmrc sets //example.test/:_authToken"},
		"a pnpmfile":           {"pnpmfile=hooks.cjs\n", ".npmrc sets pnpmfile"},
		"a global pnpmfile":    {"global-pnpmfile=hooks.cjs\n", ".npmrc sets global-pnpmfile"},
		"another pnpm":         {"manage-package-manager-versions=true\n", ".npmrc sets manage-package-manager-versions"},
		"pmOnFail":             {"pm-on-fail=download\n", ".npmrc sets pm-on-fail"},
		"an unknown key":       {"node-linker=hoisted\n", ".npmrc sets node-linker, which this test does not know"},
		"a section":            {"[acme]\nengine-strict=true\n", "a line it cannot read"},
		"no value":             {"engine-strict\n", "a line it cannot read"},
		"a key twice":          {"engine-strict=true\nengine-strict=false\n", "engine-strict appears twice"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := strings.Join(npmrcProblems(c.text), "\n")
			if !strings.Contains(got, c.want) {
				t.Errorf("problems %q, want %q", got, c.want)
			}
		})
	}
}
