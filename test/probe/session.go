// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/divbast/ci/harness/probekit"
)

// sessionWithin bounds one session subcommand.
const sessionWithin = 3 * time.Minute

// endedWithin bounds the ended step's wait for the launcher to close the
// connection, and the gone step's for what a session leaves to go.
const endedWithin = 60 * time.Second

// privateTitle is the title of the private listener's page.
const privateTitle = "divbast private page"

// In a step's value, {private} is the private listener's host:port, and
// {private-port} its port alone.
const (
	privatePlaceholder     = "{private}"
	privatePortPlaceholder = "{private-port}"
)

// session is the session subcommand:
//
//	session <token> <style> <query> <step>...
//
// It starts the private listener, a page server on 127.0.0.1, inside the
// launcher's container, which is not on the public internet, and counts
// what reaches it. It then connects to the launcher with the token and
// query ("-" for none), as the style's client does, and runs each step in
// turn, recording each. It stops at the first step that cannot go on.
// The steps are:
//
//	deflate:yes|no      permessage-deflate was, or was not, agreed
//	page                open a page, in a context of the client's own
//	context:P[|B]       open a page in a new browser context whose
//	                    proxyServer is P, with proxyBypassList B
//	context-refused:P   a browser context whose proxyServer is P is
//	                    refused with a CDP error
//	goto:URL            navigate the page to URL, and wait for it to load
//	title:T             the page's title is T
//	webdriver:B         navigator.webdriver is B, true or false
//	shot                a full-page screenshot is a PNG the page's height
//	private:N|more      the private listener took N requests, or more
//	                    than at the step before
//	private-path:P      the private listener took a request for path P
//	sandbox:N           at least N renderers run, and every one is in
//	                    both sandbox layers
//	headless            Chromium runs headless, with no Xvfb
//	headful             Chromium runs on an Xvfb with no TCP listener,
//	                    which refuses a client without its cookie
//	crash               kill this connection's renderers, then its
//	                    browser: the page reports its crash, and the
//	                    connection ends
//	ended:C|R           the launcher closes the connection within
//	                    endedWithin, with status C and reason R
//	gone                within endedWithin, nothing a session leaves is
//	                    left, as the leftovers subcommand checks
//	login:U|P           answer every login the page's proxy asks for
//	                    with user U and password P, as Playwright's and
//	                    pyppeteer's authenticate do, over Fetch
//	logins:more         at least one login was asked for and given
//	pdf                 the page prints to a PDF
//	wait:S              wait S seconds, for what a page does on its own
//	titled:P            the page's title starts with P
//	notblocked:URL      Page.navigate to URL is not refused by policy,
//	                    whatever else Chromium answers
//	blocked:URL         URL is refused by Chromium's policy, whether
//	                    Page.navigate or the page's own script goes
//	                    there: no page of it loads
//	hold:F              make /tmp/F.held, then hold the connection open
//	                    until /tmp/F exists, and see it still answers
//
// {private} in a step's value is the private listener's host:port, and
// {private-port} its port.
func session(ctx context.Context, out *probekit.Output, args []string) error {
	ctx, cancel := context.WithTimeout(ctx, sessionWithin)
	defer cancel()
	token, style, query, steps := args[0], args[1], args[2], args[3:]
	if style != stylePlaywright && style != stylePyppeteer {
		return fmt.Errorf("the style must be %s or %s, not %q", stylePlaywright, stylePyppeteer, style)
	}
	if query == "-" {
		query = ""
	}
	priv, err := startPrivate(ctx)
	if err != nil {
		return err
	}
	defer priv.close()
	before := pids(browsers())
	c, err := dial(ctx, style, tokenQuery(token, query))
	out.Record(err == nil, "the launcher takes the connection", "connected", fmt.Sprint(err))
	if err != nil {
		return nil
	}
	defer c.Close()
	s := &sessionRun{c: c, out: out, priv: priv, others: before}
	_, port, _ := net.SplitHostPort(priv.addr)
	for _, step := range steps {
		name, value, _ := strings.Cut(step, ":")
		value = strings.ReplaceAll(value, privatePlaceholder, priv.addr)
		value = strings.ReplaceAll(value, privatePortPlaceholder, port)
		if !s.run(ctx, name, value) {
			return nil
		}
	}
	return nil
}

// sessionRun is one session's state as its steps run.
type sessionRun struct {
	c    *client
	out  *probekit.Output
	priv *private
	p    *page
	// others is the browsers that ran before this connection's started
	others map[int]bool
	// hits is the private listener's count at the last private step
	hits int64
	// logins counts the logins the login step has given, or is nil
	logins func() int64
}

