#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-2-Clause
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# closure SOURCE BASE OUT LISTS PACKAGE...: copy PACKAGE and every
# package it needs out of the image tree at SOURCE into OUT, as dpkg
# installed them there, for an image whose base lists its own packages in
# the directory BASE, as DHI's images do in /var/lib/dpkg/status.d, and
# write the paths each package's files were copied to, one a line, to
# LISTS/<name>, which ci's prune reads.
#
# Each package's entry is SOURCE/var/lib/dpkg/status.d/<name>, and the
# packages it needs are those its Pre-Depends and Depends name. Of a
# choice, a | b, the first that BASE or SOURCE has is taken, by its own
# name or by one a package there provides. A package BASE has is the
# base's, and neither copied nor followed further: apt-get check, after
# this, holds its version to what each package asks. A PACKAGE the base
# has, a package needed that neither has, and a package SOURCE lists no
# files for each fail the run.
#
# Each package's files are those SOURCE/var/lib/dpkg/info/<name>.list
# (or <name>:<arch>.list) lists, copied into OUT at the same paths, with
# their modes, owners and times, and no extended attribute. A directory is
# made only where a file needs it. A path under a top-level directory that
# is a link in SOURCE, such as /lib to usr/lib, is copied where the link
# leads, so OUT never holds a directory where the base has a link. Manual
# pages, lintian overrides and bug-reporting scripts are left out. A
# listed path SOURCE does not have fails the run, but under
# /usr/share/doc and /usr/share/locale, from which DHI's images remove
# changelogs, read-mes and translations, and keep each copyright file. The package's entry is
# copied byte for byte to OUT/var/lib/dpkg/status.d/<name>, where
# scanners read it, and its md5sums, from SOURCE/var/lib/dpkg/info when
# it has them, byte for byte to OUT/var/lib/dpkg/status.d/<name>.md5sums,
# beside the entry, where a scanner reading status.d looks for a
# package's files: so it knows which files are the package's, and does
# not report the packaging note a library carries as a package apart.
#
# On success it prints one line for each package copied, its name and
# version, in name order. On failure it prints one ERROR line on stderr
# for each fault, and copies nothing more.
set -euo pipefail
shopt -s inherit_errexit
export LC_ALL=C

