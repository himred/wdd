package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/plugin"
	"github.com/himred/wdd/internal/store"
)

var errStall = errors.New("no data received")

// transfer streams the direct link to the destination. Reading (HTTP) and
// writing (destination) run side by side; blocks are written in order, each
// write complete before the next one, so the partial file never has a hole
// before its last block.
func (e *Engine) transfer(ctx context.Context, r *run, link *plugin.Link, dst dest.Destination, overwrite bool) (int64, string, error) {
	j := r.job
	_, direct := dst.(*dest.Direct)
	if direct {
		// the page of the user starts the download
		r.setState(StateBrowser)
	}
	up, err := dst.Begin(ctx, j.Name, TempName(j))
	if errors.Is(err, dest.ErrNoBrowser) {
		// the page did not ask for it (closed, download refused): try again
		// soon without counting it
		return 0, "", &jobError{kind: "browser", msg: err.Error(), wait: true, until: time.Now().Add(time.Minute)}
	}
	if err != nil {
		return 0, "", retryable("destination", "%v", err)
	}
	if direct {
		r.setState(store.StateTransferring)
	}
	finished := false
	defer func() {
		if finished {
			return
		}
		if errors.Is(context.Cause(ctx), errCanceled) {
			up.Remove()
		} else {
			up.Abort()
		}
	}()

	off := up.Offset()
	tctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)

	req, err := http.NewRequestWithContext(tctx, http.MethodGet, link.URL, nil)
	if err != nil {
		return off, "", fatal("internal", "%v", err)
	}
	req.Header.Set("User-Agent", plugin.UserAgent())
	for k, v := range link.Headers {
		req.Header.Set(k, v)
	}
	if off > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", off))
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return off, "", retryable("network", "%s: %v", hostOf(link.URL), err)
	}
	defer resp.Body.Close()

	total := int64(-1)
	switch {
	case resp.StatusCode == http.StatusPartialContent && off > 0:
		start, size, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != off {
			return off, "", retryable("http", "bad Content-Range %q for offset %d", resp.Header.Get("Content-Range"), off)
		}
		total = size
	case resp.StatusCode == http.StatusOK:
		if off > 0 {
			// the server ignored the Range header: start again from 0
			log.Printf("job %d: no resume support, restarting from 0", j.ID)
			if err := up.Truncate(0); err != nil {
				return off, "", retryable("destination", "truncate: %v", err)
			}
			off = 0
		}
		total = resp.ContentLength
	default:
		// 403/404/410 on a direct link usually means it expired: a new attempt
		// unrestricts again
		return off, "", retryable("http", "%s: HTTP %d", hostOf(link.URL), resp.StatusCode)
	}
	if link.Size > 0 && total > 0 && total != link.Size {
		log.Printf("job %d: size announced %d, served %d", j.ID, link.Size, total)
	}
	if total > 0 {
		r.mu.Lock()
		r.size = total
		r.mu.Unlock()
	}
	if s, ok := up.(dest.Sizer); ok {
		if total > 0 {
			s.SetSize(total)
		} else if link.Size > 0 && off == 0 && resp.ContentLength < 0 {
			s.SetSize(link.Size)
		}
	}
	r.bytes.Store(off)
	r.progress(off)

	written, err := e.pump(tctx, stop, r, resp.Body, up, off)
	if err != nil {
		if errors.Is(context.Cause(tctx), errStall) {
			return written, "", retryable("stall", "%s: nothing received for %s", hostOf(link.URL), e.StallTimeout)
		}
		if ctx.Err() != nil {
			return written, "", ctx.Err()
		}
		return written, "", err
	}
	if total >= 0 && written != total {
		return written, "", retryable("size", "got %d bytes, expected %d", written, total)
	}

	// canceled or stopping while the last blocks were written: no file
	if ctx.Err() != nil {
		return written, "", ctx.Err()
	}
	r.setState(StateFinishing)
	final, err := up.Finish(ctx, overwrite)
	if err != nil {
		return written, "", retryable("destination", "%v", err)
	}
	finished = true
	return written, final, nil
}