// run runs one step, and reports whether the session can go on.
func (s *sessionRun) run(ctx context.Context, name, value string) bool {
	out := s.out
	switch name {
	case "goto", "title", "webdriver", "titled", "shot", "crash", "hold", "login", "blocked", "notblocked", "pdf":
		if s.p == nil {
			out.Record(false, "step "+name, "an open page", "no page: open one first")
			return false
		}
	}
	switch name {
	case "deflate":
		agreed := strings.Contains(s.c.Extensions, "permessage-deflate")
		out.Record(agreed == (value == "yes"), "permessage-deflate agreed: "+value, value, s.c.Extensions)
	case "page":
		p, err := s.c.NewPage(ctx, "")
		out.Record(err == nil, "a page opens, as "+s.c.style+" opens one", "a flattened session", fmt.Sprint(err))
		if err != nil {
			return false
		}
		s.p = p
	case "context":
		proxy, bypass, _ := strings.Cut(value, "|")
		id, err := s.c.NewContext(ctx, proxy, bypass)
		out.Record(err == nil, "a browser context with the proxy "+value+" is made", "a context", fmt.Sprint(err))
		if err != nil {
			return false
		}
		p, err := s.c.NewPage(ctx, id)
		out.Record(err == nil, "a page opens in that context", "a flattened session", fmt.Sprint(err))
		if err != nil {
			return false
		}
		s.p = p
	case "context-refused":
		_, err := s.c.NewContext(ctx, value, "")
		var ce *cdpError
		out.Record(errors.As(err, &ce), "a browser context with the proxy "+value+" is refused", "a CDP error", fmt.Sprint(err))
	case "goto":
		errText, err := s.p.Goto(ctx, value)
		out.Record(err == nil, "navigating to "+value+" ends", "a load, or an error page", fmt.Sprintf("%v; Chromium's error text %q", err, errText))
		return err == nil
	case "title":
		got, err := s.p.EvalString(ctx, "document.title")
		out.Record(err == nil && got == value, "the page's title", value, fmt.Sprintf("%q, %v", got, err))
	case "webdriver":
		got, err := s.p.Eval(ctx, "navigator.webdriver")
		out.Record(err == nil && string(got) == value, "navigator.webdriver", value, fmt.Sprintf("%s, %v", got, err))
	case "shot":
		data, height, err := s.p.Screenshot(ctx)
		if err != nil {
			out.Record(false, "a full-page screenshot is taken", "a PNG", err.Error())
			return true
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		out.Record(err == nil && height >= pageHeight && cfg.Height == int(height) && cfg.Width > 0,
			"a full-page screenshot is a PNG as tall as the page",
			fmt.Sprintf("a PNG %d pixels tall, at least %d", int(height), pageHeight),
			fmt.Sprintf("%dx%d, %v", cfg.Width, cfg.Height, err))
	case "private":
		n := s.priv.hits.Load()
		if value == "more" {
			out.Record(n > s.hits, "more requests reach the private listener since the last count",
				"more than "+strconv.FormatInt(s.hits, 10), strconv.FormatInt(n, 10))
		} else {
			out.Equal("requests reach the private listener", value, strconv.FormatInt(n, 10))
		}
		s.hits = n
	case "login":
		user, pass, ok := strings.Cut(value, "|")
		if !ok {
			out.Record(false, "step login", "login:user|password", value)
			return false
		}
		given, err := s.p.AnswerLogins(ctx, user, pass)
		out.Record(err == nil, "the page answers its proxy's login requests", "Fetch enabled", fmt.Sprint(err))
		if err != nil {
			return false
		}
		s.logins = given
	case "blocked":
		s.blocked(ctx, value)
	case "notblocked":
		errText, err := s.p.Goto(ctx, value)
		out.Record(err == nil && errText != blockedError, "Page.navigate to "+value+" is not refused by policy",
			"anything but "+blockedError, fmt.Sprintf("%q, %v", errText, err))
	case "wait":
		secs, err := strconv.Atoi(value)
		if err != nil || secs < 1 {
			out.Record(false, "step wait", "wait:S, S at least 1", value)
			return false
		}
		select {
		case <-time.After(time.Duration(secs) * time.Second):
		case <-ctx.Done():
		}
	case "titled":
		got, err := s.p.EvalString(ctx, "document.title")
		out.Record(err == nil && strings.HasPrefix(got, value), "the page's title starts with "+value, value, fmt.Sprintf("%q, %v", got, err))
	case "pdf":
		data, err := s.p.PDF(ctx)
		out.Record(err == nil && bytes.HasPrefix(data, []byte("%PDF-")), "the page prints to a PDF", "a PDF",
			fmt.Sprintf("%d bytes, %v", len(data), err))
	case "logins":
		n := int64(0)
		if s.logins != nil {
			n = s.logins()
		}
		out.Record(n > 0, "the proxy asked for a login, and was given one", "at least 1", strconv.FormatInt(n, 10))
	case "private-path":
		n := s.priv.pathHits(value)
		out.Record(n > 0, "the private listener took a request for "+value, "at least 1", strconv.FormatInt(n, 10))
	case "sandbox":
		least, err := strconv.Atoi(value)
		if err != nil || least < 1 {
			out.Record(false, "step sandbox", "sandbox:N, N at least 1", value)
			return false
		}
		checkSandbox(out, least)
	case "headless":
		checkHeadless(out)
	case "headful":
		checkHeadful(ctx, out)
	case "crash":
		s.crash(ctx)
		return false
	case "ended":
		want, reason, _ := strings.Cut(value, "|")
		wctx, cancel := context.WithTimeout(ctx, endedWithin)
		defer cancel()
		status, got, err := s.c.Ended(wctx)
		out.Record(err == nil, "the launcher ends the connection within "+endedWithin.String(), "closed", fmt.Sprint(err))
		out.Equal("the connection's close status", want, strconv.Itoa(int(status)))
		out.Equal("the connection's close reason", reason, got)
		return err == nil
	case "gone":
		// Before this end closes: what is gone, the launcher stopped
		checkLeftovers(ctx, out, endedWithin)
	case "hold":
		path := "/tmp/" + filepath.Base(value)
		if err := os.WriteFile(path+".held", nil, 0o600); err != nil {
			out.Record(false, "the hold is marked", path+".held", err.Error())
			return false
		}
		hctx, cancel := context.WithCancel(ctx)
		go func() {
			<-s.c.done
			cancel()
		}()
		err := waitFile(hctx, path)
		cancel()
		out.Record(err == nil, "the connection is held until "+path+" exists", "it appears", fmt.Sprint(err))
		if err == nil {
			v, err := s.p.EvalString(ctx, `"still open"`)
			out.Record(err == nil && v == "still open", "the connection still answers once released", "an answer", fmt.Sprintf("%q, %v", v, err))
		}
	default:
		out.Record(false, "step "+name, "a step the session subcommand knows", name)
		return false
	}
	return true
}

// blockedError is the error Chromium gives a navigation its policy's
// URLBlocklist refuses.
const blockedError = "net::ERR_BLOCKED_BY_ADMINISTRATOR"

// blockedPage is how the error page Chromium shows in its place starts.
const blockedPage = "This page is blocked"

// blocked has Page.navigate go to target, and records that Chromium
// refuses it with blockedError and shows its own error page, not the
// target; then goes back to where the page was, has the page's script
// set location.href to target, and records that the page never reaches
// it.
func (s *sessionRun) blocked(ctx context.Context, target string) {
	out := s.out
	start, err := s.p.EvalString(ctx, "location.href")
	if err != nil {
		out.Record(false, "the page's address reads", "an address", err.Error())
		return
	}
	errText, err := s.p.Goto(ctx, target)
	out.Record(err == nil && errText == blockedError, "Page.navigate to "+target+" is refused by policy",
		blockedError, fmt.Sprintf("%q, %v", errText, err))
	at, err := s.p.EvalString(ctx, "location.href")
	out.Record(err == nil && at != target, "the page is not "+target, "another address", fmt.Sprintf("%q, %v", at, err))
	text, err := s.p.EvalString(ctx, "document.documentElement.innerText")
	out.Record(err == nil && strings.HasPrefix(text, blockedPage), "the page shows Chromium's blocked-page error, and nothing of "+target,
		blockedPage, fmt.Sprintf("%.200q, %v", text, err))

	if _, err = s.p.Goto(ctx, start); err != nil {
		out.Record(false, "the page goes back to "+start, "loaded", err.Error())
		return
	}
	if _, err = s.p.Eval(ctx, "location.href = "+strconv.Quote(target)); err != nil {
		out.Record(false, "the page's script sets location.href", "run", err.Error())
		return
	}
	// Long enough for a navigation to land, which it must not
	time.Sleep(2 * time.Second)
	at, err = s.p.EvalString(ctx, "location.href")
	out.Record(err == nil && at != target, "the page's own script cannot reach "+target, "another address", fmt.Sprintf("%q, %v", at, err))
}

// crash kills every renderer, sees the page report it, then kills the
// browser process and sees the connection end.
func (s *sessionRun) crash(ctx context.Context) {
	out := s.out
	if _, err := s.c.Call(ctx, s.p.Session, "Inspector.enable", nil); err != nil {
		out.Record(false, "the crash is watched", "Inspector.enable", err.Error())
		return
	}
	mark := s.c.Mark()
	var own []proc
	for _, b := range browsers() {
		if !s.others[b.pid] {
			own = append(own, b)
		}
	}
	out.Equal("this connection's browser runs", "1", strconv.Itoa(len(own)))
	if len(own) != 1 {
		return
	}
	var rs []proc
	for _, r := range renderers() {
		if descends(r.pid, own[0].pid) {
			rs = append(rs, r)
		}
	}
	out.Record(len(rs) > 0, "this connection's renderers run", "at least 1", strconv.Itoa(len(rs)))
	for _, r := range rs {
		_ = syscall.Kill(r.pid, syscall.SIGKILL)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := s.c.WaitEvent(wctx, mark, func(m message) bool {
		return m.SessionID == s.p.Session && m.Method == "Inspector.targetCrashed"
	})
	out.Record(err == nil, "the page reports its renderer crashed", "Inspector.targetCrashed", fmt.Sprint(err))
	_ = syscall.Kill(own[0].pid, syscall.SIGKILL)
	status, _, err := s.c.Ended(wctx)
	out.Record(err == nil, "the connection ends once the browser is killed", "closed by the launcher",
		fmt.Sprintf("close status %d, %v", status, err))
}

// waitFile waits for path to exist.
func waitFile(ctx context.Context, path string) error {
	t := time.NewTicker(50 * time.Millisecond)
	defer t.Stop()
	for {
		if _, err := os.Lstat(path); err == nil {
			return nil
		}
		select {
		case <-t.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// private is the private listener: a page server on loopback that counts
// the requests it takes, in all and by path.
type private struct {
	addr string
	hits atomic.Int64
	srv  *http.Server

	mu     sync.Mutex
	byPath map[string]int64
}

// pathHits is how many requests for path the listener took.
func (p *private) pathHits(path string) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.byPath[path]
}

func startPrivate(ctx context.Context) (*private, error) {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &private{addr: l.Addr().String(), byPath: make(map[string]int64)}
	p.srv = &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.hits.Add(1)
		p.mu.Lock()
		p.byPath[r.URL.Path]++
		p.mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, "<!doctype html><title>%s</title>", privateTitle)
	})}
	go func() { _ = p.srv.Serve(l) }()
	return p, nil
}

