package main

import (
	"archive/zip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/himred/wdd/internal/unpack"
	"github.com/pkg/sftp"
)

// makeZip writes a zip of the given files.
func makeZip(t *testing.T, p string, files map[string]string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(files[n]))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

// tree lists the files under dir, the state of the client aside, folders
// with a trailing "/".
func tree(t *testing.T, dir string) string {
	t.Helper()
	var out []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		rel, _ := filepath.Rel(dir, p)
		switch {
		case rel == ".":
		case rel == ".wdd":
			return filepath.SkipDir
		case d.IsDir():
			out = append(out, rel+"/")
		default:
			out = append(out, rel)
		}
		return nil
	})
	return strings.Join(out, " ")
}

// TestUnpacker: a file renamed from its temporary name is one the server has
// written, an archive then extracted; a file renamed by hand is not one.
func TestUnpacker(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	os.MkdirAll(filepath.Join(dir, ".wdd"), 0o700)
	fs := &fsys{root: root, dir: dir, hidden: ".wdd"}
	u := newUnpacker(fs, filepath.Join(dir, ".wdd"))
	u.Quiet = 0
	u.SetEnabled(true)
	fs.written = u.Written
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { u.Run(stop); close(done) }()
	defer func() { close(stop); <-done }()

	makeZip(t, filepath.Join(dir, ".down-x"), map[string]string{"a1": "1", "a2": "2"})
	if err := fs.rename(".down-x", "a.zip"); err != nil {
		t.Fatal(err)
	}
	makeZip(t, filepath.Join(dir, "d.zip"), map[string]string{"d": "d"})
	fs.rename("d.zip", "e.zip")

	deadline := time.Now().Add(5 * time.Second)
	for st := u.Status(); st.Done != 1 || st.Waiting != 0 || st.Current != nil; st = u.Status() {
		if time.Now().After(deadline) {
			t.Fatalf("unpacking does not end: %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := tree(t, dir); got != "a/ a/a1 a/a2 e.zip" {
		t.Errorf("tree %s", got)
	}
	if len(u.outbox) != 3 || u.outbox[2].State != "done" {
		t.Errorf("events %+v", u.outbox)
	}

	// an extraction in progress is not listed
	os.Mkdir(filepath.Join(dir, unpack.Prefix+"x"), 0o755)
	l, err := fs.Filelist(sftp.NewRequest("List", "/"))
	if err != nil {
		t.Fatal(err)
	}
	fis := make([]os.FileInfo, 20)
	n, _ := l.ListAt(fis, 0)
	for _, fi := range fis[:n] {
		if strings.HasPrefix(fi.Name(), unpack.Prefix) {
			t.Errorf("listed: %s", fi.Name())
		}
	}
}
