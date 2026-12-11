package engine

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/store"
)

// directHarness gives the harness user the destination Direct Download and
// a page that is open when online is set.
func directHarness(t *testing.T, size int) (*harness, *atomic.Bool) {
	h := newHarness(t, size)
	ctx := context.Background()
	if err := h.db.EnsureDirect(ctx, h.user.ID, "Direct Download"); err != nil {
		t.Fatal(err)
	}
	ds, _ := h.db.DestinationsByKind(ctx, dest.KindDirect)
	if len(ds) != 1 {
		t.Fatalf("direct destinations: %d", len(ds))
	}
	h.user.DestinationID = ds[0].ID
	h.db.UpdateUser(ctx, h.user, "")
	h.eng.NewDestination = func(d *store.Destination) (dest.Destination, error) { return dest.New(d.Kind, d.Config) }
	online := &atomic.Bool{}
	h.eng.BrowserOnline = func(int64) bool { return online.Load() }
	old := dest.AttachTimeout
	dest.AttachTimeout = 2 * time.Second
	t.Cleanup(func() { dest.AttachTimeout = old })
	return h, online
}

// browser asks for the file of job j until the download waits for it, then
// reads at most limit bytes (-1: all).
func browser(t *testing.T, j *store.Job, limit int64) (*http.Response, []byte) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started, err := dest.Directs.Attach(TempName(j), w, r)
		if err == dest.ErrNotWaiting {
			w.WriteHeader(http.StatusConflict)
		} else if err != nil && started {
			panic(http.ErrAbortHandler)
		}
	}))
	defer srv.Close()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode == http.StatusConflict {
			resp.Body.Close()
			time.Sleep(20 * time.Millisecond)
			continue
		}
		var body []byte
		if limit < 0 {
			body, _ = io.ReadAll(resp.Body)
		} else {
			body, _ = io.ReadAll(io.LimitReader(resp.Body, limit))
		}
		resp.Body.Close()
		return resp, body
	}
	t.Fatal("the download never waited for the browser")
	return nil, nil
}

func TestDirectDownload(t *testing.T) {
	h, online := directHarness(t, 3<<20)
	ctx := context.Background()
	stop := h.run()
	defer stop()

	// no page open: the job waits without unrestricting
	j, _ := h.db.CreateJob(ctx, h.user.ID, "https://host/file", 0)
	h.eng.Wake()
	j = h.wait(j.ID, func(j *store.Job) bool { return j.ErrorKind == "browser" })
	if j.State != store.StateQueued || h.links.Load() != 0 {
		t.Fatalf("waiting job %+v, %d unrestricts", j, h.links.Load())
	}

	// a page opens: the file goes to it
	online.Store(true)
	h.db.WakePostponedOf(ctx, "browser", h.user.ID)
	h.eng.Wake()
	resp, body := browser(t, j, -1)
	if !bytes.Equal(body, h.fs.data) {
		t.Fatalf("got %d bytes, want %d", len(body), len(h.fs.data))
	}
	if resp.ContentLength != int64(len(h.fs.data)) || resp.Header.Get("Content-Disposition") != `attachment; filename="f.bin"; filename*=UTF-8''f.bin` {
		t.Fatalf("headers %v", resp.Header)
	}
	j = h.wait(j.ID, func(j *store.Job) bool { return store.Final(j.State) })
	if j.State != store.StateDone || j.DestPath != "f.bin" || j.BytesDone != int64(len(h.fs.data)) {
		t.Fatalf("done job %+v", j)
	}
}

func TestDirectDownloadStopped(t *testing.T) {
	h, online := directHarness(t, 40<<20)
	online.Store(true)
	ctx := context.Background()
	stop := h.run()
	defer stop()

	// the page never asks: the job waits again, without counting an attempt
	j, _ := h.db.CreateJob(ctx, h.user.ID, "https://host/file", 0)
	h.eng.Wake()
	j = h.wait(j.ID, func(j *store.Job) bool { return j.ErrorKind == "browser" && j.State == store.StateQueued })
	if j.Attempts != 0 {
		t.Fatalf("attempts %d", j.Attempts)
	}

	// the browser stops the download: the job fails, the user retries
	h.db.WakePostponedOf(ctx, "browser", h.user.ID)
	h.eng.Wake()
	_, body := browser(t, j, 1<<20)
	if len(body) != 1<<20 {
		t.Fatalf("read %d", len(body))
	}
	j = h.wait(j.ID, func(j *store.Job) bool { return store.Final(j.State) })
	if j.State != store.StateFailed || j.ErrorKind != "browser" {
		t.Fatalf("stopped job %+v", j)
	}
}
