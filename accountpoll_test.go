package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/himred/wdd/internal/plugin"
	"github.com/himred/wdd/internal/store"
)

// Showing the accounts never calls the debrid service: the background
// readings do, at most once a minute per account.
func TestAccountStateInBackground(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"plan": "test"}`)
	}))
	defer svc.Close()

	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "fake.js"), []byte(`
exports.name = "Fake";
exports.unrestrict = function (url, acct) { throw err.unsupported("no"); };
exports.account = function (acct) {
  const r = http.get("`+svc.URL+`/account");
  return { premium: true, plan: r.json.plan };
};
`), 0o644)
	plugins := plugin.NewManager(dir)
	plugins.Reload()
	if plugins.Get("fake") == nil {
		t.Fatal("plugin not loaded")
	}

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
	acct := &store.Account{UserID: admin.ID, Plugin: "fake", Enabled: true, Credentials: map[string]string{"token": "a"}}
	if err := db.AddAccount(ctx, acct); err != nil {
		t.Fatal(err)
	}

	a := &app{db: db, admin: admin, plugins: plugins, events: newHub(), accts: loadAccountStates(ctx, db, "")}
	mux := http.NewServeMux()
	a.routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	do := func(method, path string, body any) []accountView {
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
		var out []accountView
		if path == "/api/accounts" && method == "GET" {
			json.NewDecoder(resp.Body).Decode(&out)
		}
		return out
	}
	do("POST", "/api/login", map[string]string{"name": "admin", "password": "pw-admin"})

	for range 5 {
		v := do("GET", "/api/accounts", nil)
		if len(v) != 1 || v[0].Info != nil || v[0].CheckedAt != nil {
			t.Fatalf("before any reading: %+v", v)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("%d calls to the service on page loads", n)
	}

	a.readAccounts(ctx)
	a.readAccounts(ctx) // within the minimum gap: no new call
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d calls after two rounds, want 1", n)
	}
	v := do("GET", "/api/accounts", nil)
	if len(v) != 1 || v[0].Info == nil || v[0].Info.Plan != "test" || v[0].CheckedAt == nil {
		t.Fatalf("after a reading: %+v", v)
	}

	// a restart keeps the readings: no round before the interval
	b := &app{db: db, admin: admin, plugins: plugins, events: newHub(), accts: loadAccountStates(ctx, db, "")}
	if last := b.lastAccountReading(); time.Since(last) > time.Minute {
		t.Fatalf("readings lost at restart: last %v", last)
	}

	// new credentials are checked at once (an admin change)
	do("PATCH", fmt.Sprintf("/api/accounts/%d", acct.ID), map[string]any{"credentials": map[string]string{"token": "b"}})
	if n := calls.Load(); n != 2 {
		t.Fatalf("%d calls after new credentials, want 2", n)
	}
}

// The readings of an older version, in a file, move into the database once;
// those of deleted accounts are dropped, and the file goes.
func TestAccountStatesLegacyFile(t *testing.T) {
	ctx := context.Background()
	key := make([]byte, 32)
	sl, _ := store.NewSealer(key)
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"), sl)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	admin, _ := db.EnsureAdmin(ctx, "admin")
	acct := &store.Account{UserID: admin.ID, Plugin: "fake", Enabled: true, Credentials: map[string]string{"token": "a"}}
	if err := db.AddAccount(ctx, acct); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "accounts_status.json")
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	b, _ := json.Marshal(map[int64]accountState{acct.ID: {Ms: 7, CheckedAt: at}, acct.ID + 50: {Ms: 1}})
	os.WriteFile(file, b, 0o600)

	s := loadAccountStates(ctx, db, file)
	if st, ok := s.get(acct.ID); !ok || st.Ms != 7 || !st.CheckedAt.Equal(at) {
		t.Fatalf("legacy reading %+v %v", st, ok)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("legacy file kept")
	}
	saved, _ := db.AccountStates(ctx)
	if len(saved) != 1 {
		t.Fatalf("saved %v", saved)
	}
	// read again from the database alone
	if st, ok := loadAccountStates(ctx, db, file).get(acct.ID); !ok || st.Ms != 7 {
		t.Fatalf("after restart %+v %v", st, ok)
	}
}
