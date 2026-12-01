// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package probe

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The heads of /proc/net/tcp and tcp6, and one socket line of each, as the
// kernel writes them: the local address and port in hex, then the remote,
// then the state, 0A for a listener and 01 for a connection.
const (
	tcpHead  = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	tcp6Head = "  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	anyV6    = "00000000000000000000000000000000"
	loV6     = "00000000000000000000000001000000"
)

// tcpListener is a socket listening on 8080, 1F90, as net/tcp lists it.
func tcpListener(addr string) string {
	return "   0: " + addr + ":1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000 65532        0 4242 1 0000000000000000 100 0 0 10 0\n"
}

func tcp6Line(addr, port, state string) string {
	return "   0: " + addr + ":" + port + " " + anyV6 + ":0000 " + state + " 00000000:00000000 00:00000000 00000000 65532        0 4242 1 0000000000000000 100 0 0 10 0\n"
}

// proc writes a /proc holding net/tcp and, unless tcp6 is nil, net/tcp6,
// each with the kernel's head line, and returns its path.
func proc(t *testing.T, tcp string, tcp6 *string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "net"), 0o750); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"tcp": tcpHead + tcp}
	if tcp6 != nil {
		files["tcp6"] = tcp6Head + *tcp6
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, "net", name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestHealthNeedsEveryAddress is where the app may listen: on every
// address, so the container's port reaches it, or not, as with a host
// setting of 127.0.0.1 copied from an upstream's docs, when health must
// fail and say where it listens.
func TestHealthNeedsEveryAddress(t *testing.T) {
	t.Parallel()
	const port = 8080 // 1F90
	for _, tt := range []struct {
		name      string
		tcp       string
		tcp6      *string
		wantError string
		// notSaid must not be in the error: a claim that is false there
		notSaid string
	}{
		{name: "every-address-v6", tcp6: new(tcp6Line(anyV6, "1F90", "0A"))},
		// Node's default, with no host given, on a kernel with IPv6: ::,
		// beside 0.0.0.0 here
		{name: "every-address-v4-and-v6", tcp: tcpListener("00000000"), tcp6: new(tcp6Line(anyV6, "1F90", "0A"))},
		// A kernel with no IPv6, where Node listens on 0.0.0.0
		{name: "every-address-v4", tcp: tcpListener("00000000")},
		{name: "every-address-v4-and-v6-file", tcp: tcpListener("00000000"), tcp6: new("")},
		{name: "loopback-v4", tcp: tcpListener("0100007F"), tcp6: new(""), wantError: "8080 is not listened on every address"},
		{name: "loopback-v4-named", tcp: tcpListener("0100007F"), tcp6: new(""), wantError: "the app listens on it only on loopback (127.0.0.1), so nothing outside the container reaches it."},
		{name: "loopback-v6", tcp6: new(tcp6Line(loV6, "1F90", "0A")), wantError: "the app listens on it only on loopback (::1), so nothing outside the container reaches it."},
		{name: "loopback-how-to", tcp: tcpListener("0100007F"), wantError: "It must listen on every address, :: or 0.0.0.0: change what the app is told to listen on, and restart the container"},
		// The container's own address, 172.17.0.2
		// A published port reaches the container's own address, so saying
		// nothing outside reaches it would be false; health, which
		// connects on 127.0.0.1, does not
		{
			name: "other-address", tcp: tcpListener("020011AC"), notSaid: "nothing outside",
			wantError: "the app listens on it only at 172.17.0.2, so it does not answer on the container's other addresses, " +
				"and the image's health check, which connects on loopback, cannot reach it.",
		},
		// Loopback beside another address: health reaches it, so the error
		// must not say it cannot
		{
			name: "loopback-and-other", tcp: tcpListener("0100007F") + tcpListener("020011AC"), notSaid: "health check",
			wantError: "the app listens on it only at 127.0.0.1, 172.17.0.2, so it does not answer on the container's other addresses. It must",
		},
		{name: "other-address-how-to", tcp: tcpListener("020011AC"), wantError: "It must listen on every address, :: or 0.0.0.0: change"},
		{name: "other-port", tcp6: new(tcp6Line(anyV6, "1F95", "0A")), wantError: "nothing listens on port 8080"},
		// A connection to 8080 is no listener
		{name: "connection-only", tcp6: new(tcp6Line(anyV6, "1F90", "01")), wantError: "nothing listens on port 8080"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := listening(proc(t, tt.tcp, tt.tcp6), port)
			switch {
			case tt.wantError == "" && err != nil:
				t.Errorf("listening() = %v, want nil", err)
			case tt.wantError != "" && (err == nil || !strings.Contains(err.Error(), tt.wantError)):
				t.Errorf("listening() = %v, want an error naming %q", err, tt.wantError)
			case tt.notSaid != "" && strings.Contains(err.Error(), tt.notSaid):
				t.Errorf("listening() = %v, which must not say %q", err, tt.notSaid)
			}
		})
	}
	if err := listening(t.TempDir(), port); err == nil {
		t.Error("listening() with no /proc/net/tcp = nil, want an error")
	}

	// Through Probe: the app answers both halves on loopback while it
	// listens there alone, which is one "listen:" line, and passes once it
	// listens on every address
	o := Options{Origin: app(t, &healthy), Within: time.Second, Port: port}
	o.Proc = proc(t, tcpListener("0100007F"), new(""))
	var stderr bytes.Buffer
	if code := Probe(t.Context(), o, &stderr); code != 1 || !strings.HasPrefix(stderr.String(), "listen: 8080 is not listened on every address") || strings.Count(stderr.String(), "\n") != 1 {
		t.Errorf("Probe() listening on loopback alone = %d, %q; want 1 and one listen: line", code, stderr.String())
	}
	o.Proc = proc(t, "", new(tcp6Line(anyV6, "1F90", "0A")))
	stderr.Reset()
	if code := Probe(t.Context(), o, &stderr); code != 0 || stderr.Len() != 0 {
		t.Errorf("Probe() listening on every address = %d, %q; want 0 and nothing", code, stderr.String())
	}
}

// TestHealthRefusedSaysWhere: requests to 127.0.0.1 that are refused
// because the app listens on another address alone, as a host setting can
// make it, are reported as one listen line, which says what to change;
// ones refused because nothing listens stay a line for each half.
func TestHealthRefusedSaysWhere(t *testing.T) {
	t.Parallel()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := "http://" + l.Addr().String()
	_ = l.Close()

	for _, tt := range []struct {
		name, tcp, tcp6 string
		want            string
	}{
		{"loopback-v6-only", "", tcp6Line(loV6, "1F90", "0A"), "listen: 8080 is not listened on every address: the app listens on it only on loopback (::1)"},
		{"container-address-only", tcpListener("020011AC"), "", "listen: 8080 is not listened on every address: the app listens on it only at 172.17.0.2"},
		{"nothing", "", "", "healthz: "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var stderr bytes.Buffer
			o := Options{Origin: refused, Within: time.Second, Port: 8080, Proc: proc(t, tt.tcp, new(tt.tcp6))}
			code := Probe(t.Context(), o, &stderr)
			lines := 1
			if tt.want == "healthz: " {
				lines = 2 // healthz: and page:, each refused
			}
			if code != 1 || !strings.HasPrefix(stderr.String(), tt.want) || strings.Count(stderr.String(), "\n") != lines {
				t.Errorf("Probe() with the requests refused = %d, %q; want 1 and %d lines, the first starting %q", code, stderr.String(), lines, tt.want)
			}
		})
	}
}
