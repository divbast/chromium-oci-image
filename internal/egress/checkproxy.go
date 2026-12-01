// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package egress

import (
	"context"
	"errors"
	"net/netip"
)

// ErrProxyRestricted is CheckProxy's error for a proxy that is only at
// addresses not on the public internet.
var ErrProxyRestricted = errors.New("the proxy server is not on the public internet")

// CheckProxy checks the upstream proxy before any connection goes to it,
// under the rule each connection to it is held to: it returns
// ErrProxyRestricted when the proxy is only at Restricted addresses and
// the filter does not allow those, and, whatever is allowed, when its
// name is under .invalid, which never resolves and which the filter
// never asks for. It returns nil with no upstream proxy,
// and when the proxy's name does not resolve: the filter then fails, and
// logs, each connection to it. It resolves the name once, here: each
// connection resolves it again, and is checked again.
func (f *Filter) CheckProxy(ctx context.Context) error {
	switch {
	case f.upstream == nil:
		return nil
	case invalidName(f.proxyHost):
		return ErrProxyRestricted
	case f.allow:
		return nil
	}
	answers := []netip.Addr{}
	if ip, err := netip.ParseAddr(f.proxyHost); err == nil {
		answers = append(answers, ip)
	} else if answers, err = f.resolver.LookupNetIP(ctx, "ip", f.proxyHost); err != nil {
		return nil //nolint:nilerr // a name that does not resolve is the filter's to fail, connection by connection, with its log line
	}
	for _, ip := range answers {
		if !Restricted(ip) {
			return nil
		}
	}
	if len(answers) == 0 {
		return nil
	}
	return ErrProxyRestricted
}
