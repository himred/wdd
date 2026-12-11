package store

import (
	"context"
	"testing"
)

func TestAccountState(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	u, _ := s.EnsureAdmin(ctx, "admin")
	a := &Account{UserID: u.ID, Plugin: "rd", Enabled: true, Credentials: map[string]string{"token": "x"}}
	if err := s.AddAccount(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAccountState(ctx, a.ID, `{"ms":1}`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAccountState(ctx, a.ID, `{"ms":2}`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAccountState(ctx, a.ID+100, `{}`); err == nil {
		t.Fatal("state of a missing account saved")
	}
	m, err := s.AccountStates(ctx)
	if err != nil || len(m) != 1 || m[a.ID] != `{"ms":2}` {
		t.Fatalf("%v %v", m, err)
	}
	// the reading goes with its account
	if err := s.DeleteAccount(ctx, u.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.AccountStates(ctx); len(m) != 0 {
		t.Fatalf("kept after delete: %v", m)
	}
}
