#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-2-Clause
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# Usage: check-links.sh APP_DIR
#
# Fails unless every symbolic link under APP_DIR, pnpm's links into its
# store and any a build makes, as Turbopack's .next/node_modules, resolves,
# and resolves inside APP_DIR, so the tree works wherever it is copied
# whole. It lists each link that resolves to nothing, as one into a
# package the prune deleted does, and each that resolves outside APP_DIR,
# on its own ERROR line. On success it prints how many links it read, and
# exits 0. Lifted from seerr-oci-image's, which reads node_modules and
# .next/node_modules alone, and generalised to the whole tree.
set -euo pipefail
export LC_ALL=C

FAILED=0

fail() {
	echo "ERROR: ${1}" >&2
	FAILED=1
}

if (($# != 1)); then
	echo "usage: check-links.sh APP_DIR" >&2
	exit 2
fi
if [[ ! -d "${1}" ]]; then
	echo "ERROR: ${1} is not a directory" >&2
	exit 1
fi
app=$(cd "${1}" && pwd -P)

# find and realpath each run on their own, so that one that fails fails
# the check rather than reading as no links. pnpm's paths hold no newline.
links=$(find "${app}" -type l)
resolved=()
while IFS= read -r path; do
	[[ -n "${path}" ]] || continue
	if [[ -e "${path}" ]]; then
		resolved+=("${path}")
	else
		target=$(readlink "${path}")
		fail "resolves to nothing: ${path#"${app}"/} -> ${target}"
	fi
done <<<"${links}"

if ((${#resolved[@]})); then
	realpaths=$(printf '%s\0' "${resolved[@]}" | xargs -0 realpath)
	targets=()
	while IFS= read -r target; do
		targets+=("${target}")
	done <<<"${realpaths}"
	if ((${#targets[@]} != ${#resolved[@]})); then
		echo "ERROR: realpath resolved ${#targets[@]} of ${#resolved[@]} links" >&2
		exit 1
	fi
	for i in "${!resolved[@]}"; do
		if [[ "${targets[i]}" != "${app}" && "${targets[i]}" != "${app}"/* ]]; then
			fail "resolves outside ${app}: ${resolved[i]#"${app}"/} -> ${targets[i]}"
		fi
	done
fi

if ((FAILED)); then
	exit 1
fi
echo "check-links: ${#resolved[@]} links, each resolving inside ${app}"
