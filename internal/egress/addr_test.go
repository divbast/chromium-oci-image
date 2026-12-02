// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package egress

import (
	"net/netip"
	"testing"
)

// TestRestrictedTable is one row per range changedetection.io 0.71.1
// refuses, in the order its is_special_purpose_ip checks them
// (changedetectionio/validate_url.py:96-142), plus the addresses on either
// side of each exception and public addresses it lets through. Python's
// ipaddress flags behind the first six checks are those of Python 3.15
// (Lib/ipaddress.py, _IPv4Constants and _IPv6Constants), the Python the
// divbast changedetection.io image runs.
func TestRestrictedTable(t *testing.T) {
	t.Parallel()
	rows := []struct {
		addr string
		want bool
		why  string
	}{
		// validate_url.py:110, ip.is_private: IPv4
		{"0.1.2.3", true, "is_private 0.0.0.0/8"},
		{"10.0.0.1", true, "is_private 10.0.0.0/8"},
		{"127.0.0.1", true, "is_private 127.0.0.0/8"},
		{"169.254.169.254", true, "is_private 169.254.0.0/16"},
		{"172.16.0.1", true, "is_private 172.16.0.0/12"},
		{"172.31.255.255", true, "is_private 172.16.0.0/12, last"},
		{"172.32.0.1", false, "just past 172.16.0.0/12"},
		{"192.0.0.8", true, "is_private 192.0.0.0/24"},
		{"192.0.0.9", false, "is_private exception 192.0.0.9/32"},
		{"192.0.0.10", false, "is_private exception 192.0.0.10/32"},
		{"192.0.0.171", true, "is_private 192.0.0.170/31"},
		{"192.0.2.1", true, "is_private 192.0.2.0/24"},
		{"192.168.1.1", true, "is_private 192.168.0.0/16"},
		{"198.18.0.1", true, "is_private 198.18.0.0/15"},
		{"198.19.255.255", true, "is_private 198.18.0.0/15, last"},
		{"198.51.100.1", true, "is_private 198.51.100.0/24"},
		{"203.0.113.1", true, "is_private 203.0.113.0/24"},
		{"255.255.255.255", true, "is_private 255.255.255.255/32"},
		// validate_url.py:110, ip.is_private: IPv6
		{"::1", true, "is_private ::1/128"},
		{"64:ff9b:1::1", true, "is_private 64:ff9b:1::/48"},
		{"100::1", true, "is_private 100::/64"},
		{"2001:2::1", true, "is_private 2001::/23"},
		{"2001:1::1", false, "is_private exception 2001:1::1/128"},
		{"2001:1::2", false, "is_private exception 2001:1::2/128"},
		{"2001:1::3", true, "is_private 2001::/23, beside its exceptions"},
		{"2001:3::1", false, "is_private exception 2001:3::/32"},
		{"2001:4:112::1", false, "is_private exception 2001:4:112::/48"},
		{"2001:20::1", false, "is_private exception 2001:20::/28"},
		{"2001:30::1", false, "is_private exception 2001:30::/28"},
		{"2001:db8::1", true, "is_private 2001:db8::/32"},
		{"2002:808:808::1", true, "is_private 2002::/16 (6to4 of a public address)"},
		{"3fff::1", true, "is_private 3fff::/20"},
		{"fc00::1", true, "is_private fc00::/7"},
		{"fd12:3456::1", true, "is_private fc00::/7"},
		{"fe80::1", true, "is_private fe80::/10"},
		{"fe80::1%eth0", true, "is_private fe80::/10, with a zone"},
		// validate_url.py:112-121: the other flags
		{"127.255.255.254", true, "is_loopback 127.0.0.0/8"},
		{"169.254.0.1", true, "is_link_local 169.254.0.0/16"},
		{"febf::1", true, "is_link_local fe80::/10, last"},
		{"240.0.0.1", true, "is_reserved 240.0.0.0/4"},
		{"::8.8.8.8", true, "is_reserved ::/8 (IPv4-compatible)"},
		{"64:ff9b::808:808", true, "is_reserved ::/8 (NAT64)"},
		{"100:0:0:1::1", true, "is_reserved 100::/8"},
		{"200::1", true, "is_reserved 200::/7"},
		{"400::1", true, "is_reserved 400::/6"},
		{"800::1", true, "is_reserved 800::/5"},
		{"1000::1", true, "is_reserved 1000::/4"},
		{"4000::1", true, "is_reserved 4000::/3"},
		{"6000::1", true, "is_reserved 6000::/3"},
		{"8000::1", true, "is_reserved 8000::/3"},
		{"a000::1", true, "is_reserved a000::/3"},
		{"c000::1", true, "is_reserved c000::/3"},
		{"e000::1", true, "is_reserved e000::/4"},
		{"f000::1", true, "is_reserved f000::/5"},
		{"f800::1", true, "is_reserved f800::/6"},
		{"fe00::1", true, "is_reserved fe00::/9"},
		{"fec0::1", false, "fec0::/10 is in none of upstream's ranges"},
		{"224.0.0.1", true, "is_multicast 224.0.0.0/4"},
		{"239.255.255.255", true, "is_multicast 224.0.0.0/4, last"},
		{"ff02::1", true, "is_multicast ff00::/8"},
		{"0.0.0.0", true, "is_unspecified"},
		{"::", true, "is_unspecified"},
		// validate_url.py:123-125, _NON_GLOBAL_EXTRA_NETWORKS (:85-93)
		{"100.64.0.1", true, "extra 100.64.0.0/10"},
		{"100.127.255.255", true, "extra 100.64.0.0/10, last"},
		{"100.128.0.1", false, "just past 100.64.0.0/10"},
		{"192.88.99.1", true, "extra 192.88.99.0/24"},
		// validate_url.py:133-140: an IPv6 address judged by the IPv4
		// address it carries
		{"::ffff:10.0.0.1", true, "IPv4-mapped 10.0.0.1"},
		{"::ffff:127.0.0.1", true, "IPv4-mapped 127.0.0.1"},
		{"::ffff:100.64.0.1", true, "IPv4-mapped 100.64.0.1"},
		{"::ffff:192.88.99.1", true, "IPv4-mapped 192.88.99.1, caught only by the recursion"},
		{"::ffff:192.0.0.9", false, "IPv4-mapped exception 192.0.0.9"},
		{"::ffff:8.8.8.8", false, "IPv4-mapped public 8.8.8.8"},
		{"2002:a00:1::1", true, "6to4 of 10.0.0.1"},
		{"2001:0:4136:e378:8000:63bf:3fff:fdd2", true, "Teredo"},
		// Public addresses
		{"8.8.8.8", false, "public IPv4"},
		{"1.1.1.1", false, "public IPv4"},
		{"93.184.215.14", false, "public IPv4"},
		{"2606:4700:4700::1111", false, "public IPv6"},
		{"2001:4860:4860::8888", false, "public IPv6"},
		{"2620:fe::fe", false, "public IPv6"},
	}
	for _, r := range rows {
		ip, err := netip.ParseAddr(r.addr)
		if err != nil {
			t.Fatalf("%s: %v", r.addr, err)
		}
		if got := Restricted(ip); got != r.want {
			t.Errorf("Restricted(%s) = %t, want %t (%s)", r.addr, got, r.want, r.why)
		}
	}
	if !Restricted(netip.Addr{}) {
		t.Error("Restricted(the zero Addr) = false, want true")
	}
}
