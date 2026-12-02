// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package egress

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// Bypass is a proxy bypass list in Chromium's syntax: the targets a
// filter with an upstream proxy connects to itself, still checked, rather
// than through the proxy. It decides as Chromium does: the last rule that
// matches wins, and when none does, Chromium's implicit rules send
// localhost, link-local and unspecified addresses direct, unless the list
// has <-loopback>.
//
// It reads every rule Chromium's manual proxy settings read whose meaning
// it can hold exactly, and refuses the rest:
//
//   - a host name pattern, such as foobar.com, *foobar.com or x.*.y.com,
//     with * the one wildcard, matched against the host as written in
//     the target, lower case, an IPv6 address in brackets;
//   - .example.com, which is *.example.com;
//   - an IP address, IPv4 dotted or IPv6 in brackets, compared as an
//     address;
//   - any of those with :port, and with http:// before it, for a plain
//     http:// request alone, or https:// before it, for a tunnel alone:
//     a CONNECT, which Chromium sends for https and wss;
//   - an address range, ip/bits, IPv6 not in brackets, which matches an
//     IP address target alone, never a name;
//   - <local>, a host with no dot that is no IP address;
//   - <-loopback>, which takes away the implicit rules.
//
// It refuses any other scheme, ws:// and wss:// among them, since a
// CONNECT does not say which it carries, and a scheme on a range; the ?
// wildcard and \ escapes; and an IPv4 address in any form but four plain
// decimal numbers, which Chromium would read as an address and this as a
// name.
type Bypass struct {
	rules []bypassRule
}

// bypassRule is one rule. match reports whether the rule applies, and if
// so, whether it bypasses the proxy.
type bypassRule interface {
	match(t bypassTarget) (applies, bypass bool)
}

// bypassTarget is the host a client asked for, as the rules read it.
type bypassTarget struct {
	host string     // lower case; an IPv6 address in brackets
	ip   netip.Addr // the host's address, when it is one
	port uint16
	// tunnel is a CONNECT, which Chromium sends for https and wss, and
	// not a plain http:// request
	tunnel bool
}

// schemeMatches reports whether a rule's scheme, "" for any, holds for
// t: http:// for a plain request, https:// for a tunnel.
func schemeMatches(scheme string, t bypassTarget) bool {
	switch scheme {
	case "http":
		return !t.tunnel
	case "https":
		return t.tunnel
	default:
		return true
	}
}

// ImplicitBypass is a bypass list with no rules: Chromium's implicit
// ones alone, which send localhost names, and loopback, link-local and
// unspecified addresses past a proxy, as Chromium does for a proxy named
// with no bypass list. A filter still checks every target they send
// direct.
func ImplicitBypass() *Bypass { return &Bypass{} }

// ParseBypass reads a bypass list: rules separated by commas or
// semicolons, with spaces around them and empty entries ignored. Its
// error names the rule it cannot read.
func ParseBypass(list string) (*Bypass, error) {
	b := &Bypass{}
	for raw := range strings.FieldsFuncSeq(list, func(r rune) bool { return r == ',' || r == ';' }) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		r, err := parseBypassRule(raw)
		if err != nil {
			return nil, fmt.Errorf("the rule %q %s", raw, err.Error())
		}
		b.rules = append(b.rules, r)
	}
	return b, nil
}

// ruleError is why a rule cannot be read, in words that follow its quote.
type ruleError string

func (e ruleError) Error() string { return string(e) }

