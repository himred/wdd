package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/engine"
)

// Speed test of a destination, for a few seconds. A wdd-client reads what
// it receives and throws it away: the disks are spared. Otherwise (an older
// client, an SFTP server) wdd writes a file there as a download would,
// blocks one after the other, then removes it. The limits of the
// destination and of wdd do not apply: it measures the link.

const (
	speedTestTime = 10 * time.Second
	// speedTestMax bounds the file; never more than a quarter of the free space
	speedTestMax = 2 << 30
)

// speedTests: the destinations being tested, one test at a time each.
var speedTests sync.Map

// speedBlock is written again and again: random, so that nothing on the
// way compresses it.
var speedBlock = func() []byte {
	b := make([]byte, dest.BlockSize)
	rand.Read(b)
	return b
}()

type speedResult struct {
	Bytes   int64   `json:"bytes"`
	Seconds float64 `json:"seconds"`
	// Rate in bytes per second
	Rate int64 `json:"rate"`
	// Disk: written to a file, not thrown away by the client
	Disk bool `json:"disk"`
}

func (a *app) handleSpeedTest(w http.ResponseWriter, r *http.Request) {
	d := a.destination(w, r)
	if d == nil {
		return
	}
	if d.Kind == dest.KindDirect {
		writeJSON(w, http.StatusBadRequest, apiError{"nothing to test: the files go to the browser of the user"})
		return
	}
	if _, busy := speedTests.LoadOrStore(d.ID, true); busy {
		writeJSON(w, http.StatusConflict, apiError{"a test of this destination is running"})
		return
	}
	defer speedTests.Delete(d.ID)

	dst, err := dest.New(d.Kind, d.Config)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, apiError{err.Error()})
		return
	}
	if ds, ok := dst.(dest.Discarder); ok {
		res, err := discardTest(r.Context(), ds)
		if err == nil {
			log.Printf("speed test of %q: %d bytes in %.1f s, %d B/s", d.Name, res.Bytes, res.Seconds, res.Rate)
			writeJSON(w, http.StatusOK, res)
			return
		}
		if !errors.Is(err, dest.ErrNoDiscard) {
			log.Printf("speed test of %q: %v", d.Name, err)
			writeJSON(w, http.StatusBadGateway, apiError{err.Error()})
			return
		}
	}
	limit := int64(speedTestMax)
	if b, ok := dst.(dest.Browser); ok {
		sctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		st := b.Status(sctx)
		cancel()
		if !st.Online {
			writeJSON(w, http.StatusBadGateway, apiError{st.Error})
			return
		}
		if st.Free > 0 && st.Free/4 < limit {
			limit = st.Free / 4
		}
	}
	if limit < dest.BlockSize {
		writeJSON(w, http.StatusInsufficientStorage, apiError{"not enough free space for a test"})
		return
	}

	res, err := speedTest(r.Context(), dst, limit)
	if err != nil {
		log.Printf("speed test of %q: %v", d.Name, err)
		writeJSON(w, http.StatusBadGateway, apiError{err.Error()})
		return
	}
	log.Printf("speed test of %q (file): %d bytes in %.1f s, %d B/s", d.Name, res.Bytes, res.Seconds, res.Rate)
	writeJSON(w, http.StatusOK, res)
}

// discardTest sends to a client that throws the data away.
func discardTest(ctx context.Context, ds dest.Discarder) (speedResult, error) {
	ctx, cancel := context.WithTimeout(ctx, speedTestTime+30*time.Second)
	defer cancel()
	start := time.Now()
	n, err := ds.Discard(ctx, speedTestTime, speedTestMax, speedBlock)
	if err != nil {
		return speedResult{}, err
	}
	secs := time.Since(start).Seconds()
	if n == 0 || secs <= 0 {
		return speedResult{}, errors.New("nothing received")
	}
	return speedResult{Bytes: n, Seconds: secs, Rate: int64(float64(n) / secs)}, nil
}

// speedTest writes up to limit bytes for speedTestTime under a hidden
// temporary name, and removes the file.
func speedTest(ctx context.Context, dst dest.Destination, limit int64) (speedResult, error) {
	ctx, cancel := context.WithTimeout(ctx, speedTestTime+30*time.Second)
	defer cancel()
	tag := make([]byte, 6)
	rand.Read(tag)
	tmp := engine.TempPrefix + "speedtest-" + hex.EncodeToString(tag)
	up, err := dst.Begin(ctx, tmp, tmp)
	if err != nil {
		return speedResult{}, err
	}
	// the destination's own context ends with the request: the file goes
	// in any case
	defer up.Remove()

	var off int64
	start := time.Now()
	for off+dest.BlockSize <= limit && time.Since(start) < speedTestTime {
		if err := ctx.Err(); err != nil {
			return speedResult{}, err
		}
		n, err := up.WriteAt(speedBlock, off)
		off += int64(n)
		if err != nil {
			return speedResult{}, err
		}
	}
	secs := time.Since(start).Seconds()
	if off == 0 || secs <= 0 {
		return speedResult{}, errors.New("nothing written")
	}
	return speedResult{Bytes: off, Seconds: secs, Rate: int64(float64(off) / secs), Disk: true}, nil
}
