#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-2-Clause
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# Stands in for chroot in runtime_test.go's check-runtime tests, for
# `chroot ROOT /lib/ld-linux-aarch64.so.1 --list MODULE` alone: the
# runtime's loader listing what MODULE loads. Each module under ROOT is a
# file that begins with ELF's magic on a line of its own, so that
# check-runtime takes it for one, and then holds the answer itself;
# testdata/runtime/list-bcrypt.txt is what that loader printed for
# bcrypt's module in seerr-oci-image's tree, and list-vendored.txt the
# same shape for a module whose libraries the image keeps in a folder of
# its own. An answer
# whose first line is "exit N" prints the rest to stderr and exits N, as
# the loader does on a module it cannot load.
set -euo pipefail

if (($# != 4)) || [[ "${2}" != /lib/ld-linux-aarch64.so.1 || "${3}" != --list ]]; then
	echo "stub chroot: no answer for ${*}" >&2
	exit 2
fi
answer=$(tail -n +2 "${1}${4}")
first=$(head -n 1 <<<"${answer}")
if [[ "${first}" =~ ^exit\ ([0-9]+)$ ]]; then
	tail -n +2 <<<"${answer}" >&2
	exit "${BASH_REMATCH[1]}"
fi
printf '%s\n' "${answer}"
