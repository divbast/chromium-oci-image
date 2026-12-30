// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package settings reads the launcher's settings from its environment. The
// names and defaults are those of sockpuppetbrowser, which changedetection.io
// is written for, plus the token and two divbast settings.
package settings

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/divbast/chromium-oci-image/internal/secret"
)

const (
	// MinTokenLength is the fewest characters a token may have.
	MinTokenLength = 32
	// MaxWindow is the most pixels a window or screen may have, in each
	// direction.
	MaxWindow = 16384
)

// Settings is everything the operator sets for the launcher.
type Settings struct {
	// Token is what a connection's token= must equal.
	Token string
	// MaxBrowsers is how many Chromiums may run at once.
	MaxBrowsers int
	// StartTimeout is how long a Chromium has to open its DevTools port.
	StartTimeout time.Duration
	// QueueTimeout is how long a connection waits for a free slot.
	QueueTimeout time.Duration
	// DropExcess refuses a connection at once when no slot is free.
	DropExcess bool
	// ScreenW and ScreenH are the window size for a connection that sends
	// none; both are 0 when the operator sets neither.
	ScreenW, ScreenH int
	// Headful runs every Chromium headful, on a virtual display.
	Headful bool
	// HideWebdriver makes pages read navigator.webdriver as false.
	HideWebdriver bool
	// AllowRestricted lets a browser reach addresses in the IANA
	// special-purpose ranges.
	AllowRestricted bool
}

// Load reads the settings. env looks a variable up; an empty value counts
// as not set. Its errors name the variable, and never the token.
func Load(env func(string) string) (Settings, error) {
	s := Settings{
		MaxBrowsers:  10,
		StartTimeout: 25 * time.Second,
		QueueTimeout: 120 * time.Second,
	}
	var err error
	if s.Token, err = loadToken(env); err != nil {
		return Settings{}, err
	}
	if s.MaxBrowsers, err = intSetting(env, "MAX_CONCURRENT_CHROME_PROCESSES", s.MaxBrowsers, 1, 1<<16); err != nil {
		return Settings{}, err
	}
	if s.StartTimeout, err = secondsSetting(env, "CHROME_START_TIMEOUT", s.StartTimeout, false); err != nil {
		return Settings{}, err
	}
	if s.QueueTimeout, err = secondsSetting(env, "CONNECTION_QUEUE_TIMEOUT", s.QueueTimeout, true); err != nil {
		return Settings{}, err
	}
	if s.DropExcess, err = strToBool(env, "DROP_EXCESS_CONNECTIONS"); err != nil {
		return Settings{}, err
	}
	if s.AllowRestricted, err = strToBool(env, "ALLOW_IANA_RESTRICTED_ADDRESSES"); err != nil {
		return Settings{}, err
	}
	if s.ScreenW, s.ScreenH, err = screen(env); err != nil {
		return Settings{}, err
	}
	s.Headful = IsTrue(env("CHROME_HEADFUL"))
	s.HideWebdriver = IsTrue(env("CHROME_HIDE_WEBDRIVER"))
	return s, nil
}

// IsTrue is how sockpuppetbrowser reads CHROME_HEADFUL and a connection's
// headful=, and how CHROME_HIDE_WEBDRIVER is read: true or 1, in any case;
// anything else is false.
func IsTrue(v string) bool {
	v = strings.ToLower(v)
	return v == "true" || v == "1"
}

func loadToken(env func(string) string) (string, error) {
	token, err := secret.Read(env, "CHROMIUM_TOKEN")
	if err != nil {
		return "", err
	}
	variable := "CHROMIUM_TOKEN"
	if env(variable) == "" {
		variable += "_FILE"
	}
	if err := secret.CheckHidden(variable, token); err != nil {
		return "", err
	}
	if utf8.RuneCountInString(token) < MinTokenLength {
		return "", fmt.Errorf("%s: the token must have at least %d characters", variable, MinTokenLength)
	}
	return token, nil
}

func intSetting(env func(string) string, name string, def, lo, hi int) (int, error) {
	v := env(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%s must be a whole number from %d to %d", name, lo, hi)
	}
	return n, nil
}

// secondsSetting reads a number of seconds, which may have a fraction, as
// sockpuppetbrowser's CHROME_START_TIMEOUT does.
func secondsSetting(env func(string) string, name string, def time.Duration, zeroOK bool) (time.Duration, error) {
	v := env(name)
	if v == "" {
		return def, nil
	}
	least := "more than 0"
	if zeroOK {
		least = "0 or more"
	}
	f, err := strconv.ParseFloat(v, 64)
	// 1 hour is far past any sensible wait, and keeps the product in range
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > 3600 {
		return 0, fmt.Errorf("%s must be a number of seconds, %s and at most 3600", name, least)
	}
	// A value too small for a nanosecond rounds to 0, and is judged as 0
	d := time.Duration(f * float64(time.Second))
	if d <= 0 && !zeroOK {
		return 0, fmt.Errorf("%s must be a number of seconds, %s and at most 3600", name, least)
	}
	return d, nil
}

// strToBool reads a boolean as Python's strtobool does, which is what
// sockpuppetbrowser and changedetection.io use: y, yes, t, true, on and 1,
// or n, no, f, false, off and 0, in any case. Unset or empty is false.
func strToBool(env func(string) string, name string) (bool, error) {
	switch strings.ToLower(env(name)) {
	case "", "n", "no", "f", "false", "off", "0":
		return false, nil
	case "y", "yes", "t", "true", "on", "1":
		return true, nil
	}
	return false, fmt.Errorf("%s must be true or false", name)
}

func screen(env func(string) string) (w, h int, err error) {
	ws, hs := env("SCREEN_WIDTH"), env("SCREEN_HEIGHT")
	switch {
	case ws == "" && hs == "":
		return 0, 0, nil
	case hs == "":
		return 0, 0, errors.New("SCREEN_WIDTH is set but SCREEN_HEIGHT is not: set both or neither")
	case ws == "":
		return 0, 0, errors.New("SCREEN_HEIGHT is set but SCREEN_WIDTH is not: set both or neither")
	}
	if w, err = intSetting(env, "SCREEN_WIDTH", 0, 1, MaxWindow); err != nil {
		return 0, 0, err
	}
	if h, err = intSetting(env, "SCREEN_HEIGHT", 0, 1, MaxWindow); err != nil {
		return 0, 0, err
	}
	return w, h, nil
}
