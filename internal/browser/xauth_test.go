// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package browser

import (
	"bytes"
	"testing"
)

// TestXauthorityFormat: one entry, as libXau writes and reads it: each
// field a big-endian 16-bit length and its bytes, after the family.
func TestXauthorityFormat(t *testing.T) {
	t.Parallel()
	cookie := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	want := []byte{
		0x01, 0x00, // FamilyLocal, 256
		0x00, 0x03, 'b', 'o', 'x', // the address: the host's name
		0x00, 0x02, '9', '9', // the display's number, in decimal
		0x00, 0x12, // the method's name
		'M', 'I', 'T', '-', 'M', 'A', 'G', 'I', 'C', '-', 'C', 'O', 'O', 'K', 'I', 'E', '-', '1',
		0x00, 0x10, // the cookie
		0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15,
	}
	if got := xauthority("box", 99, cookie); !bytes.Equal(got, want) {
		t.Errorf("got  %x\nwant %x", got, want)
	}
}

// TestCookieFresh: each cookie is 16 bytes, and no two are the same.
func TestCookieFresh(t *testing.T) {
	t.Parallel()
	a, err := newCookie()
	if err != nil {
		t.Fatal(err)
	}
	b, err := newCookie()
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 16 || len(b) != 16 || bytes.Equal(a, b) {
		t.Errorf("cookies %x and %x", a, b)
	}
}
