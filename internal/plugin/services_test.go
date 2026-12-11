package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// loadService loads a plugin of the plugins directory with its API address
// replaced by a test server.
func loadService(t *testing.T, id, api string, h http.Handler) *Plugin {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	src, err := os.ReadFile("../../plugins/" + id + ".js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), api) {
		t.Fatalf("%s does not use %s", id, api)
	}
	return loadOne(t, strings.ReplaceAll(string(src), api, srv.URL))
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func TestDebridLink(t *testing.T) {
	p := loadService(t, "debridlink", "https://debrid-link.com/api/v2", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer K" {
			reply(w, 401, map[string]any{"success": false, "error": "badToken"})
			return
		}
		switch r.URL.Path {
		case "/downloader/add":
			r.ParseForm()
			switch u := r.PostForm.Get("url"); {
			case u == "https://h/folder":
				reply(w, 200, map[string]any{"success": true, "value": []any{map[string]any{"downloadUrl": "a"}, map[string]any{"downloadUrl": "b"}}})
			case strings.HasPrefix(u, "https://h/err/"):
				reply(w, 400, map[string]any{"success": false, "error": strings.TrimPrefix(u, "https://h/err/")})
			default:
				reply(w, 200, map[string]any{"success": true, "value": map[string]any{"downloadUrl": "https://dl/f", "name": "f.mkv", "size": 1234}})
			}
		case "/account/infos":
			reply(w, 200, map[string]any{"success": true, "value": map[string]any{"accountType": 1, "premiumLeft": 86400 * 10}})
		case "/downloader/limits":
			reply(w, 200, map[string]any{"success": true, "value": map[string]any{
				"usagePercent":     map[string]any{"current": 12.5, "value": 100},
				"nextResetSeconds": map[string]any{"current": -1, "value": 3600},
				"hosters":          []any{map[string]any{"name": "rapid", "daySize": map[string]any{"current": 5368709120, "value": 21474836480}, "dayCount": map[string]any{"current": 3, "value": 0}}},
			}})
		}
	}))
	ctx := context.Background()
	acct := Account{"token": "K"}

	l, err := p.Unrestrict(ctx, "https://h/file", acct)
	if err != nil || l.URL != "https://dl/f" || l.Name != "f.mkv" || l.Size != 1234 {
		t.Fatalf("%+v %v", l, err)
	}
	_, err = p.Unrestrict(ctx, "https://h/folder", acct)
	wantKind(t, err, ErrUnsupported)
	for code, k := range map[string]Kind{"fileNotFound": ErrNotFound, "hostNotValid": ErrUnsupported, "maxData": ErrQuota,
		"maintenanceHost": ErrHostDown, "notDebrid": ErrTemporary, "floodDetected": ErrTemporary, "strange": ErrUnknown,
		"maxSimultaneousFilesHost": ErrTemporary, "serverNotAllowed": ErrAuth, "accountLocked": ErrAuth} {
		_, err = p.Unrestrict(ctx, "https://h/err/"+code, acct)
		wantKind(t, err, k)
	}
	_, err = p.Unrestrict(ctx, "https://h/file", Account{"token": "bad"})
	wantKind(t, err, ErrAuth)

	info, err := p.Account(ctx, acct)
	if err != nil || !info.Premium || info.Plan != "premium" || info.Expires == nil || len(info.Quotas) != 2 {
		t.Fatalf("%+v %v", info, err)
	}
	if q := info.Quotas[1]; q.Label != "rapid" || q.Used != 5 || q.Limit != 20 || q.Unit != "GB" || q.Period != "day" {
		t.Fatalf("quota %+v", q)
	}
	// daily, back to zero in an hour
	if q := info.Quotas[0]; q.Label != "Global" || q.Period != "day" || q.Reset == nil || time.Until(*q.Reset) < 59*time.Minute || time.Until(*q.Reset) > 61*time.Minute {
		t.Fatalf("quota %+v", q)
	}
}

// Real-Debrid: each limited host has its own period, its limit in
// gigabytes, links or bytes.
func TestRealDebridQuotas(t *testing.T) {
	p := loadService(t, "realdebrid", "https://api.real-debrid.com/rest/1.0", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user":
			reply(w, 200, map[string]any{"type": "premium", "expiration": "2027-01-07T02:11:07.000Z"})
		case "/traffic":
			reply(w, 200, map[string]any{
				"katfile.com":   map[string]any{"left": 0, "bytes": 5368709120, "links": 2, "limit": 30, "type": "gigabytes", "reset": "daily"},
				"scribd.com":    map[string]any{"left": 3, "bytes": 0, "links": 2, "limit": 5, "type": "links", "reset": "weekly"},
				"mediafire.com": map[string]any{"left": 0, "bytes": 0, "links": 0, "limit": 21474836480, "type": "bytes", "reset": "monthly"},
				"remaining":     0,
			})
		}
	}))
	info, err := p.Account(context.Background(), Account{"token": "K"})
	if err != nil || len(info.Quotas) != 3 {
		t.Fatalf("%+v %v", info, err)
	}
	got := map[string]Quota{}
	for _, q := range info.Quotas {
		got[q.Label] = q
	}
	if q := got["katfile.com"]; q.Period != "day" || q.Used != 5 || q.Limit != 30 || q.Unit != "GB" {
		t.Fatalf("katfile %+v", q)
	}
	if q := got["scribd.com"]; q.Period != "week" || q.Used != 2 || q.Unit != "links" {
		t.Fatalf("scribd %+v", q)
	}
	if q := got["mediafire.com"]; q.Period != "month" || q.Limit != 20 {
		t.Fatalf("mediafire %+v", q)
	}
}

