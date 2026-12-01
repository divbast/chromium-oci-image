#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-2-Clause
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# Usage: check-runtime.sh ROOT [LIBDIR...]
#
# Fails unless every native module under ROOT/app, every ELF file there
# whatever its name, finds every library it needs, and each of theirs, in
# ROOT, a tree that is the image's own filesystem: the runtime's, with the
# image's files added. It asks the runtime's own loader, the one
# ROOT/usr/bin/node names, run in ROOT by chroot, to list what each
# module loads, as it would load it in the image: through the module's
# RUNPATH, then the loader's default directories. A library missing, the
# module's own or one another needs, makes the loader fail on the module.
# Each must be found in the runtime's /lib or /usr/lib, or in a LIBDIR,
# an absolute folder where the image holds libraries of its own, as
# seerr-oci-image's /usr/local/lib/libvips, the libvips carrier's; one
# found anywhere else, inside /app say, fails. A library that duplicates
# code Node carries is not a fault: libvips, libpng and libtiff need
# libz.so.1, which the runtime ships, and Node exports a zlib of its own,
# which their calls bind to. A line of the loader's listing that names no
# library found, as "=> not found" or a version the loader could not find
# does, fails, as does any line but the kernel's vDSO and the loader
# itself, which name no file, and an empty one. A tree with no module
# fails too: the build runs this only once it has built one. It lists
# each fault on its own ERROR line. On success it prints, for each
# module, how many libraries it loads and from which directories, and
# exits 0. Lifted from seerr-oci-image's, which allows its one LIBDIR in
# the script itself, and generalised.
set -euo pipefail
export LC_ALL=C

FAILED=0

fail() {
	echo "ERROR: ${1}" >&2
	FAILED=1
}

if (($# < 1)); then
	echo "usage: check-runtime.sh ROOT [LIBDIR...]" >&2
	exit 2
fi
root=$1
shift
allowed=(/lib/ /usr/lib/)
for dir in "$@"; do
	if [[ "${dir}" != /* ]]; then
		echo "usage: check-runtime.sh ROOT [LIBDIR...]: ${dir} is not an absolute folder" >&2
		exit 2
	fi
	allowed+=("${dir%/}/")
done

if ! headers=$(readelf -lW "${root}/usr/bin/node"); then
	echo "ERROR: readelf cannot read ${root}/usr/bin/node as an ELF file" >&2
	exit 1
fi
loader=$(sed -nE 's/^.*\[Requesting program interpreter: (.*)\]$/\1/p' <<<"${headers}")
if [[ -z "${loader}" ]]; then
	echo "ERROR: ${root}/usr/bin/node names no program interpreter" >&2
	exit 1
fi

# A native module is any ELF file, whatever its name: one that begins
# with ELF's magic. grep, which follows no link, finds the files with it
# at the start of a line, exiting 1 when there is none and 2 when it
# cannot read one, and head keeps those with it at the start of the file.
magic=$'\x7fELF'
status=0
found=$(grep -r -l -a -- "^${magic}" "${root}/app") || status=$?
if ((status > 1)); then
	echo "ERROR: grep cannot read ${root}/app" >&2
	exit 1
fi
modules=()
while IFS= read -r path; do
	[[ -n "${path}" ]] || continue
	start=$(head -c 4 "${path}")
	[[ "${start}" == "${magic}" ]] || continue
	modules+=("${path#"${root}"}")
done <<<"${found}"
if ((${#modules[@]} == 0)); then
	echo "ERROR: ${root}/app holds no native module" >&2
	exit 1
fi

for module in "${modules[@]}"; do
	if ! list=$(chroot "${root}" "${loader}" --list "${module}" 2>&1); then
		fail "the runtime's loader cannot load ${module}: ${list//$'\n'/; }"
		continue
	fi
	libs=0
	dirs=()
	while IFS= read -r line; do
		# An empty line names nothing, and says nothing wrong
		[[ -n "${line//[[:space:]]/}" ]] || continue
		if [[ "${line}" != *" => "* ]]; then
			name=${line%% (*}
			name=${name//[[:space:]]/}
			if [[ "${name}" != linux-vdso.so.1 && "${name}" != linux-gate.so.1 && "${name}" != "${loader}" ]]; then
				fail "the runtime's loader, listing ${module}, printed a line that names no library found: ${line}"
			fi
			continue
		fi
		lib=${line%% => *}
		lib=${lib//[[:space:]]/}
		at=${line#* => }
		at=${at%% (*}
		inside=0
		for dir in "${allowed[@]}"; do
			[[ "${at}" != "${dir}"* ]] || inside=1
		done
		if ((! inside)); then
			fail "${module} loads ${lib} from ${at}, outside ${allowed[*]}"
			continue
		fi
		libs=$((libs + 1))
		dir=${at%/*}
		[[ " ${dirs[*]-} " == *" ${dir} "* ]] || dirs+=("${dir}")
	done <<<"${list}"
	echo "check-runtime: ${module} loads ${libs} libraries, from ${dirs[*]-nowhere}"
done

if ((FAILED)); then
	exit 1
fi
