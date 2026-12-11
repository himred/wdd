package engine

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/himred/wdd/internal/plugin"
	"github.com/himred/wdd/internal/store"
	"github.com/himred/wdd/internal/torrent"
)

type testDebrid struct {
	db    *store.Store
	owner int64
	m     *plugin.Manager
}

func (d testDebrid) Accounts(ctx context.Context, userID int64) ([]*store.Account, error) {
	return d.db.UsableAccounts(ctx, userID)
}

func (d testDebrid) Account(ctx context.Context, id int64) (*store.Account, error) {
	return d.db.Account(ctx, d.owner, id)
}

func (d testDebrid) Plugin(id string) *plugin.Plugin { return d.m.Get(id) }

// torrentHarness gives the harness account a plugin that takes torrents: it
// downloads a torrent in two looks, its files are served by the harness.
func torrentHarness(t *testing.T) *harness {
	h := newHarness(t, 1<<20)
	dir := t.TempDir()
	src := fmt.Sprintf(`
exports.unrestrict = (url) => ({url: %q, name: url.split("/").pop() + ".mkv", size: %d});
const t = {}; let n = 0;
exports.torrentAdd = (m) => { n++; t[n] = {looks: 0, sel: null, bad: m.includes("dn=bad"), slow: m.includes("dn=slow")}; return "T" + n; };
exports.torrentInfo = (id) => {
  const x = t[id.slice(1)];
  if (!x) throw err.notFound("gone");
  if (x.bad) return {status: "error", message: "dead torrent"};
  if (x.sel === null) return {status: "select", name: "Show", size: 20000000, files: [
    {id: 1, path: "/Show/e1.mkv", size: 5000000}, {id: 2, path: "/Show/e1.nfo", size: 10},
    {id: 3, path: "/Show/e2.mkv", size: 5000000}]};
  x.looks++;
  if (x.looks < 4 || x.slow) return {status: "downloading", name: "Show", progress: 50, speed: 1000, seeders: 4};
  return {status: "done", name: "Show", progress: 100,
    links: x.sel.map((i) => ({url: "https://h/d/" + i, name: "/Show/e" + i + ".mkv", size: 5000000}))};
};
exports.torrentSelect = (id, files) => { t[id.slice(1)].sel = files; };
exports.torrentDelete = (id) => { delete t[id.slice(1)]; };
exports.cleanup = (acct, keep) => {
  let n = 0;
  for (const k of Object.keys(t)) if (!keep.torrents.includes("T" + k)) { delete t[k]; n++; }
  return n;
};
`, h.srv.URL+"/f", len(h.fs.data))
	if err := os.WriteFile(filepath.Join(dir, "fake.js"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	m := plugin.NewManager(dir)
	m.Reload()
	if m.Get("fake") == nil {
		t.Fatalf("plugin: %v", m.Infos())
	}
	h.eng.Debrid = testDebrid{h.db, h.user.ID, m}
	h.plugins = m
	h.eng.TorrentPoll, h.eng.torrentLook = 50*time.Millisecond, 10*time.Millisecond
	return h
}

func TestTorrent(t *testing.T) {
	h := torrentHarness(t)
	h.eng.TorrentConfig = func(context.Context) TorrentSettings {
		s := DefaultTorrentSettings()
		s.DeleteDone = true
		return s
	}
	ctx := context.Background()
	stop := h.run()
	defer stop()
	j, _ := h.db.CreateJob(ctx, h.user.ID, "magnet:?xt=urn:btih:c12fe1c06bba254a9dc9f519b335aa7c1367a88a", 0)
	h.eng.Wake()
	deadline := time.Now().Add(10 * time.Second)
	var jobs []*store.Job
	for time.Now().Before(deadline) {
		jobs, _ = h.db.Jobs(ctx, h.user.ID, 10)
		done := 0
		for _, k := range jobs {
			if k.State == store.StateDone {
				done++
			}
		}
		if done == 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := h.db.Job(ctx, j.ID); err != store.ErrNotFound {
		t.Fatalf("torrent job still there: %v", err)
	}
	if len(jobs) != 2 {
		t.Fatalf("jobs %d", len(jobs))
	}
	for _, k := range jobs {
		if k.State != store.StateDone || !k.Pinned || k.Plugin != "fake" || k.Attempts != 1 {
			t.Fatalf("file job %+v", k)
		}
	}
	for _, name := range []string{"1.mkv", "3.mkv"} {
		if _, ok := h.md.get(name); !ok {
			t.Fatalf("%s not written: %v", name, h.md.files)
		}
	}
	if len(h.eng.Torrents()) != 0 {
		t.Fatal("torrent state left in memory")
	}
	// both files downloaded: the torrent is removed from the service
	p := h.plugins.Get("fake")
	for i := 0; ; i++ {
		_, err := p.TorrentInfo(ctx, "T1", plugin.Account{})
		if err != nil {
			break
		}
		if i == 100 {
			t.Fatal("torrent not removed from the service")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTorrentKeptAndDisabled(t *testing.T) {
	h := torrentHarness(t)
	ctx := context.Background()
	var disabled atomic.Bool
	h.eng.TorrentConfig = func(context.Context) TorrentSettings {
		s := DefaultTorrentSettings()
		s.Enabled = !disabled.Load()
		return s
	}
	stop := h.run()
	defer stop()
	h.db.CreateJob(ctx, h.user.ID, "magnet:?xt=urn:btih:c12fe1c06bba254a9dc9f519b335aa7c1367a88a", 0)
	h.eng.Wake()
	deadline := time.Now().Add(10 * time.Second)
	for {
		jobs, _ := h.db.Jobs(ctx, h.user.ID, 10)
		if len(jobs) == 2 && final(jobs[0]) && final(jobs[1]) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("jobs %v", jobs)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// DeleteDone off: the torrent stays at the service
	time.Sleep(100 * time.Millisecond)
	if _, err := h.plugins.Get("fake").TorrentInfo(ctx, "T1", plugin.Account{}); err != nil {
		t.Fatalf("torrent removed: %v", err)
	}
	disabled.Store(true)
	j, _ := h.db.CreateJob(ctx, h.user.ID, "magnet:?xt=urn:btih:08ada5a7a6183aae1e09d831df6748d566095a10", 0)
	h.eng.Wake()
	j = h.wait(j.ID, final)
	if j.State != store.StateFailed || j.ErrorKind != "unsupported" {
		t.Fatalf("job %+v", j)
	}
}

func TestTorrentError(t *testing.T) {
	h := torrentHarness(t)
	stop := h.run()
	defer stop()
	j, _ := h.db.CreateJob(context.Background(), h.user.ID, "magnet:?xt=urn:btih:c12fe1c06bba254a9dc9f519b335aa7c1367a88a&dn=bad", 0)
	h.eng.Wake()
	j = h.wait(j.ID, final)
	if j.State != store.StateFailed || j.ErrorKind != "torrent" || j.ErrorMsg != "dead torrent" || j.RemoteID != "" {
		t.Fatalf("job %+v", j)
	}
}

func TestTorrentWithoutService(t *testing.T) {
	h := newHarness(t, 1<<10)
	stop := h.run()
	defer stop()
	j, _ := h.db.CreateJob(context.Background(), h.user.ID, "magnet:?xt=urn:btih:c12fe1c06bba254a9dc9f519b335aa7c1367a88a", 0)
	h.eng.Wake()
	j = h.wait(j.ID, final)
	if j.State != store.StateFailed || j.ErrorKind != "unsupported" {
		t.Fatalf("job %+v", j)
	}
}

// The account cleans the service after a download: every torrent goes but
// the one still downloading.
func TestCleanupAfterDownload(t *testing.T) {
	h := torrentHarness(t)
	ctx := context.Background()
	accts, _ := h.db.Accounts(ctx, h.user.ID, false)
	accts[0].Cleanup = true
	if err := h.db.UpdateAccount(ctx, accts[0]); err != nil {
		t.Fatal(err)
	}
	// the slow torrent must not hold the only slot of the user
	h.setMaxJobs(3)
	h.eng.TorrentPoll = time.Second
	stop := h.run()
	defer stop()
	p := h.plugins.Get("fake")
	h.db.CreateJob(ctx, h.user.ID, "magnet:?xt=urn:btih:08ada5a7a6183aae1e09d831df6748d566095a10&dn=slow", 0)
	h.eng.Wake()
	for i := 0; ; i++ {
		if _, err := p.TorrentInfo(ctx, "T1", plugin.Account{}); err == nil {
			break
		}
		if i == 200 {
			t.Fatal("slow torrent never added")
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.db.CreateJob(ctx, h.user.ID, "magnet:?xt=urn:btih:c12fe1c06bba254a9dc9f519b335aa7c1367a88a", 0)
	h.eng.Wake()
	// a postponed job waits for the next round of the engine (5 s at most)
	deadline := time.Now().Add(30 * time.Second)
	for {
		jobs, _ := h.db.Jobs(ctx, h.user.ID, 10)
		done := 0
		for _, k := range jobs {
			if k.State == store.StateDone {
				done++
			}
		}
		if done == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("files not downloaded: %v", jobs)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for {
		_, err := p.TorrentInfo(ctx, "T2", plugin.Account{})
		if err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("finished torrent not cleaned")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := p.TorrentInfo(ctx, "T1", plugin.Account{}); err != nil {
		t.Fatalf("torrent still downloading was cleaned: %v", err)
	}
}

func TestTorrentFileLink(t *testing.T) {
	info := "d6:lengthi1048576e4:name4:Show12:piece lengthi262144e6:pieces20:aaaaaaaaaaaaaaaaaaaae"
	file := "d8:announce30:udp://tracker.example.org:13374:info" + info + "e"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get_torrents/abc":
			w.Header().Set("Content-Type", "application/x-bittorrent")
			io.WriteString(w, file)
		case "/torrent/page":
			io.WriteString(w, "<html>a page</html>")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	saved := publicOnly
	publicOnly = func(string, string, syscall.RawConn) error { return nil }
	defer func() { publicOnly = saved }()

	for link, want := range map[string]bool{
		"https://x.org/get_torrents/abc": true, "https://x.org/a.TORRENT": true,
		"https://1fichier.com/?abc": false, "magnet:?xt=urn:btih:abc": false, "ftp://x/torrent": false,
	} {
		if torrentFileLink(link) != want {
			t.Errorf("torrentFileLink(%s) != %v", link, want)
		}
	}
	ctx := context.Background()
	if _, err := fetchTorrent(ctx, srv.URL+"/torrent/page"); err != errNotTorrent {
		t.Fatalf("page: %v", err)
	}
	if _, err := fetchTorrent(ctx, srv.URL+"/torrent/missing"); err == nil || err == errNotTorrent {
		t.Fatalf("missing: %v", err)
	}

	h := torrentHarness(t)
	stop := h.run()
	defer stop()
	j, _ := h.db.CreateJob(ctx, h.user.ID, srv.URL+"/get_torrents/abc", 0)
	h.eng.Wake()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		jobs, _ := h.db.Jobs(ctx, h.user.ID, 10)
		done := 0
		for _, k := range jobs {
			if k.State == store.StateDone {
				done++
			}
		}
		if done == 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := h.db.Job(ctx, j.ID); err != store.ErrNotFound {
		t.Fatalf("torrent job still there: %v", err)
	}
	for _, name := range []string{"1.mkv", "3.mkv"} {
		if _, ok := h.md.get(name); !ok {
			t.Fatalf("%s not written: %v", name, h.md.files)
		}
	}
}

func TestPublicOnly(t *testing.T) {
	for addr, ok := range map[string]bool{"8.8.8.8:443": true, "127.0.0.1:80": false, "192.168.1.1:80": false, "10.1.2.3:80": false, "[::1]:80": false, "169.254.1.1:80": false} {
		if (publicOnly("tcp", addr, nil) == nil) != ok {
			t.Errorf("%s: want %v", addr, ok)
		}
	}
}

func TestPickLinks(t *testing.T) {
	links := []plugin.Link{
		{URL: "https://h/1", Name: "e1.mkv", Path: "Show/e1.mkv", Size: 5 << 20},
		{URL: "https://h/2", Name: "s.mkv", Path: "Show/Sample/s.mkv", Size: 5 << 20},
		{URL: "https://h/3", Name: "e1.nfo", Path: "Show/e1.nfo", Size: 10},
		{URL: "https://h/4", Name: "e1.srt", Size: 100},
	}
	got := pickLinks(links, torrent.DefaultExtensions)
	if len(got) != 2 || got[0].URL != "https://h/1" || got[1].URL != "https://h/4" {
		t.Fatalf("picked %+v", got)
	}
	// nothing matches: the biggest file
	got = pickLinks([]plugin.Link{{URL: "https://h/a", Name: "a.bin", Size: 9}, {URL: "https://h/b", Name: "b.txt", Size: 99}}, torrent.DefaultExtensions)
	if len(got) != 1 || got[0].URL != "https://h/b" {
		t.Fatalf("fallback %+v", got)
	}
}