func TestWorldDebrid(t *testing.T) {
	var issued, resolves atomic.Int32
	cloudflare := atomic.Bool{}
	p := loadService(t, "worlddebrid", "https://world-debrid.com/api/v1", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "JDownloader:53530" {
			reply(w, 400, map[string]any{"success": false, "error": "bad client"})
			return
		}
		if cloudflare.Load() {
			w.WriteHeader(403)
			io.WriteString(w, "<html><title>Just a moment...</title></html>")
			return
		}
		switch r.URL.Path {
		case "/auth/token":
			var b map[string]string
			json.NewDecoder(r.Body).Decode(&b)
			if r.Header.Get("Authorization") != "Bearer CLIENT" || b["link_token"] != "LINK" {
				reply(w, 401, map[string]any{"success": false, "error": "invalid link token"})
				return
			}
			n := issued.Add(1)
			reply(w, 200, map[string]any{"success": true, "data": map[string]any{"access_token": "T" + string(rune('0'+n)), "expires_in": 3600}})
		case "/links/resolve":
			resolves.Add(1)
			// the first token is refused once, as an expired one
			if r.Header.Get("Authorization") == "Bearer T1" {
				reply(w, 401, map[string]any{"success": false, "error": "token expired"})
				return
			}
			var b map[string]string
			json.NewDecoder(r.Body).Decode(&b)
			switch b["link"] {
			case "https://h/gone":
				reply(w, 400, map[string]any{"success": false, "error": "File not found"})
			case "https://h/nohost":
				reply(w, 400, map[string]any{"success": false, "error": "Host not supported"})
			case "https://h/hoster503":
				// its answer for a host it does not handle
				reply(w, 503, map[string]any{"success": false, "error": "Hoster temporarily unavailable"})
			case "https://h/hoster429":
				reply(w, 429, map[string]any{"success": false, "error": "Hoster temporarily unavailable"})
			case "https://h/429":
				reply(w, 429, map[string]any{"success": false, "error": "Too many requests"})
			case "https://h/500":
				reply(w, 500, map[string]any{"success": false, "error": "something broke"})
			default:
				reply(w, 200, map[string]any{"success": true, "data": map[string]any{"url": "https://dl/x", "filename": "x.zip", "size": nil}})
			}
		case "/account":
			reply(w, 200, map[string]any{"success": true, "data": map[string]any{"plan": "premium", "premium_until": "2027-03-01T00:00:00Z",
				"quota": map[string]any{"daily_gb_used": 2, "daily_gb_limit": 100, "monthly_gb_used": 40, "monthly_gb_limit": 1000}}})
		}
	}))
	ctx := context.Background()
	acct := Account{"link_token": "LINK", "client": "CLIENT"}

	l, err := p.Unrestrict(ctx, "https://h/file", acct)
	if err != nil || l.URL != "https://dl/x" || l.Name != "x.zip" || l.Size != 0 {
		t.Fatalf("%+v %v", l, err)
	}
	// the file is downloaded under the User-Agent of the API calls
	if l.Headers["User-Agent"] != "JDownloader:53530" {
		t.Fatalf("download headers %v", l.Headers)
	}
	if issued.Load() != 2 || resolves.Load() != 2 {
		t.Fatalf("tokens %d, resolves %d: the refused token must be renewed once", issued.Load(), resolves.Load())
	}
	// the token is reused
	p.Unrestrict(ctx, "https://h/file", acct)
	if issued.Load() != 2 {
		t.Fatalf("token not cached: %d issued", issued.Load())
	}
	_, err = p.Unrestrict(ctx, "https://h/gone", acct)
	wantKind(t, err, ErrNotFound)
	_, err = p.Unrestrict(ctx, "https://h/nohost", acct)
	wantKind(t, err, ErrUnsupported)
	_, err = p.Unrestrict(ctx, "https://h/hoster503", acct)
	wantKind(t, err, ErrHostDown)
	_, err = p.Unrestrict(ctx, "https://h/hoster429", acct)
	wantKind(t, err, ErrHostDown)
	_, err = p.Unrestrict(ctx, "https://h/429", acct)
	wantKind(t, err, ErrTemporary)
	_, err = p.Unrestrict(ctx, "https://h/500", acct)
	wantKind(t, err, ErrTemporary)
	_, err = p.Unrestrict(ctx, "https://h/file", Account{"link_token": "OTHER", "client": "CLIENT"})
	wantKind(t, err, ErrAuth)
	_, err = p.Unrestrict(ctx, "https://h/file", Account{"link_token": "LINK"})
	wantKind(t, err, ErrAuth)

	info, err := p.Account(ctx, acct)
	if err != nil || !info.Premium || info.Plan != "premium" || info.Expires == nil || len(info.Quotas) != 2 || info.Quotas[1].Used != 40 ||
		info.Quotas[0].Period != "day" || info.Quotas[1].Period != "month" {
		t.Fatalf("%+v %v", info, err)
	}

	// anti-bot page: temporary, not a refused account
	cloudflare.Store(true)
	_, err = p.Unrestrict(ctx, "https://h/file", Account{"link_token": "LINK2", "client": "CLIENT"})
	wantKind(t, err, ErrTemporary)
}

