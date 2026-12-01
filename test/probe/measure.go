// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"context"
	"fmt"
	"image"
	"image/png"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/divbast/ci/harness/probekit"
)

// watchEvery is how often watch samples /tmp and the container's memory.
const watchEvery = 10 * time.Millisecond

// watch is the watch subcommand:
//
//	watch <name>
//
// It marks /tmp/<name>.watching, then samples, every watchEvery until
// /tmp/<name> exists, the bytes used on /tmp's file system and the
// container's memory cgroup, and records the first sample and the
// highest of each.
func watch(ctx context.Context, out *probekit.Output, args []string) error {
	stop := "/tmp/" + filepath.Base(args[0])
	var first, peak sample
	read := func() sample {
		var s sample
		var st syscall.Statfs_t
		if err := syscall.Statfs("/tmp", &st); err == nil {
			s.tmp = (int64(st.Blocks) - int64(st.Bfree)) * int64(st.Bsize) //nolint:unconvert,gosec // uint32 on some platforms; a tmpfs is far below 2^63 bytes
		}
		s.current = readInt("/sys/fs/cgroup/memory.current")
		stat, _ := os.ReadFile("/sys/fs/cgroup/memory.stat")
		for line := range strings.Lines(string(stat)) {
			f := strings.Fields(line)
			if len(f) != 2 {
				continue
			}
			n, _ := strconv.ParseInt(f[1], 10, 64)
			switch f[0] {
			case "anon":
				s.anon = n
			case "shmem":
				s.shmem = n
			}
		}
		return s
	}
	first = read()
	peak = first
	if err := os.WriteFile(stop+".watching", nil, 0o600); err != nil {
		return err
	}
	samples := 0
	for {
		if _, err := os.Stat(stop); err == nil {
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s := read()
		samples++
		peak.tmp = max(peak.tmp, s.tmp)
		peak.current = max(peak.current, s.current)
		peak.anon = max(peak.anon, s.anon)
		peak.shmem = max(peak.shmem, s.shmem)
		time.Sleep(watchEvery)
	}
	out.Record(true, "watch", "samples", strconv.Itoa(samples))
	out.Record(true, "tmp", strconv.FormatInt(first.tmp, 10), strconv.FormatInt(peak.tmp, 10))
	out.Record(true, "memory.current", strconv.FormatInt(first.current, 10), strconv.FormatInt(peak.current, 10))
	out.Record(true, "anon", strconv.FormatInt(first.anon, 10), strconv.FormatInt(peak.anon, 10))
	out.Record(true, "shmem", strconv.FormatInt(first.shmem, 10), strconv.FormatInt(peak.shmem, 10))
	out.Record(true, "memory.peak", "-", strconv.FormatInt(readInt("/sys/fs/cgroup/memory.peak"), 10))
	return nil
}

// sample is one reading of /tmp and the memory cgroup, in bytes.
type sample struct{ tmp, current, anon, shmem int64 }

// readInt reads a file holding one whole number, or -1.
func readInt(path string) int64 {
	b, err := os.ReadFile(path) //nolint:gosec // G304: the cgroup's own files
	if err != nil {
		return -1
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// The heavy page: heavyImages images of noise, each heavyW by heavyH,
// one under another, so the page is heavyImages*heavyH pixels tall, with
// text between them.
const (
	heavyImages = 8
	heavyW      = 1600
	heavyH      = 2000
)

// noise is the PNG of noise for each seed, made once.
var noise = struct {
	sync.Mutex
	pngs map[int][]byte
}{pngs: map[int][]byte{}}

// noisePNG is a heavyW by heavyH PNG of noise from seed, which no
// compression shrinks much and which decodes to heavyW*heavyH*4 bytes.
func noisePNG(seed int) ([]byte, error) {
	noise.Lock()
	defer noise.Unlock()
	if b, ok := noise.pngs[seed]; ok {
		return b, nil
	}
	r := rand.New(rand.NewPCG(uint64(seed), 1)) //nolint:gosec // G404: noise for a test page
	img := image.NewNRGBA(image.Rect(0, 0, heavyW, heavyH))
	for i := 0; i < len(img.Pix); i += 4 {
		v := r.Uint32()
		img.Pix[i], img.Pix[i+1], img.Pix[i+2] = byte(v), byte(v>>8), byte(v>>16) //nolint:gosec // G115: taking the low byte is the point
		img.Pix[i+3] = 0xff
	}
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	w := &byteWriter{}
	if err := enc.Encode(w, img); err != nil {
		return nil, err
	}
	noise.pngs[seed] = w.b
	return w.b, nil
}

// byteWriter collects what is written to it.
type byteWriter struct{ b []byte }

func (w *byteWriter) Write(p []byte) (int, error) {
	w.b = append(w.b, p...)
	return len(p), nil
}

// heavyRoutes adds the heavy page, /heavy, and its images, /noise?seed=N,
// to mux.
func heavyRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/heavy", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		var b strings.Builder
		fmt.Fprintf(&b, `<!doctype html><title>%s</title><body style="margin:0">`, fixtureTitle)
		for i := range heavyImages {
			fmt.Fprintf(&b, `<p>section %d: %s</p><img src="/noise?seed=%d&r=%d" width="%d" height="%d" style="display:block">`,
				i, strings.Repeat("lorem ipsum dolor sit amet ", 40), i, rand.Int(), heavyW, heavyH) //nolint:gosec // G404: a cache-buster
		}
		_, _ = fmt.Fprint(w, b.String())
	})
	mux.HandleFunc("/noise", func(w http.ResponseWriter, r *http.Request) {
		seed, _ := strconv.Atoi(r.URL.Query().Get("seed"))
		b, err := noisePNG(seed)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write(b)
	})
}
