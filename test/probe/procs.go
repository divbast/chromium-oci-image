// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/divbast/ci/harness/probekit"
)

// The image's programs, as they show in a process's argv.
const (
	chromiumBin = "/usr/lib/chromium/chromium"
	xvfbBin     = "/usr/bin/Xvfb"
)

// proc is one process in the container, as /proc shows it.
type proc struct {
	pid   int
	argv  []string
	state string // the State line's letter: R, S, Z and so on
}

// procs lists every process in the container but this one.
func procs() []proc {
	entries, _ := os.ReadDir("/proc")
	var ps []proc
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		cmdline, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err != nil {
			continue
		}
		// Chromium's processes rewrite their title as one string, its words
		// apart by spaces: no path or flag here holds a space
		p := proc{pid: pid, argv: strings.Fields(strings.ReplaceAll(string(cmdline), "\x00", " "))}
		if st, ok := statusField(pid, "State"); ok && st != "" {
			p.state = st[:1]
		}
		ps = append(ps, p)
	}
	return ps
}

// statusField is one field of /proc/<pid>/status.
func statusField(pid int, name string) (string, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return "", false
	}
	for line := range strings.Lines(string(data)) {
		if v, ok := strings.CutPrefix(line, name+":"); ok {
			return strings.TrimSpace(v), true
		}
	}
	return "", false
}

// isChromium reports whether p is one of Chromium's processes, and kind
// is its --type=, empty for the browser process.
func (p proc) isChromium() (kind string, ok bool) {
	if len(p.argv) == 0 || p.argv[0] != chromiumBin {
		return "", false
	}
	for _, a := range p.argv[1:] {
		if t, ok := strings.CutPrefix(a, "--type="); ok {
			return t, true
		}
	}
	return "", true
}

// pids is the set of ps's pids.
func pids(ps []proc) map[int]bool {
	m := make(map[int]bool, len(ps))
	for _, p := range ps {
		m[p.pid] = true
	}
	return m
}

// descends reports whether pid is ancestor's child, or a child's, and so
// on, by each process's PPid as the container sees it.
func descends(pid, ancestor int) bool {
	for range 64 {
		v, ok := statusField(pid, "PPid")
		if !ok {
			return false
		}
		ppid, err := strconv.Atoi(v)
		if err != nil || ppid <= 1 {
			return false
		}
		if ppid == ancestor {
			return true
		}
		pid = ppid
	}
	return false
}

// renderers lists Chromium's renderer processes.
func renderers() []proc {
	return slices.DeleteFunc(procs(), func(p proc) bool {
		kind, ok := p.isChromium()
		return !ok || kind != "renderer"
	})
}

// browsers lists Chromium's browser processes: those the launcher, PID 1,
// started itself. A Chromium with no --type= is not always one. The
// image's HEALTHCHECK, which Docker runs every 5 s while the container
// starts, runs chromium --version, a child of the health command; and a
// child a browser forks shows the browser's own argv until it execs.
func browsers() []proc {
	return slices.DeleteFunc(procs(), func(p proc) bool {
		kind, ok := p.isChromium()
		if !ok || kind != "" {
			return true
		}
		ppid, ok := statusField(p.pid, "PPid")
		return !ok || ppid != "1"
	})
}

// xvfbs lists the Xvfb processes.
func xvfbs() []proc {
	return slices.DeleteFunc(procs(), func(p proc) bool { return len(p.argv) == 0 || p.argv[0] != xvfbBin })
}

