#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-2-Clause
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# trace.sh CHECK FILE: prune.sh's TRACE for the fixture trees, which print
# what CHECK/.trace/FILE holds, the libraries FILE loads, and nothing
# when there is no such file. A FILE named in CHECK/.trace-fails fails.
set -euo pipefail
if [[ -f "${1}/.trace-fails" ]] && grep -qxF "${2}" "${1}/.trace-fails"; then
	exit 1
fi
if [[ -f "${1}/.trace${2}" ]]; then
	cat "${1}/.trace${2}"
fi
