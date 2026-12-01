// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package browser

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// TestDisplayPick: displays are taken from 99 upward, passing over one
// in use here and one whose socket or lock file another X server left,
// and a display given back is taken again, its files gone.
func TestDisplayPick(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".X11-unix"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{".X11-unix/X100", ".X101-lock"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := newDisplays(dir)
	take := func(want int) {
		t.Helper()
		if n, err := d.take(); err != nil || n != want {
			t.Fatalf("took %d, %v; want %d", n, err, want)
		}
	}
	take(99)
	take(102)
	take(103)
	// What Xvfb leaves when it is killed: its lock and socket
	for _, f := range []string{".X102-lock", ".X11-unix/X102"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d.release(102)
	for _, f := range []string{".X102-lock", ".X11-unix/X102"} {
		if _, err := os.Stat(filepath.Join(dir, f)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there", f)
		}
	}
	take(102)
	take(104)
}

// TestDisplayPickConcurrent: displays taken at once are each taken once.
func TestDisplayPickConcurrent(t *testing.T) {
	t.Parallel()
	d := newDisplays(t.TempDir())
	const n = 50
	got := make(chan int, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			k, err := d.take()
			if err != nil {
				t.Error(err)
			}
			got <- k
		})
	}
	wg.Wait()
	close(got)
	seen := map[int]bool{}
	for k := range got {
		if seen[k] || k < 99 || k >= 99+n {
			t.Errorf("display %d taken twice or out of range", k)
		}
		seen[k] = true
	}
}
