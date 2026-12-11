package dest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/net/webdav"
)

// davServer serves dir in WebDAV for alice/pw under prefix; with nextcloud,
// it also takes chunked uploads like Nextcloud (an uploads folder whose
// .file is moved to the destination).
func davServer(t *testing.T, dir, prefix string, nextcloud bool, tlsSrv bool) *httptest.Server {
	files := &webdav.Handler{Prefix: prefix, FileSystem: webdav.Dir(dir), LockSystem: webdav.NewMemLS()}
	updir := t.TempDir()
	uploads := &webdav.Handler{Prefix: "/remote.php/dav/uploads/alice", FileSystem: webdav.Dir(updir), LockSystem: webdav.NewMemLS()}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "alice" || p != "pw" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if nextcloud && strings.HasPrefix(r.URL.Path, "/remote.php/dav/uploads/alice/") {
			if r.Method == "MOVE" && strings.HasSuffix(r.URL.Path, "/.file") {
				folder := filepath.Join(updir, filepath.FromSlash(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/remote.php/dav/uploads/alice/"), "/.file")))
				ents, _ := os.ReadDir(folder)
				names := []string{}
				for _, e := range ents {
					names = append(names, e.Name())
				}
				sort.Strings(names)
				var all bytes.Buffer
				for _, n := range names {
					b, _ := os.ReadFile(filepath.Join(folder, n))
					all.Write(b)
				}
				du, _ := url.Parse(r.Header.Get("Destination"))
				target := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(du.Path, prefix)))
				os.WriteFile(target, all.Bytes(), 0o644)
				w.WriteHeader(http.StatusCreated)
				return
			}
			uploads.ServeHTTP(w, r)
			return
		}
		files.ServeHTTP(w, r)
	})
	if tlsSrv {
		s := httptest.NewTLSServer(h)
		t.Cleanup(s.Close)
		return s
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s
}

