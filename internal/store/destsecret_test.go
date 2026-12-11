package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// The password and the private key of a destination are sealed in the
// database and opened when it is read.
func TestDestinationSecrets(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	u := &User{Name: "u", Enabled: true}
	if err := s.AddUser(ctx, u, ""); err != nil {
		t.Fatal(err)
	}
	d := &Destination{UserID: u.ID, Name: "srv", Kind: "sftp",
		Config: json.RawMessage(`{"host":"h","user":"x","dir":"/d","password":"secret-pw","private_key":"secret-key"}`)}
	if err := s.AddDestination(ctx, d); err != nil {
		t.Fatal(err)
	}
	var raw string
	s.db.QueryRowContext(ctx, `SELECT config FROM destinations WHERE id = ?`, d.ID).Scan(&raw)
	if strings.Contains(raw, "secret") || !strings.Contains(raw, `"host":"h"`) {
		t.Fatalf("stored %s", raw)
	}
	got, err := s.Destination(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]string
	json.Unmarshal(got.Config, &c)
	if c["password"] != "secret-pw" || c["private_key"] != "secret-key" || c["dir"] != "/d" {
		t.Fatalf("read %s", got.Config)
	}
}
