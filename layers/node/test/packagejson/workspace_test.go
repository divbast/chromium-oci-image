// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package packagejson

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// safeKeys are the top-level keys of pnpm-workspace.yaml that are let
// through as they are, each harmless for the build's install, which is
// pnpm fetch and pnpm install --offline --frozen-lockfile --ignore-scripts
// --ignore-pnpmfile. They are the ones a pnpm 11 project's file commonly
// has, as samplePnpm11 below does:
//   - overrides changes how dependencies resolve, and the lockfile records
//     the result: --frozen-lockfile refuses a lockfile whose overrides
//     differ, and every tarball is still checked against the lockfile's
//     integrity, so it can change no file the build takes;
//   - engineStrict makes pnpm refuse a Node that a package's engines.node
//     does not admit, which can only stop the install.
//
// The build lists, allowBuilds and onlyBuiltDependencies, are read by
// workspaceProblems itself; every other key fails, by name.
var safeKeys = []string{"overrides", "engineStrict"}

// dangerousKeys are keys that make pnpm fetch, load or run code of its own
// choosing, each with what to say about it.
var dangerousKeys = map[string]string{
	"configDependencies":        "packages pnpm installs before anything else and can take hooks from",
	"pnpmfile":                  "a hooks file pnpm loads",
	"globalPnpmfile":            "a hooks file pnpm loads",
	"ignorePnpmfile":            "the switch for the hooks files pnpm loads",
	"dangerouslyAllowAllBuilds": "lets every package's install script run",
	"neverBuiltDependencies":    "pnpm 10's other build list",
	"ignoredBuiltDependencies":  "pnpm 10's other build list",
	"onlyBuiltDependenciesFile": "a build list in another file",
	"pmOnFail":                  "whether pnpm downloads and runs another pnpm",
	"packageExtensions":         "adds dependencies the lockfile then holds",
	"patchedDependencies":       "patches a package's files",
}

// A YAML node of the shapes pnpm-workspace.yaml takes: a scalar, a list of
// scalars, or a map of scalars, one level deep.
type yamlNode struct {
	scalar string
	list   []string
	pairs  [][2]string
	isList bool
	isMap  bool
}

var (
	topLine  = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_-]*):(?: +(.*))?$`)
	itemLine = regexp.MustCompile(`^- (.+)$`)
	pairLine = regexp.MustCompile(`^('[^']*'|"[^"\\]*"|[^\s'"#:][^:#]*?):(?: +(.*))?$`)
)

// errYAML is text the reader does not take.
var errYAML = errors.New("pnpm-workspace.yaml")

// parseWorkspace reads pnpm-workspace.yaml in the flat shape pnpm's
// settings take: top-level keys, each a scalar, or a list or map of
// scalars indented under it. Anything else, flow collections, anchors,
// block scalars, tabs, deeper nesting, a repeated key, fails, so text it
// cannot read is never taken for text it read.
func parseWorkspace(text string) (keys []string, nodes map[string]*yamlNode, err error) {
	nodes = map[string]*yamlNode{}
	var cur *yamlNode
	indent := ""
	for i, raw := range strings.Split(text, "\n") {
		line := strings.TrimRight(raw, " \r")
		trimmed := strings.TrimLeft(line, " ")
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(line, "\t") {
			return nil, nil, fmt.Errorf("%w: line %d has a tab", errYAML, i+1)
		}
		lead := line[:len(line)-len(trimmed)]
		if lead == "" {
			m := topLine.FindStringSubmatch(line)
			if m == nil {
				return nil, nil, fmt.Errorf("%w: line %d is not key: value: %q", errYAML, i+1, line)
			}
			if _, dup := nodes[m[1]]; dup {
				return nil, nil, fmt.Errorf("%w: %s appears twice", errYAML, m[1])
			}
			cur = &yamlNode{}
			nodes[m[1]] = cur
			keys = append(keys, m[1])
			indent = ""
			if m[2] != "" {
				if cur.scalar, err = scalar(m[2]); err != nil {
					return nil, nil, fmt.Errorf("%w: line %d: %w", errYAML, i+1, err)
				}
				cur = nil // a scalar takes no lines under it
			}
			continue
		}
		if cur == nil {
			return nil, nil, fmt.Errorf("%w: line %d is indented under no key that takes a list or map", errYAML, i+1)
		}
		if indent == "" {
			indent = lead
		} else if lead != indent {
			return nil, nil, fmt.Errorf("%w: line %d is indented otherwise than the line above it", errYAML, i+1)
		}
		if m := itemLine.FindStringSubmatch(trimmed); m != nil {
			if cur.isMap {
				return nil, nil, fmt.Errorf("%w: line %d mixes a list into a map", errYAML, i+1)
			}
			v, err := scalar(m[1])
			if err != nil {
				return nil, nil, fmt.Errorf("%w: line %d: %w", errYAML, i+1, err)
			}
			cur.isList, cur.list = true, append(cur.list, v)
			continue
		}
		m := pairLine.FindStringSubmatch(trimmed)
		if len(m) < 3 || m[2] == "" || cur.isList {
			return nil, nil, fmt.Errorf("%w: line %d is not a list item or a key: value pair: %q", errYAML, i+1, trimmed)
		}
		k, err := scalar(m[1])
		if err != nil {
			return nil, nil, fmt.Errorf("%w: line %d: %w", errYAML, i+1, err)
		}
		v, err := scalar(m[2])
		if err != nil {
			return nil, nil, fmt.Errorf("%w: line %d: %w", errYAML, i+1, err)
		}
		cur.isMap, cur.pairs = true, append(cur.pairs, [2]string{k, v})
	}
	return keys, nodes, nil
}

