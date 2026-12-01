#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-2-Clause
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# Stands in for readelf in runtime_test.go's check-runtime tests, for -lW
# alone. The node the test hands check-runtime is a file holding the
# answer itself; testdata/runtime/node-lW.txt is what GNU readelf 2.44
# printed for DHI's Node 22 runtime's /usr/bin/node. An empty file is one
# readelf cannot read.
set -euo pipefail

if [[ "${1-}" != -lW ]]; then
	echo "stub readelf: no answer for ${*}" >&2
	exit 2
fi
if [[ ! -s "${2:?the file to read}" ]]; then
	echo "readelf: Error: Not an ELF file - it has the wrong magic bytes at the start" >&2
	exit 1
fi
cat "${2}"
