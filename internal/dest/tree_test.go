package dest

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/pkg/sftp"
)

// pipeTree is a tree over an SFTP server in memory, serving dir.
func pipeTree(t *testing.T, dir string) Tree {
	t.Helper()
	cr, sw := io.Pipe()
	sr, cw := io.Pipe()
	srv, err := sftp.NewServer(struct {
		io.Reader
		io.WriteCloser
	}{sr, sw})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	cl, err := sftp.NewClientPipe(cr, cw)
	if err != nil {
		t.Fatal(err)
	}
	// closing the pipes ends both sides
	t.Cleanup(func() { cw.Close(); sw.Close(); cl.Close() })
	return &sftpTree{cl: cl, base: dir}
}

func TestSFTPTree(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.mkv"), []byte("a"), 0o644)
	os.WriteFile(filepath.Join(dir, "b.mkv"), []byte("bb"), 0o644)
	tr := pipeTree(t, dir)

	if err := tr.MkdirAll("Vus/2026"); err != nil {
		t.Fatal(err)
	}
	if err := tr.MkdirAll("Vus/2026"); err != nil {
		t.Fatalf("again: %v", err)
	}
	if err := tr.Move("a.mkv", "Vus/2026/a.mkv"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "a.mkv"), []byte("new"), 0o644)
	if err := tr.Move("a.mkv", "Vus/2026/a.mkv"); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("move over a file: %v", err)
	}
	if err := tr.Move("b.mkv", "../escape.mkv"); err != nil {
		t.Fatal(err)
	}
	// never above the directory: ../escape.mkv is escape.mkv in it
	if _, err := os.Stat(filepath.Join(dir, "escape.mkv")); err != nil {
		t.Fatalf("escape: %v", err)
	}
	es, err := tr.List("Vus/2026")
	if err != nil || len(es) != 1 || es[0].Name != "a.mkv" || es[0].Mtime == 0 {
		t.Fatalf("list %+v %v", es, err)
	}
	if _, err := tr.List("nothing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("list of a missing folder: %v", err)
	}
	if err := tr.Remove("Vus/2026/a.mkv"); err != nil {
		t.Fatal(err)
	}
	if err := tr.Move("", "x"); !errors.Is(err, ErrRoot) {
		t.Fatalf("move of the root: %v", err)
	}
}
