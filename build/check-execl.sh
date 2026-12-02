#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-2-Clause
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# check-execl XVFB: check that XVFB imports execl from the C library. The
# keymap library, xkbcomp-exec.so, works by standing in for that execl,
# the call the X server makes to run xkbcomp through /bin/sh: an Xvfb
# that runs it some other way would pass the library by, and stop at
# start for want of a shell. Prints one ERROR line on stderr, and exits
# 1, when XVFB does not import it.
set -euo pipefail

if [[ $# -ne 1 ]]; then
	echo "ERROR: usage: check-execl XVFB" >&2
	exit 2
fi
# The names are read whole before grep looks: grep -q stops at the first
# match, and under pipefail the writer it leaves would fail the check
imports=$(readelf --dyn-syms -W "$1" | awk '$7 == "UND" { sub(/@.*/, "", $8); print $8 }')
if ! grep -qx execl <<<"${imports}"; then
	echo "ERROR: $1 does not import execl, so the keymap library xkbcomp-exec.so would be bypassed and Xvfb could not compile its keyboard map: see how this Xvfb runs xkbcomp, and change the library to match" >&2
	exit 1
fi
echo "$1 imports execl, which xkbcomp-exec.so stands in for"