// scalar returns a plain, 'single' or "double" quoted scalar's value, with
// a trailing comment dropped; anything with more to it is refused.
func scalar(s string) (string, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return "", errors.New("an empty value")
	case s[0] == '\'' || s[0] == '"':
		end := strings.IndexByte(s[1:], s[0])
		if end < 0 {
			return "", fmt.Errorf("an unclosed quote: %s", s)
		}
		rest := strings.TrimSpace(s[end+2:])
		if rest != "" && !strings.HasPrefix(rest, "#") || s[0] == '"' && strings.Contains(s[1:end+1], `\`) {
			return "", fmt.Errorf("a quoted value it cannot read: %s", s)
		}
		return s[1 : end+1], nil
	case strings.ContainsAny(s[:1], "{[&*!|>%@`"):
		return "", fmt.Errorf("a value it cannot read: %s", s)
	}
	if i := strings.Index(s, " #"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if strings.ContainsAny(s, "'\"") || strings.Contains(s, ": ") {
		return "", fmt.Errorf("a value it cannot read: %s", s)
	}
	return s, nil
}

// allowList is one place that says which packages pnpm lets run their
// install scripts, and what it says.
type allowList struct {
	source string
	names  []string
}

// workspaceLists checks pnpm-workspace.yaml's text: every key must be one
// of safeKeys or a build list, and returns its build lists, or the
// problems, each naming its key.
func workspaceLists(text string) (lists []allowList, problems []string) {
	keys, nodes, err := parseWorkspace(text)
	if err != nil {
		return nil, []string{err.Error() + ": read it, and teach this reader its shape only if it is safe"}
	}
	for _, key := range keys {
		n := nodes[key]
		switch {
		case slices.Contains(safeKeys, key):
		case key == "onlyBuiltDependencies":
			if !n.isList {
				problems = append(problems, "pnpm-workspace.yaml's onlyBuiltDependencies is not a list")
				continue
			}
			lists = append(lists, allowList{"pnpm-workspace.yaml's onlyBuiltDependencies", slices.Sorted(slices.Values(n.list))})
		case key == "allowBuilds":
			if !n.isMap {
				problems = append(problems, "pnpm-workspace.yaml's allowBuilds is not a map")
				continue
			}
			var allowed []string
			for _, p := range n.pairs {
				switch p[1] {
				case "true":
					allowed = append(allowed, p[0])
				case "false":
				default:
					problems = append(problems, fmt.Sprintf("pnpm-workspace.yaml's allowBuilds gives %s %q, neither true nor false", p[0], p[1]))
				}
			}
			lists = append(lists, allowList{"pnpm-workspace.yaml's allowBuilds", slices.Sorted(slices.Values(allowed))})
		case dangerousKeys[key] != "":
			problems = append(problems, fmt.Sprintf("pnpm-workspace.yaml sets %s, %s: the build must not take it unread", key, dangerousKeys[key]))
		default:
			problems = append(problems, fmt.Sprintf("pnpm-workspace.yaml sets %s, which this test does not know: read what it does to pnpm fetch and pnpm install --offline, and add it to safeKeys only if it can make neither fetch, load nor run anything", key))
		}
	}
	return lists, problems
}

// pnpmProblems returns what is wrong with the app's pnpm settings, given
// the packages the build knows to build, or to need nothing of, built;
// package.json's pnpm.onlyBuiltDependencies (nil when it has none); and
// pnpm-workspace.yaml's text (nil when there is no such file): each build
// list either holds must be exactly built, so the two agree, and at least
// one must say it.
func pnpmProblems(built []string, pkg *[]string, workspace *string) []string {
	var lists []allowList
	var problems []string
	if pkg != nil {
		lists = append(lists, allowList{"package.json's pnpm.onlyBuiltDependencies", slices.Sorted(slices.Values(*pkg))})
	}
	if workspace != nil {
		wl, wp := workspaceLists(*workspace)
		lists, problems = append(lists, wl...), append(problems, wp...)
	}
	if len(lists) == 0 {
		problems = append(problems, "neither package.json's pnpm.onlyBuiltDependencies nor pnpm-workspace.yaml says which packages pnpm builds: say it in package.json, as an empty list if the app builds nothing")
	}
	for _, l := range lists {
		for _, name := range l.names {
			if !slices.Contains(built, name) {
				problems = append(problems, fmt.Sprintf("%s adds %s, whose install script the build does not run: build it in the Containerfile's native blocks, or say why it needs nothing, then add it to builtByApp", l.source, name))
			}
		}
		for _, name := range built {
			if !slices.Contains(l.names, name) {
				problems = append(problems, fmt.Sprintf("%s no longer names %s: check whether the build still needs to build it, then remove it from builtByApp", l.source, name))
			}
		}
	}
	return problems
}

// sampleBuilt is what a sample app's build knows its package.json lets
// build: three packages with native modules, which the build builds
// itself, and two whose install scripts it needs nothing of.
var sampleBuilt = []string{"@swc/core", "bcrypt", "cypress", "sharp", "sqlite3"}

// samplePnpm11 is shaped as a pnpm 11 project's pnpm-workspace.yaml:
// overrides, engineStrict and the build map, quoted as pnpm writes them.
const samplePnpm11 = `overrides:
  sqlite3>node-gyp: 8.4.1
  '@types/express-session': 1.18.2
  '@types/react': 19.2.14
  '@types/react-dom': 19.2.3
engineStrict: true
allowBuilds:
  '@swc/core': true
  bcrypt: true
  cypress: true
  sharp: true
  sqlite3: true
  unrs-resolver: false
`

// TestPnpmSettingsPass checks the settings a sample app may have pass,
// given what its build builds: pnpm 10's, with the list in package.json
// and no pnpm-workspace.yaml, and pnpm 11's, with the list in
// pnpm-workspace.yaml alone, or in both where they agree; and pnpm 10's
// list form there. The demo's, an empty list in package.json, passes
// given that the build builds nothing.
func TestPnpmSettingsPass(t *testing.T) {
	t.Parallel()
	five := slices.Clone(sampleBuilt)
	ws := samplePnpm11
	pnpm10 := "# a comment\nonlyBuiltDependencies:\n  - '@swc/core'\n  - bcrypt\n  - cypress  # the binary is never fetched\n  - sharp\n  - sqlite3\nengineStrict: true\n"
	for name, c := range map[string]struct {
		pkg       *[]string
		workspace *string
	}{
		"pnpm 10: package.json alone":          {&five, nil},
		"pnpm 11: pnpm-workspace.yaml alone":   {nil, &ws},
		"both, agreeing":                       {&five, &ws},
		"pnpm 10's list in the workspace file": {nil, &pnpm10},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if p := pnpmProblems(sampleBuilt, c.pkg, c.workspace); p != nil {
				t.Errorf("problems:\n%s", strings.Join(p, "\n"))
			}
		})
	}
}

