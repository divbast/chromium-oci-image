// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package status is the launcher's health: what its status endpoint on
// loopback reports, and the check divbast-chromium health makes of it.
// The endpoint reports the Chromium version the launcher read at boot and
// how its last Chromium start went, and nothing a client sent.
package status

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// Report is what the status endpoint answers, as JSON.
type Report struct {
	// Chromium is the version the launcher read at boot.
	Chromium string `json:"chromium"`
	// LastStart is how the last Chromium start went: ok or failed. The
	// boot check is the first start.
	LastStart string `json:"last_start"`
}

// What Report.LastStart holds.
const (
	startOK     = "ok"
	startFailed = "failed"
)

// Status is the launcher's status.
type Status struct {
	version string
	failed  atomic.Bool
}

// New is the status of a launcher that read version at boot, and whose
// boot check started Chromium.
func New(version string) *Status {
	return &Status{version: version}
}

// Started records how a Chromium start went: nil for one that did.
func (s *Status) Started(err error) {
	s.failed.Store(err != nil)
}

// Report is the status now.
func (s *Status) Report() Report {
	r := Report{Chromium: s.version, LastStart: startOK}
	if s.failed.Load() {
		r.LastStart = startFailed
	}
	return r
}

// Handler serves the status endpoint: GET or HEAD on /healthz answers the
// Report, 200 while the last start went well and 503 once one failed.
// Anything else is an empty 404.
func (s *Status) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		rep := s.Report()
		body, err := json.Marshal(rep)
		if err != nil {
			// Unreachable: two strings always marshal
			panic(err)
		}
		w.Header().Set("Content-Type", "application/json")
		code := http.StatusOK
		if rep.LastStart != startOK {
			code = http.StatusServiceUnavailable
		}
		w.WriteHeader(code)
		if r.Method == http.MethodGet {
			_, _ = w.Write(append(body, '\n'))
		}
	})
}

// Probe is what Check checks.
type Probe struct {
	// StatusURL is the status endpoint's /healthz.
	StatusURL string
	// Version reads the version of the Chromium the image holds.
	Version func(context.Context) (string, error)
	// Proc is where /proc is, whose net/tcp6 and net/tcp Check reads.
	Proc string
	// Port is the launcher's port, which must be listened on, on every
	// address.
	Port int
}

// askWithin bounds the request to the status endpoint.
const askWithin = 3 * time.Second

// unhealthy starts each line Check returns.
const unhealthy = "divbast-chromium: unhealthy: "

// Check returns nil when the launcher is healthy: its status endpoint
// answers, its last Chromium start went well, the version it read at boot
// is the image's Chromium's, and its port is listened on, on every
// address. It never starts a browser. Otherwise its error is one line
// saying what is wrong, the first thing found.
func Check(ctx context.Context, p Probe) error {
	rep, err := ask(ctx, p.StatusURL)
	if err != nil {
		return errors.New(unhealthy + "the launcher's status endpoint did not answer: " + err.Error())
	}
	if rep.LastStart != startOK {
		return errors.New(unhealthy + "the last Chromium start failed: the container's log says why")
	}
	v, err := p.Version(ctx)
	if err != nil {
		return errors.New(unhealthy + "Chromium's version could not be read: " + oneLine(err.Error()))
	}
	if v != rep.Chromium {
		return fmt.Errorf(unhealthy+"the launcher runs Chromium %s, but the image holds Chromium %s: restart the container", rep.Chromium, v)
	}
	if err := listening(p.Proc, p.Port); err != nil {
		return errors.New(unhealthy + err.Error())
	}
	return nil
}

// ask fetches the Report at statusURL.
func ask(ctx context.Context, statusURL string) (Report, error) {
	ctx, cancel := context.WithTimeout(ctx, askWithin)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, statusURL, http.NoBody)
	if err != nil {
		return Report{}, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return Report{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return Report{}, err
	}
	var rep Report
	if err := json.Unmarshal(body, &rep); err != nil || rep.Chromium == "" ||
		(resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusServiceUnavailable) {
		return Report{}, fmt.Errorf("it answered %d, with no status", resp.StatusCode)
	}
	return rep, nil
}

// oneLine keeps a message to one line.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// listen is the state /proc/net/tcp and tcp6 give a listening socket.
const listen = "0A"

// listening returns nil when a socket listens on port on every address of
// the network namespace that proc's net/tcp6 and net/tcp describe: ::,
// or 0.0.0.0 on a kernel with no IPv6. Otherwise its error says where
// port is listened on, if anywhere.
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
		for _, line := range strings.Split(string(data), "\n")[1:] {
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
	return fmt.Errorf("port %d is listened on only at %s, not on every address", port, strings.Join(names, ", "))
}

// address reads an address as /proc/net/tcp and tcp6 write it: in hex, in
// 32-bit words each in the host's order, which is little-endian on every
// architecture the image is built for. An IPv4-mapped address is read as
// the IPv4 address it holds.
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