func TestDebridLinkTorrent(t *testing.T) {
	type file struct {
		ID, Name string
		Size     int64
		Pct      int
	}
	var mu sync.Mutex
	wait, status := true, 4
	files := []file{{"T1-1", "Show/e1.mkv", 5 << 20, 0}, {"T1-2", "Show/e1.nfo", 10, 0}}
	var unwanted string
	var removed []string
	view := func() map[string]any {
		fs := []any{}
		for _, f := range files {
			fs = append(fs, map[string]any{"id": f.ID, "name": f.Name, "size": f.Size, "downloadPercent": f.Pct, "downloadUrl": "https://seed1.debrid.link/dl/x/" + f.Name})
		}
		return map[string]any{"id": "T1", "name": "Show", "wait": wait, "status": status, "totalSize": 5<<20 + 10,
			"downloadPercent": 40, "downloadSpeed": 1000, "peersConnected": 7, "files": fs}
	}
	p := loadService(t, "debridlink", "https://debrid-link.com/api/v2", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/seedbox/add":
			r.ParseForm()
			if !strings.HasPrefix(r.PostForm.Get("url"), "magnet:") || r.PostForm.Get("wait") != "true" {
				reply(w, 400, map[string]any{"success": false, "error": "badArguments"})
				return
			}
			reply(w, 200, map[string]any{"success": true, "value": view()})
		case r.URL.Path == "/seedbox/list":
			if ids := r.URL.Query().Get("ids"); ids == "gone" {
				reply(w, 200, map[string]any{"success": true, "value": []any{}})
				return
			}
			reply(w, 200, map[string]any{"success": true, "value": []any{view(),
				map[string]any{"id": "OLD", "status": 100, "wait": false}, map[string]any{"id": "KEEP", "status": 100}},
				"pagination": map[string]any{"next": -1}})
		case r.URL.Path == "/seedbox/T1/config":
			r.ParseForm()
			unwanted, wait = r.PostForm.Get("files-unwanted"), false
			reply(w, 200, map[string]any{"success": true, "value": []any{}})
		case strings.HasSuffix(r.URL.Path, "/remove") && strings.HasPrefix(r.URL.Path, "/seedbox/"):
			removed = append(removed, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/seedbox/"), "/remove"))
			reply(w, 200, map[string]any{"success": true, "value": []any{}})
		case r.URL.Path == "/downloader/list":
			reply(w, 200, map[string]any{"success": true, "value": []any{}})
		default:
			reply(w, 404, map[string]any{"success": false, "error": "unknowR"})
		}
	}))
	ctx := context.Background()
	acct := Account{"token": "K"}
	if !p.HasTorrents() || !p.HasCleanup() {
		t.Fatal("no torrents or cleanup")
	}
	id, err := p.TorrentAdd(ctx, "magnet:?xt=urn:btih:abc", acct)
	if err != nil || id != "T1" {
		t.Fatalf("add %q %v", id, err)
	}
	tr, err := p.TorrentInfo(ctx, id, acct)
	if err != nil || tr.Status != TorrentSelect || len(tr.Files) != 2 || tr.Files[0].ID != "T1-1" || tr.Files[0].Path != "Show/e1.mkv" {
		t.Fatalf("select: %+v %v", tr, err)
	}
	if err := p.TorrentSelect(ctx, id, []string{"T1-1"}, acct); err != nil || unwanted != `["T1-2"]` {
		t.Fatalf("select %q %v", unwanted, err)
	}
	tr, err = p.TorrentInfo(ctx, id, acct)
	if err != nil || tr.Status != TorrentDownloading || tr.Progress != 40 || tr.Seeders != 7 {
		t.Fatalf("downloading: %+v %v", tr, err)
	}
	mu.Lock()
	status, files[0].Pct = 100, 100
	mu.Unlock()
	tr, err = p.TorrentInfo(ctx, id, acct)
	if err != nil || tr.Status != TorrentDone || len(tr.Links) != 1 || tr.Links[0].Name != "e1.mkv" {
		t.Fatalf("done: %+v %v", tr, err)
	}
	l, err := p.Unrestrict(ctx, tr.Links[0].URL, acct)
	if err != nil || l.URL != tr.Links[0].URL || l.Name != "" {
		t.Fatalf("seed link %+v %v", l, err)
	}
	_, err = p.TorrentInfo(ctx, "gone", acct)
	wantKind(t, err, ErrNotFound)
	if err := p.TorrentDelete(ctx, id, acct); err != nil {
		t.Fatal(err)
	}
	n, err := p.Cleanup(ctx, acct, []string{"KEEP"})
	if err != nil || n != 2 {
		t.Fatalf("cleanup %d %v", n, err)
	}
	if strings.Join(removed, " ") != "T1 T1,OLD" {
		t.Fatalf("removed %v", removed)
	}
}

// fastSleep shortens sleep() of the plugins for a test.
func fastSleep(t *testing.T) {
	old := maxSleep
	maxSleep = time.Millisecond
	t.Cleanup(func() { maxSleep = old })
}

