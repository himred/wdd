package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/himred/wdd/internal/store"
)

// The browser keeps several logins and passes from one to another.
func TestAccountSelector(t *testing.T) {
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
	ids := map[string]int64{"admin": admin.ID}
	for _, n := range []string{"bob", "carol"} {
		u := &store.User{Name: n, Enabled: true}
		h, _ := bcrypt.GenerateFromPassword([]byte("pw-"+n), bcrypt.MinCost)
		if err := db.AddUser(ctx, u, string(h)); err != nil {
			t.Fatal(err)
		}
		ids[n] = u.ID
	}

	web := t.TempDir()
	os.WriteFile(filepath.Join(web, "login.html"), []byte("login"), 0o644)
	a := &app{db: db, admin: admin, events: newHub()}
	mux := http.NewServeMux()
	a.routes(mux)
	mux.Handle("/", a.pages(staticHandler(web)))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	call := func(method, path string, body any) (int, meView) {
		t.Helper()
		var b []byte
		if body != nil {
			b, _ = json.Marshal(body)
		}
		req, _ := http.NewRequest(method, srv.URL+path, bytes.NewReader(b))
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var v meView
		json.NewDecoder(resp.Body).Decode(&v)
		return resp.StatusCode, v
	}
	login := func(name string, add bool) {
		t.Helper()
		if st, v := call("POST", "/api/login", map[string]any{"name": name, "password": "pw-" + name, "add": add}); st != 200 || v.Name != name {
			t.Fatalf("login %s: %d %+v", name, st, v)
		}
	}
	// expect checks the current account and the others, in order
	expect := func(step, name string, others ...string) {
		t.Helper()
		st, v := call("GET", "/api/me", nil)
		got := []string{}
		for _, o := range v.Others {
			got = append(got, o.Name)
		}
		if st != 200 || v.Name != name || !slices.Equal(got, others) {
			t.Fatalf("%s: %d %s %v, want %s %v", step, st, v.Name, got, name, others)
		}
	}

	login("bob", false)
	expect("bob", "bob")
	if st, _ := call("GET", "/login", nil); st != http.StatusFound {
		t.Fatalf("login page while logged in: %d", st)
	}
	if st, _ := call("GET", "/login?add=1", nil); st != 200 {
		t.Fatalf("login page to add an account: %d", st)
	}
	login("admin", true)
	expect("add admin", "admin", "bob")
	login("carol", true)
	expect("add carol", "carol", "admin", "bob")
	if st, v := call("POST", "/api/switch", map[string]any{"user": ids["bob"]}); st != 200 || v.Name != "bob" {
		t.Fatalf("switch to bob: %d %+v", st, v)
	}
	expect("switch bob", "bob", "carol", "admin")
	if st, _ := call("POST", "/api/switch", map[string]any{"user": 999}); st != http.StatusConflict {
		t.Fatalf("switch to an unknown login: %d", st)
	}
	expect("after a bad switch", "bob", "carol", "admin")
	// carol again: her new login replaces the old one
	login("carol", true)
	expect("carol again", "carol", "bob", "admin")

	// display preferences: each account its own
	if st, v := call("PATCH", "/api/me", map[string]any{"prefs": map[string]string{"history": "50"}}); st != 200 || v.Prefs["history"] != "50" || v.OnExists != "refuse" {
		t.Fatalf("carol prefs: %d %+v", st, v)
	}
	// the theme is a choice of the browser
	for _, bad := range []string{"color", "theme"} {
		if st, _ := call("PATCH", "/api/me", map[string]any{"prefs": map[string]string{bad: "dark"}}); st != http.StatusBadRequest {
			t.Fatalf("pref %s: %d", bad, st)
		}
	}
	if st, _ := call("PATCH", "/api/me", map[string]any{}); st != http.StatusBadRequest {
		t.Fatalf("empty update: %d", st)
	}
	if st, v := call("POST", "/api/switch", map[string]any{"user": ids["bob"]}); st != 200 || len(v.Prefs) != 0 {
		t.Fatalf("bob prefs: %d %+v", st, v)
	}
	call("POST", "/api/switch", map[string]any{"user": ids["carol"]})
	if st, v := call("GET", "/api/me", nil); st != 200 || v.Prefs["history"] != "50" {
		t.Fatalf("carol prefs again: %d %+v", st, v)
	}

	// logout of the current account: the next one takes over
	if st, v := call("POST", "/api/logout", nil); st != 200 || v.Name != "bob" {
		t.Fatalf("logout carol: %d %+v", st, v)
	}
	expect("after logout", "bob", "admin")

	// logout of every account, in the database too
	saved := jar.Cookies(mustURL(t, srv.URL))
	if st, _ := call("POST", "/api/logout", map[string]any{"all": true}); st != http.StatusNoContent {
		t.Fatalf("logout all: %d", st)
	}
	if st, _ := call("GET", "/api/me", nil); st != http.StatusUnauthorized {
		t.Fatalf("me after logout all: %d", st)
	}
	n := 0
	for _, ck := range saved {
		for _, tok := range bytes.Split([]byte(ck.Value), []byte(".")) {
			n++
			if s, _ := db.SessionUser(ctx, hashToken(string(tok))); s != nil {
				t.Fatalf("session of %s still valid after logout", s.User.Name)
			}
		}
	}
	if n != 2 {
		t.Fatalf("%d sessions checked, want 2", n)
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