func parseBypassRule(raw string) (bypassRule, error) {
	switch strings.ToLower(raw) {
	case "<local>":
		return localRule{}, nil
	case "<-loopback>":
		return subtractImplicitRule{}, nil
	}
	var scheme string
	if before, after, found := strings.Cut(raw, "://"); found {
		scheme, raw = strings.ToLower(before), after
		if scheme != "http" && scheme != "https" {
			return nil, ruleError("names a scheme other than http:// or https://: the filter cannot tell such requests apart")
		}
	}
	if strings.Contains(raw, "/") {
		if scheme != "" {
			return nil, ruleError("gives an address range a scheme, which is not supported: give the range alone")
		}
		p, err := netip.ParsePrefix(raw)
		if err != nil {
			return nil, ruleError("is not an address range: give an IPv4 or IPv6 address, not in brackets, then / and the prefix length")
		}
		return prefixRule{p.Masked()}, nil
	}
	if host, port, ok := ipAndPort(raw); ok {
		ip, err := netip.ParseAddr(host)
		if err == nil && ip.Zone() == "" {
			return ipRule{scheme, ip, port}, nil
		}
	}
	host, port := raw, -1
	if i := strings.LastIndexByte(raw, ':'); i >= 0 {
		n, err := strconv.Atoi(raw[i+1:])
		if err != nil || n < 0 || n > 65535 {
			return nil, ruleError("has a port that is not a number from 0 to 65535")
		}
		host, port = raw[:i], n
	}
	host = strings.ToLower(host)
	if host == "" {
		return nil, ruleError("has no host")
	}
	for _, c := range host {
		switch {
		case c == '?' || c == '\\':
			return nil, ruleError("uses ? or \\, which are not supported: * is the one wildcard")
		case (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '.' && c != '_' && c != '*':
			return nil, ruleError("is not a host name pattern: give letters, digits, -, _, . and * alone, a name in its ASCII form")
		}
	}
	if !strings.Contains(host, "*") && endsInNumber(host) {
		return nil, ruleError("is not an IPv4 address in its usual form, four decimal numbers from 0 to 255")
	}
	if strings.HasPrefix(host, ".") {
		host = "*" + host
	}
	return patternRule{scheme, host, port}, nil
}

// ipAndPort splits an IP address rule with an optional port: an IPv6
// address must be in brackets. It reports false for anything else.
func ipAndPort(raw string) (host string, port int, ok bool) {
	if strings.HasPrefix(raw, "[") {
		if strings.HasSuffix(raw, "]") {
			return raw[1 : len(raw)-1], -1, true
		}
		h, p, err := net.SplitHostPort(raw)
		if err != nil {
			return "", 0, false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 65535 {
			return "", 0, false
		}
		return h, n, true
	}
	h, p, found := strings.Cut(raw, ":")
	if !found {
		return raw, -1, true
	}
	if strings.Contains(p, ":") {
		return "", 0, false
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 0 || n > 65535 {
		return "", 0, false
	}
	return h, n, true
}

// endsInNumber reports whether a host's last label is a number, decimal
// or 0x hexadecimal, so that a browser reads the host as an IPv4 address.
func endsInNumber(host string) bool {
	label := host[strings.LastIndexByte(host, '.')+1:]
	if label == "" {
		return false
	}
	if l, ok := strings.CutPrefix(label, "0x"); ok {
		for _, c := range l {
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
		return true
	}
	for _, c := range label {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// Matches reports whether a target goes direct: host as a request names
// it, a name, or an IP address without brackets, port, and whether the
// request is a tunnel (CONNECT), or a plain http:// request.
func (b *Bypass) Matches(host string, port uint16, tunnel bool) bool {
	t := bypassTarget{host: strings.ToLower(host), port: port, tunnel: tunnel}
	if ip, err := netip.ParseAddr(host); err == nil {
		t.ip = ip
		if ip.Is6() {
			t.host = "[" + ip.String() + "]"
		}
	}
	for _, r := range slices.Backward(b.rules) {
		if applies, bypass := r.match(t); applies {
			return bypass
		}
	}
	return implicit(t)
}

// mappedZero is the unspecified IPv4 address, IPv4-mapped, which
// Chromium's implicit rules name.
var mappedZero = netip.MustParseAddr("::ffff:0.0.0.0")

// implicit is Chromium's implicit bypass: localhost names, and loopback,
// link-local and unspecified addresses.
func implicit(t bypassTarget) bool {
	if t.ip.IsValid() {
		return t.ip.IsLoopback() || t.ip.IsLinkLocalUnicast() || t.ip.IsUnspecified() || t.ip == mappedZero
	}
	h := strings.TrimSuffix(t.host, ".")
	return h == "localhost" || strings.HasSuffix(h, ".localhost")
}

// patternRule is a host name pattern, with * matching any run of
// characters, and a port, or -1 for any.
type patternRule struct {
	scheme  string
	pattern string
	port    int
}

func (r patternRule) match(t bypassTarget) (applies, bypass bool) {
	if !schemeMatches(r.scheme, t) || (r.port >= 0 && r.port != int(t.port)) {
		return false, false
	}
	m := globMatch(r.pattern, t.host)
	return m, m
}

// globMatch reports whether s matches pattern, where * matches any run
// of characters, none included.
func globMatch(pattern, s string) bool {
	// The classic two-pointer match, going back to the last * on a miss
	p, i, star, mark := 0, 0, -1, 0
	for i < len(s) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, i
			p++
		case p < len(pattern) && pattern[p] == s[i]:
			p++
			i++
		case star >= 0:
			p = star + 1
			mark++
			i = mark
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}

// ipRule is one IP address, which an IPv4 address matches in its
// IPv4-mapped IPv6 form too, and the other way round, and a port, or -1
// for any.
type ipRule struct {
	scheme string
	ip     netip.Addr
	port   int
}

func (r ipRule) match(t bypassTarget) (applies, bypass bool) {
	m := t.ip.IsValid() && t.ip.Unmap() == r.ip.Unmap() && schemeMatches(r.scheme, t) &&
		(r.port < 0 || r.port == int(t.port))
	return m, m
}

// prefixRule is an address range, which an IPv4 address matches in its
// IPv4-mapped IPv6 form too, and the other way round, as in Chromium.
type prefixRule struct {
	p netip.Prefix
}

func (r prefixRule) match(t bypassTarget) (applies, bypass bool) {
	if !t.ip.IsValid() {
		return false, false
	}
	ip := t.ip
	switch {
	case r.p.Addr().Is4() && ip.Is4In6():
		ip = ip.Unmap()
	case r.p.Addr().Is6() && ip.Is4():
		ip = netip.AddrFrom16(ip.As16())
	}
	m := r.p.Contains(ip)
	return m, m
}

// localRule is <local>: a host with no dot in it that is no IP address.
type localRule struct{}

func (localRule) match(t bypassTarget) (applies, bypass bool) {
	m := !t.ip.IsValid() && !strings.Contains(t.host, ".")
	return m, m
}

// subtractImplicitRule is <-loopback>: what the implicit rules would send
// direct goes through the proxy.
type subtractImplicitRule struct{}

func (subtractImplicitRule) match(t bypassTarget) (applies, bypass bool) {
	return implicit(t), false
}