func TestAllDebrid(t *testing.T) {
	fastSleep(t)
	var mu sync.Mutex
	code := 1
	var deleted []string
	history := 2
	adErr := func(w http.ResponseWriter, c string) {
		reply(w, 200, map[string]any{"status": "error", "error": map[string]any{"code": c, "message": "m"}})
	}
	ok := func(w http.ResponseWriter, d any) { reply(w, 200, map[string]any{"status": "success", "data": d}) }
	p := loadService(t, "alldebrid", "https://api.alldebrid.com", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer K" {
			adErr(w, "AUTH_BAD_APIKEY")
			return
		}
		r.ParseForm()
		switch r.URL.Path {
		case "/v4/link/unlock":
			switch l := r.PostForm.Get("link"); {
			case l == "https://h/delayed":
				ok(w, map[string]any{"filename": "d.mkv", "filesize": 9, "delayed": 7})
			case strings.HasPrefix(l, "https://h/err/"):
				adErr(w, strings.TrimPrefix(l, "https://h/err/"))
			default:
				ok(w, map[string]any{"link": "https://dl/f", "filename": "f.mkv", "filesize": 1234})
			}
		case "/v4/link/delayed":
			if r.PostForm.Get("id") != "7" {
				adErr(w, "DELAYED_INVALID_ID")
				return
			}
			ok(w, map[string]any{"status": 2, "time_left": 0, "link": "https://dl/d"})
		case "/v4/user":
			ok(w, map[string]any{"user": map[string]any{"isPremium": true, "isTrial": false, "premiumUntil": 1900000000}})
		case "/v4/magnet/upload":
			if !strings.HasPrefix(r.PostForm.Get("magnets[]"), "magnet:") {
				ok(w, map[string]any{"magnets": []any{map[string]any{"error": map[string]any{"code": "MAGNET_INVALID_URI"}}}})
				return
			}
			ok(w, map[string]any{"magnets": []any{map[string]any{"id": 42, "ready": false}}})
		case "/v4.1/magnet/status":
			if s := r.PostForm.Get("status"); s != "" {
				list := []any{}
				if s == "ready" {
					list = []any{map[string]any{"id": 42}, map[string]any{"id": 43}}
				}
				ok(w, map[string]any{"magnets": list})
				return
			}
			if r.PostForm.Get("id") != "42" {
				adErr(w, "MAGNET_INVALID_ID")
				return
			}
			ok(w, map[string]any{"magnets": []any{map[string]any{"id": 42, "filename": "Show", "size": 1000,
				"downloaded": 250, "statusCode": code, "status": "Error x", "seeders": 3, "downloadSpeed": 99}}})
		case "/v4/magnet/files":
			ok(w, map[string]any{"magnets": []any{map[string]any{"id": "42", "files": []any{
				map[string]any{"n": "Show", "e": []any{
					map[string]any{"n": "e1.mkv", "s": 5 << 20, "l": "https://alldebrid.com/f/1"},
					map[string]any{"n": "Sample", "e": []any{map[string]any{"n": "s.mkv", "s": 2 << 20, "l": "https://alldebrid.com/f/2"}}},
				}},
				map[string]any{"n": "info.nfo", "s": 10, "l": "https://alldebrid.com/f/3"},
			}}}})
		case "/v4/magnet/delete":
			deleted = append(deleted, r.PostForm.Get("id"))
			ok(w, map[string]any{"message": "deleted"})
		case "/v4/user/history":
			links := []any{}
			for i := 0; i < history; i++ {
				links = append(links, map[string]any{"link": "x"})
			}
			ok(w, map[string]any{"links": links})
		case "/v4/user/history/delete":
			history = 0
			ok(w, map[string]any{"message": "deleted"})
		default:
			reply(w, 404, map[string]any{"status": "error", "error": map[string]any{"code": "404"}})
		}
	}))
	ctx := context.Background()
	acct := Account{"token": "K"}

	l, err := p.Unrestrict(ctx, "https://h/file", acct)
	if err != nil || l.URL != "https://dl/f" || l.Name != "f.mkv" || l.Size != 1234 {
		t.Fatalf("%+v %v", l, err)
	}
	l, err = p.Unrestrict(ctx, "https://h/delayed", acct)
	if err != nil || l.URL != "https://dl/d" || l.Name != "d.mkv" {
		t.Fatalf("delayed %+v %v", l, err)
	}
	for c, k := range map[string]Kind{"LINK_DOWN": ErrNotFound, "LINK_HOST_NOT_SUPPORTED": ErrUnsupported, "NO_SERVER": ErrUnsupported,
		"LINK_HOST_LIMIT_REACHED": ErrQuota, "LINK_HOST_UNAVAILABLE": ErrHostDown, "LINK_HOST_FULL": ErrTemporary, "LINK_ERROR": ErrUnknown} {
		_, err = p.Unrestrict(ctx, "https://h/err/"+c, acct)
		wantKind(t, err, k)
	}
	_, err = p.Unrestrict(ctx, "https://h/file", Account{"token": "bad"})
	wantKind(t, err, ErrAuth)

	info, err := p.Account(ctx, acct)
	if err != nil || !info.Premium || info.Plan != "premium" || info.Expires == nil {
		t.Fatalf("%+v %v", info, err)
	}

	if !p.HasTorrents() || p.CanSelect() || !p.HasCleanup() {
		t.Fatal("torrents, no choice, cleanup expected")
	}
	_, err = p.TorrentAdd(ctx, "nope", acct)
	wantKind(t, err, ErrUnsupported)
	id, err := p.TorrentAdd(ctx, "magnet:?xt=urn:btih:abc", acct)
	if err != nil || id != "42" {
		t.Fatalf("add %q %v", id, err)
	}
	tr, err := p.TorrentInfo(ctx, id, acct)
	if err != nil || tr.Status != TorrentDownloading || tr.Progress != 25 || tr.Seeders != 3 || tr.Speed != 99 {
		t.Fatalf("downloading %+v %v", tr, err)
	}
	mu.Lock()
	code = 4
	mu.Unlock()
	tr, err = p.TorrentInfo(ctx, id, acct)
	if err != nil || tr.Status != TorrentDone || len(tr.Links) != 3 || tr.Links[1].Path != "Show/Sample/s.mkv" || tr.Links[1].Name != "s.mkv" {
		t.Fatalf("done %+v %v", tr, err)
	}
	mu.Lock()
	code = 7
	mu.Unlock()
	tr, err = p.TorrentInfo(ctx, id, acct)
	if err != nil || tr.Status != TorrentError || tr.Message != "AllDebrid: Error x" {
		t.Fatalf("error %+v %v", tr, err)
	}
	_, err = p.TorrentInfo(ctx, "9", acct)
	wantKind(t, err, ErrNotFound)
	n, err := p.Cleanup(ctx, acct, []string{"42"})
	if err != nil || n != 3 || strings.Join(deleted, " ") != "43" {
		t.Fatalf("cleanup %d %v %v", n, deleted, err)
	}
}

