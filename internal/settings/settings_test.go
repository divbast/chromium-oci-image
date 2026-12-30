// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const goodToken = "0123456789abcdef0123456789abcdef" // 32 characters

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// TestLoadDefaults is every setting at the default sockpuppetbrowser has.
func TestLoadDefaults(t *testing.T) {
	t.Parallel()
	got, err := Load(envOf(map[string]string{"CHROMIUM_TOKEN": goodToken}))
	if err != nil {
		t.Fatal(err)
	}
	want := Settings{
		Token:        goodToken,
		MaxBrowsers:  10,
		StartTimeout: 25 * time.Second,
		QueueTimeout: 120 * time.Second,
	}
	if got != want {
		t.Errorf("Load() = %+v, want %+v", got, want)
	}
}

func TestLoadAll(t *testing.T) {
	t.Parallel()
	got, err := Load(envOf(map[string]string{
		"CHROMIUM_TOKEN":                  goodToken,
		"MAX_CONCURRENT_CHROME_PROCESSES": "3",
		"CHROME_START_TIMEOUT":            "7",
		"CONNECTION_QUEUE_TIMEOUT":        "9",
		"DROP_EXCESS_CONNECTIONS":         "True",
		"SCREEN_WIDTH":                    "1920",
		"SCREEN_HEIGHT":                   "1080",
		"CHROME_HEADFUL":                  "1",
		"CHROME_HIDE_WEBDRIVER":           "true",
		"ALLOW_IANA_RESTRICTED_ADDRESSES": "on",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := Settings{
		Token: goodToken, MaxBrowsers: 3, StartTimeout: 7 * time.Second, QueueTimeout: 9 * time.Second,
		DropExcess: true, ScreenW: 1920, ScreenH: 1080, Headful: true, HideWebdriver: true, AllowRestricted: true,
	}
	if got != want {
		t.Errorf("Load() = %+v, want %+v", got, want)
	}
}

func TestTokenRequired(t *testing.T) {
	t.Parallel()
	_, err := Load(envOf(nil))
	if err == nil || !strings.Contains(err.Error(), "CHROMIUM_TOKEN") {
		t.Errorf("Load() error = %v, want one naming CHROMIUM_TOKEN", err)
	}
}

func TestTokenTooShort(t *testing.T) {
	t.Parallel()
	short := strings.Repeat("x", 31)
	_, err := Load(envOf(map[string]string{"CHROMIUM_TOKEN": short}))
	if err == nil || !strings.Contains(err.Error(), "CHROMIUM_TOKEN") || !strings.Contains(err.Error(), "32") {
		t.Fatalf("Load() error = %v, want one naming CHROMIUM_TOKEN and 32", err)
	}
	if strings.Contains(err.Error(), short) {
		t.Errorf("error %q holds the token", err)
	}
	// Characters, not bytes: 31 two-byte characters are too short
	_, err = Load(envOf(map[string]string{"CHROMIUM_TOKEN": strings.Repeat("é", 31)}))
	if err == nil {
		t.Error("31 characters of 2 bytes each were accepted")
	}
	if _, err = Load(envOf(map[string]string{"CHROMIUM_TOKEN": strings.Repeat("é", 32)})); err != nil {
		t.Errorf("32 characters refused: %v", err)
	}
}

func tokenFile(t *testing.T, content string) func(string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return envOf(map[string]string{"CHROMIUM_TOKEN_FILE": path})
}

func TestTokenFile(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"", "\n", "\r\n"} {
		got, err := Load(tokenFile(t, goodToken+end))
		if err != nil || got.Token != goodToken {
			t.Errorf("Load() with end %q = %q, %v", end, got.Token, err)
		}
	}
}

func TestTokenFileBOM(t *testing.T) {
	t.Parallel()
	_, err := Load(tokenFile(t, "\uFEFF"+goodToken+"\n"))
	if err == nil || !strings.Contains(err.Error(), "byte-order mark") || strings.Contains(err.Error(), goodToken) {
		t.Errorf("Load() error = %v, want one naming the byte-order mark and not the token", err)
	}
}

func TestTokenFileCR(t *testing.T) {
	t.Parallel()
	_, err := Load(tokenFile(t, goodToken+"\r"))
	if err == nil || !strings.Contains(err.Error(), "carriage return") || strings.Contains(err.Error(), goodToken) {
		t.Errorf("Load() error = %v, want one naming the carriage return and not the token", err)
	}
}

func TestTokenBothSet(t *testing.T) {
	t.Parallel()
	_, err := Load(envOf(map[string]string{"CHROMIUM_TOKEN": goodToken, "CHROMIUM_TOKEN_FILE": "/x"}))
	if err == nil || !strings.Contains(err.Error(), "CHROMIUM_TOKEN_FILE") || strings.Contains(err.Error(), goodToken) {
		t.Errorf("Load() error = %v, want one naming both variables", err)
	}
}

// TestLoadBad is each setting a value that is not valid: refused, naming the variable.
func TestLoadBad(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{
		"MAX_CONCURRENT_CHROME_PROCESSES": "0",
		"CHROME_START_TIMEOUT":            "0",
		"CONNECTION_QUEUE_TIMEOUT":        "-1",
		"DROP_EXCESS_CONNECTIONS":         "maybe",
		"ALLOW_IANA_RESTRICTED_ADDRESSES": "2",
		"SCREEN_WIDTH":                    "0",
		"SCREEN_HEIGHT":                   "16385",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{"CHROMIUM_TOKEN": goodToken, name: value}
			if name == "SCREEN_WIDTH" {
				env["SCREEN_HEIGHT"] = "800"
			}
			if name == "SCREEN_HEIGHT" {
				env["SCREEN_WIDTH"] = "800"
			}
			_, err := Load(envOf(env))
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("Load() error = %v, want one naming %s", err, name)
			}
		})
	}
	// Only one of the two screen sizes
	_, err := Load(envOf(map[string]string{"CHROMIUM_TOKEN": goodToken, "SCREEN_WIDTH": "800"}))
	if err == nil || !strings.Contains(err.Error(), "SCREEN_HEIGHT") {
		t.Errorf("Load() error = %v, want one naming SCREEN_HEIGHT", err)
	}
}

