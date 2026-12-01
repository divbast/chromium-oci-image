// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Command probe is the acceptance suite's own probe: what a test needs
// done inside the launcher's container that divbast's core probe does not
// do. The harness builds it static, for the image's architecture, and
// mounts it read-only at /divbast/probe/app, and a test runs it in the
// container under test, beside the launcher.
//
// Usage:
//
//	probe idle-session <token> <seconds>
//
// idle-session connects to the launcher on 127.0.0.1:3000 with the token,
// opens one blank page, and holds the connection for that many seconds
// doing nothing more, then closes it. It records each step.
package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/divbast/ci/harness/probekit"
)

func main() {
	os.Exit(probekit.Main(context.Background(), map[string]probekit.Command{
		"idle-session": {Args: []string{"token", "seconds"}, Run: idleSession},
	}, os.Args[1:], os.Stdout, os.Stderr))
}

// idleSession is the idle-session subcommand.
func idleSession(ctx context.Context, out *probekit.Output, args []string) error {
	secs, err := strconv.Atoi(args[1])
	if err != nil || secs < 1 {
		return fmt.Errorf("seconds must be a whole number above 0, not %q", args[1])
	}
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(dctx, "ws://127.0.0.1:3000/?token="+args[0], nil)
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
