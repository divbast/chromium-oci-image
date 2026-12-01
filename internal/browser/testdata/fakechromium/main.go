// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Command fakechromium stands in for Chromium in the browser package's
// tests. It reads what to do from the file mode beside it, records its
// PID, argv and environment in record.json beside it, and, as Chromium does,
// writes DevToolsActivePort into its --user-data-dir:
//
//   - port: writes the port file, then runs until it is killed
//   - noport: never writes it
//   - exit: exits 1 at once
//   - ignoreterm: as port, but SIGTERM does not stop it
//   - crash: as port, and starts a child that runs until it is killed,
//     writing the child's PID to child beside it; once the file crash
//     appears beside it, it exits 1, leaving the child behind
//   - sandbox: logs to stderr, as Chromium does at --v=1, a few lines and
//     then that a renderer's seccomp-bpf sandbox is on, prints the page
//     to stdout, and exits 0
//   - longline: as sandbox, after a first line of 256 KiB
//   - nosandbox: logs the line Chromium stops on when it finds no
//     sandbox, and exits 1
//   - quiet: logs nothing, prints the page and exits 0
//   - manylines: logs line 1 to line 50, and exits 1
//
// With --version it records nothing, and prints the file version beside
// it, exiting 0, or exits 3 when there is none.
//
// Run as Xvfb, by a link of that name, it records itself in
// record-xvfb.json instead, and acts as the file xvfbmode beside it says,
// ready when there is none:
//
//   - ready: writes its display's number to the -displayfd, as Xvfb does
//     once clients can connect, then runs until it is killed
//   - noready: never writes it
//   - exit: exits 1 at once
//   - ignoreterm: as ready, but SIGTERM does not stop it
package main

import (
	"encoding/json"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--fake-child" {
		time.Sleep(time.Hour)
		os.Exit(0)
	}
	if filepath.Base(os.Args[0]) == "Xvfb" {
		os.Exit(xvfb())
	}
	os.Exit(run())
}

func xvfb() int {
	self, err := os.Executable()
	if err != nil {
		return 2
	}
	dir := filepath.Dir(self)
	rec, err := json.Marshal(map[string]any{"pid": os.Getpid(), "argv": os.Args, "env": os.Environ()})
	if err != nil || atomicWrite(filepath.Join(dir, "record-xvfb.json"), rec) != nil {
		return 2
	}
	mode := []byte("ready")
	if b, err := os.ReadFile(filepath.Join(dir, "xvfbmode")); err == nil {
		mode = b
	}
	switch strings.TrimSpace(string(mode)) {
	case "exit":
		return 1
	case "ignoreterm":
		signal.Ignore(syscall.SIGTERM)
		fallthrough
	case "ready":
		if len(os.Args) < 2 || os.Args[len(os.Args)-2] != "-displayfd" || os.Args[len(os.Args)-1] != "1" {
			return 2
		}
		if _, err := os.Stdout.WriteString(strings.TrimPrefix(os.Args[1], ":") + "\n"); err != nil {
			return 2
		}
		_ = os.Stdout.Close()
	}
	time.Sleep(time.Hour)
	return 0
}

func run() int {
	self, err := os.Executable()
	if err != nil {
		return 2
	}
	dir := filepath.Dir(self)
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		v, err := os.ReadFile(filepath.Join(dir, "version"))
		if err != nil {
			return 3
		}
		_, _ = os.Stdout.Write(v)
		return 0
	}
	mode, err := os.ReadFile(filepath.Join(dir, "mode"))
	if err != nil {
		return 2
	}
	rec, err := json.Marshal(map[string]any{"pid": os.Getpid(), "argv": os.Args, "env": os.Environ()})
	if err != nil || atomicWrite(filepath.Join(dir, "record.json"), rec) != nil {
		return 2
	}
	switch strings.TrimSpace(string(mode)) {
	case "noport":
		time.Sleep(time.Hour)
		return 0
	case "exit":
		return 1
	case "sandbox":
		return logSandbox(false)
	case "longline":
		return logSandbox(true)
	case "nosandbox":
		_, _ = os.Stderr.WriteString("[1:1:1201/000000.000001:FATAL:content/browser/zygote_host/zygote_host_impl_linux.cc:128] " +
			"No usable sandbox! If you are running on Ubuntu 23.10+ or another Linux distro that has disabled unprivileged user namespaces with AppArmor, see https://chromium.googlesource.com/chromium/src/+/main/docs/security/apparmor-userns-restrictions.md.\n")
		return 1
	case "manylines":
		for i := 1; i <= 50; i++ {
			_, _ = os.Stderr.WriteString("line " + strconv.Itoa(i) + "\n")
		}
		return 1
	case "quiet":
		_, _ = os.Stdout.WriteString(page)
		return 0
	case "ignoreterm":
		signal.Ignore(syscall.SIGTERM)
	}
	if strings.TrimSpace(string(mode)) == "crash" {
		null, err := os.Open(os.DevNull)
		if err != nil {
			return 2
		}
		c, err := os.StartProcess(self, []string{self, "--fake-child"}, &os.ProcAttr{
			Files: []*os.File{null, null, null},
		})
		if err != nil || atomicWrite(filepath.Join(dir, "child"), []byte(strconv.Itoa(c.Pid))) != nil {
			return 2
		}
	}
	if !writePort() {
		return 2
	}
	for range time.Tick(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "crash")); err == nil {
			return 1
		}
	}
	return 0
}

// writePort writes DevToolsActivePort into the --user-data-dir, in
// Chromium's format: the port, then the browser's websocket path.
func writePort() bool {
	for _, a := range os.Args {
		if d, ok := strings.CutPrefix(a, "--user-data-dir="); ok {
			return atomicWrite(filepath.Join(d, "DevToolsActivePort"),
				[]byte("40123\n/devtools/browser/0b5e3f4a-7c1d-4e2f-9a6b-8c7d6e5f4a3b\n")) == nil
		}
	}
	return false
}

func atomicWrite(path string, b []byte) error {
	if err := os.WriteFile(path+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// page is what the fake prints for --dump-dom.
const page = "<html><head></head><body><p>ok</p></body></html>\n"

// logSandbox logs as Chromium does at --v=1 when a renderer's sandbox
// starts, after a 256 KiB line when long is set, and prints the page.
func logSandbox(long bool) int {
	if long {
		_, _ = os.Stderr.WriteString(strings.Repeat("x", 256<<10) + "\n")
	}
	for _, line := range []string{
		"[1:1:1201/000000.000001:ERROR:dbus/bus.cc:405] Failed to connect to the bus",
		"[94:1:1201/000000.000002:VERBOSE1:sandbox/policy/linux/sandbox_linux.cc:78] Activated seccomp-bpf sandbox for process type: renderer.",
		"[3:3:1201/000000.000003:VERBOSE1:content/browser/renderer_host/render_process_host_impl.cc:1] done",
	} {
		_, _ = os.Stderr.WriteString(line + "\n")
	}
	_, _ = os.Stdout.WriteString(page)
	return 0
}
