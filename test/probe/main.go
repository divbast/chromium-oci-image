// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Command probe is the acceptance suite's own probe: what a test needs
// done inside a container that divbast's core probe does not do. The
// harness builds it static, for the image's architecture, and mounts it
// read-only at /divbast/probe/app. A test runs it in the launcher's
// container, beside the launcher, as the clients changedetection.io uses
// would connect; or as the PID 1 of a container of its own, the fixture.
//
// Usage:
//
//	probe idle-session <token> <seconds> [proxy]
//	probe session <token> <style> <query> <step>...
//	probe handshake <query> <status> <body>
//	probe limits <token> queue|refuse [seconds]
//	probe churn <token> <n> <parallel>
//	probe leftovers <seconds>
//	probe mkfile <name>
//	probe waitfile <name> <seconds>
//	probe fill
//	probe fixture
//
// idle-session connects to the launcher on 127.0.0.1:3000 with the token,
// opens one blank page, and holds the connection for that many seconds
// doing nothing more, then closes it. It records each step. With the word
// proxy last, it first listens on loopback as the connection's proxy,
// named in the URL as --proxy-server, which closes each connection it
// takes, and records how many reached it: none should.
//
// session speaks CDP as Playwright or pyppeteer does, and runs the steps
// its doc comment lists; handshake checks how the launcher answers one
// connection URL; limits and churn run many connections at once;
// leftovers checks what is left once sessions end; mkfile makes a file
// in /tmp, waitfile waits for one, and fill fills /tmp. fixture serves
// the pages, and is the HTTP and SOCKS5 proxies, the tests load through
// the launcher.
package main

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/divbast/ci/harness/probekit"
)

func main() {
	os.Exit(probekit.Main(context.Background(), map[string]probekit.Command{
		"idle-session": {Args: []string{"token", "seconds"}, Variadic: true, Run: idleSession},
		"session":      {Args: []string{"token", "style", "query", "step"}, Variadic: true, Run: session},
		"handshake":    {Args: []string{"query", "status", "body"}, Run: handshake},
		"limits":       {Args: []string{"token", "mode"}, Variadic: true, Run: limits},
		"churn":        {Args: []string{"token", "n", "parallel"}, Run: churn},
		"leftovers":    {Args: []string{"seconds"}, Run: leftovers},
		"mkfile":       {Args: []string{"name"}, Run: mkfile},
		"waitfile":     {Args: []string{"name", "seconds"}, Run: waitfile},
		"fill":         {Run: fill},
		"fixture":      {Run: fixture},
		"watch":        {Args: []string{"name"}, Run: watch},
	}, os.Args[1:], os.Stdout, os.Stderr))
}

// idleSession is the idle-session subcommand.
func idleSession(ctx context.Context, out *probekit.Output, args []string) error {
	secs, err := strconv.Atoi(args[1])
	if err != nil || secs < 1 || len(args) > 3 || (len(args) == 3 && args[2] != "proxy") {
		return fmt.Errorf("want <token> <seconds> [proxy], seconds a whole number above 0, not %q", args)
	}
	target := "ws://127.0.0.1:3000/?token=" + url.QueryEscape(args[0])
	if len(args) == 3 {
		reached, stop, perr := countingProxy(ctx)
		if perr != nil {
			return perr
		}
		defer func() {
			n := stop()
			out.Record(n == 0, "no connection reaches the connection's proxy", "0", strconv.Itoa(n))
		}()
		target += "&--proxy-server=" + url.QueryEscape("http://"+reached)
	}
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(dctx, target, nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	out.Record(err == nil, "the launcher takes the connection", "connected", fmt.Sprint(err))
	if err != nil {
		return nil
	}
	defer func() { _ = c.CloseNow() }()
	c.SetReadLimit(256 << 20)
	const open = `{"id":1,"method":"Target.createTarget","params":{"url":"about:blank"}}`
	if err := c.Write(dctx, websocket.MessageText, []byte(open)); err != nil {
		return err
	}
	for {
		_, msg, err := c.Read(dctx)
		if err != nil {
			return err
		}
		if len(msg) > 7 && string(msg[:7]) == `{"id":1` {
			out.Record(true, "a blank page opens", "an answer to Target.createTarget", string(msg))
			break
		}
	}
	// Idle: read whatever the browser sends until the time is up
	ictx, icancel := context.WithTimeout(ctx, time.Duration(secs)*time.Second)
	defer icancel()
	for {
		if _, _, err := c.Read(ictx); err != nil {
			break
		}
	}
	out.Record(ictx.Err() != nil, "the connection stays open while idle", "open until the time is up", fmt.Sprint(ictx.Err()))
	return c.Close(websocket.StatusNormalClosure, "")
}

// countingProxy listens on loopback and closes every connection it
// takes. It returns its address, and stop, which closes it and returns
// how many connections it took.
func countingProxy(ctx context.Context) (addr string, stop func() int, err error) {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	var n atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			_ = c.Close()
		}
	}()
	return l.Addr().String(), func() int {
		_ = l.Close()
		<-done
		return int(n.Load())
	}, nil
}