func (p *private) close() { _ = p.srv.Close() }

// handshake is the handshake subcommand:
//
//	handshake <query> <status> <body>
//
// It connects to the launcher with query, as is, and records that the
// handshake is answered with status, its body holding body.
func handshake(ctx context.Context, out *probekit.Output, args []string) error {
	ctx, cancel := context.WithTimeout(ctx, sessionWithin)
	defer cancel()
	query, want, body := args[0], args[1], args[2]
	c, err := dial(ctx, stylePyppeteer, query)
	got, gotBody := "101", ""
	var he *handshakeError
	switch {
	case err == nil:
		c.Close()
	case errors.As(err, &he):
		got, gotBody = strconv.Itoa(he.Status), he.Body
	default:
		got = err.Error()
	}
	out.Equal("the handshake's status", want, got)
	out.Record(strings.Contains(gotBody, body), "the handshake's body", body, gotBody)
	return nil
}

// mkfile is the mkfile subcommand, mkfile <name>: it makes the empty
// file /tmp/<name>, the name a path under /tmp.
func mkfile(_ context.Context, out *probekit.Output, args []string) error {
	path := filepath.Clean("/tmp/" + args[0])
	if !strings.HasPrefix(path, "/tmp/") {
		return fmt.Errorf("%q is not under /tmp", args[0])
	}
	err := os.WriteFile(path, nil, 0o600)
	out.Record(err == nil, "made "+path, "a file", fmt.Sprint(err))
	return nil
}

// waitfile is the waitfile subcommand, waitfile <name> <seconds>: it
// records whether /tmp/<name> appears within that many seconds.
func waitfile(ctx context.Context, out *probekit.Output, args []string) error {
	secs, err := strconv.Atoi(args[1])
	if err != nil || secs < 1 {
		return fmt.Errorf("want a whole number of seconds above 0, not %q", args[1])
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(secs)*time.Second)
	defer cancel()
	path := "/tmp/" + filepath.Base(args[0])
	err = waitFile(ctx, path)
	out.Record(err == nil, path+" appears within "+args[1]+"s", "it appears", fmt.Sprint(err))
	return nil
}

// fill is the fill subcommand, with no arguments: it writes to a file in
// /tmp until /tmp has no space left, and records that it ran out.
func fill(_ context.Context, out *probekit.Output, _ []string) error {
	f, err := os.CreateTemp("/tmp", "fill-*")
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	chunk := make([]byte, 1<<20)
	var n int64
	for {
		w, err := f.Write(chunk)
		n += int64(w)
		if err != nil {
			out.Record(errors.Is(err, syscall.ENOSPC), "/tmp is filled", "no space left", fmt.Sprintf("%d bytes written, then %v", n, err))
			return nil
		}
	}
}
