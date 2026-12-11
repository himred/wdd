package dest

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"testing"
)

// TestSFTPReal runs against a real server when WDD_SFTP_TEST holds an SFTP
// destination config (JSON). It writes, interrupts, resumes and checks the
// file, then deletes what it created.
func TestSFTPReal(t *testing.T) {
	cfg := os.Getenv("WDD_SFTP_TEST")
	if cfg == "" {
		t.Skip("WDD_SFTP_TEST not set")
	}
	d, err := New("sftp", json.RawMessage(cfg))
	if err != nil {
		t.Fatal(err)
	}
	s := d.(*SFTP)
	ctx := context.Background()
	name := fmt.Sprintf("wdd-test-%x.bin", randBytes(4))
	data := randBytes(10<<20 + 777)

	// first session: 6.5 MiB in blocks, then a "crash" (Abort)
	up, err := d.Begin(ctx, name, name+".part")
	if err != nil {
		t.Fatal(err)
	}
	if up.Offset() != 0 {
		t.Fatalf("new file offset %d", up.Offset())
	}
	off := int64(0)
	for off < 6<<20+512<<10 {
		n := min(int64(BlockSize), int64(len(data))-off, 6<<20+512<<10-off)
		if _, err := up.WriteAt(data[off:off+n], off); err != nil {
			t.Fatal(err)
		}
		off += n
	}
	up.Abort()

	// second session resumes one block before the end
	up, err = d.Begin(ctx, name, name+".part")
	if err != nil {
		t.Fatal(err)
	}
	if want := off - BlockSize; up.Offset() != want {
		t.Fatalf("resume offset %d, want %d", up.Offset(), want)
	}
	off = up.Offset()
	for off < int64(len(data)) {
		n := min(int64(BlockSize), int64(len(data))-off)
		if _, err := up.WriteAt(data[off:off+n], off); err != nil {
			t.Fatal(err)
		}
		off += n
	}
	final, err := up.Finish(ctx, false)
	if err != nil {
		t.Fatal(err)
	}

	// a second file with the same name must not overwrite the first
	up2, err := d.Begin(ctx, name, name+".part")
	if err != nil {
		t.Fatal(err)
	}
	up2.WriteAt([]byte("other"), 0)
	final2, err := up2.Finish(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if final2 == final {
		t.Fatalf("overwrote %s", final)
	}

	// read back and clean up
	sc, cl, err := s.dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()
	defer cl.Close()
	defer cl.Remove(final)
	defer cl.Remove(final2)
	f, err := cl.Open(final)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	io.Copy(h, f)
	f.Close()
	want := sha256.Sum256(data)
	if !bytes.Equal(h.Sum(nil), want[:]) {
		t.Fatal("remote content differs")
	}
	if _, err := cl.Stat(path.Join(s.cfg.Dir, name+".part")); err == nil {
		t.Fatal(".part left")
	}
	t.Logf("ok: %s and %s", final, final2)
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func TestCandidates(t *testing.T) {
	c := candidates("film.mkv", 2)
	if c[0] != "film.mkv" || c[1] != "film_1.mkv" || c[2] != "film_2.mkv" {
		t.Fatal(c)
	}
	if c := candidates("README", 1); c[1] != "README_1" {
		t.Fatal(c)
	}
	if c := candidates("a.tar.gz", 1); c[1] != "a.tar_1.gz" {
		t.Fatal(c)
	}
}
