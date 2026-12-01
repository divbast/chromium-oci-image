// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package probe is the Node layer's health check, which the image's
// HEALTHCHECK runs as divbast-template health: the app answers both
// halves of health on its one port, and listens on every address, so the
// container's port reaches it.
//
// The two halves are the template's: /healthz answers 200, and / answers
// 200 with exactly the page. Neither implies the other. An app replaces
// them with its own, as Seerr's asks for its public settings. Each
// follows no redirect, and reports one as the status it is: a half that
// followed it would pass on whatever answered where it led, the other
// half's answer among them.
package probe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"syscall"
	"time"
)

// Page is exactly what GET / answers.
const Page = "Hello from oci-image-template"

// shown is how much of an answer that is not wanted an error line quotes.
const shown = 128

// readAtMost bounds how much of an answer is read. One cut short is not
// the page, and fails.
const readAtMost = 1 << 16

// Options say where the app is, and how long each half has to answer.
type Options struct {
	// Origin is the app's address from inside the container,
	// http://127.0.0.1:8080.
	Origin string
	// Within bounds each half: the HEALTHCHECK's timeout clears both, one
	// after the other.
	Within time.Duration
	// Port, when not 0, is the port the app must listen on on every
	// address, as the network namespace that Proc, /proc, describes.
	Port int
	Proc string
}

// half is one half of health: the path it asks for, the name its error
// line starts with, and what it makes of the answer.
type half struct {
	name, path string
	check      func(status int, body []byte) error
}

// halves are the template's two, in the order their lines are printed.
var halves = []half{
	{"healthz", "/healthz", func(status int, _ []byte) error {
		if status != http.StatusOK {
			return fmt.Errorf("GET /healthz answered %d, want 200", status)
		}
		return nil
	}},
	{"page", "/", func(status int, body []byte) error {
		if status != http.StatusOK || string(body) != Page {
			return fmt.Errorf("GET / answered %d %s, want 200 %q", status, quote(body), Page)
		}
		return nil
	}},
}

// Probe asks the app for each half, and returns 0 when both hold and,
// with o.Port set, it listens on that port on every address, printing
// nothing. Otherwise it prints one "<half>: <reason>" line to stderr for
// each half that failed, or one "listen: <reason>" line, which is the
// only record of why, and returns 1. Requests refused because the app
// listens on another address alone are the one listen line, which says
// what to change, in place of the halves' lines.
func Probe(ctx context.Context, o Options, stderr io.Writer) int {
	// A failed write to stderr leaves nowhere better to report it.
	var lines []string
	refused := false
	for _, h := range halves {
		if err := ask(ctx, o, h); err != nil {
			refused = refused || errors.Is(err, syscall.ECONNREFUSED)
			lines = append(lines, h.name+": "+err.Error())
		}
	}
	if refused && o.Port != 0 {
		if lerr := listening(o.Proc, o.Port); errors.Is(lerr, errNotEveryAddress) {
			lines = []string{"listen: " + lerr.Error()}
		}
	}
	if len(lines) == 0 && o.Port != 0 {
		if err := listening(o.Proc, o.Port); err != nil {
			lines = []string{"listen: " + err.Error()}
		}
	}
	for _, line := range lines {
		_, _ = fmt.Fprintln(stderr, line)
	}
	if len(lines) > 0 {
		return 1
	}
	return 0
}

// ask sends GET h.path within o.Within, and returns what h makes of the
// answer, a redirect's included, or why there was none.
func ask(ctx context.Context, o Options, h half) error {
	u, err := url.Parse(o.Origin)
	if err != nil {
		return err
	}
	u.Path = h.path
	ctx, cancel := context.WithTimeout(ctx, o.Within)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
	if err != nil {
		return err
	}
	resp, err := noRedirects.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() // read-only, so nothing to lose
	body, err := io.ReadAll(io.LimitReader(resp.Body, readAtMost))
	if err != nil {
		return fmt.Errorf("GET %s: reading the answer: %w", h.path, err)
	}
	return h.check(resp.StatusCode, body)
}

// quote is body as a Go string, its first shown bytes alone when it is
// longer, then an ellipsis.
func quote(body []byte) string {
	if len(body) <= shown {
		return fmt.Sprintf("%q", body)
	}
	return fmt.Sprintf("%q…", body[:shown])
}

// noRedirects reports a redirect as its status instead of following it.
var noRedirects = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}