func TestPremiumize(t *testing.T) {
	var mu sync.Mutex
	status := "running"
	var deleted []string
	pmErr := func(w http.ResponseWriter, c string) {
		reply(w, 200, map[string]any{"status": "error", "code": c, "message": "m"})
	}
	p := loadService(t, "premiumize", "https://www.premiumize.me/api", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer K" {
			pmErr(w, "authentication_failed")
			return
		}
		r.ParseForm()
		switch r.URL.Path {
		case "/transfer/directdl":
			switch s := r.PostForm.Get("src"); {
			case s == "https://h/folder":
				reply(w, 200, map[string]any{"status": "success", "content": []any{map[string]any{"link": "a"}, map[string]any{"link": "b"}}})
			case strings.HasPrefix(s, "https://h/err/"):
				pmErr(w, strings.TrimPrefix(s, "https://h/err/"))
			default:
				reply(w, 200, map[string]any{"status": "success", "content": []any{map[string]any{"path": "Dir/f.mkv", "size": 1234, "link": "https://dl/f"}}})
			}
		case "/item/details":
			if r.Form.Get("id") != "F1" {
				pmErr(w, "not_found")
				return
			}
			reply(w, 200, map[string]any{"status": "success", "id": "F1", "name": "e1.mkv", "size": 77, "link": "https://cdn/e1"})
		case "/account/info":
			reply(w, 200, map[string]any{"status": "success", "premium_until": 1900000000, "limit_used": 0.42})
		case "/transfer/create":
			reply(w, 200, map[string]any{"status": "success", "id": "T1", "name": "Show"})
		case "/transfer/list":
			reply(w, 200, map[string]any{"status": "success", "transfers": []any{
				map[string]any{"id": "T1", "name": "Show", "status": status, "progress": 0.5, "message": "Downloading", "folder_id": "D1"},
				map[string]any{"id": "T2", "name": "Old", "status": "finished", "progress": 1, "folder_id": "ROOT", "file_id": "F9"},
				map[string]any{"id": "T3", "name": "Run", "status": "running"},
			}})
		case "/folder/list":
			switch r.Form.Get("id") {
			case "":
				reply(w, 200, map[string]any{"status": "success", "folder_id": "ROOT", "content": []any{}})
			case "D1":
				reply(w, 200, map[string]any{"status": "success", "folder_id": "D1", "content": []any{
					map[string]any{"id": "D2", "name": "Sub", "type": "folder"},
					map[string]any{"id": "F1", "name": "e1.mkv", "type": "file", "size": 5 << 20},
				}})
			case "D2":
				reply(w, 200, map[string]any{"status": "success", "folder_id": "D2", "content": []any{
					map[string]any{"id": "F2", "name": "e1.srt", "type": "file", "size": 100},
				}})
			}
		case "/item/delete", "/folder/delete", "/transfer/delete":
			deleted = append(deleted, r.URL.Path[1:]+"="+r.PostForm.Get("id"))
			reply(w, 200, map[string]any{"status": "success"})
		default:
			reply(w, 404, map[string]any{"status": "error", "code": "invalid_request"})
		}
	}))
	ctx := context.Background()
	acct := Account{"token": "K"}

	l, err := p.Unrestrict(ctx, "https://h/file", acct)
	if err != nil || l.URL != "https://dl/f" || l.Name != "f.mkv" || l.Size != 1234 {
		t.Fatalf("%+v %v", l, err)
	}
	_, err = p.Unrestrict(ctx, "https://h/folder", acct)
	wantKind(t, err, ErrUnsupported)
	for c, k := range map[string]Kind{"not_found": ErrNotFound, "service_unsupported": ErrUnsupported, "account_limit_reached": ErrQuota,
		"service_down": ErrHostDown, "transient_error": ErrTemporary, "semi_permanent_error": ErrUnknown} {
		_, err = p.Unrestrict(ctx, "https://h/err/"+c, acct)
		wantKind(t, err, k)
	}
	_, err = p.Unrestrict(ctx, "https://h/file", Account{"token": "bad"})
	wantKind(t, err, ErrAuth)
	info, err := p.Account(ctx, acct)
	if err != nil || !info.Premium || info.Expires == nil || len(info.Quotas) != 1 || info.Quotas[0].Used != 42 {
		t.Fatalf("%+v %v", info, err)
	}

	if !p.HasTorrents() || p.CanSelect() || !p.HasCleanup() {
		t.Fatal("torrents, no choice, cleanup expected")
	}
	id, err := p.TorrentAdd(ctx, "magnet:?xt=urn:btih:abc", acct)
	if err != nil || id != "T1" {
		t.Fatalf("add %q %v", id, err)
	}
	tr, err := p.TorrentInfo(ctx, id, acct)
	if err != nil || tr.Status != TorrentDownloading || tr.Progress != 50 {
		t.Fatalf("downloading %+v %v", tr, err)
	}
	mu.Lock()
	status = "finished"
	mu.Unlock()
	tr, err = p.TorrentInfo(ctx, id, acct)
	if err != nil || tr.Status != TorrentDone || len(tr.Links) != 2 || tr.Links[0].Path != "Sub/e1.srt" || tr.Links[1].URL != "https://www.premiumize.me/file?id=F1" {
		t.Fatalf("done %+v %v", tr, err)
	}
	l, err = p.Unrestrict(ctx, tr.Links[1].URL, acct)
	if err != nil || l.URL != "https://cdn/e1" || l.Name != "e1.mkv" {
		t.Fatalf("cloud file %+v %v", l, err)
	}
	_, err = p.TorrentInfo(ctx, "nope", acct)
	wantKind(t, err, ErrNotFound)
	// T1 kept, T2 a single file in the root (the root stays), T3 running
	n, err := p.Cleanup(ctx, acct, []string{"T1"})
	if err != nil || n != 1 || strings.Join(deleted, " ") != "item/delete=F9 transfer/delete=T2" {
		t.Fatalf("cleanup %d %v %v", n, deleted, err)
	}
	deleted = nil
	if err := p.TorrentDelete(ctx, "T1", acct); err != nil || strings.Join(deleted, " ") != "folder/delete=D1 transfer/delete=T1" {
		t.Fatalf("delete %v %v", deleted, err)
	}
}

