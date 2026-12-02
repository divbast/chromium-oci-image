// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package browser

import (
	"crypto/rand"
	"encoding/binary"
	"strconv"
)

// cookieLen is the length of an MIT-MAGIC-COOKIE-1 cookie.
const cookieLen = 16

// familyLocal is libXau's FamilyLocal: a client on this host, by name.
const familyLocal = 256

// newCookie is a fresh X authority cookie.
func newCookie() ([]byte, error) {
	c := make([]byte, cookieLen)
	if _, err := rand.Read(c); err != nil {
		return nil, err
	}
	return c, nil
}

// xauthority is an X authority file holding one entry, as libXau writes
// it: for local clients of host, on display, the MIT-MAGIC-COOKIE-1
// cookie. After the family, each field is a big-endian 16-bit length and
// its bytes.
func xauthority(host string, display int, cookie []byte) []byte {
	b := binary.BigEndian.AppendUint16(nil, familyLocal)
	for _, f := range [][]byte{[]byte(host), []byte(strconv.Itoa(display)), []byte("MIT-MAGIC-COOKIE-1"), cookie} {
		b = binary.BigEndian.AppendUint16(b, uint16(len(f))) //nolint:gosec // G115: a host name, a number, the method and a 16-byte cookie
		b = append(b, f...)
	}
	return b
}
