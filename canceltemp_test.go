package main

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/engine"
	"github.com/himred/wdd/internal/store"
)

// A paused job has no run: canceled, its partial file must still go.
func TestCancelPausedDropsTemp(t *testing.T) {
	ctx := context.Background()
	key := make([]byte, 32)
	rand.Read(key)
	sl, _ := store.NewSealer(key)
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"), sl)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := t.TempDir()
	old := dest.LocalRoot
	dest.LocalRoot = root
	defer func() { dest.LocalRoot = old }()

	u := &store.User{Name: "u", Enabled: true}
	if err := db.AddUser(ctx, u, ""); err != nil {
		t.Fatal(err)
	}
	d := &store.Destination{UserID: u.ID, Name: "disk", Kind: dest.KindLocal}
	if err := db.AddDestination(ctx, d); err != nil {
		t.Fatal(err)
	}
	j, err := db.CreateJob(ctx, u.ID, "https://example.com/f", 0)
	if err != nil {
		t.Fatal(err)
	}
	j.DestinationID, j.Name = d.ID, "f.mkv"
	if err := db.SetTransferring(ctx, j); err != nil {
		t.Fatal(err)
	}
	if err := db.Pause(ctx, j.ID, 10); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(root, engine.TempName(j))
	if err := os.WriteFile(tmp, make([]byte, 10), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := db.Cancel(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	a := &app{db: db, events: newHub()}
	done := make(chan struct{})
	close(done)
	a.dropTempAfter(j, done)
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(tmp); os.IsNotExist(err) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("temporary file still there")
}

// Deleting a user takes his jobs and their partial files with him.
func TestDeleteUserDropsTemps(t *testing.T) {
	ctx := context.Background()
	key := make([]byte, 32)
	rand.Read(key)
	sl, _ := store.NewSealer(key)
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"), sl)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := t.TempDir()
	old := dest.LocalRoot
	dest.LocalRoot = root
	defer func() { dest.LocalRoot = old }()

	u := &store.User{Name: "u", Enabled: true}
	if err := db.AddUser(ctx, u, ""); err != nil {
		t.Fatal(err)
	}
	d := &store.Destination{UserID: u.ID, Name: "disk", Kind: dest.KindLocal}
	if err := db.AddDestination(ctx, d); err != nil {
		t.Fatal(err)
	}
	var temps []string
	for i, end := range []func(id int64) error{
		func(id int64) error { return db.Pause(ctx, id, 10) },
		func(id int64) error { return db.Cancel(ctx, id) },
		func(id int64) error { return db.Fail(ctx, id, 10, "http", "gone") },
	} {
		j, err := db.CreateJob(ctx, u.ID, "https://example.com/"+string(rune('a'+i)), 0)
		if err != nil {
			t.Fatal(err)
		}
		j.DestinationID, j.Name = d.ID, "f.mkv"
		if err := db.SetTransferring(ctx, j); err != nil {
			t.Fatal(err)
		}
		if err := end(j.ID); err != nil {
			t.Fatal(err)
		}
		tmp := filepath.Join(root, engine.TempName(j))
		if err := os.WriteFile(tmp, make([]byte, 10), 0o644); err != nil {
			t.Fatal(err)
		}
		temps = append(temps, tmp)
	}
	a := &app{db: db, events: newHub(), engine: engine.New(db, nil, 0)}
	req := httptest.NewRequest("DELETE", "/api/users/x", nil)
	req.SetPathValue("id", strconv.FormatInt(u.ID, 10))
	req = req.WithContext(context.WithValue(req.Context(), ctxUser, &store.User{Name: "admin"}))
	rec := httptest.NewRecorder()
	a.handleDeleteUser(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	if jobs, _ := db.UserJobs(ctx, u.ID); len(jobs) != 0 {
		t.Fatalf("%d job(s) left", len(jobs))
	}
	for i := 0; i < 100; i++ {
		left := 0
		for _, p := range temps {
			if _, err := os.Stat(p); err == nil {
				left++
			}
		}
		if left == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("temporary files still there")
}
