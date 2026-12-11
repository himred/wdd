package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testArchiver serves dir, where alice and bob are archives; every move
// is a copy, as across two disks.
func testArchiver(t *testing.T, dir string) *archiver {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	state := filepath.Join(dir, ".wdd")
	os.MkdirAll(state, 0o700)
	a := newArchiver(&fsys{root: root, dir: dir, hidden: ".wdd"}, state)
	a.isArchive = func(n string) bool { return n == "alice" || n == "bob" }
	a.noRename = true
	return a
}

func put(t *testing.T, p, data string, mtime time.Time) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(p, mtime, mtime)
}

func waitIdle(t *testing.T, a *archiver) archiveStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := a.status()
		if st.Waiting == 0 && st.Current == nil {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("archiving does not end: %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestArchive(t *testing.T) {
	dir := t.TempDir()
	old := time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)
	put(t, filepath.Join(dir, "a.mkv"), "film a", old)
	put(t, filepath.Join(dir, "A trier", "b.mkv"), "film b", old)
	put(t, filepath.Join(dir, ".down-x"), "partial", old)
	put(t, filepath.Join(dir, "alice", "a.mkv"), "older a", old)
	put(t, filepath.Join(dir, "alice", partPrefix+"left.mkv"), "left by a crash", old)
	os.MkdirAll(filepath.Join(dir, "bob"), 0o755)
	os.MkdirAll(filepath.Join(dir, "plain"), 0o755)

	a := testArchiver(t, dir)
	if got := strings.Join(a.archives(), " "); got != "alice bob" {
		t.Fatalf("archives: %q", got)
	}
	a.load()
	if _, err := os.Stat(filepath.Join(dir, "alice", partPrefix+"left.mkv")); !os.IsNotExist(err) {
		t.Fatal("unfinished copy left in the archive")
	}

	if n, refused := a.add([]string{"a.mkv"}, "plain"); n != 0 || len(refused) != 1 {
		t.Fatalf("plain folder taken as an archive: %d %v", n, refused)
	}
	n, refused := a.add([]string{"a.mkv", "A trier/b.mkv", "a.mkv", ".down-x", "alice/a.mkv", "nope.mkv", "../x", "A trier"}, "alice")
	if n != 2 || len(refused) != 5 {
		t.Fatalf("queued %d, refused %v", n, refused)
	}
	// a folder of an archive, if it is there
	if _, refused := a.add([]string{"a.mkv"}, "alice/Films"); len(refused) != 1 {
		t.Fatalf("missing folder of an archive accepted: %v", refused)
	}
	if _, refused := a.add([]string{"a.mkv"}, "plain/x"); len(refused) != 1 {
		t.Fatalf("folder outside the archives accepted: %v", refused)
	}
	// the queue is on disk before anything moves
	var q []archiveItem
	b, _ := os.ReadFile(filepath.Join(dir, ".wdd", "archive.json"))
	if json.Unmarshal(b, &q) != nil || len(q) != 2 {
		t.Fatalf("queue on disk: %s", b)
	}

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { a.run(stop); close(done) }()
	st := waitIdle(t, a)
	close(stop)
	<-done
	if st.Done != 2 || len(st.Failed) != 0 {
		t.Fatalf("status %+v", st)
	}
	for p, want := range map[string]string{"alice/a.mkv": "older a", "alice/a_1.mkv": "film a", "alice/b.mkv": "film b"} {
		got, err := os.ReadFile(filepath.Join(dir, p))
		if err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", p, got, err)
		}
	}
	if fi, _ := os.Stat(filepath.Join(dir, "alice", "b.mkv")); !fi.ModTime().Equal(old) {
		t.Fatalf("time not kept: %v", fi.ModTime())
	}
	for _, p := range []string{"a.mkv", "A trier/b.mkv"} {
		if _, err := os.Stat(filepath.Join(dir, p)); !os.IsNotExist(err) {
			t.Fatalf("%s still there", p)
		}
	}
	b, _ = os.ReadFile(filepath.Join(dir, ".wdd", "archive.json"))
	if string(b) != "[]" && string(b) != "null" {
		t.Fatalf("queue on disk after: %s", b)
	}
}