// checkSandbox records that no fewer than least renderers run and, for
// each, both of Chromium's sandbox layers. A renderer that ends while it
// is read, as Chromium ends spare ones, is left out, and does not count.
// The namespace sandbox: the renderer is in a PID namespace of its own,
// under the container's, so /proc/<pid>/status's NSpid names it twice or
// more; and in a user namespace of its own, so its uid_map, read from the
// container's, is not PID 1's. The seccomp-bpf sandbox: the container's
// profile already filters every process, PID 1 included, so a renderer
// is in seccomp mode 2 with more filters than PID 1 has.
func checkSandbox(out *probekit.Output, least int) {
	baseFilters, _ := statusField(1, "Seccomp_filters")
	base, err := strconv.Atoi(baseFilters)
	out.Record(err == nil && base >= 1, "PID 1 runs under the container's seccomp profile", "Seccomp_filters at least 1", baseFilters)
	pid1Map, err := os.ReadFile("/proc/1/uid_map")
	out.Record(err == nil, "PID 1's uid_map reads", "its uid_map", fmt.Sprint(err))
	read := 0
	for _, r := range renderers() {
		st, ok := readSandbox(r.pid)
		if !ok {
			continue
		}
		read++
		who := fmt.Sprintf("renderer %d", r.pid)
		out.Equal(who+" is in seccomp filter mode", "2", st.mode)
		n, err := strconv.Atoi(st.filters)
		out.Record(err == nil && n > base, who+" has seccomp-bpf filters of its own beside the container's",
			fmt.Sprintf("more than PID 1's %d", base), st.filters)
		out.Record(len(strings.Fields(st.nspid)) >= 2, who+" is in a PID namespace of its own", "two or more pids in NSpid", st.nspid)
		out.Record(len(st.uidMap) > 0 && !bytes.Equal(st.uidMap, pid1Map), who+" is in a user namespace of its own",
			"a uid_map other than PID 1's "+strings.Join(strings.Fields(string(pid1Map)), " "),
			strings.Join(strings.Fields(string(st.uidMap)), " "))
	}
	out.Record(read >= least, "renderers run, each read whole", "at least "+strconv.Itoa(least), strconv.Itoa(read))
}

// sandboxState is what checkSandbox reads of one process.
type sandboxState struct {
	mode, filters, nspid string
	uidMap               []byte
}

// readSandbox reads pid's sandbox state, and reports false when pid ended
// before all of it was read.
func readSandbox(pid int) (sandboxState, bool) {
	var st sandboxState
	var ok [3]bool
	st.mode, ok[0] = statusField(pid, "Seccomp")
	st.filters, ok[1] = statusField(pid, "Seccomp_filters")
	st.nspid, ok[2] = statusField(pid, "NSpid")
	m, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/uid_map")
	st.uidMap = m
	// Read again last: a pid whose status still reads was alive
	// throughout what came before
	_, alive := statusField(pid, "Pid")
	return st, ok[0] && ok[1] && ok[2] && err == nil && alive
}

// checkHeadless records that the one browser runs headless, with no
// Xvfb.
func checkHeadless(out *probekit.Output) {
	bs := browsers()
	out.Equal("one browser process runs", "1", strconv.Itoa(len(bs)))
	for _, b := range bs {
		out.Record(slices.Contains(b.argv, "--headless"), "the browser runs headless", "--headless in its argv", strings.Join(b.argv, " "))
	}
	out.Equal("no Xvfb runs", "0", strconv.Itoa(len(xvfbs())))
}

// checkHeadful records that the one browser runs headful, on the one
// Xvfb, which listens on no TCP port, and which refuses a client without
// its cookie and takes one with it.
func checkHeadful(ctx context.Context, out *probekit.Output) {
	bs := browsers()
	out.Equal("one browser process runs", "1", strconv.Itoa(len(bs)))
	for _, b := range bs {
		out.Record(!slices.Contains(b.argv, "--headless"), "the browser runs headful", "no --headless in its argv", strings.Join(b.argv, " "))
	}
	xs := xvfbs()
	out.Equal("one Xvfb runs", "1", strconv.Itoa(len(xs)))
	if len(xs) != 1 {
		return
	}
	x := xs[0]
	listening, err := tcpListeners()
	out.Record(err == nil, "the kernel's TCP socket tables read", "both", fmt.Sprint(err))
	var xPorts []int
	for _, l := range listening {
		if l.port >= 6000 && l.port < 6100 {
			xPorts = append(xPorts, l.port)
		}
	}
	out.Record(len(xPorts) == 0, "nothing listens on an X port, 6000 to 6099", "none", fmt.Sprint(xPorts))
	inodes, err := socketInodes(x.pid)
	out.Record(err == nil && len(inodes) > 0, "Xvfb's sockets read", "at least its X socket", fmt.Sprintf("%d, %v", len(inodes), err))
	var its []int
	for _, l := range listening {
		if inodes[l.inode] {
			its = append(its, l.port)
		}
	}
	out.Record(len(its) == 0, "Xvfb listens on no TCP port", "none", fmt.Sprint(its))

	display, auth := xArgs(x.argv)
	socket := "/tmp/.X11-unix/X" + display
	abstract, err := abstractSockets("@" + socket)
	out.Record(err == nil && abstract == 0, "Xvfb listens on no abstract socket, only on its file in /tmp", "none",
		fmt.Sprintf("%d, %v", abstract, err))
	got, err := xConnect(ctx, socket, "", nil)
	out.Record(err == nil && got == xFailed, "Xvfb refuses a client without its cookie", "setup failed (0)", fmt.Sprintf("%d, %v", got, err))
	cookie, err := readCookie(auth, display)
	out.Record(err == nil, "the connection's cookie reads from "+auth, "a MIT-MAGIC-COOKIE-1", fmt.Sprint(err))
	if err == nil {
		got, err = xConnect(ctx, socket, cookieName, cookie)
		out.Record(err == nil && got == xSuccess, "Xvfb takes a client with its cookie", "setup succeeded (1)", fmt.Sprintf("%d, %v", got, err))
	}
}

