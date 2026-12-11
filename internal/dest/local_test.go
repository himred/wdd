package dest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLocal(t *testing.T) {
	ctx := context.Background()
	old := LocalRoot
	LocalRoot = t.TempDir()
	defer func() { LocalRoot = old }()

	d, err := New(KindLocal, json.RawMessage(`{"dir":"../a/./b"}`))
	if err != nil {
		t.Fatal(err)
	}
	l := d.(*Local)
	if want := filepath.Join(LocalRoot, "a", "b"); l.Dir() != want {
		t.Fatalf("dir = %s, want %s (never above the root)", l.Dir(), want)
	}
	write := func(name, data string, overwrite bool) string {
		t.Helper()
		u, err := l.Begin(ctx, name, ".down-x")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := u.WriteAt([]byte(data), u.Offset()); err != nil {
			t.Fatal(err)
		}
		p, err := u.Finish(ctx, overwrite)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := write("f.txt", "one", false); p != filepath.Join(l.Dir(), "f.txt") {
		t.Fatalf("path = %s", p)
	}
	if p := write("f.txt", "two", false); filepath.Base(p) != "f_1.txt" {
		t.Fatalf("second file = %s, want f_1.txt", p)
	}
	write("f.txt", "three", true)
	if b, _ := os.ReadFile(filepath.Join(l.Dir(), "f.txt")); string(b) != "three" {
		t.Fatalf("f.txt = %q, want replaced", b)
	}
	// a name that climbs stays inside
	write("../../escape.txt", "x", false)
	if _, err := os.Stat(filepath.Join(l.Dir(), "escape.txt")); err != nil {
		t.Fatalf("escape.txt not kept inside: %v", err)
	}

	st := l.Status(ctx)
	if !st.Online || st.Total <= 0 {
		t.Fatalf("status = %+v", st)
	}
	es, err := l.List(ctx, "")
	if err != nil || len(es) != 3 {
		t.Fatalf("list = %v, %v", es, err)
	}
	if e, err := l.Stat(ctx, "f_1.txt"); err != nil || e.Size != 3 {
		t.Fatalf("stat = %+v, %v", e, err)
	}
	if _, err := l.Stat(ctx, "none"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat of a missing file: %v", err)
	}

	tr, err := l.OpenTree(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.MkdirAll("Vus/2026"); err != nil {
		t.Fatal(err)
	}
	if err := tr.Move("f.txt", "Vus/2026/f.txt"); err != nil {
		t.Fatal(err)
	}
	if err := tr.Move("f_1.txt", "Vus/2026/f.txt"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("move onto a file: %v, want ErrExist", err)
	}
	if err := tr.Remove("/"); !errors.Is(err, ErrRoot) {
		t.Fatalf("remove of the root: %v", err)
	}
	if err := tr.Remove("Vus"); err != nil {
		t.Fatal(err)
	}
	tr.Close()

	// a symbolic link out of the directory is not followed
	os.Symlink(t.TempDir(), filepath.Join(l.Dir(), "out"))
	if _, err := l.Begin(ctx, "x", "out/.down-y"); err == nil {
		t.Fatal("wrote through a link out of the directory")
	}

	// no directory bound: offline, said so
	LocalRoot = filepath.Join(t.TempDir(), "none")
	if st := l.Status(ctx); st.Online || st.Error == "" {
		t.Fatalf("status without root = %+v", st)
	}
}
