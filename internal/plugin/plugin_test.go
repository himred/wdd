package plugin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writePlugin(t *testing.T, dir, id, src string) {
	t.Helper()
	f := filepath.Join(dir, id+".js")
	if err := os.WriteFile(f, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	// distinct mtime on each write, so Reload sees the change
	mt := time.Now().Add(time.Duration(len(src)) * time.Millisecond)
	if err := os.Chtimes(f, mt, mt); err != nil {
		t.Fatal(err)
	}
}

func loadOne(t *testing.T, src string) *Plugin {
	t.Helper()
	dir := t.TempDir()
	writePlugin(t, dir, "p", src)
	m := NewManager(dir)
	m.Reload()
	p := m.Get("p")
	if p == nil {
		t.Fatalf("not loaded: %v", m.Infos())
	}
	return p
}

func wantKind(t *testing.T, err error, k Kind) {
	t.Helper()
	var pe *Error
	if !errors.As(err, &pe) {
		t.Fatalf("error %v (%T), want *Error", err, err)
	}
	if pe.Kind != k {
		t.Fatalf("kind %q (%s), want %q", pe.Kind, pe.Msg, k)
	}
}

func TestLoadErrors(t *testing.T) {
	dir := t.TempDir()
	writePlugin(t, dir, "syntax", "exports.unrestrict = function( {")
	writePlugin(t, dir, "nofn", `exports.name = "x";`)
	writePlugin(t, dir, "notfn", `exports.unrestrict = 3;`)
	m := NewManager(dir)
	m.Reload()
	if len(m.List()) != 0 {
		t.Fatalf("broken plugins loaded: %v", m.Infos())
	}
	for _, in := range m.Infos() {
		if in.Error == "" {
			t.Errorf("%s: no load error", in.ID)
		}
	}
}

func TestReloadKeepsPreviousAndDrops(t *testing.T) {
	dir := t.TempDir()
	writePlugin(t, dir, "p", `exports.name = "v1"; exports.unrestrict = () => ({url: "http://a/b"});`)
	m := NewManager(dir)
	m.Reload()
	writePlugin(t, dir, "p", `exports.name = "v2"; exports.unrestrict = (`)
	m.Reload()
	if p := m.Get("p"); p == nil || p.Name != "v1" {
		t.Fatalf("previous version not kept: %+v", m.Infos())
	}
	if m.Infos()[0].Error == "" {
		t.Fatal("load error not reported")
	}
	writePlugin(t, dir, "p", `exports.name = "v3 ok"; exports.unrestrict = () => ({url: "http://a/b"});`)
	m.Reload()
	if p := m.Get("p"); p == nil || p.Name != "v3 ok" {
		t.Fatalf("new version not loaded: %+v", m.Infos())
	}
	os.Remove(filepath.Join(dir, "p.js"))
	m.Reload()
	if m.Get("p") != nil || len(m.Infos()) != 0 {
		t.Fatalf("deleted plugin still there: %+v", m.Infos())
	}
}

func TestTypedErrors(t *testing.T) {
	p := loadOne(t, `exports.unrestrict = function (url) {
		if (url === "q") throw err.quota("full");
		if (url === "a") throw err.auth("bad");
		if (url === "plain") throw new Error("boom");
		if (url === "str") throw "boom";
		if (url === "bad") return { url: "ftp://x" };
		return null;
	};`)
	ctx := context.Background()
	_, err := p.Unrestrict(ctx, "q", nil)
	wantKind(t, err, ErrQuota)
	if !strings.Contains(err.Error(), "full") {
		t.Errorf("message lost: %v", err)
	}
	_, err = p.Unrestrict(ctx, "a", nil)
	wantKind(t, err, ErrAuth)
	_, err = p.Unrestrict(ctx, "plain", nil)
	wantKind(t, err, ErrInternal)
	_, err = p.Unrestrict(ctx, "str", nil)
	wantKind(t, err, ErrInternal)
	_, err = p.Unrestrict(ctx, "bad", nil)
	wantKind(t, err, ErrInternal)
	_, err = p.Unrestrict(ctx, "null", nil)
	wantKind(t, err, ErrInternal)
}

func TestInterruptThenReusable(t *testing.T) {
	p := loadOne(t, `exports.unrestrict = function (url) {
		if (url === "loop") { for (;;) {} }
		return { url: "https://h/f", name: "f", size: 12 };
	};`)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	_, err := p.Unrestrict(ctx, "loop", nil)
	wantKind(t, err, ErrTemporary)
	if d := time.Since(t0); d > 2*time.Second {
		t.Fatalf("interrupt took %v", d)
	}
	l, err := p.Unrestrict(context.Background(), "ok", nil)
	if err != nil || l.URL != "https://h/f" || l.Size != 12 {
		t.Fatalf("plugin not reusable after interrupt: %+v %v", l, err)
	}
}

func TestHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/form":
			if r.Header.Get("Authorization") != "Bearer tok" || string(b) != "link=x%26y" ||
				r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
				w.WriteHeader(400)
				io.WriteString(w, `{"error":"bad request"}`)
				return
			}
			io.WriteString(w, `{"download":"https://d/f","filename":"f.bin","filesize":1234,"list":[1,2]}`)
		case "/json":
			io.WriteString(w, `{"got":`+string(b)+`,"q":"`+r.URL.Query().Get("a")+`"}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	p := loadOne(t, `exports.unrestrict = function (url, acct) {
		const r = http.post(url + "/form", { link: "x&y" }, { token: acct.token });
		if (r.status !== 200) throw err.unknown(r.body);
		if (!Array.isArray(r.json.list)) throw err.unknown("json arrays");
		const j = http.post(url + "/json", { n: 1 }, { json: true, query: { a: "b c" } });
		if (j.json.got.n !== 1 || j.json.q !== "b c") throw err.unknown(j.body);
		const nf = http.get(url + "/none");
		if (nf.status !== 404 || nf.json !== null) throw err.unknown("404");
		return { url: r.json.download, name: r.json.filename, size: r.json.filesize };
	};`)
	l, err := p.Unrestrict(context.Background(), srv.URL, Account{"token": "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if l.URL != "https://d/f" || l.Name != "f.bin" || l.Size != 1234 {
		t.Fatalf("link %+v", l)
	}
}

func TestHTTPNetworkErrorIsTemporary(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	u := srv.URL
	srv.Close() // nothing listens any more
	p := loadOne(t, `exports.unrestrict = function (url) { http.get(url); return { url: "http://x/y" }; };`)
	_, err := p.Unrestrict(context.Background(), u, nil)
	wantKind(t, err, ErrTemporary)
}

func TestAccount(t *testing.T) {
	p := loadOne(t, `exports.unrestrict = () => null;
	exports.account = (a) => ({ premium: true, plan: "premium", expires: "2027-01-02T03:04:05.000Z",
		quotas: [{ label: "h", used: 1.5, limit: 10, unit: "GB", period: "day", reset: 1800000000 },
			{ label: "k", used: 1, limit: 2, unit: "GB", period: "year", reset: "2027-01-02T00:00:00Z" }] });`)
	info, err := p.Account(context.Background(), Account{})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Premium || info.Expires == nil || info.Expires.Year() != 2027 || len(info.Quotas) != 2 || info.Quotas[0].Used != 1.5 {
		t.Fatalf("info %+v", info)
	}
	if q := info.Quotas[0]; q.Period != "day" || q.Reset == nil || q.Reset.Unix() != 1800000000 {
		t.Fatalf("quota %+v", q)
	}
	// an unknown period is dropped; an ISO reset is read
	if q := info.Quotas[1]; q.Period != "" || q.Reset == nil || q.Reset.Year() != 2027 {
		t.Fatalf("quota %+v", q)
	}
}

func TestFields(t *testing.T) {
	p := loadOne(t, `exports.unrestrict = function () {};`)
	if len(p.Fields) != 1 || p.Fields[0].Key != "token" || !p.Fields[0].Secret {
		t.Fatalf("default fields %+v", p.Fields)
	}
	p = loadOne(t, `exports.site = "https://x"; exports.unrestrict = function () {};
		exports.fields = [{key: "login", label: "Login"}, {key: "pass", secret: true, optional: true, url: "https://x/k"}];`)
	if p.Site != "https://x" || len(p.Fields) != 2 || p.Fields[1].Label != "pass" || !p.Fields[1].Optional || p.Fields[1].URL != "https://x/k" {
		t.Fatalf("fields %+v", p.Fields)
	}
	for _, bad := range []string{`[]`, `[{key: "A"}]`, `[{key: "a"}, {key: "a"}]`, `"token"`} {
		dir := t.TempDir()
		writePlugin(t, dir, "p", `exports.unrestrict = function () {}; exports.fields = `+bad+`;`)
		m := NewManager(dir)
		m.Reload()
		if m.Get("p") != nil {
			t.Fatalf("fields %s accepted", bad)
		}
	}
}

func TestTorrent(t *testing.T) {
	p := loadOne(t, `
exports.unrestrict = () => ({url: "http://a/b"});
let state = "select", picked = null;
exports.torrentAdd = (magnet, acct) => magnet.startsWith("magnet:") ? 42 : (() => { throw err.unsupported("no") })();
exports.torrentInfo = (id, acct) => {
  if (state === "select") return {status: "select", name: "T", size: 30, progress: 0,
    files: [{id: 1, path: "/a.mkv", size: 10}, {id: 2, path: "/b.nfo", size: 20}]};
  return {status: "done", progress: 100, speed: 5, seeders: 3,
    links: [{url: "https://h/d/1", name: "a.mkv", size: 10}]};
};
exports.torrentSelect = (id, files, acct) => { picked = files.join(","); state = "done"; };
`)
	ctx := context.Background()
	if !p.HasTorrents() {
		t.Fatal("HasTorrents false")
	}
	id, err := p.TorrentAdd(ctx, "magnet:?xt=urn:btih:x", Account{})
	if err != nil || id != "42" {
		t.Fatalf("add = %q %v", id, err)
	}
	if _, err := p.TorrentAdd(ctx, "http://x", Account{}); err == nil {
		t.Fatal("add accepted a bad link")
	}
	tr, err := p.TorrentInfo(ctx, id, Account{})
	if err != nil || tr.Status != TorrentSelect || len(tr.Files) != 2 || tr.Files[0].ID != "1" || tr.Size != 30 {
		t.Fatalf("info = %+v %v", tr, err)
	}
	if err := p.TorrentSelect(ctx, id, []string{"1"}, Account{}); err != nil {
		t.Fatal(err)
	}
	tr, err = p.TorrentInfo(ctx, id, Account{})
	if err != nil || tr.Status != TorrentDone || len(tr.Links) != 1 || tr.Links[0].Name != "a.mkv" || tr.Seeders != 3 {
		t.Fatalf("info = %+v %v", tr, err)
	}
	if err := p.TorrentDelete(ctx, id, Account{}); err != nil {
		t.Fatalf("delete without torrentDelete: %v", err)
	}

	dir := t.TempDir()
	writePlugin(t, dir, "half", `exports.unrestrict = () => ({url: "http://a/b"}); exports.torrentAdd = () => 1;`)
	writePlugin(t, dir, "badstatus", `exports.unrestrict = () => ({url: "http://a/b"});
exports.torrentAdd = () => 1; exports.torrentSelect = () => 1; exports.torrentInfo = () => ({status: "nope"});`)
	m := NewManager(dir)
	m.Reload()
	if m.Get("half") != nil {
		t.Fatal("a plugin with torrentAdd alone was loaded")
	}
	if _, err := m.Get("badstatus").TorrentInfo(ctx, "1", Account{}); err == nil {
		t.Fatal("unknown status accepted")
	}
}

func TestCleanup(t *testing.T) {
	p := loadOne(t, `
exports.unrestrict = () => ({url: "http://a/b"});
exports.cleanup = (acct, keep) => acct.token === "t" ? 3 + keep.torrents.length : 0;
`)
	if !p.HasCleanup() {
		t.Fatal("HasCleanup false")
	}
	n, err := p.Cleanup(context.Background(), Account{"token": "t"}, []string{"A", "B"})
	if err != nil || n != 5 {
		t.Fatalf("cleanup = %d %v", n, err)
	}
	if loadOne(t, `exports.unrestrict = () => ({url: "http://a/b"});`).HasCleanup() {
		t.Fatal("HasCleanup without cleanup")
	}
}