// abstractSockets counts the Unix sockets in /proc/net/unix bound to the
// abstract name, which is written with an @ before it.
func abstractSockets(name string) (int, error) {
	b, err := os.ReadFile("/proc/net/unix")
	if err != nil {
		return 0, err
	}
	n := 0
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) >= 8 && f[7] == name {
			n++
		}
	}
	return n, nil
}

// xArgs reads Xvfb's display number and -auth file from its argv.
func xArgs(argv []string) (display, auth string) {
	for i, a := range argv {
		if strings.HasPrefix(a, ":") {
			display = a[1:]
		}
		if a == "-auth" && i+1 < len(argv) {
			auth = argv[i+1]
		}
	}
	return display, auth
}

// listener is one TCP socket in the LISTEN state.
type listener struct {
	port  int
	inode string
}

// tcpListeners reads the kernel's TCP socket tables for listeners.
func tcpListeners() ([]listener, error) {
	var ls []listener
	for _, name := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(name) //nolint:gosec // G304: one of the two socket tables, named just above
		if errors.Is(err, os.ErrNotExist) && strings.HasSuffix(name, "6") {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(string(data), "\n")[1:] {
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "0A" {
				continue
			}
			_, p, _ := strings.Cut(f[1], ":")
			port, err := strconv.ParseUint(p, 16, 16)
			if err != nil {
				return nil, err
			}
			ls = append(ls, listener{port: int(port), inode: f[9]})
		}
	}
	return ls, nil
}

