package unpack

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// testUnpacker serves dir, unpacking on, without the quiet time.
func testUnpacker(t *testing.T, dir string) *Unpacker {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	state := filepath.Join(dir, ".wdd")
	os.MkdirAll(state, 0o700)
	u := New(root, dir, filepath.Join(state, "unpack.json"), nil)
	u.enabled, u.Quiet = true, 0
	return u
}

// fixture copies a file of testdata into dir, under name.
func fixture(t *testing.T, dir, file, name string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", file))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// makeZip writes a zip of the given files (a name ending in "/" is a
// folder).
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

// tree lists the files under dir, the state aside, folders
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

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestArchiveOf(t *testing.T) {
	for _, c := range []struct{ in, first, kind string }{
		{"a/Film.zip", "a/Film.zip", "zip"},
		{"Film.rar", "Film.rar", "rar"},
		{"x/Film.part03.rar", "x/Film.part01.rar", "rar"},
		{"Film.part1.rar", "Film.part1.rar", "rar"},
		{"Film.PART12.RAR", "Film.PART01.RAR", "rar"},
		{"Film.r07", "Film.rar", "rar"},
		{"Film.R00", "Film.RAR", "rar"},
		{"Film.7z", "Film.7z", "7z"},
		{"Film.7z.002", "Film.7z.001", "7z"},
		{"Film.mkv", "", ""},
		{"Film.mkv.001", "", ""},
		{".down-123.rar", "", ""},
	} {
		first, kind, ok := archiveOf(c.in)
		if first != c.first || kind != c.kind || ok != (c.kind != "") {
			t.Errorf("archiveOf(%q) = %q %q %v, want %q %q", c.in, first, kind, ok, c.first, c.kind)
		}
	}
	for in, want := range map[string]string{"a/Film.part01.rar": "Film", "Film.7z.001": "Film", "Film.zip": "Film", "Film.rar": "Film"} {
		if got := archiveName(in); got != want {
			t.Errorf("archiveName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUnpackZip(t *testing.T) {
	dir := t.TempDir()
	u := testUnpacker(t, dir)
	makeZip(t, filepath.Join(dir, "dl/Show.zip"), map[string]string{
		"Show/": "", "Show/e1.mkv": "one", "Show/e2.mkv": "two", "../../evil.txt": "out", "/abs.txt": "abs"})
	final, err := u.unpack("dl/Show.zip", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if final != "dl/Show" {
		t.Errorf("final = %q", final)
	}
	// everything kept, nothing out of the folder, the archive removed
	if got, want := tree(t, dir), "dl/ dl/Show/ dl/Show/Show/ dl/Show/Show/e1.mkv dl/Show/Show/e2.mkv dl/Show/abs.txt dl/Show/evil.txt"; got != want {
		t.Errorf("tree:\n got %s\nwant %s", got, want)
	}
	if s := readFile(t, filepath.Join(dir, "dl/Show/Show/e2.mkv")); s != "two" {
		t.Errorf("e2.mkv = %q", s)
	}

	// one file: next to the archive, no folder; a name taken is kept
	makeZip(t, filepath.Join(dir, "One.zip"), map[string]string{"deep/inside/film.mkv": "film"})
	os.WriteFile(filepath.Join(dir, "film.mkv"), []byte("other"), 0o644)
	if final, err = u.unpack("One.zip", nil, nil); err != nil || final != "film_1.mkv" {
		t.Fatalf("one file: %q %v", final, err)
	}
	if s := readFile(t, filepath.Join(dir, "film_1.mkv")); s != "film" {
		t.Errorf("film_1.mkv = %q", s)
	}
	if _, err := os.Stat(filepath.Join(dir, "One.zip")); !errors.Is(err, os.ErrNotExist) {
		t.Error("One.zip not removed")
	}
}

func TestUnpackRar(t *testing.T) {
	dir := t.TempDir()
	u := testUnpacker(t, dir)

	// a volume missing: nothing done, the archive waits
	fixture(t, dir, "vol.part01.rar", "dl/vol.part01.rar")
	if _, err := u.unpack("dl/vol.part01.rar", nil, nil); !errors.Is(err, errIncomplete) {
		t.Fatalf("one volume of two: %v", err)
	}
	if got := tree(t, dir); got != "dl/ dl/vol.part01.rar" {
		t.Errorf("after a missing volume: %s", got)
	}
	fixture(t, dir, "vol.part02.rar", "dl/vol.part02.rar")
	final, err := u.unpack("dl/vol.part01.rar", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if final != "dl/test.txt" || tree(t, dir) != "dl/ dl/test.txt" {
		t.Errorf("final %q, tree %s", final, tree(t, dir))
	}
	if fi, _ := os.Stat(filepath.Join(dir, "dl/test.txt")); fi == nil || fi.Size() != 8895 {
		t.Errorf("test.txt: %v", fi)
	}

	fixture(t, dir, "single.rar", "single.rar")
	if final, err := u.unpack("single.rar", nil, nil); err != nil || final != "rar" || readFile(t, filepath.Join(dir, "rar")) == "" {
		t.Errorf("single.rar: %q %v", final, err)
	}
}

func TestUnpack7z(t *testing.T) {
	dir := t.TempDir()
	u := testUnpacker(t, dir)

	fixture(t, dir, "multi.7z", "multi.7z")
	os.Mkdir(filepath.Join(dir, "multi"), 0o755)
	final, err := u.unpack("multi.7z", nil, nil)
	if err != nil || final != "multi_1" {
		t.Fatalf("multi.7z: %q %v", final, err)
	}
	if got := tree(t, dir); got != "multi/ multi_1/ multi_1/a.bin multi_1/sub/ multi_1/sub/b.txt" {
		t.Errorf("tree %s", got)
	}
	if s := readFile(t, filepath.Join(dir, "multi_1/sub/b.txt")); s != "hello\n" {
		t.Errorf("b.txt = %q", s)
	}

	// volumes: the last one missing, then there
	fixture(t, dir, "split.7z.001", "split.7z.001")
	fixture(t, dir, "split.7z.002", "split.7z.002")
	if _, err := u.unpack("split.7z.001", nil, nil); !errors.Is(err, errIncomplete) {
		t.Fatalf("two volumes of three: %v", err)
	}
	fixture(t, dir, "split.7z.003", "split.7z.003")
	if final, err := u.unpack("split.7z.001", nil, nil); err != nil || final != "big.bin" {
		t.Fatalf("split.7z: %q %v", final, err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "big.bin")); fi == nil || fi.Size() != 40000 {
		t.Errorf("big.bin: %v", fi)
	}
	if got := tree(t, dir); strings.Contains(got, "split") {
		t.Errorf("volumes left: %s", got)
	}
}

func TestUnpackPassword(t *testing.T) {
	dir := t.TempDir()
	u := testUnpacker(t, dir)
	for _, f := range []string{"pass.zip", "pass.7z", "passhead.7z"} {
		fixture(t, dir, f, f)
		if _, err := u.unpack(f, nil, nil); !errors.Is(err, errPassword) {
			t.Errorf("%s: %v, want a password", f, err)
		}
	}
	// the archives stay, nothing else
	if got := tree(t, dir); got != "pass.7z pass.zip passhead.7z" {
		t.Errorf("tree %s", got)
	}
}

// TestUnpacker follows the files written: the archives are extracted, the
// other files left alone, and each step is told.
func TestUnpacker(t *testing.T) {
	dir := t.TempDir()
	u := testUnpacker(t, dir)
	// the archives written together wait for each other
	u.Quiet = 200 * time.Millisecond
	var mu sync.Mutex
	var events []string
	u.tell = func(e Event) {
		mu.Lock()
		events = append(events, strings.Join(e.Files, ",")+" "+e.State+" "+e.Error)
		mu.Unlock()
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { u.Run(stop); close(done) }()
	defer func() { close(stop); <-done }()

	written := func(name string, write func(p string)) {
		t.Helper()
		write(filepath.Join(dir, name))
		u.Written(name)
	}
	wait := func(n int) *Status {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			st := u.Status()
			if st.Waiting == 0 && st.Current == nil && st.Done+len(st.Failed) == n {
				return st
			}
			if time.Now().After(deadline) {
				t.Fatalf("unpacking does not end: %+v", st)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	written("a.zip", func(p string) { makeZip(t, p, map[string]string{"a1": "1", "a2": "2"}) })
	written("b.zip", func(p string) { makeZip(t, p, map[string]string{"b": "b"}) })
	written("c.mkv", func(p string) { os.WriteFile(p, []byte("c"), 0o644) })
	written("pass.zip", func(p string) { b, _ := os.ReadFile("testdata/pass.zip"); os.WriteFile(p, b, 0o644) })
	st := wait(3)
	if st.Done != 2 || len(st.Failed) != 1 || st.Failed[0].File != "pass.zip" || st.Failed[0].Error != "password protected" {
		t.Errorf("status %+v", st)
	}
	if got := tree(t, dir); got != "a/ a/a1 a/a2 b c.mkv pass.zip" {
		t.Errorf("tree %s", got)
	}

	// a volume missing: still waiting, never running, until it comes
	written("v/vol.part02.rar", func(p string) { fixture(t, dir, "vol.part02.rar", "v/vol.part02.rar") })
	wait(3)
	written("v/vol.part01.rar", func(p string) { fixture(t, dir, "vol.part01.rar", "v/vol.part01.rar") })
	wait(4)
	mu.Lock()
	got := strings.Join(events, "|")
	mu.Unlock()
	want := "a.zip waiting |b.zip waiting |pass.zip waiting |a.zip running |a.zip done |b.zip running |b.zip done |" +
		"pass.zip failed password protected|v/vol.part02.rar waiting |" +
		"v/vol.part01.rar,v/vol.part02.rar waiting |v/vol.part01.rar,v/vol.part02.rar running |v/vol.part01.rar,v/vol.part02.rar done "
	if got != want {
		t.Errorf("events:\n got %s\nwant %s", got, want)
	}

	// off: the archives written stay
	u.SetEnabled(false)
	written("f.zip", func(p string) { makeZip(t, p, map[string]string{"f": "f"}) })
	time.Sleep(50 * time.Millisecond)
	if st := u.Status(); st.Waiting != 0 || st.Done != 3 {
		t.Errorf("off: %+v", st)
	}

	// the setting and the failures survive a restart
	u2 := New(u.root, dir, u.file, nil)
	u2.Load()
	if u2.enabled || len(u2.failed) != 1 {
		t.Errorf("after load: enabled %v, failed %v", u2.enabled, u2.failed)
	}
}
