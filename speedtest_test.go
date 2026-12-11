package main

import (
	"context"
	"strings"
	"testing"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/engine"
)

// memDest keeps what is written to it.
type memDest struct {
	name    string
	written int64
	removed bool
}

func (m *memDest) Begin(ctx context.Context, name, tmp string) (dest.Upload, error) {
	m.name = tmp
	return &memUpload{m}, nil
}

type memUpload struct{ m *memDest }

func (u *memUpload) Offset() int64 { return 0 }
func (u *memUpload) WriteAt(p []byte, off int64) (int, error) {
	u.m.written = off + int64(len(p))
	return len(p), nil
}
func (u *memUpload) Truncate(int64) error                         { return nil }
func (u *memUpload) Finish(context.Context, bool) (string, error) { return "", nil }
func (u *memUpload) Abort() error                                 { return nil }
func (u *memUpload) Remove() error                                { u.m.removed = true; return nil }

func TestSpeedTest(t *testing.T) {
	m := &memDest{}
	res, err := speedTest(context.Background(), m, 3*dest.BlockSize)
	if err != nil {
		t.Fatal(err)
	}
	// the limit stops it before the time
	if res.Bytes != 3*dest.BlockSize || m.written != res.Bytes || res.Rate <= 0 {
		t.Fatalf("%+v, written %d", res, m.written)
	}
	if !m.removed || !strings.HasPrefix(m.name, engine.TempPrefix+"speedtest-") {
		t.Fatalf("file %q removed %v", m.name, m.removed)
	}
}
