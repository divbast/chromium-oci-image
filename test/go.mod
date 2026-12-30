// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// The acceptance suite, its probe and the seccomp profile's generator,
// which import divbast/ci's harness and contract suite, in a module of its
// own, so that the root module, the launcher's, takes only the package
// supervise from divbast/ci.
module github.com/divbast/chromium-oci-image/test

go 1.27.4

require (
	github.com/coder/websocket v1.8.17
	github.com/divbast/ci v0.0.0-00010101000000-000000000000
)

// The harness and the contract suite, from the checkout of divbast/ci that
// just setup makes at the commit the workflows pin
replace github.com/divbast/ci => ../.ci
