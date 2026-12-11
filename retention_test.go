package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/himred/wdd/internal/store"
)

func TestNextPurge(t *testing.T) {
	at := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, time.Local) }
	for _, c := range []struct{ now, want time.Time }{
		{at(9, 3, 59), at(9, 4, 0)},
		{at(9, 4, 0), at(10, 4, 0)},
		{at(9, 18, 0), at(10, 4, 0)},
	} {
		if got := nextPurge(c.now); !got.Equal(c.want) {
			t.Errorf("nextPurge(%v) = %v, want %v", c.now, got, c.want)
		}
	}
}

func TestRetentionClean(t *testing.T) {
	ctx := context.Background()
	key := make([]byte, 32)
	rand.Read(key)
	sl, _ := store.NewSealer(key)
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"), sl)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := &app{db: db}
	now := time.Now()
	if err := db.AddLogs(ctx, []store.LogLine{
		{At: now.AddDate(0, 0, -10), Kind: logServer, Message: "old"},
		{At: now, Kind: logServer, Message: "new"},
	}); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(retention{LogDays: 1})
	if err := db.SetSetting(ctx, retentionSetting, string(b)); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	a.handleRetentionPreview(rec, httptest.NewRequest("GET", "/api/retention/preview", nil))
	var p purgeCount
	json.Unmarshal(rec.Body.Bytes(), &p)
	if p.Log != 1 || p.History != 0 || p.At == 0 {
		t.Fatalf("preview = %s", rec.Body)
	}
	body, _ := json.Marshal(map[string]int64{"at": p.At})
	req := httptest.NewRequest("POST", "/api/retention/clean", bytes.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), ctxUser, &store.User{Name: "admin"}))
	rec = httptest.NewRecorder()
	a.handleRetentionClean(rec, req)
	json.Unmarshal(rec.Body.Bytes(), &p)
	if rec.Code != 200 || p.Log != 1 {
		t.Fatalf("clean = %d %s", rec.Code, rec.Body)
	}
	if pg, _ := db.Log(ctx, store.LogFilter{}); pg.Total != 1 {
		t.Fatalf("%d line(s) left, want 1", pg.Total)
	}
}

func TestNightlyOff(t *testing.T) {
	ctx := context.Background()
	key := make([]byte, 32)
	rand.Read(key)
	sl, _ := store.NewSealer(key)
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"), sl)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := &app{db: db}
	// no setting, or one saved before the switch: on
	if c, _ := a.retention(ctx); !c.Nightly {
		t.Fatal("nightly off by default")
	}
	db.SetSetting(ctx, retentionSetting, `{"history_days":0,"log_days":1}`)
	if c, _ := a.retention(ctx); !c.Nightly {
		t.Fatal("nightly off for an older setting")
	}
	now := time.Now()
	db.AddLogs(ctx, []store.LogLine{{At: now.AddDate(0, 0, -10), Kind: logServer, Message: "old"}})
	db.SetSetting(ctx, retentionSetting, `{"history_days":0,"log_days":1,"nightly":false}`)
	a.purgeOnce(ctx, now)
	if p, _ := db.Log(ctx, store.LogFilter{}); p.Total != 1 {
		t.Fatalf("purged with nightly off: %d line(s) left", p.Total)
	}
	db.SetSetting(ctx, retentionSetting, `{"history_days":0,"log_days":1,"nightly":true}`)
	a.purgeOnce(ctx, now)
	if p, _ := db.Log(ctx, store.LogFilter{}); p.Total != 0 {
		t.Fatalf("not purged with nightly on: %d line(s) left", p.Total)
	}
}
