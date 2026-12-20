# SPDX-License-Identifier: BSD-2-Clause
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

set shell := ["mise", "exec", "--", "bash", "-euo", "pipefail", "-c"]

# go-lint, go-test and acceptance below replace the ones divbast/ci's
# recipes define
set allow-duplicate-recipes := true

# The image's name, without its registry: everything below is named from it
APP := "chromium"

# What divbast/ci's app recipes act on: the engine, the image the build
# writes and the acceptance suite runs, where archive writes it and scan
# reads it, and the published image scan compares it with. IMAGE is a
# plain value, so `just IMAGE=<image> acceptance` tests another image.
ENGINE := env_var_or_default("ENGINE", "docker")
IMAGE := "localhost/" + APP + ":dev"
ARCHIVE := env_var_or_default("ARCHIVE", "/tmp/" + APP + "-image.tar")
PUBLISHED := env_var_or_default("PUBLISHED", "ghcr.io/divbast/" + APP + ":latest")

# build, acceptance, test, archive, scan and app-lint come from divbast/ci's
# app.just, and the other lint recipes from its common.just. Each is run
# from a recipe's body, never named as a dependency, so `just setup` still
# runs before .ci exists.
import? '.ci/just/common.just'
import? '.ci/just/app.just'

# Tool versions live in mise.toml

default:
    @just --list

# Fetch divbast/ci at the commit the workflows pin, then install the toolchain
setup: ci-checkout
    #!/usr/bin/env bash
    # Not through the mise exec shell: this is what installs what it runs
    set -euo pipefail
    mise install

# Fetch divbast/ci at the commit the workflows pin, into .ci, and nothing else
ci-checkout:
    #!/usr/bin/env bash
    # Not through the mise exec shell, which would first install what is missing
    set -euo pipefail
    # The one commit the workflows call divbast/ci at, spelt in any case
    uses="^[[:space:]]*(-[[:space:]]+)?uses:[[:space:]]*[\"']?divbast/ci/[^@[:space:]\"']+@[^[:space:]\"'#]+"
    sha=$(grep -hoiE "${uses}" .github/workflows/*.y*ml | sed 's/.*@//' | sort -u | paste -sd ' ' - || true)
    if [[ ! "${sha}" =~ ^[0-9a-f]{40}$ ]]; then
        echo "ci-checkout: the workflows must call divbast/ci at one full commit SHA, not at: ${sha:-none}" >&2
        exit 1
    elif [[ "$(git -C .ci rev-parse HEAD 2>/dev/null || true)" == "${sha}" ]]; then
        echo "ci-checkout: .ci is already at ${sha}"
        exit 0
    fi
    changed=$([[ ! -e .ci/.git ]] || git -C .ci status --porcelain)
    if [[ -n "${changed}" ]]; then
        printf 'ci-checkout: moving .ci to %s would carry its own changes across, or stop on them; save or discard them first:\n%s\n' "${sha}" "${changed}" >&2
        exit 1
    fi
    git init -q .ci
    git -C .ci fetch -q --depth 1 https://github.com/divbast/ci "${sha}"
    git -C .ci checkout -q FETCH_HEAD && rm -rf .ci/bin

# Every lint gate. Needs a running Docker daemon, for docker build --check,
# logged in to dhi.io for the Containerfile's images
lint:
    {{ just_executable() }} ci-fresh actions-check workflow-audit actionlint shell-lint go-lint go-test reuse-lint app-lint seccomp-check

# chromium-seccomp.json, which must be what divbast-seccomp-profile writes
# from the copy of Docker's default profile in .ci, the one the workflows'
# pin of divbast/ci carries
seccomp-check:
    go -C test run ./cmd/divbast-seccomp-profile -check

# Two Go modules: the root, the launcher's, which needs nothing from
# divbast/ci, and test, the acceptance suite, its probe and the profile's
# generator, which import ci through a replace of ../.ci. Renovate's
# clone has no .ci, so it updates the root module alone, and modsync
# gives test the root's version and go.sum lines of each module both
# require, before go mod tidy runs in test. The recipes below are
# divbast/ci's go-lint, go-test and acceptance, run in both modules, or in
# test; .ci is named as a path rather than by ci's ci_dir, so the justfile
# parses before .ci exists.

# go-lint, go-test and acceptance are copies of divbast/ci's recipes of
# the same names, in common.just and app.just, made to run in both
# modules: when ci changes one of those, the copy here must follow it, in
# the pull request that moves the pin.

# Every Go gate but the tests, in both modules, and the two modules in
# step. ci's go-lint runs ci-checkout-copy as a dependency; here it runs
# from the body, so the justfile still parses before .ci exists
go-lint:
    {{ just_executable() }} ci-checkout-copy
    go run ./cmd/modsync -check
    go build ./...
    go vet ./...
    go fix -diff ./...
    go mod tidy -diff
    golangci-lint fmt -c .ci/go/golangci.yml --diff ./...
    golangci-lint run -c .ci/go/golangci.yml ./...
    go -C test build ./...
    go -C test vet ./...
    go -C test fix -diff ./...
    go -C test mod tidy -diff
    cd test && golangci-lint fmt -c ../.ci/go/golangci.yml --diff ./...
    cd test && golangci-lint run -c ../.ci/go/golangci.yml ./...

# The tests of both modules, under the race detector
go-test:
    go test -race -count=1 ./...
    go -C test test -race -count=1 ./...

# acceptance is divbast/ci's recipe, run from the test module. ci-tools
# runs first every time, so the tool is the one this checkout of ci
# builds; pipefail keeps go test's exit status through divbast-testcount.

# Run the acceptance suite against the image
acceptance:
    {{ just_executable() }} ci-tools
    set -o pipefail; ENGINE={{ ENGINE }} IMAGE={{ IMAGE }} go -C test test -json -count=1 -timeout 90m ./acceptance/... | .ci/bin/divbast-testcount

# Every gate. Run before committing
ci:
    {{ just_executable() }} lint test archive scan