// socketInodes is the inodes of the sockets pid holds open.
func socketInodes(pid int) (map[string]bool, error) {
	dir := "/proc/" + strconv.Itoa(pid) + "/fd"
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	inodes := make(map[string]bool)
	for _, e := range entries {
		target, err := os.Readlink(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		if s, ok := strings.CutPrefix(target, "socket:["); ok {
			inodes[strings.TrimSuffix(s, "]")] = true
		}
	}
	return inodes, nil
}

// The X connection setup's first reply byte.
const (
	xFailed  = 0
	xSuccess = 1
)

// cookieName is the X authorization protocol the launcher's cookie is
// for.
const cookieName = "MIT-MAGIC-COOKIE-1"

// xConnect opens an X connection on socket, with the authorization name
// and data given, and returns the first byte of the server's answer.
func xConnect(ctx context.Context, socket, name string, data []byte) (byte, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return 0, err
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	pad := func(b []byte) []byte { return append(b, make([]byte, (4-len(b)%4)%4)...) }
	if len(name) > 0xffff || len(data) > 0xffff {
		return 0, errors.New("an X authorization name or data is at most 65535 bytes")
	}
	req := []byte{'l', 0, 11, 0, 0, 0}
	req = binary.LittleEndian.AppendUint16(req, uint16(len(name))) //nolint:gosec // G115: at most 0xffff, checked above
	req = binary.LittleEndian.AppendUint16(req, uint16(len(data))) //nolint:gosec // G115: at most 0xffff, checked above
	req = append(req, 0, 0)
	req = append(req, pad([]byte(name))...)
	req = append(req, pad(slices.Clone(data))...)
	if _, err := c.Write(req); err != nil {
		return 0, err
	}
	var b [1]byte
	if _, err := io.ReadFull(c, b[:]); err != nil {
		return 0, err
	}
	return b[0], nil
}

// readCookie reads the MIT-MAGIC-COOKIE-1 for display from the
// Xauthority file at path.
func readCookie(path, display string) ([]byte, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the Xauthority Xvfb's own argv names
	if err != nil {
		return nil, err
	}
	r := bytes.NewReader(data)
	field := func() ([]byte, error) {
		var n uint16
		if ferr := binary.Read(r, binary.BigEndian, &n); ferr != nil {
			return nil, ferr
		}
		b := make([]byte, n)
		_, ferr := io.ReadFull(r, b)
		return b, ferr
	}
	for r.Len() > 0 {
		var family uint16
		err = binary.Read(r, binary.BigEndian, &family)
		if err != nil {
			return nil, err
		}
		var f [4][]byte
		for i := range f {
			if f[i], err = field(); err != nil {
				return nil, err
			}
		}
		if string(f[1]) == display && string(f[2]) == cookieName {
			return f[3], nil
		}
	}
	return nil, fmt.Errorf("no %s for display %s", cookieName, display)
}

// leftovers is the leftovers subcommand, leftovers <seconds>: within that
// many seconds, every Chromium and Xvfb has ended and been collected, no
// process but PID 1 and this one runs, no process is a zombie, and /tmp holds no profile, X lock file or X
// socket. It records each, as found once all are so, or once the time
// is up.
func leftovers(ctx context.Context, out *probekit.Output, args []string) error {
	secs, err := strconv.Atoi(args[0])
	if err != nil || secs < 1 {
		return fmt.Errorf("want a whole number of seconds above 0, not %q", args[0])
	}
	checkLeftovers(ctx, out, time.Duration(secs)*time.Second)
	return nil
}

// checkLeftovers records what is left, once nothing is, or once within
// has passed.
func checkLeftovers(ctx context.Context, out *probekit.Output, within time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		f := findLeftovers()
		if f.clean() || ctx.Err() != nil {
			f.record(out)
			return
		}
		select {
		case <-t.C:
		case <-ctx.Done():
		}
	}
}

// found is what a session can leave behind.
type found struct {
	chromium, xvfb, other, zombies, tmp []string
}

func findLeftovers() found {
	var f found
	for _, p := range procs() {
		desc := fmt.Sprintf("%d %s", p.pid, strings.Join(p.argv, " "))
		if p.state == "Z" {
			f.zombies = append(f.zombies, desc)
		}
		_, chromium := p.isChromium()
		switch {
		case p.pid == 1:
		case chromium:
			f.chromium = append(f.chromium, desc)
		case len(p.argv) > 0 && p.argv[0] == xvfbBin:
			f.xvfb = append(f.xvfb, desc)
		default:
			f.other = append(f.other, desc)
		}
	}
	entries, _ := os.ReadDir("/tmp")
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, "chromium-") || (strings.HasPrefix(n, ".X") && strings.HasSuffix(n, "-lock")) {
			f.tmp = append(f.tmp, "/tmp/"+n)
		}
	}
	sockets, _ := os.ReadDir("/tmp/.X11-unix")
	for _, e := range sockets {
		f.tmp = append(f.tmp, "/tmp/.X11-unix/"+e.Name())
	}
	return f
}

func (f *found) clean() bool {
	return len(f.chromium)+len(f.xvfb)+len(f.other)+len(f.zombies)+len(f.tmp) == 0
}

func (f *found) record(out *probekit.Output) {
	out.Record(len(f.chromium) == 0, "no Chromium process is left", "none", strings.Join(f.chromium, "; "))
	out.Record(len(f.xvfb) == 0, "no Xvfb is left", "none", strings.Join(f.xvfb, "; "))
	out.Record(len(f.other) == 0, "no other process is left beside PID 1", "none", strings.Join(f.other, "; "))
	out.Record(len(f.zombies) == 0, "no process is left a zombie", "none", strings.Join(f.zombies, "; "))
	out.Record(len(f.tmp) == 0, "no profile, X lock file or X socket is left in /tmp", "none", strings.Join(f.tmp, " "))
}
