#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-2-Clause
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# Usage: check-native.sh APP_DIR [MODULE...]
#
# Fails unless the only native code under APP_DIR is the MODULEs, each a
# path under APP_DIR of a module the build compiled from source, where
# node-gyp leaves it and its package loads it: <package>/build/Release/
# <name>.node, or the same in a folder of the package, as sharp's
# src/build/Release. The demo builds none, so it names none, and then
# any native code at all fails. Lifted from seerr-oci-image's, which
# names its three modules and its packages' own prebuilt files in the
# script itself, and generalised: an app passes its modules, and deletes
# what its packages bring prebuilt before it runs this. It lists, each on
# its own ERROR line:
#   - a MODULE that is not a file at such a path under APP_DIR, or one
#     named twice;
#   - any other .node file or link, a prebuilt one included;
#   - any other ELF file, whatever its name: a program or a shared library
#     a package brings prebuilt;
#   - any prebuilds directory, where packages keep their prebuilt modules;
#   - anything else in a MODULE's build directory, which node-gyp leaves:
#     object files, Makefiles, config.gypi; and the directories it writes
#     a dependency's objects to, under the package itself, named
#     <name>@<version>;
#   - a binding.gyp anywhere but beside a MODULE's build directory: native
#     sources nothing builds.
# On success it prints the MODULEs, or that there is no native code, and
# exits 0.
set -euo pipefail
export LC_ALL=C

FAILED=0

fail() {
	echo "ERROR: ${1}" >&2
	FAILED=1
}

if (($# < 1)); then
	echo "usage: check-native.sh APP_DIR [MODULE...]" >&2
	exit 2
fi
app=${1%/}
shift
if [[ ! -d "${app}" ]]; then
	echo "ERROR: ${app} is not a directory" >&2
	exit 1
fi

# A module node-gyp built, in its package: the package is the last
# node_modules/<name> or node_modules/@<scope>/<name> on the path, and
# the build directory sits in it or in a folder of it.
shape='^(.*node_modules/(@[^/]+/)?[^/]+)/(([^/]+/)*)build/Release/[^/]+\.node$'

# The MODULEs, each with its build directory and its package.
modules=()
builds=()
packages=()
for rel in "$@"; do
	if [[ " ${modules[*]-} " == *" ${rel} "* ]]; then
		fail "a module named twice: ${rel}"
		continue
	fi
	if [[ ! "${rel}" =~ ${shape} || "/${rel}/" == */../* || ! -f "${app}/${rel}" || -L "${app}/${rel}" ]]; then
		fail "not a module built here: ${rel}"
		continue
	fi
	modules+=("${rel}")
	builds+=("${rel%/Release/*}")
	packages+=("${BASH_REMATCH[1]}")
done

# Each find runs on its own, so that one that fails fails the check rather
# than reading as nothing found. pnpm's paths hold no newline.
list() {
	find "${@}" -print
}

paths=$(list "${app}" \( -type f -o -type l \) -name '*.node')
while IFS= read -r path; do
	[[ -n "${path}" ]] || continue
	rel=${path#"${app}"/}
	[[ " ${modules[*]-} " == *" ${rel} "* ]] || fail "a native module not built here: ${rel}"
done <<<"${paths}"

for i in "${!modules[@]}"; do
	# The build directory holds the module in Release, and nothing else.
	dir="${app}/${builds[i]}"
	paths=$(find "${dir}" -mindepth 1 \( -path "${dir}/Release" -o -path "${app}/${modules[i]}" \) -o -print -prune)
	while IFS= read -r path; do
		[[ -z "${path}" ]] || fail "left by the build: ${path#"${app}"/}"
	done <<<"${paths}"
	# node-gyp writes what it builds of a dependency, node-addon-api's
	# objects and stamps, under the package, in a directory named for the
	# dependency's place in the store, <name>@<version>.
	paths=$(find "${app}/${packages[i]}" -mindepth 1 -maxdepth 2 -type d -name '*@*' -print -prune)
	while IFS= read -r path; do
		[[ -z "${path}" ]] || fail "left by the build: ${path#"${app}"/}"
	done <<<"${paths}"
done

# Every file that starts with ELF's magic, read by bash itself, so the
# whole tree costs no process per file. Files shorter than the magic are
# not ELF.
paths=$(list "${app}" -type f -size +3c)
magic=$'\x7fELF'
while IFS= read -r path; do
	[[ -n "${path}" ]] || continue
	if [[ ! -r "${path}" ]]; then
		fail "cannot read ${path#"${app}"/}"
		continue
	fi
	head=
	IFS= read -r -N 4 head <"${path}" || true
	[[ "${head}" == "${magic}" ]] || continue
	rel=${path#"${app}"/}
	# A .node file not named is reported above already
	[[ " ${modules[*]-} " == *" ${rel} "* || "${rel}" == *.node ]] || fail "an ELF file not built here: ${rel}"
done <<<"${paths}"

paths=$(list "${app}" -name prebuilds -prune)
while IFS= read -r path; do
	[[ -z "${path}" ]] || fail "a prebuilds directory: ${path#"${app}"/}"
done <<<"${paths}"

paths=$(list "${app}" -type f -name binding.gyp)
while IFS= read -r path; do
	[[ -n "${path}" ]] || continue
	rel=${path#"${app}"/}
	known=0
	for build in "${builds[@]}"; do
		[[ "${rel}" != "${build%/build}/binding.gyp" ]] || known=1
	done
	((known)) || fail "a package with native sources not built here: ${rel}"
done <<<"${paths}"

if ((FAILED)); then
	exit 1
fi
if ((${#modules[@]} == 0)); then
	echo "check-native: no native code"
else
	echo "check-native: ${modules[*]}"
fi
