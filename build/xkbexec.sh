#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-2-Clause
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# xkbexec SRC OUT: build xkbcomp-exec.so, the library preloaded into Xvfb
# alone so that it can compile its keymap with no shell, from SRC's
# preload.c and xkbcmd.c into OUT, hardened, then check it with
# check-hardening.sh, beside this script. XKBCOMP names the xkbcomp it
# runs, /usr/bin/xkbcomp unless set; CC the compiler, cc unless set.
set -euo pipefail

if [[ $# -ne 2 ]]; then
	echo "ERROR: usage: xkbexec SRC OUT" >&2
	exit 2
fi
src=$1
out=$2
"${CC:-cc}" -std=c11 -O2 -Wall -Wextra -Werror \
	-fPIC -shared -fvisibility=hidden \
	-fstack-protector-strong -fstack-clash-protection -D_FORTIFY_SOURCE=3 \
	-Wl,-z,relro -Wl,-z,now -Wl,-z,noexecstack -Wl,--no-undefined \
	-DXKBCOMP="\"${XKBCOMP:-/usr/bin/xkbcomp}\"" \
	-o "${out}" "${src}/preload.c" "${src}/xkbcmd.c"
"$(dirname "${BASH_SOURCE[0]}")/check-hardening.sh" "${out}"
