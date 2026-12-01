// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

//go:build !linux

package supervise

// becomeSubreaper does nothing where Linux's child subreaper does not
// exist: the image runs on Linux alone, and the tests build elsewhere too.
func becomeSubreaper() {}