// TestBoolSpellings is the spellings Python's strtobool takes, which
// sockpuppetbrowser reads DROP_EXCESS_CONNECTIONS with; CHROME_HEADFUL
// and CHROME_HIDE_WEBDRIVER take only true and 1, and read anything else
// as false.
func TestBoolSpellings(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]bool{"y": true, "YES": true, "t": true, "true": true, "On": true, "1": true, "n": false, "no": false, "f": false, "False": false, "off": false, "0": false, "": false} {
		got, err := Load(envOf(map[string]string{"CHROMIUM_TOKEN": goodToken, "DROP_EXCESS_CONNECTIONS": v}))
		if err != nil || got.DropExcess != want {
			t.Errorf("DROP_EXCESS_CONNECTIONS=%q: %v, %v; want %v", v, got.DropExcess, err, want)
		}
	}
	for v, want := range map[string]bool{"true": true, "TRUE": true, "1": true, "yes": false, "on": false, "0": false, "": false, "junk": false} {
		got, err := Load(envOf(map[string]string{"CHROMIUM_TOKEN": goodToken, "CHROME_HEADFUL": v}))
		if err != nil || got.Headful != want {
			t.Errorf("CHROME_HEADFUL=%q: %v, %v; want %v", v, got.Headful, err, want)
		}
		got, err = Load(envOf(map[string]string{"CHROMIUM_TOKEN": goodToken, "CHROME_HIDE_WEBDRIVER": v}))
		if err != nil || got.HideWebdriver != want {
			t.Errorf("CHROME_HIDE_WEBDRIVER=%q: %v, %v; want %v", v, got.HideWebdriver, err, want)
		}
	}
}

// TestLoadBadSeconds is a duration that is not a real number of seconds,
// or that rounds to nothing.
func TestLoadBadSeconds(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"NaN", "nan", "Inf", "+Inf", "-inf", "Infinity", "1e-12", "1e400", "3601", "-1", "x"} {
		_, err := Load(envOf(map[string]string{"CHROMIUM_TOKEN": goodToken, "CHROME_START_TIMEOUT": v}))
		if err == nil || !strings.Contains(err.Error(), "CHROME_START_TIMEOUT must be a number of seconds, more than 0 and at most 3600") {
			t.Errorf("CHROME_START_TIMEOUT=%q: error = %v", v, err)
		}
	}
	for _, v := range []string{"NaN", "nan", "Inf", "-inf", "1e400", "3601", "-1", "x"} {
		_, err := Load(envOf(map[string]string{"CHROMIUM_TOKEN": goodToken, "CONNECTION_QUEUE_TIMEOUT": v}))
		if err == nil || !strings.Contains(err.Error(), "CONNECTION_QUEUE_TIMEOUT must be a number of seconds, 0 or more and at most 3600") {
			t.Errorf("CONNECTION_QUEUE_TIMEOUT=%q: error = %v", v, err)
		}
	}
	for _, v := range []string{"0", "1e-12"} {
		got, err := Load(envOf(map[string]string{"CHROMIUM_TOKEN": goodToken, "CONNECTION_QUEUE_TIMEOUT": v}))
		if err != nil || got.QueueTimeout != 0 {
			t.Errorf("CONNECTION_QUEUE_TIMEOUT=%q = %v, %v; want 0", v, got.QueueTimeout, err)
		}
	}
	got, err := Load(envOf(map[string]string{"CHROMIUM_TOKEN": goodToken, "CHROME_START_TIMEOUT": "0.5"}))
	if err != nil || got.StartTimeout != 500*time.Millisecond {
		t.Errorf("CHROME_START_TIMEOUT=0.5 = %v, %v", got.StartTimeout, err)
	}
}