// pump copies body to up from offset off. The reader fills blocks, the writer
// writes them in order; a stall watchdog cancels when nothing arrives.
func (e *Engine) pump(ctx context.Context, stop context.CancelCauseFunc, r *run, body io.Reader, up dest.Upload, off int64) (int64, error) {
	type block struct {
		buf []byte
		n   int
	}
	free := make(chan []byte, 3)
	for i := 0; i < 3; i++ {
		free <- make([]byte, dest.BlockSize)
	}
	full := make(chan block, 2)
	readErr := make(chan error, 1)

	watchdog := time.AfterFunc(e.StallTimeout, func() { stop(errStall) })
	defer watchdog.Stop()
	lim := newLimiter(e.RateLimit)

	go func() {
		defer close(full)
		for {
			var buf []byte
			// a slow destination is not a stalled source: no watchdog while
			// the blocks wait to be written
			watchdog.Stop()
			select {
			case buf = <-free:
			case <-ctx.Done():
				readErr <- ctx.Err()
				return
			}
			watchdog.Reset(e.StallTimeout)
			n, err := readBlock(body, buf, watchdog, e.StallTimeout, func(m int) {
				r.progress(r.bytes.Add(int64(m)))
				r.got.Add(int64(m))
				lim.wait(ctx, m)
				r.pacer.wait(ctx, m)
				r.dpacer.wait(ctx, m)
			})
			if n > 0 {
				full <- block{buf, n}
			}
			if err == io.EOF {
				readErr <- nil
				return
			}
			if err != nil {
				readErr <- err
				return
			}
		}
	}()

	written := off
	lastSave := time.Now()
	for b := range full {
		// canceled: the blocks already received are not written
		if ctx.Err() != nil {
			for range full { // let the reader finish
			}
			return written, context.Cause(ctx)
		}
		if _, err := up.WriteAt(b.buf[:b.n], written); err != nil {
			stop(err)
			for range full { // let the reader finish
			}
			if errors.Is(err, dest.ErrBrowserGone) {
				// stopped in the browser: on purpose, maybe; a retry is the
				// user's choice
				return written, fatal("browser", "%v", err)
			}
			return written, retryable("destination", "write: %v", err)
		}
		written += int64(b.n)
		free <- b.buf
		if time.Since(lastSave) > 5*time.Second {
			e.db.SetProgress(ctx, r.job.ID, written)
			lastSave = time.Now()
		}
	}
	if err := <-readErr; err != nil {
		return written, retryable("network", "read: %v", err)
	}
	return written, nil
}

// readBlock fills buf from body like io.ReadFull, resetting the stall
// watchdog and reporting each read. It returns io.EOF at the end of the body.
func readBlock(body io.Reader, buf []byte, watchdog *time.Timer, stall time.Duration, got func(int)) (int, error) {
	n := 0
	for n < len(buf) {
		m, err := body.Read(buf[n:])
		if m > 0 {
			watchdog.Reset(stall)
			got(m)
		}
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// limiter paces a transfer to a rate in bytes per second.
type limiter struct {
	rate  float64
	start time.Time
	n     int64
}

func newLimiter(rate int64) *limiter {
	if rate <= 0 {
		return nil
	}
	return &limiter{rate: float64(rate), start: time.Now()}
}

// wait sleeps until n more bytes fit in the rate.
func (l *limiter) wait(ctx context.Context, n int) {
	if l == nil {
		return
	}
	l.n += int64(n)
	due := l.start.Add(time.Duration(float64(l.n) / l.rate * float64(time.Second)))
	if d := time.Until(due); d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
		}
	}
}

// pacer shares a rate in bytes per second between the transfers of a user.
// Its rate may change while they run.
type pacer struct {
	mu   sync.Mutex
	rate float64
	next time.Time // when the bytes already let through are paid for
}

func (p *pacer) setRate(rate int64) {
	p.mu.Lock()
	p.rate = float64(rate)
	p.mu.Unlock()
}

