package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/himred/wdd/internal/plugin"
	"github.com/himred/wdd/internal/store"
)

func TestUserAgentSetting(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	sl, _ := store.NewSealer(key)
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"), sl)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer plugin.SetUserAgent(defaultUserAgent())
	a := &app{db: db}
	put := func(ua string) (int, userAgentView) {
		t.Helper()
		b, _ := json.Marshal(map[string]string{"user_agent": ua})
		w := httptest.NewRecorder()
		a.handleUpdateUserAgent(w, httptest.NewRequest("PUT", "/api/useragent", bytes.NewReader(b)))
		var v userAgentView
		json.NewDecoder(w.Body).Decode(&v)
		return w.Code, v
	}
	if st, v := put("  Mozilla/5.0 test  "); st != http.StatusOK || v.UserAgent != "Mozilla/5.0 test" || plugin.UserAgent() != "Mozilla/5.0 test" {
		t.Fatalf("set: %d %+v %q", st, v, plugin.UserAgent())
	}
	// read back at start
	plugin.SetUserAgent("other")
	a.loadUserAgent(context.Background())
	if plugin.UserAgent() != "Mozilla/5.0 test" {
		t.Fatalf("loaded %q", plugin.UserAgent())
	}
	for _, bad := range []string{"a\nb", "café", string(make([]byte, 301))} {
		if st, _ := put(bad); st != http.StatusBadRequest {
			t.Fatalf("%q accepted: %d", bad, st)
		}
	}
	if st, v := put(""); st != http.StatusOK || v.UserAgent != "" || plugin.UserAgent() != defaultUserAgent() {
		t.Fatalf("default: %d %+v %q", st, v, plugin.UserAgent())
	}
}
