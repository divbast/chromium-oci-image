// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/divbast/ci/contract"
)

// The launcher's ports: 3000 takes CDP connections, and 3001, on
// loopback, is the status endpoint, which serves /healthz alone.
const (
	appPort    = 3000
	healthPort = 3001
)

// binary is the launcher, which the image's ENTRYPOINT, HEALTHCHECK and
// the contract's Exec all run.
const binary = "/usr/local/bin/divbast-chromium"

// serverArgv is PID 1's argv: the image's ENTRYPOINT.
var serverArgv = []string{binary, "serve"}

// healthCmd is the shipped health probe, as the image's HEALTHCHECK runs
// it and a Podman user passes it with --health-cmd.
var healthCmd = []string{binary, "health"}

// testToken is the token every launcher here is given.
const testToken = "acceptance-token-0123456789-abcdefghij"

// TestContract runs divbast's confinement contract against the image,
// under the image's seccomp profile, on a network with no route out: no
// capability, no new privileges, the profile, a read-only root and no
// writable mount that can execute, uid 65532, the launcher as PID 1, no
// shell and no package manager, two listeners, no egress, the
// HEALTHCHECK and the status endpoint.
func TestContract(t *testing.T) {
	t.Parallel()
	_, image := underTest(t)
	contract.Run(t, &contract.Config{
		Image:          image,
		AppPort:        appPort,
		HealthPort:     healthPort,
		TmpfsSize:      tmpfsSize,
		SeccompProfile: profile,
		PID1:           serverArgv,
		Exec:           []string{binary, "version"},
		HealthCmd:      healthCmd,
		Healthcheck: contract.Healthcheck{
			Test:        slices.Concat([]string{"CMD"}, healthCmd),
			Interval:    30 * time.Second,
			Timeout:     10 * time.Second,
			StartPeriod: 60 * time.Second,
			Retries:     3,
		},
		Env: map[string]string{"CHROMIUM_TOKEN": testToken},
		// The status port's root, and the discovery path a CDP client may
		// ask: neither may answer there
		HealthOnly404: []string{"/", "/json/version"},
		Redact:        func(s string) string { return strings.ReplaceAll(s, testToken, "<token>") },
	})
}