// wait sleeps until n more bytes fit in the rate.
func (p *pacer) wait(ctx context.Context, n int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.rate <= 0 {
		p.mu.Unlock()
		return
	}
	now := time.Now()
	if p.next.Before(now) {
		p.next = now
	}
	p.next = p.next.Add(time.Duration(float64(n) / p.rate * float64(time.Second)))
	d := p.next.Sub(now)
	p.mu.Unlock()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// parseContentRange reads "bytes start-end/size" (size may be "*").
func parseContentRange(h string) (start, size int64, ok bool) {
	h = strings.TrimSpace(h)
	if !strings.HasPrefix(h, "bytes ") {
		return 0, 0, false
	}
	rng, sz, found := strings.Cut(strings.TrimPrefix(h, "bytes "), "/")
	if !found {
		return 0, 0, false
	}
	a, _, found := strings.Cut(rng, "-")
	if !found {
		return 0, 0, false
	}
	start, err := strconv.ParseInt(a, 10, 64)
	if err != nil {
		return 0, 0, false
	}
	if sz == "*" {
		return start, -1, true
	}
	size, err = strconv.ParseInt(sz, 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return start, size, true
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Host
	}
	return "?"
}

// SafeName makes a file name from the name given by the debrid service, or
// from the link: one path element made only of ASCII letters, digits, dots,
// dashes and underscores (spaces become underscores, accents are dropped from
// their letters, anything else goes), not hidden, at most 200 bytes.
func SafeName(name, rawURL string) string {
	n, ext := cleanName(name)
	if n != "" {
		return n
	}
	if u, err := url.Parse(rawURL); err == nil {
		if p, err := url.PathUnescape(u.Path); err == nil {
			if n, _ := cleanName(p); n != "" {
				return n
			}
		}
	}
	return "download-" + time.Now().Format("20060102-150405") + ext
}

// originalName is the name of the file as the host gives it, without a
// directory nor spaces around, or safe when there is none.
func originalName(name, safe string) string {
	name = strings.TrimSpace(path.Base(strings.ReplaceAll(strings.ToValidUTF8(name, ""), "\\", "/")))
	if name == "" || name == "." || name == "/" {
		return safe
	}
	return name
}

// ligatures and letters that do not decompose into a letter and an accent
var spelled = strings.NewReplacer(
	"\u00c6", "AE", "\u00e6", "ae", "\u0152", "OE", "\u0153", "oe", "\u00df", "ss",
	"\u00d8", "O", "\u00f8", "o", "\u0141", "L", "\u0142", "l", "\u0110", "D", "\u0111", "d",
	"\u00de", "Th", "\u00fe", "th", "\u00d0", "D", "\u00f0", "d",
)

var dropAccents = transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)

// cleanName returns the cleaned name, or "" when nothing is left before the
// extension; ext is the cleaned extension in any case.
func cleanName(s string) (name, ext string) {
	s = strings.ToValidUTF8(s, "_")
	s = path.Base(strings.ReplaceAll(s, "\\", "/"))
	if s == "/" || s == "." {
		return "", ""
	}
	// a hidden name is shown: its leading dots go
	s = spelled.Replace(strings.TrimLeft(s, "."))
	if t, _, err := transform.String(dropAccents, s); err == nil {
		s = t
	}
	var b strings.Builder
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '_':
			b.WriteRune(c)
		case unicode.IsSpace(c):
			b.WriteByte('_')
		}
	}
	s = b.String()
	for strings.Contains(s, "__") {
		s = strings.ReplaceAll(s, "__", "_")
	}
	s = strings.TrimRight(s, "._-")
	ext = path.Ext(s)
	if len(ext) > 16 {
		ext = ""
	}
	base := strings.Trim(strings.TrimSuffix(s, ext), "._-")
	if base == "" {
		return "", ext
	}
	if len(base)+len(ext) > 200 {
		base = strings.TrimRight(base[:200-len(ext)], "._-")
	}
	return base + ext, ext
}

// TempName is the temporary file of a job at its destination: hidden, and
// unique to the job, so that two transfers never share it (two files of the
// same name, or the same link added twice). It stays the same from one
// attempt to the next, for the resume.
func TempName(j *store.Job) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("wdd|%d|%d|%s", j.ID, j.UserID, j.URL)))
	return TempPrefix + hex.EncodeToString(h[:8])
}

// TempPrefix starts the name of the temporary files.
const TempPrefix = ".down-"
