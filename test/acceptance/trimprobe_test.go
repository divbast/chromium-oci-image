// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestTrimProbe runs Chromium under the image's profile with each of the
// syscalls it adds to Docker's default taken out, one at a time, and logs
// whether Chromium still runs every renderer in its seccomp-bpf sandbox.
// It records, and never fails: a throwaway probe, not a check.
func TestTrimProbe(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	abs, err := filepath.Abs(profile)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(abs) //nolint:gosec // G304: the repository's own profile
	if err != nil {
		t.Fatal(err)
	}
	additions := []string{"clone", "clone3", "unshare", "setns", "chroot"}
	for _, drop := range append([]string{"none"}, additions...) {
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		rules, _ := p["syscalls"].([]any)
		last, _ := rules[len(rules)-1].(map[string]any)
		names, _ := last["names"].([]any)
		var kept []any
		for _, n := range names {
			if n != drop {
				kept = append(kept, n)
			}
		}
		if len(names) != len(additions) {
			t.Fatalf("the profile's last rule names %v, not the additions", names)
		}
		last["names"] = kept
		out, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "without-"+drop+".json")
		if err := os.WriteFile(path, out, 0o644); err != nil { //nolint:gosec // G306: the engine reads it
			t.Fatal(err)
		}
		res := dump(t, e, image, "--security-opt", "seccomp="+path)
		stdout, stderr := string(res.Stdout), string(res.Stderr)
		renderers := strings.Count(stderr, rendererSandbox)
		needed := res.Code != 0 || renderers == 0 || !strings.Contains(stdout, dom)
		label := drop
		if drop == "none" {
			label = "control(full profile)"
		}
		reason := ""
		for line := range strings.Lines(stderr) {
			if strings.Contains(line, "No usable sandbox") || strings.Contains(line, "Check failed") || strings.Contains(line, "FATAL") {
				reason = strings.TrimSpace(line)
				reason = reason[:min(len(reason), 160)]
				break
			}
		}
		msg := fmt.Sprintf("TRIM %s %s %s needed=%t exit=%d renderers=%d dom=%t %s",
			e.Name(), runtime.GOARCH, label, needed, res.Code, renderers, strings.Contains(stdout, dom), reason)
		t.Log(msg)
		fmt.Fprintln(os.Stderr, msg)
	}
}
