package dest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// KindDirect is the destination "Direct Download": the file is not written
// anywhere, it is streamed to the browser of the user as it arrives. The job
// waits until the page of the user asks for it (Attach).
const KindDirect = "direct"

var (
	// ErrNoBrowser: no browser asked for the file in time.
	ErrNoBrowser = errors.New("the browser did not start the download")
	// ErrBrowserGone: the browser stopped the download.
	ErrBrowserGone = errors.New("the browser stopped the download")
	// ErrNotWaiting: no download waits for a browser under this key.
	ErrNotWaiting = errors.New("this download does not wait for a browser")
)

// Waits of a direct download, variables for the tests.
var (
	// AttachTimeout is how long a download waits for the browser.
	AttachTimeout = 45 * time.Second
	// WriteTimeout cuts a browser that takes nothing for that long.
	WriteTimeout = 2 * time.Minute
)

// DirectHub matches the downloads waiting for a browser with the requests
// of the browsers.
type DirectHub struct {
	mu    sync.Mutex
	slots map[string]chan *stream
}

// Directs is the hub of the direct downloads of this process.
var Directs = &DirectHub{slots: map[string]chan *stream{}}

// Waiting tells whether a download waits for a browser under key.
func (h *DirectHub) Waiting(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.slots[key] != nil
}

// Direct is the destination of a user who downloads with his browser.
type Direct struct{ hub *DirectHub }

// Begin waits until a browser asks for the file (Attach under key tmp), at
// most AttachTimeout. The upload writes to that browser.
func (d *Direct) Begin(ctx context.Context, name, tmp string) (Upload, error) {
	ch := make(chan *stream)
	d.hub.mu.Lock()
	if d.hub.slots[tmp] != nil {
		d.hub.mu.Unlock()
		return nil, fmt.Errorf("download %s already waits for a browser", tmp)
	}
	d.hub.slots[tmp] = ch
	d.hub.mu.Unlock()
	defer func() {
		d.hub.mu.Lock()
		delete(d.hub.slots, tmp)
		d.hub.mu.Unlock()
	}()
	t := time.NewTimer(AttachTimeout)
	defer t.Stop()
	select {
	case s := <-ch:
		s.name = name
		return s, nil
	case <-t.C:
		return nil, ErrNoBrowser
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// Attach serves the download waiting under key to the browser of w and r,
// until the transfer ends: it uses w until then. ErrNotWaiting when none
// waits (or another browser has it). started tells whether the response has
// begun: a failed transfer must then cut the connection.
func (h *DirectHub) Attach(key string, w http.ResponseWriter, r *http.Request) (started bool, err error) {
	s := &stream{w: w, rc: http.NewResponseController(w), ctx: r.Context(), done: make(chan error, 1)}
	h.mu.Lock()
	ch := h.slots[key]
	h.mu.Unlock()
	if ch == nil {
		return false, ErrNotWaiting
	}
	select {
	case ch <- s:
	default:
		// Begin has just given up, or another browser was faster
		return false, ErrNotWaiting
	}
	// a browser that leaves makes the next write fail: the transfer ends
	err = <-s.done
	return s.started, err
}

// stream is the upload of a direct download: the response to the browser.
// The engine writes its blocks in order, from 0.
type stream struct {
	w       http.ResponseWriter
	rc      *http.ResponseController
	ctx     context.Context
	done    chan error
	name    string
	size    int64
	sent    int64
	started bool
	once    sync.Once
}

// SetSize gives the size of the file, sent to the browser before the data.
func (s *stream) SetSize(n int64) { s.size = n }

func (s *stream) Offset() int64 { return 0 }

func (s *stream) start() {
	h := s.w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", disposition(s.name))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	// no buffering in a proxy in front: the data goes on as it comes
	h.Set("X-Accel-Buffering", "no")
	if s.size > 0 {
		h.Set("Content-Length", strconv.FormatInt(s.size, 10))
	}
	s.w.WriteHeader(http.StatusOK)
	s.started = true
}

func (s *stream) WriteAt(p []byte, off int64) (int, error) {
	if off != s.sent {
		return 0, fmt.Errorf("direct download: write at %d, %d sent", off, s.sent)
	}
	if err := s.ctx.Err(); err != nil {
		return 0, ErrBrowserGone
	}
	if !s.started {
		s.start()
	}
	s.rc.SetWriteDeadline(time.Now().Add(WriteTimeout))
	n, err := s.w.Write(p)
	s.sent += int64(n)
	if err != nil {
		return n, ErrBrowserGone
	}
	return n, nil
}

// Truncate restarts the file: possible only before anything was sent.
func (s *stream) Truncate(size int64) error {
	if size != 0 || s.sent != 0 {
		return errors.New("direct download: cannot truncate what the browser has")
	}
	return nil
}

func (s *stream) end(err error) { s.once.Do(func() { s.done <- err }) }

func (s *stream) Finish(ctx context.Context, overwrite bool) (string, error) {
	if !s.started {
		s.start()
	}
	if err := s.rc.Flush(); err != nil {
		s.end(ErrBrowserGone)
		return "", ErrBrowserGone
	}
	s.end(nil)
	return s.name, nil
}

// Abort and Remove cut the response: the browser sees a failed download, not
// a short file.
func (s *stream) Abort() error {
	s.end(errAborted)
	return nil
}

func (s *stream) Remove() error { return s.Abort() }

// errAborted ends the request of a transfer that failed.
var errAborted = errors.New("the download failed")

// disposition is the Content-Disposition of a file name: an ASCII fallback
// and the exact name (RFC 6266).
func disposition(name string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	if ascii == "" {
		ascii = "download"
	}
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, ascii, url.PathEscape(name))
}
