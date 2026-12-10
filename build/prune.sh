#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-2-Clause
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# prune CHECK OUT LISTS [-x FILE]... PACKAGE...: keep, of the packages closure.sh and
# the closure stage unpacked into OUT, only those the image uses, and
# delete the rest from OUT. CHECK is the image's whole tree, the runtime
# with OUT copied over it, where files are traced; LISTS/<name> holds the
# paths of each package's files, one a line.
#
# The packages kept are each PACKAGE, then every package that ships a
# library an ELF file of a kept package loads, as the runtime's loader
# finds it in CHECK, until no more are added. Only direct links count,
# the DT_NEEDED entries the loader traces: a library a program opens
# only at run time, with dlopen, is never seen here, so its package must
# be one of the PACKAGEs. A library the runtime
# ships needs no package. A library no package ships, and one the loader
# cannot find, fail the run, as does a PACKAGE with no list.
#
# Each FILE after -x is a file of a kept package the image never loads,
# such as a GPU driver an image that draws with no GPU has no use for: it
# is deleted, and its libraries are not followed. A FILE no package
# lists, and one whose package is not kept, fail the run.
#
# Each package not kept loses its files, but those a kept package lists
# too, and its entry and md5sums in OUT/var/lib/dpkg/status.d. Then every
# directory under OUT left empty goes, whoever's it was. No other file outside the
# packages' lists is touched.
#
# TRACE names the command that traces a file: called with CHECK and the
# file's path, it prints the path of each library the file loads, one a
# line, and nothing for a file that is no dynamic ELF file; "not found"
# on a line means the loader could not find one. Unset, the runtime's
# loader runs in a chroot of CHECK.
#
# On success it prints "keep <name>" or "drop <name>" for each package,
# in name order. On failure it prints one ERROR line on stderr for each
# fault, and deletes nothing.
set -euo pipefail
shopt -s inherit_errexit
export LC_ALL=C

