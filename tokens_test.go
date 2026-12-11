package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/himred/wdd/internal/engine"
	"github.com/himred/wdd/internal/store"
)

// A user makes a token, adds downloads with it, then deletes it.
func TestAPIToken(t *testing.T) {
	ctx := context.Background()
	key := make([]byte, 32)
	rand.Read(key)
	sl, _ := store.NewSealer(key)
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"), sl)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	admin, _ := db.EnsureAdmin(ctx, "admin")
	h, _ := bcrypt.GenerateFromPassword([]byte("pw-admin"), bcrypt.MinCost)
	db.SetPassword(ctx, admin.ID, string(h))
	bob := &store.User{Name: "bob", Enabled: true}
	h, _ = bcrypt.GenerateFromPassword([]byte("pw-bob"), bcrypt.MinCost)
	if err := db.AddUser(ctx, bob, string(h)); err != nil {
		t.Fatal(err)
	}

	a := &app{db: db, admin: admin, events: newHub(), engine: engine.New(db, nil, 1)}
	mux := http.NewServeMux()
	a.routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// call sends a request with the cookies of jar (nil: none) and the
	// token tok ("" none)
	call := func(jar http.CookieJar, tok, method, path string, body any, out any) int {
		t.Helper()
		var b []byte
		if body != nil {
			b, _ = json.Marshal(body)
		}
		req, _ := http.NewRequest(method, srv.URL+path, bytes.NewReader(b))
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := (&http.Client{Jar: jar}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if out != nil {
			json.NewDecoder(resp.Body).Decode(out)
		}
		return resp.StatusCode
	}
	login := func(name string) http.CookieJar {
		jar, _ := cookiejar.New(nil)
		if st := call(jar, "", "POST", "/api/login", map[string]any{"name": name, "password": "pw-" + name}, nil); st != 200 {
			t.Fatalf("login %s: %d", name, st)
		}
		return jar
	}
	bj, aj := login("bob"), login("admin")

	var v tokenView
	if st := call(bj, "", "GET", "/api/token", nil, &v); st != 200 || v.Active {
		t.Fatalf("no token yet: %d %+v", st, v)
	}
	if st := call(aj, "", "POST", "/api/token", nil, nil); st != 403 {
		t.Fatalf("admin token: %d", st)
	}
	if st := call(bj, "", "POST", "/api/token", nil, &v); st != 201 || !v.Active || !strings.HasPrefix(v.Token, "wdd_") || v.CreatedAt == nil {
		t.Fatalf("make: %d %+v", st, v)
	}
	tok := v.Token
	if st := call(bj, "", "POST", "/api/token", nil, nil); st != 409 {
		t.Fatalf("second token: %d", st)
	}
	v = tokenView{}
	if st := call(bj, "", "GET", "/api/token", nil, &v); st != 200 || !v.Active || v.Token != "" {
		t.Fatalf("token shown again: %d %+v", st, v)
	}

	var res struct {
		Jobs []*store.Job `json:"jobs"`
	}
	if st := call(nil, tok, "POST", "/api/jobs", map[string]any{"url": "https://1fichier.com/?abc"}, &res); st != 201 || len(res.Jobs) != 1 || res.Jobs[0].UserID != bob.ID {
		t.Fatalf("add with token: %d %+v", st, res)
	}
	// nothing else with the token, nor with a wrong one
	if st := call(nil, tok, "GET", "/api/jobs", nil, nil); st != 401 {
		t.Fatalf("list with token: %d", st)
	}
	for _, bad := range []string{"wdd_nope", "x", tok + "x"} {
		if st := call(nil, bad, "POST", "/api/jobs", map[string]any{"url": "https://1fichier.com/?abc"}, nil); st != 401 {
			t.Fatalf("bad token %q: %d", bad, st)
		}
	}
	// a disabled user's token stops working
	bob.Enabled = false
	if err := db.UpdateUser(ctx, bob, ""); err != nil {
		t.Fatal(err)
	}
	if st := call(nil, tok, "POST", "/api/jobs", map[string]any{"url": "https://1fichier.com/?abc"}, nil); st != 401 {
		t.Fatalf("disabled user: %d", st)
	}
	bob.Enabled = true
	db.UpdateUser(ctx, bob, "")

	if st := call(bj, "", "DELETE", "/api/token", nil, nil); st != 204 {
		t.Fatalf("delete: %d", st)
	}
	if st := call(nil, tok, "POST", "/api/jobs", map[string]any{"url": "https://1fichier.com/?abc"}, nil); st != 401 {
		t.Fatalf("deleted token: %d", st)
	}
	if st := call(bj, "", "POST", "/api/token", nil, &v); st != 201 || v.Token == tok {
		t.Fatalf("new token: %d %+v", st, v)
	}

	// downloading with his browser, bob has no token: his own stops working
	// and he cannot make one
	tok = v.Token
	if err := db.EnsureDirect(ctx, admin.ID, "Direct Download"); err != nil {
		t.Fatal(err)
	}
	ds, _ := db.DestinationsByKind(ctx, "direct")
	bob.DestinationID = ds[0].ID
	if err := db.UpdateUser(ctx, bob, ""); err != nil {
		t.Fatal(err)
	}
	if st := call(nil, tok, "POST", "/api/jobs", map[string]any{"url": "https://1fichier.com/?abc"}, nil); st != 403 {
		t.Fatalf("token of a direct user: %d", st)
	}
	call(bj, "", "DELETE", "/api/token", nil, nil)
	if st := call(bj, "", "POST", "/api/token", nil, nil); st != 403 {
		t.Fatalf("token made by a direct user: %d", st)
	}
	var m struct {
		Direct bool `json:"direct"`
	}
	if st := call(bj, "", "GET", "/api/me", nil, &m); st != 200 || !m.Direct {
		t.Fatalf("me of a direct user: %d %+v", st, m)
	}
	// a link sent from his page still works
	if st := call(bj, "", "POST", "/api/jobs", map[string]any{"url": "https://1fichier.com/?abd"}, nil); st != 201 {
		t.Fatalf("add from the page: %d", st)
	}
	// the same link again, still on its way: not queued twice
	var again struct {
		Jobs   []*store.Job `json:"jobs"`
		Active []string     `json:"active"`
	}
	if st := call(bj, "", "POST", "/api/jobs", map[string]any{"url": "https://1fichier.com/?abd"}, &again); st != 400 || len(again.Jobs) != 0 || len(again.Active) != 1 {
		t.Fatalf("same link again: %d %+v", st, again)
	}
}
