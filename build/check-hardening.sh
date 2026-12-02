#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-2-Clause
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# check-hardening LIB: check that LIB, a shared library the image preloads,
# is built hardened: an ELF shared library, bound at load time (BIND_NOW)
# with its relocations then read-only (RELRO), with no text relocations
# and a stack that cannot run code, built with the stack protector, and
# exporting execl alone. Prints one ERROR line on stderr for each fault,
# and exits 1 if there is one.
set -euo pipefail

if [[ $# -ne 1 ]]; then
	echo "ERROR: usage: check-hardening LIB" >&2
	exit 2
fi
lib=$1
faults=0
fault() {
	echo "ERROR: ${lib}: $1" >&2
	faults=$((faults + 1))
}

segments=$(readelf -lW "${lib}")
# A position-independent program is of type DYN too, but asks for a loader
header=$(readelf -h "${lib}")
if ! grep -Eq '^ *Type: *DYN ' <<<"${header}" || grep -q INTERP <<<"${segments}"; then
	fault "not an ELF shared library"
fi
dynamic=$(readelf -dW "${lib}")
if ! grep -Eq '\(FLAGS\).*BIND_NOW|\(FLAGS_1\).*NOW' <<<"${dynamic}"; then
	fault "not bound at load time (BIND_NOW)"
fi
if grep -q TEXTREL <<<"${dynamic}"; then
	fault "has text relocations"
fi
if ! grep -q GNU_RELRO <<<"${segments}"; then
	fault "has no read-only relocations (RELRO)"
fi
stack=$(grep GNU_STACK <<<"${segments}" || true)
if [[ -z "${stack}" ]] || awk '{ exit !($7 ~ /E/) }' <<<"${stack}"; then
	fault "its stack can run code"
fi
symbols=$(readelf --dyn-syms -W "${lib}")
# Read whole before grep looks: grep -q stops at the first match, and
# under pipefail the writer it leaves would fail the check
imports=$(awk '$7 == "UND" { sub(/@.*/, "", $8); print $8 }' <<<"${symbols}")
if ! grep -qx __stack_chk_fail <<<"${imports}"; then
	fault "built without the stack protector"
fi
exported=$(awk '$7 != "UND" && $7 != "Ndx" && ($5 == "GLOBAL" || $5 == "WEAK") && ($4 == "FUNC" || $4 == "OBJECT") { sub(/@.*/, "", $8); print $8 }' <<<"${symbols}" | sort -u | paste -sd ' ' -)
if [[ "${exported}" != "execl" ]]; then
	fault "exports ${exported:-nothing}, not execl alone"
fi
if [[ ${faults} -gt 0 ]]; then
	exit 1
fi
echo "${lib}: hardened, and exports execl alone"
