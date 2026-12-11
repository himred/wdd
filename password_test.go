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
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/himred/wdd/internal/store"
)

// A user changes his password: the current one is required, the new one
// follows the policy, his other sessions end and this one stays.
func TestMyPassword(t *testing.T) {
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
	u := &store.User{Name: "bob", Enabled: true}
	h, _ := bcrypt.GenerateFromPassword([]byte("old-pw"), bcrypt.MinCost)
	if err := db.AddUser(ctx, u, string(h)); err != nil {
		t.Fatal(err)
	}
	a := &app{db: db, admin: admin, events: newHub()}
	mux := http.NewServeMux()
	a.routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := func() *http.Client {
		jar, _ := cookiejar.New(nil)
		return &http.Client{Jar: jar}
	}
	call := func(c *http.Client, method, path string, body any) int {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, srv.URL+path, bytes.NewReader(b))
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	here, other := client(), client()
	for _, c := range []*http.Client{here, other} {
		if st := call(c, "POST", "/api/login", map[string]string{"name": "bob", "password": "old-pw"}); st != 200 {
			t.Fatalf("login: %d", st)
		}
	}

	const good = "Nouveau-mdp-2026"
	for _, tc := range []struct {
		current, password string
		want              int
	}{
		{"wrong", good, http.StatusForbidden},
		{"old-pw", "faible", http.StatusBadRequest},
		{"old-pw", good, http.StatusNoContent},
	} {
		if st := call(here, "PUT", "/api/me/password", map[string]string{"current": tc.current, "password": tc.password}); st != tc.want {
			t.Errorf("current %q, new %q: %d, want %d", tc.current, tc.password, st, tc.want)
		}
	}
	if st := call(here, "GET", "/api/me", nil); st != 200 {
		t.Errorf("this session: %d, want 200", st)
	}
	if st := call(other, "GET", "/api/me", nil); st != http.StatusUnauthorized {
		t.Errorf("other session: %d, want 401", st)
	}
	if st := call(client(), "POST", "/api/login", map[string]string{"name": "bob", "password": good}); st != 200 {
		t.Errorf("login with the new password: %d", st)
	}
}
