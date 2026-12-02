// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package chromiumoci holds what the repository's root gives the
// launcher: the seccomp profile, which the image ships inside
// divbast-chromium, so that seccomp-profile prints it with no file.
package chromiumoci

import _ "embed"

// SeccompProfile is chromium-seccomp.json, byte for byte.
//
//go:embed chromium-seccomp.json
var SeccompProfile []byte