func davPut(t *testing.T, d *WebDAV, name, tmp, data string, overwrite bool, size int64) string {
	t.Helper()
	ctx := context.Background()
	u, err := d.Begin(ctx, name, tmp)
	if err != nil {
		t.Fatal(err)
	}
	if size >= 0 {
		u.(Sizer).SetSize(size)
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

func TestWebDAVPlain(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srv := davServer(t, dir, "/dav", false, false)
	cfg := WebDAVConfig{URL: srv.URL + "/dav", User: "alice", Password: "pw", Dir: "dl/in"}
	if err := WebDAVCheck(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	bad := cfg
	bad.Password = "no"
	if err := WebDAVCheck(ctx, bad); err == nil {
		t.Fatal("bad password accepted")
	}
	b, _ := json.Marshal(cfg)
	dd, err := New(KindWebDAV, b)
	if err != nil {
		t.Fatal(err)
	}
	d := dd.(*WebDAV)
	if d.uploads != nil {
		t.Fatal("not a Nextcloud")
	}
	if p := davPut(t, d, "f.txt", ".down-a", "one", false, 3); !strings.HasSuffix(p, "/dl/in/f.txt") {
		t.Fatal(p)
	}
	if p := davPut(t, d, "f.txt", ".down-a", "two", false, -1); !strings.HasSuffix(p, "/f_1.txt") {
		t.Fatal(p)
	}
	davPut(t, d, "f.txt", ".down-a", "three!", true, 6)
	if b, _ := os.ReadFile(filepath.Join(dir, "dl/in/f.txt")); string(b) != "three!" {
		t.Fatalf("overwrite: %q", b)
	}
	if e, err := d.Stat(ctx, "f.txt"); err != nil || e.Size != 6 || e.Dir {
		t.Fatalf("stat %+v %v", e, err)
	}
	if _, err := d.Stat(ctx, "nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat missing: %v", err)
	}
	if st := d.Status(ctx); !st.Online {
		t.Fatalf("status %+v", st)
	}
	// a plain server cannot resume: a cut upload starts again from 0
	u, _ := d.Begin(ctx, "g.bin", ".down-g")
	u.WriteAt([]byte("partial"), 0)
	u.Abort()
	u, _ = d.Begin(ctx, "g.bin", ".down-g")
	if u.Offset() != 0 {
		t.Fatalf("offset %d", u.Offset())
	}
	u.Remove()
	if _, err := d.Stat(ctx, ".down-g"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("temp left: %v", err)
	}
	ents, err := d.List(ctx, ".")
	if err != nil || len(ents) != 2 {
		t.Fatalf("list %+v %v", ents, err)
	}
	tr, _ := d.OpenTree(ctx)
	if err := tr.MkdirAll("sub/x"); err != nil {
		t.Fatal(err)
	}
	if err := tr.Move("f.txt", "f_1.txt"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("move onto a file: %v", err)
	}
	if err := tr.Move("f.txt", "sub/x/f.txt"); err != nil {
		t.Fatal(err)
	}
	if ents, _ := tr.List("sub/x"); len(ents) != 1 || ents[0].Name != "f.txt" {
		t.Fatalf("moved %+v", ents)
	}
	for _, n := range []string{"sub", "f_1.txt"} {
		if err := d.Remove(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Remove(ctx, "."); !errors.Is(err, ErrRoot) {
		t.Fatal(err)
	}
	if ents, _ := d.List(ctx, "."); len(ents) != 0 {
		t.Fatalf("left %+v", ents)
	}
}

func TestWebDAVNextcloud(t *testing.T) {
	old := ChunkSize
	ChunkSize = 4
	defer func() { ChunkSize = old }()
	ctx := context.Background()
	dir := t.TempDir()
	srv := davServer(t, dir, "/remote.php/dav/files/alice", true, false)
	cfg := WebDAVConfig{URL: srv.URL + "/remote.php/dav/files/alice/", User: "alice", Password: "pw", Dir: "dl"}
	d, err := newWebDAV(cfg)
	if err != nil || d.uploads == nil || !strings.HasSuffix(d.uploads.Path, "/remote.php/dav/uploads/alice/") {
		t.Fatalf("%v %v", d.uploads, err)
	}
	if p := davPut(t, d, "a.txt", ".down-n", "0123456789", false, 10); !strings.HasSuffix(p, "/dl/a.txt") {
		t.Fatal(p)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "dl/a.txt")); string(b) != "0123456789" {
		t.Fatalf("assembled %q", b)
	}
	// cut in the third chunk: the two complete ones are kept
	u, _ := d.Begin(ctx, "b.txt", ".down-r")
	u.(Sizer).SetSize(10)
	u.WriteAt([]byte("abcdefghi"), 0)
	u.Abort()
	u, _ = d.Begin(ctx, "b.txt", ".down-r")
	if u.Offset() != 8 {
		t.Fatalf("resume at %d", u.Offset())
	}
	u.(Sizer).SetSize(10)
	u.WriteAt([]byte("ij"), 8)
	if _, err := u.Finish(ctx, false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "dl/b.txt")); string(b) != "abcdefghij" {
		t.Fatalf("resumed %q", b)
	}
	// a server that ignores the resume: the chunks start again
	u, _ = d.Begin(ctx, "c.txt", ".down-c")
	u.WriteAt([]byte("abcdef"), 0)
	u.Abort()
	u, _ = d.Begin(ctx, "c.txt", ".down-c")
	if err := u.Truncate(0); err != nil {
		t.Fatal(err)
	}
	u.WriteAt([]byte("xyz"), 0)
	u.Finish(ctx, false)
	if b, _ := os.ReadFile(filepath.Join(dir, "dl/c.txt")); string(b) != "xyz" {
		t.Fatalf("restarted %q", b)
	}
}

func TestWebDAVCertificate(t *testing.T) {
	ctx := context.Background()
	srv := davServer(t, t.TempDir(), "/", false, true)
	cfg := WebDAVConfig{URL: srv.URL, User: "alice", Password: "pw"}
	err := WebDAVCheck(ctx, cfg)
	var ce *CertError
	if !errors.As(err, &ce) || len(ce.Fingerprint) != 64 {
		t.Fatalf("self-signed: %v", err)
	}
	if want := certFingerprint(srv.Certificate().Raw); ce.Fingerprint != want {
		t.Fatalf("fingerprint %s, want %s", ce.Fingerprint, want)
	}
	cfg.TLSFingerprint = ce.Fingerprint
	if err := WebDAVCheck(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	cfg.TLSFingerprint = strings.Repeat("0", 64)
	if err := WebDAVCheck(ctx, cfg); !errors.As(err, &ce) {
		t.Fatalf("other certificate: %v", err)
	}
	if (WebDAVConfig{Password: "pw"}).Public().Password != "" {
		t.Fatal("password shown")
	}
	if _, err := newWebDAV(WebDAVConfig{URL: "ftp://x", User: "u"}); !errors.Is(err, ErrWebDAVURL) {
		t.Fatal(err)
	}
}

// TestWebDAVServer runs against a real server: WDD_WEBDAV_TEST=url,user,password
func TestWebDAVServer(t *testing.T) {
	env := os.Getenv("WDD_WEBDAV_TEST")
	if env == "" {
		t.Skip("WDD_WEBDAV_TEST not set")
	}
	f := strings.SplitN(env, ",", 3)
	old := ChunkSize
	ChunkSize = 1 << 20
	defer func() { ChunkSize = old }()
	ctx := context.Background()
	cfg := WebDAVConfig{URL: f[0], User: f[1], Password: f[2], Dir: "wdd-test/in"}
	if err := WebDAVCheck(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	d, err := newWebDAV(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("chunked: %v", d.uploads != nil)
	data := bytes.Repeat([]byte("0123456789abcdef"), (3<<20+512<<10)/16)
	// cut after two chunks and a half, then resumed
	u, err := d.Begin(ctx, "big.bin", ".down-big")
	if err != nil {
		t.Fatal(err)
	}
	u.(Sizer).SetSize(int64(len(data)))
	if _, err := u.WriteAt(data[:5<<19], 0); err != nil {
		t.Fatal(err)
	}
	u.Abort()
	u, err = d.Begin(ctx, "big.bin", ".down-big")
	if err != nil {
		t.Fatal(err)
	}
	off := u.Offset()
	t.Logf("resume at %d", off)
	if d.uploads != nil && off != 2<<20 {
		t.Fatalf("resume at %d", off)
	}
	u.(Sizer).SetSize(int64(len(data)))
	if _, err := u.WriteAt(data[off:], off); err != nil {
		t.Fatal(err)
	}
	if _, err := u.Finish(ctx, false); err != nil {
		t.Fatal(err)
	}
	if e, err := d.Stat(ctx, "big.bin"); err != nil || e.Size != int64(len(data)) {
		t.Fatalf("stat %+v %v", e, err)
	}
	davPut(t, d, "big.bin", ".down-2", "x", false, -1)
	if _, err := d.Stat(ctx, "big_1.bin"); err != nil {
		t.Fatal(err)
	}
	davPut(t, d, "big.bin", ".down-3", "yy", true, 2)
	if e, _ := d.Stat(ctx, "big.bin"); e.Size != 2 {
		t.Fatalf("overwrite: %+v", e)
	}
	st := d.Status(ctx)
	t.Logf("status %+v", st)
	if !st.Online {
		t.Fatal(st.Error)
	}
	ents, _ := d.List(ctx, ".")
	t.Logf("list %+v", ents)
	tr, _ := d.OpenTree(ctx)
	if err := tr.Move("big.bin", "big_1.bin"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("move onto a file: %v", err)
	}
	if err := d.Remove(ctx, "."); !errors.Is(err, ErrRoot) {
		t.Fatal(err)
	}
	root, _ := newWebDAV(WebDAVConfig{URL: f[0], User: f[1], Password: f[2]})
	if err := root.Remove(ctx, "wdd-test"); err != nil {
		t.Fatal(err)
	}
}
