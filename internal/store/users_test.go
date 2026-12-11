package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestUsers(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	admin, err := s.EnsureAdmin(ctx, "admin")
	if err != nil || !admin.IsAdmin() || !admin.Enabled || admin.HasPassword {
		t.Fatalf("%+v %v", admin, err)
	}
	rd := &Account{UserID: admin.ID, Plugin: "rd", Enabled: true, Credentials: map[string]string{"token": "a"}}
	dl := &Account{UserID: admin.ID, Plugin: "dl", Enabled: true, Credentials: map[string]string{"token": "b"}, Priority: 1}
	for _, a := range []*Account{rd, dl} {
		if err := s.AddAccount(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	home := &Destination{UserID: admin.ID, Name: "maison", Kind: "agent", Config: json.RawMessage(`{}`)}
	office := &Destination{UserID: admin.ID, Name: "bureau", Kind: "agent", Config: json.RawMessage(`{}`)}
	for _, d := range []*Destination{home, office} {
		if err := s.AddDestination(ctx, d); err != nil {
			t.Fatal(err)
		}
	}

	u := &User{Name: "Bob", Enabled: true, Accounts: []int64{dl.ID}, QuotaDay: 10 << 30, RateLimit: 5 << 20}
	if err := s.AddUser(ctx, u, "hash"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddUser(ctx, &User{Name: "bob"}, "h"); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("duplicate name: %v", err)
	}

	// accounts: all for the admin, the lent ones for a user
	if a, _ := s.UsableAccounts(ctx, admin.ID); len(a) != 2 {
		t.Fatalf("admin accounts %d", len(a))
	}
	if a, _ := s.UsableAccounts(ctx, u.ID); len(a) != 1 || a[0].Plugin != "dl" || a[0].Credentials["token"] != "b" {
		t.Fatalf("user accounts %+v", a)
	}

	// destination: none until given, then his own; the admin, who only
	// configures, has none
	if _, err := s.DestinationFor(ctx, u.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("destination without one: %v", err)
	}
	if d, err := s.DestinationFor(ctx, admin.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("admin destination %+v %v", d, err)
	}
	u.DestinationID, u.Accounts, u.Name = office.ID, []int64{rd.ID, dl.ID}, "robert"
	if err := s.UpdateUser(ctx, u, ""); err != nil {
		t.Fatal(err)
	}
	if d, err := s.DestinationFor(ctx, u.ID); err != nil || d.ID != office.ID {
		t.Fatalf("own destination %+v %v", d, err)
	}
	got, err := s.UserByName(ctx, "ROBERT")
	if err != nil || got.PasswordHash() != "hash" || len(got.Accounts) != 2 || got.QuotaDay != 10<<30 {
		t.Fatalf("%+v %v", got, err)
	}
	if err := s.UpdateUser(ctx, &User{ID: u.ID, Name: "admin"}, ""); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("rename to a taken name: %v", err)
	}

	// a deleted account or destination leaves the user
	if err := s.DeleteAccount(ctx, admin.ID, rd.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteDestination(ctx, admin.ID, office.ID); err != nil {
		t.Fatal(err)
	}
	got, _ = s.User(ctx, u.ID)
	if len(got.Accounts) != 1 || got.DestinationID != 0 {
		t.Fatalf("after deletions %+v", got)
	}

	// usage by day and month
	d1 := time.Date(2026, 12, 6, 23, 0, 0, 0, time.Local)
	d2 := time.Date(2026, 12, 7, 1, 0, 0, 0, time.Local)
	s.AddUsage(ctx, u.ID, 100, d1)
	s.AddUsage(ctx, u.ID, 30, d2)
	s.AddUsage(ctx, u.ID, 20, d2)
	s.AddUsage(ctx, u.ID, 1000, time.Date(2026, 11, 30, 12, 0, 0, 0, time.Local))
	if day, month, err := s.Usage(ctx, u.ID, d2); err != nil || day != 50 || month != 150 {
		t.Fatalf("usage %d %d %v", day, month, err)
	}

	if err := s.DeleteUser(ctx, admin.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("admin deleted: %v", err)
	}
	if err := s.DeleteUser(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if users, _ := s.Users(ctx); len(users) != 1 {
		t.Fatalf("%d users left", len(users))
	}
}

func TestSessions(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	admin, _ := s.EnsureAdmin(ctx, "admin")
	u := &User{Name: "bob", Enabled: true}
	s.AddUser(ctx, u, "h")
	later := time.Now().Add(time.Hour)
	s.CreateSession(ctx, "a1", admin.ID, later, "1.2.3.4", "test")
	s.CreateSession(ctx, "b1", u.ID, later, "", "")
	s.CreateSession(ctx, "b2", u.ID, later, "", "")
	s.CreateSession(ctx, "old", u.ID, time.Now().Add(-time.Second), "", "")

	if se, err := s.SessionUser(ctx, "a1"); err != nil || se.User.ID != admin.ID || !se.User.IsAdmin() {
		t.Fatalf("%+v %v", se, err)
	}
	if _, err := s.SessionUser(ctx, "old"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired session: %v", err)
	}
	if _, err := s.SessionUser(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown session: %v", err)
	}

	// a disabled user has no valid session
	u.Enabled = false
	s.UpdateUser(ctx, u, "")
	if _, err := s.SessionUser(ctx, "b1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled user: %v", err)
	}
	u.Enabled = true
	s.UpdateUser(ctx, u, "")

	s.DeleteUserSessions(ctx, u.ID, "b2")
	if _, err := s.SessionUser(ctx, "b1"); !errors.Is(err, ErrNotFound) {
		t.Fatal("b1 kept")
	}
	if _, err := s.SessionUser(ctx, "b2"); err != nil {
		t.Fatalf("b2 removed: %v", err)
	}
	s.DeleteSession(ctx, "b2")
	if _, err := s.SessionUser(ctx, "b2"); !errors.Is(err, ErrNotFound) {
		t.Fatal("b2 after logout")
	}
	s.DeleteUser(ctx, u.ID)
	if se, _ := s.SessionUser(ctx, "a1"); se == nil {
		t.Fatal("admin session lost")
	}
}

// A destination limited to 2 jobs at once: its users share them, the one
// running the fewest jobs goes first; another destination is not held up.
func TestDestinationMaxJobs(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	admin, _ := s.EnsureAdmin(ctx, "admin")
	shared := &Destination{UserID: admin.ID, Name: "shared", Kind: "agent", Config: json.RawMessage(`{}`), MaxJobs: 2}
	other := &Destination{UserID: admin.ID, Name: "other", Kind: "agent", Config: json.RawMessage(`{}`)}
	for _, d := range []*Destination{shared, other} {
		if err := s.AddDestination(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	a := &User{Name: "a", Enabled: true, MaxJobs: 5, DestinationID: shared.ID}
	b := &User{Name: "b", Enabled: true, MaxJobs: 5, DestinationID: shared.ID}
	c := &User{Name: "c", Enabled: true, MaxJobs: 5, DestinationID: other.ID}
	for _, u := range []*User{a, b, c} {
		if err := s.AddUser(ctx, u, "h"); err != nil {
			t.Fatal(err)
		}
	}
	a1, _ := s.CreateJob(ctx, a.ID, "https://h/a1", 0)
	a2, _ := s.CreateJob(ctx, a.ID, "https://h/a2", 0)
	a3, _ := s.CreateJob(ctx, a.ID, "https://h/a3", 0)
	b1, _ := s.CreateJob(ctx, b.ID, "https://h/b1", 0)
	c1, _ := s.CreateJob(ctx, c.ID, "https://h/c1", 0)

	claim := func() int64 {
		j, err := s.ClaimNext(ctx)
		if errors.Is(err, ErrNotFound) {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		return j.ID
	}
	// a1, then b1 (b runs nothing), then c1 on the other destination
	for _, want := range []int64{a1.ID, b1.ID, c1.ID, 0} {
		if got := claim(); got != want {
			t.Fatalf("claimed %d, want %d", got, want)
		}
	}
	// a slot freed: a2, never a3 beside it
	s.Done(ctx, b1.ID, 1, "f", 0)
	if got := claim(); got != a2.ID {
		t.Fatalf("claimed %d, want %d", got, a2.ID)
	}
	if got := claim(); got != 0 {
		t.Fatalf("claimed %d over the limit", got)
	}
	// a higher limit lets a3 start
	if err := s.SetDestinationLimits(ctx, admin.ID, shared.ID, 3, 1<<20); err != nil {
		t.Fatal(err)
	}
	if got := claim(); got != a3.ID {
		t.Fatalf("claimed %d, want %d", got, a3.ID)
	}
	d, _ := s.Destination(ctx, shared.ID)
	if d.MaxJobs != 3 || d.RateLimit != 1<<20 {
		t.Fatalf("limits: %+v", d)
	}
}

func TestUserPrefs(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	a, _ := s.EnsureAdmin(ctx, "admin")
	if len(a.Prefs) != 0 {
		t.Fatalf("new user: %v", a.Prefs)
	}
	if _, err := s.SetPrefs(ctx, a.ID, map[string]string{"bar": "large", "speed": "bits"}); err != nil {
		t.Fatal(err)
	}
	p, err := s.SetPrefs(ctx, a.ID, map[string]string{"bar": "small"})
	if err != nil || p["bar"] != "small" || p["speed"] != "bits" || len(p) != 2 {
		t.Fatalf("merge: %v %v", p, err)
	}
	for _, bad := range []map[string]string{{"color": "red"}, {"theme": "dark"}, {"bar": "Large"}, {"bar": ""}, {"history": "1;2"}} {
		if _, err := s.SetPrefs(ctx, a.ID, bad); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
	u, _ := s.User(ctx, a.ID)
	if u.Prefs["bar"] != "small" || u.Prefs["speed"] != "bits" {
		t.Fatalf("read back: %v", u.Prefs)
	}
	if _, err := s.SetPrefs(ctx, 999, map[string]string{"bar": "large"}); err != ErrNotFound {
		t.Fatalf("unknown user: %v", err)
	}
}