func TestArchiveResumeAndCancel(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	put(t, filepath.Join(dir, "x.mkv"), "x", now)
	put(t, filepath.Join(dir, "y.mkv"), "y", now)
	put(t, filepath.Join(dir, "z.mkv"), "z", now)
	os.MkdirAll(filepath.Join(dir, "bob"), 0o755)

	a := testArchiver(t, dir)
	if n, _ := a.add([]string{"x.mkv", "y.mkv", "z.mkv"}, "bob"); n != 3 {
		t.Fatal("not queued")
	}
	if n := a.cancel([]string{"y.mkv"}); n != 1 {
		t.Fatalf("canceled %d", n)
	}

	// a new client finds the queue of the last one
	b := testArchiver(t, dir)
	b.load()
	if st := b.status(); st.Waiting != 2 || st.Pending[0].From != "x.mkv" || st.Pending[1].From != "z.mkv" {
		t.Fatalf("queue after a restart: %+v", st)
	}
	stop := make(chan struct{})
	go b.run(stop)
	defer close(stop)
	waitIdle(t, b)
	if _, err := os.Stat(filepath.Join(dir, "y.mkv")); err != nil {
		t.Fatal("canceled file moved")
	}
	if _, err := os.Stat(filepath.Join(dir, "bob", "z.mkv")); err != nil {
		t.Fatal("z not archived")
	}

	// the requests of the server
	reply, ok := b.archiveRequest("archive@wdd", []byte(`{"files":["y.mkv"],"to":"bob"}`))
	if !ok || !strings.Contains(string(reply), `"queued":1`) {
		t.Fatalf("archive@wdd: %s", reply)
	}
	waitIdle(t, b)
	reply, ok = b.archiveRequest("archive-status@wdd", nil)
	if !ok || !strings.Contains(string(reply), `"done":3`) || !strings.Contains(string(reply), `"archives":["bob"]`) {
		t.Fatalf("archive-status@wdd: %s", reply)
	}
	if _, ok := b.archiveRequest("other@wdd", nil); ok {
		t.Fatal("unknown request accepted")
	}
}

func TestArchiveSubfolder(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	put(t, filepath.Join(dir, "x.mkv"), "x", now)
	put(t, filepath.Join(dir, "bob", "Films", "y.mkv"), "y", now)
	os.MkdirAll(filepath.Join(dir, "bob", "Series"), 0o755)
	a := testArchiver(t, dir)
	// from the top, and from a folder of the archive to another
	if n, refused := a.add([]string{"x.mkv"}, "bob/Films"); n != 1 || len(refused) != 0 {
		t.Fatalf("%d %v", n, refused)
	}
	if n, refused := a.add([]string{"bob/Films/y.mkv"}, "bob/Series"); n != 1 || len(refused) != 0 {
		t.Fatalf("%d %v", n, refused)
	}
	// out of the archive
	put(t, filepath.Join(dir, "bob", "z.mkv"), "z", now)
	os.MkdirAll(filepath.Join(dir, "Vus"), 0o755)
	if n, refused := a.add([]string{"bob/z.mkv"}, "Vus"); n != 1 || len(refused) != 0 {
		t.Fatalf("%d %v", n, refused)
	}
	// back to the top
	put(t, filepath.Join(dir, "bob", "r.mkv"), "r", now)
	if n, refused := a.add([]string{"bob/r.mkv"}, ""); n != 1 || len(refused) != 0 {
		t.Fatalf("%d %v", n, refused)
	}
	if _, refused := a.add([]string{"x.mkv"}, ""); len(refused) != 1 {
		t.Fatalf("file into its own folder: %v", refused)
	}
	if _, refused := a.add([]string{"bob/Films/x.mkv"}, "bob/Films"); len(refused) != 1 {
		t.Fatalf("file into its own folder: %v", refused)
	}
	stop := make(chan struct{})
	go a.run(stop)
	defer close(stop)
	waitIdle(t, a)
	for _, p := range []string{"bob/Films/x.mkv", "bob/Series/y.mkv", "Vus/z.mkv", "r.mkv"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
}

func TestUnescapeMount(t *testing.T) {
	if got := unescapeMount(`/downloads/A\040trier`); got != "/downloads/A trier" {
		t.Fatalf("%q", got)
	}
}
