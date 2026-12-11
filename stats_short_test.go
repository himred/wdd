package main

import (
	"context"
	"crypto/rand"
	"maps"
	"path/filepath"
	"testing"

	"github.com/himred/wdd/internal/store"
)

// The history shows the name of the account of a plugin when its accounts
// agree on one.
func TestPluginShortNames(t *testing.T) {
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
	for _, ac := range []struct{ plugin, label string }{
		{"realdebrid", "RD"},
		{"debridlink", " DL "},
		{"debridlink", "DL"},
		{"worlddebrid", ""},
		{"alldebrid", "AD1"},
		{"alldebrid", "AD2"},
		{"torbox", "TB"},
		{"torbox", ""},
	} {
		a := &store.Account{UserID: admin.ID, Plugin: ac.plugin, Label: ac.label, Enabled: true, Credentials: map[string]string{"token": "x"}}
		if err := db.AddAccount(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	a := &app{db: db, admin: admin}
	got := a.pluginShortNames(ctx)
	want := map[string]string{"realdebrid": "RD", "debridlink": "DL"}
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