func TestTorBox(t *testing.T) {
	fastSleep(t)
	var mu sync.Mutex
	state, present := "downloading", false
	webReady := false
	created := 0
	var deleted []string
	tbErr := func(w http.ResponseWriter, status int, c string) {
		reply(w, status, map[string]any{"success": false, "error": c, "detail": "d", "data": nil})
	}
	ok := func(w http.ResponseWriter, d any) { reply(w, 200, map[string]any{"success": true, "data": d}) }
	web := func() map[string]any {
		return map[string]any{"id": 5, "original_url": "https://h/file", "download_state": "downloading", "progress": 0.3,
			"download_present": webReady, "download_finished": webReady,
			"files": []any{map[string]any{"id": 0, "name": "Dir/f.mkv", "short_name": "f.mkv", "size": 1234}}}
	}
	p := loadService(t, "torbox", "https://api.torbox.app/v1/api", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		q := r.URL.Query()
		if strings.HasSuffix(r.URL.Path, "/requestdl") {
			if q.Get("token") != "K" || r.Header.Get("Authorization") != "" {
				tbErr(w, 401, "BAD_TOKEN")
				return
			}
			ok(w, "https://cdn"+r.URL.Path+"/"+q.Get("torrent_id")+q.Get("web_id")+"/"+q.Get("file_id"))
			return
		}
		if r.Header.Get("Authorization") != "Bearer K" {
			tbErr(w, 401, "BAD_TOKEN")
			return
		}
		switch r.URL.Path {
		case "/webdl/createwebdownload":
			r.ParseForm()
			if l := r.PostForm.Get("link"); strings.HasPrefix(l, "https://h/err/") {
				c := strings.TrimPrefix(l, "https://h/err/")
				st := map[string]int{"UNSUPPORTED_SITE": 400, "ACTIVE_LIMIT": 429, "LINK_OFFLINE": 503}[c]
				tbErr(w, st, c)
				return
			}
			created++
			ok(w, map[string]any{"webdownload_id": 5, "hash": "h"})
		case "/webdl/mylist":
			if q.Get("id") != "" {
				if created == 0 || q.Get("id") != "5" {
					tbErr(w, 404, "ITEM_NOT_FOUND")
					return
				}
				ok(w, web())
				return
			}
			list := []any{}
			if created > 0 {
				list = append(list, web())
			}
			ok(w, list)
		case "/user/me":
			ok(w, map[string]any{"plan": 2, "premium_expires_at": "2030-01-01T00:00:00Z"})
		case "/torrents/createtorrent":
			r.ParseForm()
			if !strings.HasPrefix(r.PostForm.Get("magnet"), "magnet:") || r.PostForm.Get("seed") != "3" {
				tbErr(w, 400, "BOZO_TORRENT")
				return
			}
			ok(w, map[string]any{"torrent_id": 9, "hash": "h"})
		case "/torrents/mylist":
			tor := map[string]any{"id": 9, "name": "Show", "size": 1000, "download_state": state, "progress": 0.25,
				"download_speed": 50, "seeds": 4, "download_present": present, "download_finished": present,
				"files": []any{map[string]any{"id": 0, "name": "Show/e1.mkv", "short_name": "e1.mkv", "size": 5 << 20},
					map[string]any{"id": 1, "name": "Show/e1.nfo", "short_name": "e1.nfo", "size": 10}}}
			if id := q.Get("id"); id != "" {
				if id != "9" {
					tbErr(w, 404, "ITEM_NOT_FOUND")
					return
				}
				ok(w, tor)
				return
			}
			ok(w, []any{tor, map[string]any{"id": 8, "download_present": true, "download_finished": true}})
		case "/torrents/controltorrent", "/webdl/controlwebdownload":
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)
			deleted = append(deleted, fmt.Sprintf("%s=%v", strings.Split(r.URL.Path, "/")[1], b["torrent_id"]))
			if b["webdl_id"] != nil {
				deleted[len(deleted)-1] = fmt.Sprintf("webdl=%v", b["webdl_id"])
			}
			ok(w, nil)
		default:
			tbErr(w, 404, "ENDPOINT_NOT_FOUND")
		}
	}))
	ctx := context.Background()
	acct := Account{"token": "K"}

	// not in the cache: created, then prepared by TorBox
	_, err := p.Unrestrict(ctx, "https://h/file", acct)
	wantKind(t, err, ErrTemporary)
	_, err = p.Unrestrict(ctx, "https://h/file", acct)
	wantKind(t, err, ErrTemporary)
	if created != 1 {
		t.Fatalf("created %d times", created)
	}
	mu.Lock()
	webReady = true
	mu.Unlock()
	l, err := p.Unrestrict(ctx, "https://h/file", acct)
	if err != nil || l.URL != "https://cdn/webdl/requestdl/5/0" || l.Name != "f.mkv" || l.Size != 1234 {
		t.Fatalf("%+v %v", l, err)
	}
	for c, k := range map[string]Kind{"UNSUPPORTED_SITE": ErrUnsupported, "ACTIVE_LIMIT": ErrQuota, "LINK_OFFLINE": ErrHostDown} {
		_, err = p.Unrestrict(ctx, "https://h/err/"+c, acct)
		wantKind(t, err, k)
	}
	_, err = p.Unrestrict(ctx, "https://h/file2", Account{"token": "bad"})
	wantKind(t, err, ErrAuth)
	info, err := p.Account(ctx, acct)
	if err != nil || !info.Premium || info.Plan != "pro" || info.Expires == nil {
		t.Fatalf("%+v %v", info, err)
	}

	if !p.HasTorrents() || p.CanSelect() || !p.HasCleanup() {
		t.Fatal("torrents, no choice, cleanup expected")
	}
	id, err := p.TorrentAdd(ctx, "magnet:?xt=urn:btih:abc", acct)
	if err != nil || id != "9" {
		t.Fatalf("add %q %v", id, err)
	}
	tr, err := p.TorrentInfo(ctx, id, acct)
	if err != nil || tr.Status != TorrentDownloading || tr.Progress != 25 || tr.Seeders != 4 {
		t.Fatalf("downloading %+v %v", tr, err)
	}
	mu.Lock()
	state = "metaDL"
	mu.Unlock()
	if tr, err = p.TorrentInfo(ctx, id, acct); err != nil || tr.Status != TorrentMetadata {
		t.Fatalf("metadata %+v %v", tr, err)
	}
	mu.Lock()
	state, present = "completed", true
	mu.Unlock()
	tr, err = p.TorrentInfo(ctx, id, acct)
	if err != nil || tr.Status != TorrentDone || len(tr.Links) != 2 || tr.Links[0].Path != "Show/e1.mkv" ||
		!strings.HasSuffix(tr.Links[0].URL, "/torrents/requestdl?torrent_id=9&file_id=0") {
		t.Fatalf("done %+v %v", tr, err)
	}
	if strings.Contains(tr.Links[0].URL, "K") {
		t.Fatalf("key in a link: %s", tr.Links[0].URL)
	}
	l, err = p.Unrestrict(ctx, tr.Links[0].URL, acct)
	if err != nil || l.URL != "https://cdn/torrents/requestdl/9/0" {
		t.Fatalf("torrent file %+v %v", l, err)
	}
	mu.Lock()
	state, present = "failed (uploading)", false
	mu.Unlock()
	if tr, err = p.TorrentInfo(ctx, id, acct); err != nil || tr.Status != TorrentError {
		t.Fatalf("error %+v %v", tr, err)
	}
	_, err = p.TorrentInfo(ctx, "3", acct)
	wantKind(t, err, ErrNotFound)
	n, err := p.Cleanup(ctx, acct, []string{"9"})
	if err != nil || n != 2 || strings.Join(deleted, " ") != "torrents=8 webdl=5" {
		t.Fatalf("cleanup %d %v %v", n, deleted, err)
	}
}