// TestPnpmSettingsDemo checks the demo's settings, an empty build list in
// package.json, pass when the build builds nothing, and that a package
// added to the list, or a build the list does not name, fails.
func TestPnpmSettingsDemo(t *testing.T) {
	t.Parallel()
	none := []string{}
	if p := pnpmProblems(nil, &none, nil); p != nil {
		t.Errorf("the demo's: problems:\n%s", strings.Join(p, "\n"))
	}
	one := []string{"esbuild"}
	if got := strings.Join(pnpmProblems(nil, &one, nil), "\n"); !strings.Contains(got, "package.json's pnpm.onlyBuiltDependencies adds esbuild") {
		t.Errorf("a package added: problems %q", got)
	}
	if got := strings.Join(pnpmProblems([]string{"bcrypt"}, &none, nil), "\n"); !strings.Contains(got, "no longer names bcrypt") {
		t.Errorf("a build the list leaves out: problems %q", got)
	}
}

// TestPnpmSettingsFail checks each way the settings can change what the
// build takes unread fails, naming the key or package.
func TestPnpmSettingsFail(t *testing.T) {
	t.Parallel()
	five := slices.Clone(sampleBuilt)
	four := []string{"@swc/core", "bcrypt", "cypress", "sharp"}
	for name, c := range map[string]struct {
		pkg       *[]string
		workspace string
		want      string
	}{
		"configDependencies": {nil, samplePnpm11 + "configDependencies:\n  my-hooks: 1.0.0+sha512-abc\n", "pnpm-workspace.yaml sets configDependencies"},
		"an extra allowed build": {
			nil, strings.Replace(samplePnpm11, "  sqlite3: true\n", "  sqlite3: true\n  esbuild: true\n", 1),
			"pnpm-workspace.yaml's allowBuilds adds esbuild",
		},
		"a dropped build":        {nil, strings.Replace(samplePnpm11, "  sharp: true\n", "  sharp: false\n", 1), "allowBuilds no longer names sharp"},
		"an unknown key":         {nil, samplePnpm11 + "nodeLinker: hoisted\n", "pnpm-workspace.yaml sets nodeLinker, which this test does not know"},
		"a pnpmfile":             {nil, samplePnpm11 + "pnpmfile: hooks/pnpmfile.cjs\n", "pnpm-workspace.yaml sets pnpmfile"},
		"all builds allowed":     {nil, samplePnpm11 + "dangerouslyAllowAllBuilds: true\n", "sets dangerouslyAllowAllBuilds"},
		"a build neither way":    {nil, strings.Replace(samplePnpm11, "  bcrypt: true\n", "  bcrypt: maybe\n", 1), `gives bcrypt "maybe"`},
		"a versioned approval":   {nil, strings.Replace(samplePnpm11, "  sqlite3: true\n", "  sqlite3@6.0.1: true\n", 1), "allowBuilds adds sqlite3@6.0.1"},
		"the two disagree":       {&four, samplePnpm11, "package.json's pnpm.onlyBuiltDependencies no longer names sqlite3"},
		"package.json disagrees": {&five, strings.Replace(samplePnpm11, "  cypress: true\n", "", 1), "allowBuilds no longer names cypress"},
		"a flow map":             {nil, "allowBuilds: {bcrypt: true}\n", "a value it cannot read"},
		"an anchor":              {nil, "overrides: &o\n  a: 1\n", "a value it cannot read"},
		"nesting deeper":         {nil, "overrides:\n  a:\n    b: 1\n", "not a list item or a key: value pair"},
		"a tab":                  {nil, "overrides:\n\ta: 1\n", "has a tab"},
		"a key twice":            {nil, samplePnpm11 + "engineStrict: false\n", "engineStrict appears twice"},
		"no list anywhere":       {nil, "engineStrict: true\n", "neither package.json's pnpm.onlyBuiltDependencies nor pnpm-workspace.yaml"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ws := c.workspace
			p := pnpmProblems(sampleBuilt, c.pkg, &ws)
			if !slices.ContainsFunc(p, func(s string) bool { return strings.Contains(s, c.want) }) {
				t.Errorf("no problem says %q; problems:\n%s", c.want, strings.Join(p, "\n"))
			}
		})
	}
	if p := pnpmProblems(nil, nil, nil); len(p) != 1 || !strings.Contains(p[0], "neither") {
		t.Errorf("no package.json list and no file: %q", p)
	}
}
