// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"fmt"
	"testing"

	"github.com/divbast/ci/harness"
)

// TestNoUDPLeavesSession loads a page that gathers WebRTC candidates
// against a STUN and a TURN server at the fixture's UDP listener, by a
// client of each style, headless and headful: Chromium's fixed switches
// keep WebRTC to proxied, TCP connections and QUIC off, and its only way
// out is the egress filter, which takes TCP alone, so no datagram
// reaches the listener.
func TestNoUDPLeavesSession(t *testing.T) {
	t.Parallel()
	l := launch(t, launchSpec{fixture: true})
	for _, style := range []string{"playwright", "pyppeteer"} {
		for _, query := range []string{"-", "headful=true"} {
			l.session(t, style, query, "page", "goto:"+l.fixtureURL("/webrtc"), "wait:6", "titled:webrtc done")
		}
	}
	took := linesOf(t, l.fixtureC, "fixture: the udp listener took ", 0)
	harness.NewChecks(t).True("no datagram reaches the fixture's UDP listener", len(took) == 0, fmt.Sprintf("%q", took))
}