func TestOneFichier(t *testing.T) {
	subEnd, offer := "", "1"
	infoCalls, infoFlood := 0, false
	var gotURL []string
	var calls []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/dl/") {
			// the direct link: its headers only
			if r.Method != http.MethodHead {
				t.Errorf("direct link read with %s", r.Method)
			}
			switch r.URL.Path {
			case "/dl/gone00000":
				w.WriteHeader(404)
			case "/dl/plain":
				w.Header().Set("Content-Disposition", `attachment; filename="plain name.avi"`)
				w.Header().Set("Content-Length", "77")
			default:
				w.Header().Set("Content-Disposition", `attachment; filename="x.mkv"; filename*=UTF-8''f%C3%A9e.mkv`)
				w.Header().Set("Content-Length", "123456")
			}
			return
		}
		calls = append(calls, time.Now())
		if r.Header.Get("Authorization") != "Bearer K" {
			reply(w, 401, map[string]any{"status": "KO", "message": "Not authenticated #247"})
			return
		}
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		switch r.URL.Path {
		case "/download/get_token.cgi":
			u := fmt.Sprint(b["url"])
			gotURL = append(gotURL, u)
			id := strings.TrimPrefix(u, "https://1fichier.com/?")
			switch id {
			case "missing00":
				reply(w, 404, map[string]any{"status": "KO", "message": "Resource not found #469"})
			case "flood0000":
				reply(w, 403, map[string]any{"status": "KO", "message": "Flood detected: IP Locked #38"})
			case "busy00000":
				reply(w, 429, map[string]any{"status": "KO", "message": "Too many requests"})
			case "locked000":
				reply(w, 200, map[string]any{"status": "KO", "message": "Only 1 location allowed at a time #12"})
			case "secret000":
				reply(w, 403, map[string]any{"status": "KO", "message": "Invalid password. Resource not allowed #632"})
			case "acl000000":
				reply(w, 403, map[string]any{"status": "KO", "message": "Resource not allowed #631"})
			case "owner0000":
				reply(w, 403, map[string]any{"status": "KO", "message": "Owner locked #21"})
			case "nouser000":
				reply(w, 200, map[string]any{"status": "KO", "message": "No such user #33"})
			default:
				reply(w, 200, map[string]any{"status": "OK", "url": "http://" + r.Host + "/dl/" + id})
			}
		case "/user/info.cgi":
			infoCalls++
			if infoFlood {
				reply(w, 403, map[string]any{"status": "KO", "message": "Flood detected: IP Locked #38"})
				return
			}
			reply(w, 200, map[string]any{"status": "OK", "email": "a@b", "offer": offer, "subscription_end": subEnd})
		default:
			reply(w, 404, map[string]any{"status": "KO", "message": "Unknown"})
		}
	}))
	t.Cleanup(srv.Close)
	src, err := os.ReadFile("../../plugins/onefichier.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	for _, x := range []string{"https://api.1fichier.com/v1", "const GAP = 3000;"} {
		if !strings.Contains(s, x) {
			t.Fatalf("onefichier.js has no %q", x)
		}
	}
	s = strings.ReplaceAll(s, "https://api.1fichier.com/v1", srv.URL)
	s = strings.ReplaceAll(s, "const GAP = 3000;", "const GAP = 200;")
	p := loadOne(t, s)
	ctx := context.Background()
	acct := Account{"token": "K"}

	for u, want := range map[string]bool{
		"https://1fichier.com/?abc12def34":                true,
		"https://www.1fichier.com/?abc12def34&af=12345":   true,
		"http://1fichier.com/?ABC12DEF34#x":               true,
		"https://1fichier.com/dir/abc":                    false,
		"https://desfichiers.net/?abc12def34":             true,
		"https://www.megadl.fr/?abc12def34&af=1":          true,
		"https://1fichier.com/?abc1":                      false,
		"https://evil.example/?https://1fichier.com/?abc": false,
		"https://1fichier.com.evil.example/?abc12def34":   false,
		"https://rapidgator.net/file/abc":                 false,
	} {
		if got, _ := p.Supports(ctx, u); got != want {
			t.Errorf("supports %s = %v", u, got)
		}
	}

	// the referral parameter is left out; the name comes from filename*=
	l, err := p.Unrestrict(ctx, "https://www.1fichier.com/?abc12def34&af=12345", acct)
	if err != nil || !strings.HasSuffix(l.URL, "/dl/abc12def34") || l.Name != "f\u00e9e.mkv" || l.Size != 123456 {
		t.Fatalf("%+v %v", l, err)
	}
	if gotURL[0] != "https://1fichier.com/?abc12def34" {
		t.Fatalf("asked for %q", gotURL[0])
	}
	l, err = p.Unrestrict(ctx, "https://1fichier.com/?plain", acct)
	if err != nil || l.Name != "plain name.avi" || l.Size != 77 {
		t.Fatalf("%+v %v", l, err)
	}
	for id, k := range map[string]Kind{"missing00": ErrNotFound, "flood0000": ErrTemporary, "busy00000": ErrTemporary, "gone00000": ErrNotFound,
		"locked000": ErrTemporary, "secret000": ErrUnsupported, "acl000000": ErrUnsupported, "owner0000": ErrAuth, "nouser000": ErrAuth} {
		_, err = p.Unrestrict(ctx, "https://1fichier.com/?"+id, acct)
		wantKind(t, err, k)
	}
	_, err = p.Unrestrict(ctx, "https://1fichier.com/?abc12def34", Account{"token": "bad"})
	wantKind(t, err, ErrAuth)
	_, err = p.Unrestrict(ctx, "https://1fichier.com/?abc12def34", Account{})
	wantKind(t, err, ErrAuth)

	spaced := len(calls)

	// the end of the subscription is a time of Paris, winter or summer;
	// a new plugin each time, the answer being kept
	for end, want := range map[string]string{"2027-01-31 23:59:59": "2027-01-31T22:59:59Z", "2027-07-15 12:00:00": "2027-07-15T10:00:00Z"} {
		subEnd = end
		info, err := loadOne(t, s).Account(ctx, acct)
		if err != nil || info.Plan != "premium" || !info.Premium || info.Expires == nil || info.Expires.UTC().Format(time.RFC3339) != want {
			t.Fatalf("%s: %+v %v", end, info, err)
		}
	}
	subEnd, offer = "2020-01-01 00:00:00", "1"
	if info, err := loadOne(t, s).Account(ctx, acct); err != nil || info.Premium || info.Plan != "gratuit" {
		t.Fatalf("ended: %+v %v", info, err)
	}
	subEnd, offer = "", "0"
	if info, err := loadOne(t, s).Account(ctx, acct); err != nil || info.Premium || info.Plan != "gratuit" {
		t.Fatalf("free: %+v %v", info, err)
	}
	// kept 10 minutes; a flood lock without a kept answer is temporary
	subEnd, offer = "2027-01-31 23:59:59", "1"
	q := loadOne(t, s)
	n := infoCalls
	for i := 0; i < 3; i++ {
		if info, err := q.Account(ctx, acct); err != nil || !info.Premium {
			t.Fatalf("kept: %+v %v", info, err)
		}
	}
	if infoCalls != n+1 {
		t.Fatalf("user/info called %d times", infoCalls-n)
	}
	infoFlood = true
	_, err = loadOne(t, s).Account(ctx, acct)
	wantKind(t, err, ErrTemporary)
	infoFlood = false
	_, err = p.Account(ctx, Account{"token": "bad"})
	wantKind(t, err, ErrAuth)

	// the calls to the API are spaced out
	for i := 1; i < spaced; i++ {
		if d := calls[i].Sub(calls[i-1]); d < 190*time.Millisecond {
			t.Fatalf("calls %d and %d %v apart", i-1, i, d)
		}
	}
}