if (($# < 5)); then
	echo "ERROR: usage: closure SOURCE BASE OUT LISTS PACKAGE..." >&2
	exit 2
fi
source_root="${1%/}"
base="${2%/}"
out=$(realpath -m -- "${3}")
lists=$(realpath -m -- "${4}")
shift 4
roots=("$@")

status="${source_root}/var/lib/dpkg/status.d"
info="${source_root}/var/lib/dpkg/info"
for dir in "${status}" "${info}" "${base}"; do
	if [[ ! -d "${dir}" ]]; then
		echo "ERROR: ${dir} is not a directory" >&2
		exit 1
	fi
done

# fields DIR prints, for each entry in DIR, its file's name, its package,
# version, Pre-Depends and Depends joined by a comma, and Provides, each
# after a unit separator, which unlike a tab never runs two empty fields
# together, and each field's continuation lines joined to it.
fields() {
	local f
	for f in "${1}"/*; do
		[[ -f "${f}" && "${f}" != *.md5sums ]] || continue
		awk -v file="${f##*/}" '
			/^[^ \t]/ { key = $0; sub(/:.*/, "", key); val = $0; sub(/^[^:]*:[ \t]*/, "", val); v[key] = val; next }
			/^[ \t]/ { if (key != "") { line = $0; sub(/^[ \t]+/, " ", line); v[key] = v[key] line } }
			END {
				deps = v["Pre-Depends"]
				if (deps != "" && v["Depends"] != "") deps = deps ", "
				deps = deps v["Depends"]
				printf "%s\037%s\037%s\037%s\037%s\n", file, v["Package"], v["Version"], deps, v["Provides"]
			}' "${f}"
	done
}

# Each package of SOURCE and of BASE: its entry's file, version and what
# it needs, and who provides each virtual package.
declare -A entry version needs base_has provider
source_fields=$(fields "${status}")
base_fields=$(fields "${base}")
while IFS=$'\037' read -r file pkg ver deps provides; do
	[[ -n "${pkg}" ]] || continue
	entry[${pkg}]="${file}"
	version[${pkg}]="${ver}"
	needs[${pkg}]="${deps}"
	IFS=',' read -ra provided <<<"${provides}"
	for p in "${provided[@]}"; do
		p="${p%%(*}"
		p="${p//[[:space:]]/}"
		[[ -z "${p}" || -n "${provider[${p}]:-}" ]] || provider[${p}]="${pkg}"
	done
done <<<"${source_fields}"
while IFS=$'\037' read -r _ pkg _ _ provides; do
	[[ -n "${pkg}" ]] || continue
	base_has[${pkg}]=1
	IFS=',' read -ra provided <<<"${provides}"
	for p in "${provided[@]}"; do
		p="${p%%(*}"
		p="${p//[[:space:]]/}"
		[[ -z "${p}" ]] || base_has[${p}]=1
	done
done <<<"${base_fields}"

failed=0
fail() {
	echo "ERROR: ${1}" >&2
	failed=1
}

# The walk: each package taken, from the roots, through what each needs.
declare -A taken
queue=()
for pkg in "${roots[@]}"; do
	if [[ -n "${base_has[${pkg}]:-}" ]]; then
		fail "${pkg} is one the base image already ships, so it is not copied: name only packages the base does not have"
	elif [[ -z "${entry[${pkg}]:-}" ]]; then
		fail "${pkg} is not a package ${source_root} has"
	elif [[ -z "${taken[${pkg}]:-}" ]]; then
		taken[${pkg}]=1
		queue+=("${pkg}")
	fi
done
while ((${#queue[@]} > 0)); do
	pkg="${queue[0]}"
	queue=("${queue[@]:1}")
	IFS=',' read -ra clauses <<<"${needs[${pkg}]}"
	for clause in "${clauses[@]}"; do
		[[ "${clause}" =~ [^[:space:]] ]] || continue
		chosen=""
		IFS='|' read -ra choices <<<"${clause}"
		for choice in "${choices[@]}"; do
			name="${choice%%(*}"
			name="${name%%\[*}"
			name="${name//[[:space:]]/}"
			name="${name%%:*}"
			if [[ -n "${base_has[${name}]:-}" ]]; then
				chosen="-"
			elif [[ -n "${entry[${name}]:-}" ]]; then
				chosen="${name}"
			elif [[ -n "${provider[${name}]:-}" ]]; then
				chosen="${provider[${name}]}"
			fi
			[[ -z "${chosen}" ]] || break
		done
		clause="${clause#"${clause%%[![:space:]]*}"}"
		if [[ -z "${chosen}" ]]; then
			fail "${pkg} needs ${clause}, which neither ${source_root} nor the base has"
		elif [[ "${chosen}" != "-" && -z "${taken[${chosen}]:-}" ]]; then
			taken[${chosen}]=1
			queue+=("${chosen}")
		fi
	done
done
if ((failed)); then
	exit 1
fi

sorted=$(printf '%s\n' "${!taken[@]}" | sort)
mapfile -t packages <<<"${sorted}"

# Each package's list of files, and each path in it, checked before
# anything is copied.
declare -A list
for pkg in "${packages[@]}"; do
	for l in "${info}/${pkg}.list" "${info}/${pkg}":*.list; do
		if [[ -f "${l}" ]]; then
			list[${pkg}]="${l}"
			break
		fi
	done
	if [[ -z "${list[${pkg}]:-}" ]]; then
		fail "${source_root} lists no files for ${pkg}: ${info} has no ${pkg}.list"
	fi
done
if ((failed)); then
	exit 1
fi

# where PATH prints the path PATH's file is copied to: under the
# directory a top-level link in SOURCE leads to, when its first part is
# one.
where() {
	local path="${1}" top rest target
	top="${path#/}"
	top="${top%%/*}"
	rest="${path#/"${top}"}"
	if [[ -L "${source_root}/${top}" ]]; then
		target=$(readlink "${source_root}/${top}")
		path="/${target#/}${rest}"
	fi
	printf '%s\n' "${path}"
}

files=()
declare -A owned
for pkg in "${packages[@]}"; do
	while IFS= read -r path; do
		case "${path}" in
		/ | /.) continue ;;
		/*/../* | /../* | */.. | *//* | [!/]*)
			fail "${pkg} lists ${path}, which is not a plain absolute path"
			continue
			;;
		*) ;;
		esac
		path=$(where "${path}")
		case "${path}" in
		/usr/share/man/* | /usr/share/lintian/* | /usr/share/bug/*) continue ;;
		*) ;;
		esac
		if [[ -L "${source_root}${path}" || (-e "${source_root}${path}" && ! -d "${source_root}${path}") ]]; then
			files+=("${path}")
			owned[${pkg}]+="${path}"$'\n'
		elif [[ -d "${source_root}${path}" ]]; then
			continue
		elif [[ "${path}" != /usr/share/doc/* && "${path}" != /usr/share/locale/* ]]; then
			fail "${pkg} lists ${path}, which ${source_root} does not have"
		fi
	done <"${list[${pkg}]}"
done
if ((failed)); then
	exit 1
fi

install -d "${out}/var/lib/dpkg/status.d" "${lists}"
if ((${#files[@]} > 0)); then
	sorted=$(printf '%s\n' "${files[@]}" | sort -u)
	mapfile -t files <<<"${sorted}"
	(
		cd "${source_root}"
		printf '.%s\0' "${files[@]}" |
			xargs -0 cp --no-dereference --preserve=mode,ownership,timestamps --parents -t "${out}" --
	)
fi
for pkg in "${packages[@]}"; do
	cp "${status}/${entry[${pkg}]}" "${out}/var/lib/dpkg/status.d/${pkg}"
	md5sums="${list[${pkg}]%.list}.md5sums"
	if [[ -f "${md5sums}" ]]; then
		cp "${md5sums}" "${out}/var/lib/dpkg/status.d/${pkg}.md5sums"
	fi
	printf '%s' "${owned[${pkg}]-}" >"${lists}/${pkg}"
	printf '%s %s\n' "${pkg}" "${version[${pkg}]}"
done