usage="usage: prune CHECK OUT LISTS [-x FILE]... PACKAGE..."
if (($# < 4)); then
	echo "ERROR: ${usage}" >&2
	exit 2
fi
check="${1%/}"
out="${2%/}"
lists="${3%/}"
shift 3
declare -A without
while (($# > 0)) && [[ "${1}" == -x ]]; do
	if (($# < 2)); then
		echo "ERROR: ${usage}" >&2
		exit 2
	fi
	without[${2}]=1
	shift 2
done
if (($# == 0)); then
	echo "ERROR: ${usage}" >&2
	exit 2
fi
for dir in "${check}" "${out}" "${lists}"; do
	if [[ ! -d "${dir}" ]]; then
		echo "ERROR: ${dir} is not a directory" >&2
		exit 1
	fi
done

# trace CHECK FILE: the libraries FILE loads, by the runtime's own loader
# in a chroot of CHECK.
trace() {
	local root="${1}" file="${2}" interp dynamic
	cmp -s -n 4 "${root}${file}" <(printf '\177ELF') || return 0
	interp=$(readelf -lW "${root}${file}" 2>/dev/null | sed -n 's/.*Requesting program interpreter: \(.*\)\]$/\1/p')
	if [[ -z "${interp}" ]]; then
		interp=$(readelf -lW "${root}/usr/lib/chromium/chromium" | sed -n 's/.*Requesting program interpreter: \(.*\)\]$/\1/p')
	fi
	# All of readelf's output is read before it is matched: grep -q at the
	# end of a pipe stops at the first match, and under pipefail the
	# readelf it leaves writing fails the pipeline, which would skip a
	# file that needs libraries
	dynamic=$(readelf -d "${root}${file}" 2>/dev/null || true)
	[[ "${dynamic}" == *"(NEEDED)"* ]] || return 0
	chroot "${root}" /tmp/env LD_TRACE_LOADED_OBJECTS=1 "${interp}" "${file}" |
		sed -n -e 's/.*=> \(\/[^ ]*\) (0x.*/\1/p' -e 's/^\t*\([^ ]*\) => not found.*/\1 not found/p'
}

# The owners of each path, from the lists.
declare -A owners listed
for l in "${lists}"/*; do
	[[ -f "${l}" ]] || continue
	pkg="${l##*/}"
	listed[${pkg}]=1
	while IFS= read -r path; do
		[[ -n "${path}" ]] || continue
		owners[${path}]+="${pkg} "
	done <"${l}"
done

failed=0
fail() {
	echo "ERROR: ${1}" >&2
	failed=1
}

# canonical PATH prints PATH under the directory a top-level link in
# CHECK leads to, such as /lib to usr/lib, as closure.sh lists it.
canonical() {
	local path="${1}" top rest target
	top="${path#/}"
	top="${top%%/*}"
	rest="${path#/"${top}"}"
	if [[ -L "${check}/${top}" ]]; then
		target=$(readlink "${check}/${top}")
		path="/${target#/}${rest}"
	fi
	printf '%s\n' "${path}"
}

declare -A kept
queue=()
for pkg in "$@"; do
	if [[ -z "${listed[${pkg}]:-}" ]]; then
		fail "${pkg} is not a package ${lists} lists"
	elif [[ -z "${kept[${pkg}]:-}" ]]; then
		kept[${pkg}]=1
		queue+=("${pkg}")
	fi
done
for file in "${!without[@]}"; do
	if [[ -z "${owners[${file}]:-}" ]]; then
		fail "${file}, after -x, is not a file any package lists"
	fi
done
if ((failed)); then
	exit 1
fi

while ((${#queue[@]} > 0)); do
	pkg="${queue[0]}"
	queue=("${queue[@]:1}")
	while IFS= read -r file; do
		[[ -n "${file}" && -z "${without[${file}]:-}" && -f "${check}${file}" && ! -L "${check}${file}" ]] || continue
		traced=$("${TRACE:-trace}" "${check}" "${file}") || {
			fail "${file}, of ${pkg}: the loader failed on it"
			continue
		}
		while IFS= read -r lib; do
			[[ -n "${lib}" ]] || continue
			if [[ "${lib}" == *" not found" ]]; then
				fail "${file}, of ${pkg}, needs ${lib% not found}, which the loader cannot find"
				continue
			fi
			lib=$(canonical "${lib}")
			if [[ -n "${without[${lib}]:-}" ]]; then
				fail "${file}, of ${pkg}, loads ${lib}, which -x deletes"
				continue
			fi
			if [[ -z "${owners[${lib}]:-}" ]]; then
				if [[ -e "${out}${lib}" || -L "${out}${lib}" ]]; then
					fail "${file}, of ${pkg}, loads ${lib}, which no package lists"
				fi
				continue
			fi
			for owner in ${owners[${lib}]}; do
				if [[ -z "${kept[${owner}]:-}" ]]; then
					kept[${owner}]=1
					queue+=("${owner}")
				fi
			done
		done <<<"${traced}"
	done <"${lists}/${pkg}"
done
for file in "${!without[@]}"; do
	used=0
	for owner in ${owners[${file}]}; do
		[[ -z "${kept[${owner}]:-}" ]] || used=1
	done
	if ((! used)); then
		fail "${file}, after -x, belongs to no package kept: remove it from the list"
	fi
done
if ((failed)); then
	exit 1
fi

for file in "${!without[@]}"; do
	rm -f -- "${out}${file}"
done
sorted=$(printf '%s\n' "${!listed[@]}" | sort)
mapfile -t packages <<<"${sorted}"
for pkg in "${packages[@]}"; do
	if [[ -n "${kept[${pkg}]:-}" ]]; then
		printf 'keep %s\n' "${pkg}"
		continue
	fi
	while IFS= read -r path; do
		[[ -n "${path}" ]] || continue
		shared=0
		for owner in ${owners[${path}]}; do
			[[ -z "${kept[${owner}]:-}" ]] || shared=1
		done
		if ((! shared)); then
			rm -f -- "${out}${path}"
		fi
	done <"${lists}/${pkg}"
	rm -f -- "${out}/var/lib/dpkg/status.d/${pkg}" "${out}/var/lib/dpkg/status.d/${pkg}.md5sums"
	printf 'drop %s\n' "${pkg}"
done
find "${out}" -mindepth 1 -depth -type d -empty -delete
