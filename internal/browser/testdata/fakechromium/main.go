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
