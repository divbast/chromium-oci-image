// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package egress is the filter Chromium's traffic goes through: a loopback
// forward proxy that refuses addresses that are not on the public internet,
// as changedetection.io refuses them, unless the operator allows them.
package egress

import (
	"net/netip"
	"slices"
)

// Restricted reports whether ip is one changedetection.io refuses unless
// ALLOW_IANA_RESTRICTED_ADDRESSES is true. It is a port of
// is_special_purpose_ip (changedetection.io 0.71.1,
// changedetectionio/validate_url.py:96-142), check for check and in the
// same order, with Python 3.15's ipaddress flags behind it: the Python the
// divbast changedetection.io image runs. An address that is not valid is
// restricted, and a zone is ignored.
func Restricted(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	ip = ip.WithZone("")
	if isPrivate(ip) || isLoopback(ip) || isLinkLocal(ip) || isReserved(ip) ||
		isMulticast(ip) || isUnspecified(ip) {
		return true
	}
	// _NON_GLOBAL_EXTRA_NETWORKS, matched only within the address's own
	// family, as Python's ip.version == net.version is
	for _, p := range extraNetworks {
		if p.Contains(ip) {
			return true
		}
	}
	if !isGlobal(ip) {
		return true
	}
	// An IPv6 address carrying an IPv4 one is only as public as that one
	return slices.ContainsFunc(embeddedIPv4(ip), Restricted)
}

func prefixes(ss ...string) []netip.Prefix {
	ps := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		ps[i] = netip.MustParsePrefix(s)
	}
	return ps
}

func inAny(ip netip.Addr, ps []netip.Prefix) bool {
	for _, p := range ps {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

var (
	// validate_url.py:85-93.
	extraNetworks = prefixes("100.64.0.0/10", "192.88.99.0/24", "224.0.0.0/4", "ff00::/8", "3fff::/20")

	// Python 3.15's _IPv4Constants.
	v4LinkLocal  = netip.MustParsePrefix("169.254.0.0/16")
	v4Loopback   = netip.MustParsePrefix("127.0.0.0/8")
	v4Multicast  = netip.MustParsePrefix("224.0.0.0/4")
	v4Public     = netip.MustParsePrefix("100.64.0.0/10") // _public_network
	v4Reserved   = netip.MustParsePrefix("240.0.0.0/4")
	v4Private    = prefixes("0.0.0.0/8", "10.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.0.0.170/31", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "255.255.255.255/32")
	v4PrivateExc = prefixes("192.0.0.9/32", "192.0.0.10/32")

	// Python 3.15's _IPv6Constants.
	v6LinkLocal  = netip.MustParsePrefix("fe80::/10")
	v6Multicast  = netip.MustParsePrefix("ff00::/8")
	v6Private    = prefixes("::1/128", "::/128", "::ffff:0:0/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20", "fc00::/7", "fe80::/10")
	v6PrivateExc = prefixes("2001:1::1/128", "2001:1::2/128", "2001:3::/32", "2001:4:112::/48", "2001:20::/28", "2001:30::/28")
	v6Reserved   = prefixes("::/8", "100::/8", "200::/7", "400::/6", "800::/5", "1000::/4", "4000::/3", "6000::/3", "8000::/3", "a000::/3", "c000::/3", "e000::/4", "f000::/5", "f800::/6", "fe00::/9")
)

// Each predicate below is Python's property of the same name. Python's
// IPv6 properties judge an IPv4-mapped address by the IPv4 address in it,
// and so do these.

func isPrivate(ip netip.Addr) bool {
	switch {
	case ip.Is4():
		return inAny(ip, v4Private) && !inAny(ip, v4PrivateExc)
	case ip.Is4In6():
		return isPrivate(ip.Unmap())
	default:
		return inAny(ip, v6Private) && !inAny(ip, v6PrivateExc)
	}
}

func isGlobal(ip netip.Addr) bool {
	switch {
	case ip.Is4():
		return !v4Public.Contains(ip) && !isPrivate(ip)
	case ip.Is4In6():
		return isGlobal(ip.Unmap())
	default:
		return !isPrivate(ip)
	}
}

func isLoopback(ip netip.Addr) bool {
	switch {
	case ip.Is4():
		return v4Loopback.Contains(ip)
	case ip.Is4In6():
		return isLoopback(ip.Unmap())
	default:
		return ip == netip.IPv6Loopback()
	}
}

func isLinkLocal(ip netip.Addr) bool {
	switch {
	case ip.Is4():
		return v4LinkLocal.Contains(ip)
	case ip.Is4In6():
		return isLinkLocal(ip.Unmap())
	default:
		return v6LinkLocal.Contains(ip)
	}
}

func isReserved(ip netip.Addr) bool {
	switch {
	case ip.Is4():
		return v4Reserved.Contains(ip)
	case ip.Is4In6():
		return isReserved(ip.Unmap())
	default:
		return inAny(ip, v6Reserved)
	}
}

func isMulticast(ip netip.Addr) bool {
	switch {
	case ip.Is4():
		return v4Multicast.Contains(ip)
	case ip.Is4In6():
		return isMulticast(ip.Unmap())
	default:
		return v6Multicast.Contains(ip)
	}
}

func isUnspecified(ip netip.Addr) bool {
	switch {
	case ip.Is4():
		return ip == netip.IPv4Unspecified()
	case ip.Is4In6():
		return isUnspecified(ip.Unmap())
	default:
		return ip == netip.IPv6Unspecified()
	}
}

// embeddedIPv4 is the IPv4 addresses an IPv6 address carries, as Python's
// ipv4_mapped, sixtofour and teredo (server, then client) read them.
func embeddedIPv4(ip netip.Addr) []netip.Addr {
	if !ip.Is6() {
		return nil
	}
	b := ip.As16()
	var out []netip.Addr
	if ip.Is4In6() {
		out = append(out, ip.Unmap())
	}
	if b[0] == 0x20 && b[1] == 0x02 {
		out = append(out, netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
	}
	if b[0] == 0x20 && b[1] == 0x01 && b[2] == 0 && b[3] == 0 {
		out = append(out,
			netip.AddrFrom4([4]byte{b[4], b[5], b[6], b[7]}),
			netip.AddrFrom4([4]byte{^b[12], ^b[13], ^b[14], ^b[15]}))
	}
	return out
}
