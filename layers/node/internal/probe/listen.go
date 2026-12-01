// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package probe

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"slices"
	"strings"
)

// listen is the state /proc/net/tcp and tcp6 give a listening socket.
const listen = "0A"

// errNotEveryAddress is in listening's error when a socket listens on
// the port, but on one address alone.
var errNotEveryAddress = errors.New("is not listened on every address")

// howTo is what an operator changes when the app listens on one address.
const howTo = "It must listen on every address, :: or 0.0.0.0: change what the app is told to listen on, and restart the container"

// listening returns nil when a socket listens on port on every address of
// the network namespace that proc's net/tcp6 and net/tcp describe: ::, or
// 0.0.0.0. Node listens on every address unless the app gives it one, so
// a host setting of 127.0.0.1 copied from an upstream's docs leaves the
// app answering inside the container alone. The error
// then says where port is listened on, and what to change, and wraps
// errNotEveryAddress. With nothing listening on port, the error says so.
func listening(proc string, port int) error {
	root, err := os.OpenRoot(proc)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }() // read-only, so nothing to lose
	want := fmt.Sprintf("%04X", port)
	var elsewhere []netip.Addr
	for _, name := range []string{"net/tcp6", "net/tcp"} {
		data, err := root.ReadFile(name)
		if errors.Is(err, fs.ErrNotExist) && name == "net/tcp6" {
			continue // a kernel with no IPv6
		}
		if err != nil {
			return err
		}
		lines := strings.Split(string(data), "\n")
		for _, line := range lines[1:] {
			f := strings.Fields(line)
			if len(f) < 4 || f[3] != listen {
				continue
			}
			addr, p, ok := strings.Cut(f[1], ":")
			if !ok || !strings.EqualFold(p, want) {
				continue
			}
			if strings.Trim(addr, "0") == "" {
				return nil
			}
			a, err := address(addr)
			if err != nil {
				return err
			}
			elsewhere = append(elsewhere, a)
		}
	}
	if len(elsewhere) == 0 {
		return fmt.Errorf("nothing listens on port %d", port)
	}
	slices.SortFunc(elsewhere, netip.Addr.Compare)
	elsewhere = slices.Compact(elsewhere)
	names := make([]string, 0, len(elsewhere))
	for _, a := range elsewhere {
		names = append(names, a.String())
	}
	list := strings.Join(names, ", ")
	anyLoopback := slices.ContainsFunc(elsewhere, netip.Addr.IsLoopback)
	allLoopback := !slices.ContainsFunc(elsewhere, func(a netip.Addr) bool { return !a.IsLoopback() })
	var found string
	switch {
	case allLoopback:
		found = "only on loopback (" + list + "), so nothing outside the container reaches it"
	case anyLoopback:
		found = "only at " + list + ", so it does not answer on the container's other addresses"
	default:
		// Health connects to 127.0.0.1, which nothing here listens on
		found = "only at " + list + ", so it does not answer on the container's other addresses, " +
			"and the image's health check, which connects on loopback, cannot reach it"
	}
	return fmt.Errorf("%d %w: the app listens on it %s. %s", port, errNotEveryAddress, found, howTo)
}

// address reads an address as /proc/net/tcp and tcp6 write it: in hex, in
// 32-bit words each in the host's order, which is little-endian on every
// architecture the image is built for.
// An IPv4-mapped address is read as the IPv4 address it holds.
func address(h string) (netip.Addr, error) {
	b, err := hex.DecodeString(h)
	if err != nil || (len(b) != 4 && len(b) != 16) {
		return netip.Addr{}, fmt.Errorf("the kernel's socket table holds the address %q, which is not one", h)
	}
	for i := 0; i < len(b); i += 4 {
		slices.Reverse(b[i : i+4])
	}
	a, _ := netip.AddrFromSlice(b) // 4 or 16 bytes, as checked
	return a.Unmap(), nil
}
