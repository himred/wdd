package main

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/engine"
	"github.com/himred/wdd/internal/store"
)

// A local destination that extracts: the archive a job writes is extracted
// by the server, the job shows it, and turned off the archives stay.
func TestLocalUnpack(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
	d := &store.Destination{UserID: u.ID, Name: "disk", Kind: dest.KindLocal, Config: []byte(`{"dir":"films"}`)}
	if err := db.AddDestination(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDestinationUnpack(ctx, u.ID, d.ID, true); err != nil {
		t.Fatal(err)
	}
	a := &app{db: db, events: newHub(), engine: engine.New(db, nil, 0), unpack: newUnpackers(t.TempDir())}
	go a.recordUnpack(ctx)
	a.syncUnpack(ctx)
	defer a.stopUnpack()
	if a.unpack.byID[d.ID] == nil {
		t.Fatal("no unpacker for the destination")
	}
	a.unpack.byID[d.ID].u.Quiet = 0

	// a job writes Show.zip in /films
	write := func(name string, files ...string) *store.Job {
		t.Helper()
		j, err := db.CreateJob(ctx, u.ID, "https://example.com/"+name, 0)
		if err != nil {
			t.Fatal(err)
		}
		j.DestinationID, j.Name = d.ID, name
		if err := db.SetTransferring(ctx, j); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(root, "films", name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		for _, n := range files {
			w, _ := zw.Create(n)
			w.Write([]byte(n))
		}
		zw.Close()
		f.Close()
		if err := db.Done(ctx, j.ID, 1, p, 0); err != nil {
			t.Fatal(err)
		}
		a.unpackWritten(j, p)
		return j
	}
	j := write("Show.zip", "e1.mkv", "e2.mkv")
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := db.Job(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Unpack == "done" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job unpack = %q", got.Unpack)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(root, "films", "Show", "e2.mkv")); err != nil {
		t.Errorf("not extracted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "films", "Show.zip")); !os.IsNotExist(err) {
		t.Errorf("Show.zip still there: %v", err)
	}
	if st := a.unpackStatus(d.ID); st == nil || st.Done != 1 {
		t.Errorf("status %+v", st)
	}

	// off: no unpacker, the archive stays
	if err := db.SetDestinationUnpack(ctx, u.ID, d.ID, false); err != nil {
		t.Fatal(err)
	}
	a.syncUnpack(ctx)
	if a.unpackStatus(d.ID) != nil {
		t.Fatal("unpacker still running")
	}
	write("Other.zip", "x")
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(root, "films", "Other.zip")); err != nil {
		t.Errorf("Other.zip: %v", err)
	}
}
