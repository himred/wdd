package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testStore(t *testing.T) (*Store, string) {
	t.Helper()
	key := make([]byte, 32)
	rand.Read(key)
	sl, err := NewSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "wdd.db")
	s, err := Open(path, sl)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func TestMigrateIdempotent(t *testing.T) {
	s, path := testStore(t)
	v, err := s.SchemaVersion()
	if err != nil || v != 29 {
		t.Fatalf("version %d %v", v, err)
	}
	s.Close()
	s2, err := Open(path, s.sealer)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	s2.Close()
}

func TestAccountsEncrypted(t *testing.T) {
	s, path := testStore(t)
	ctx := context.Background()
	u, err := s.EnsureAdmin(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if u2, _ := s.EnsureAdmin(ctx, "other"); u2.ID != u.ID || u2.Name != "admin" {
		t.Fatalf("second EnsureAdmin created a user: %+v", u2)
	}
	a := &Account{UserID: u.ID, Plugin: "rd", Label: "main", Enabled: true,
		Credentials: map[string]string{"token": "SECRET-TOKEN"}}
	if err := s.AddAccount(ctx, a); err != nil {
		t.Fatal(err)
	}
	b := &Account{UserID: u.ID, Plugin: "pm", Priority: -1, Enabled: false, Credentials: map[string]string{"k": "v"}}
	if err := s.AddAccount(ctx, b); err != nil {
		t.Fatal(err)
	}

	all, err := s.Accounts(ctx, u.ID, false)
	if err != nil || len(all) != 2 || all[0].Plugin != "pm" {
		t.Fatalf("order by priority: %v %v", all, err)
	}
	en, _ := s.Accounts(ctx, u.ID, true)
	if len(en) != 1 || en[0].Credentials["token"] != "SECRET-TOKEN" {
		t.Fatalf("enabled accounts: %+v", en)
	}

	// the token is not in clear in the database file
	raw, _ := sql.Open("sqlite", "file:"+path)
	defer raw.Close()
	var cred string
	raw.QueryRow(`SELECT credentials FROM accounts WHERE plugin = 'rd'`).Scan(&cred)
	if strings.Contains(cred, "SECRET") || !strings.HasPrefix(cred, sealPrefix) {
		t.Fatalf("credentials stored as %q", cred)
	}
	// another key cannot read them
	other := make([]byte, 32)
	rand.Read(other)
	sl2, _ := NewSealer(other)
	if _, err := sl2.Open(cred, credAAD(u.ID, "rd")); err == nil {
		t.Fatal("opened with another key")
	}
	// bound to user and plugin
	if _, err := s.sealer.Open(cred, credAAD(u.ID, "pm")); err == nil {
		t.Fatal("opened with another aad")
	}
}

func TestJobLifecycle(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	u, _ := s.EnsureAdmin(ctx, "admin")

	if _, err := s.ClaimNext(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty queue: %v", err)
	}
	j1, err := s.CreateJob(ctx, u.ID, "https://h/1", 0)
	if err != nil || j1.State != StateQueued || j1.DestinationID != 0 {
		t.Fatalf("create: %+v %v", j1, err)
	}
	j2, _ := s.CreateJob(ctx, u.ID, "https://h/2", 0)

	c, err := s.ClaimNext(ctx)
	if err != nil || c.ID != j1.ID || c.State != StateUnrestricting || c.Attempts != 1 || c.StartedAt == nil {
		t.Fatalf("claim: %+v %v", c, err)
	}
	c.Plugin, c.Name, c.Size, c.DirectURL, c.DestPath = "rd", "f.bin", 100, "https://d/f", "/downloads/f.bin"
	if err := s.SetTransferring(ctx, c); err != nil {
		t.Fatal(err)
	}
	s.SetProgress(ctx, c.ID, 40)

	// daemon restart: the running job goes back to the queue, progress kept
	if n, err := s.ResetInterrupted(ctx); err != nil || n != 1 {
		t.Fatalf("reset: %d %v", n, err)
	}
	c, _ = s.ClaimNext(ctx)
	if c.ID != j1.ID || c.BytesDone != 40 || c.Attempts != 2 || c.DirectURL != "https://d/f" {
		t.Fatalf("resumed job: %+v", c)
	}
	if err := s.Done(ctx, c.ID, 100, "/downloads/f.bin", 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Fail(ctx, c.ID, 0, "x", "y"); !errors.Is(err, ErrFinal) {
		t.Fatalf("fail of a done job: %v", err)
	}
	if err := s.Cancel(ctx, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel of a done job: %v", err)
	}

	c, _ = s.ClaimNext(ctx)
	if err := s.Requeue(ctx, c.ID, 0, "temporary", "slow down", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Job(ctx, j2.ID)
	if got.State != StateQueued || got.ErrorKind != "temporary" || got.RetryAt == nil {
		t.Fatalf("requeue: %+v", got)
	}
	if _, err := s.ClaimNext(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("claimed before retry_at: %v", err)
	}
	if err := s.Cancel(ctx, j2.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Requeue(ctx, j2.ID, 0, "", "", time.Now()); !errors.Is(err, ErrFinal) {
		t.Fatalf("requeue of a canceled job: %v", err)
	}

	list, _ := s.Jobs(ctx, u.ID, 10)
	if len(list) != 2 || list[0].ID != j2.ID || list[0].State != StateCanceled || list[1].State != StateDone || list[1].FinishedAt == nil {
		t.Fatalf("list: %+v", list)
	}
	b, _ := json.Marshal(list[1])
	if strings.Contains(string(b), "https://d/f") {
		t.Fatalf("direct url exposed in JSON: %s", b)
	}
	if _, err := s.Job(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing job: %v", err)
	}

	// the bin hides a finished job: off the list, kept in the database
	if err := s.Hide(ctx, j2.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Hide(ctx, j2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("hidden twice: %v", err)
	}
	// still listed, marked: it counts in the history kept on the home page
	list, _ = s.Jobs(ctx, u.ID, 10)
	for _, j := range list {
		if j.Hidden != (j.ID == j2.ID) {
			t.Fatalf("list after hide: job %d hidden %v", j.ID, j.Hidden)
		}
	}
	if got, err := s.Job(ctx, j2.ID); err != nil || !got.Hidden {
		t.Fatalf("hidden job %+v %v", got, err)
	}
	// retried, it comes back
	if err := s.Retry(ctx, j2.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.Jobs(ctx, u.ID, 10); len(list) != 2 {
		t.Fatalf("list after retry: %+v", list)
	}
}

func TestDestinations(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	u, _ := s.EnsureAdmin(ctx, "admin")
	if _, err := s.DestinationFor(ctx, u.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no destination: %v", err)
	}
	d1 := &Destination{UserID: u.ID, Name: "a", Kind: "sftp", Config: json.RawMessage(`{"host":"a"}`)}
	d2 := &Destination{UserID: u.ID, Name: "b", Kind: "sftp", Config: json.RawMessage(`{"host":"b"}`)}
	if err := s.AddDestination(ctx, d1); err != nil {
		t.Fatal(err)
	}
	if err := s.AddDestination(ctx, d2); err != nil {
		t.Fatal(err)
	}
	// a new destination is nobody's until a user is given it
	if _, err := s.DestinationFor(ctx, u.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("destination given away: %v", err)
	}
	if err := s.AddDestination(ctx, &Destination{UserID: u.ID, Name: "a", Kind: "sftp", Config: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("duplicate name accepted")
	}
}

func TestPairingsAndDestinations(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	u, _ := s.EnsureAdmin(ctx, "admin")
	if err := s.AddPairing(ctx, "h1", &Pairing{UserID: u.ID, Name: "maison"}); err != nil {
		t.Fatal(err)
	}
	gone := &Pairing{UserID: u.ID, Name: "x", MaxJobs: 2}
	s.AddPairing(ctx, "h2", gone)
	if ps, _ := s.Pairings(ctx); len(ps) != 2 || ps[1].ID != gone.ID || ps[1].MaxJobs != 2 || ps[1].CreatedAt.IsZero() {
		t.Fatalf("pending %+v", ps)
	}
	if free, _ := s.PairingNameFree(ctx, u.ID, "maison"); free {
		t.Fatal("pending name free")
	}
	// deleted by the admin: the code pairs nothing
	if err := s.DeletePairing(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TakePairing(ctx, "h2"); err != ErrNotFound {
		t.Fatalf("deleted code taken: %v", err)
	}
	if err := s.DeletePairing(ctx, gone.ID); err != ErrNotFound {
		t.Fatalf("deleted twice: %v", err)
	}
	p, err := s.TakePairing(ctx, "h1")
	if err != nil || p.Name != "maison" {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := s.TakePairing(ctx, "h1"); err != ErrNotFound {
		t.Fatal("code used twice")
	}
	if ps, _ := s.Pairings(ctx); len(ps) != 0 {
		t.Fatalf("still pending %+v", ps)
	}

	a := &Destination{UserID: u.ID, Name: "a", Kind: "agent", Config: []byte(`{}`)}
	b := &Destination{UserID: u.ID, Name: "b", Kind: "sftp", Config: []byte(`{}`)}
	s.AddDestination(ctx, a)
	s.AddDestination(ctx, b)
	if ag, _ := s.DestinationsByKind(ctx, "agent"); len(ag) != 1 || ag[0].ID != a.ID {
		t.Fatalf("by kind %v", ag)
	}
	if free, _ := s.DestinationNameFree(ctx, u.ID, "a"); free {
		t.Fatal("name a free")
	}
	if err := s.DeleteDestination(ctx, u.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteDestination(ctx, u.ID, a.ID); err != ErrNotFound {
		t.Fatalf("second delete: %v", err)
	}
}

func TestAccountEditing(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	u, _ := s.EnsureAdmin(ctx, "admin")
	var ids []int64
	for _, pl := range []string{"a", "b", "c"} {
		p, _ := s.NextPriority(ctx, u.ID)
		acct := &Account{UserID: u.ID, Plugin: pl, Priority: p, Enabled: true, Credentials: map[string]string{"token": pl}}
		if err := s.AddAccount(ctx, acct); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, acct.ID)
	}
	acct, err := s.Account(ctx, u.ID, ids[1])
	if err != nil || acct.Priority != 1 || acct.Credentials["token"] != "b" {
		t.Fatalf("%+v %v", acct, err)
	}
	acct.Label, acct.Enabled, acct.Credentials, acct.Cleanup = "second", false, map[string]string{"token": "b2"}, true
	if err := s.UpdateAccount(ctx, acct); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Account(ctx, u.ID, ids[1]); got.Label != "second" || got.Enabled || got.Credentials["token"] != "b2" || !got.Cleanup {
		t.Fatalf("after update %+v", got)
	}
	if err := s.OrderAccounts(ctx, u.ID, []int64{ids[2], 999, ids[0]}); err != nil {
		t.Fatal(err)
	}
	all, _ := s.Accounts(ctx, u.ID, false)
	if all[0].ID != ids[2] || all[1].ID != ids[0] || all[2].ID != ids[1] {
		t.Fatalf("order %d %d %d", all[0].ID, all[1].ID, all[2].ID)
	}
	if err := s.DeleteAccount(ctx, u.ID, ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Account(ctx, u.ID, ids[0]); err != ErrNotFound {
		t.Fatalf("deleted account: %v", err)
	}
	if err := s.DeleteAccount(ctx, u.ID+1, ids[1]); err != ErrNotFound {
		t.Fatalf("delete by another user: %v", err)
	}
}

func TestPauseQueued(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	bob := &User{Name: "bob", Role: "user", Enabled: true}
	s.AddUser(ctx, bob, "h")
	j, _ := s.CreateJob(ctx, bob.ID, "https://h/a", 0)
	if err := s.Resume(ctx, j.ID); err != ErrFinal {
		t.Fatalf("resume of a queued job: %v", err)
	}
	if err := s.PauseQueued(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimNext(ctx); err != ErrNotFound {
		t.Fatalf("paused job claimed: %v", err)
	}
	if err := s.PauseQueued(ctx, j.ID); err != ErrFinal {
		t.Fatalf("pause again: %v", err)
	}
	if err := s.Resume(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if c, err := s.ClaimNext(ctx); err != nil || c.ID != j.ID {
		t.Fatalf("resumed job not claimed: %v", err)
	}
	// running: paused by the engine with its bytes
	if err := s.Pause(ctx, j.ID, 1234); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Job(ctx, j.ID); got.State != StatePaused || got.BytesDone != 1234 {
		t.Fatalf("%+v", got)
	}
	if err := s.Cancel(ctx, j.ID); err != nil {
		t.Fatalf("cancel of a paused job: %v", err)
	}
}

func TestGiveAccountToAll(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	admin, _ := s.EnsureAdmin(ctx, "admin")
	a := &Account{UserID: admin.ID, Plugin: "a", Enabled: true, Credentials: map[string]string{"token": "a"}}
	b := &Account{UserID: admin.ID, Plugin: "b", Enabled: true, Credentials: map[string]string{"token": "b"}}
	s.AddAccount(ctx, a)
	s.AddAccount(ctx, b)
	bob := &User{Name: "bob", Role: "user", Enabled: true, Accounts: []int64{a.ID}}
	eve := &User{Name: "eve", Role: "user", Enabled: true}
	if err := s.AddUser(ctx, bob, "h"); err != nil {
		t.Fatal(err)
	}
	s.AddUser(ctx, eve, "h")
	if n, err := s.GiveAccountToAll(ctx, a.ID); err != nil || n != 1 {
		t.Fatalf("added %d %v", n, err)
	}
	if n, _ := s.GiveAccountToAll(ctx, a.ID); n != 0 {
		t.Fatalf("again: added %d", n)
	}
	for _, u := range []*User{bob, eve} {
		got, _ := s.UsableAccounts(ctx, u.ID)
		if len(got) != 1 || got[0].ID != a.ID {
			t.Fatalf("%s: %d accounts", u.Name, len(got))
		}
	}
	// the admin is not given his own account
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM user_accounts WHERE user_id = ?`, admin.ID).Scan(&n)
	if n != 0 {
		t.Fatalf("admin has %d", n)
	}
}

// TestAdminJobsDropped checks migration 9: the admin's jobs and destination go.
func TestAdminJobsDropped(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	admin, _ := s.EnsureAdmin(ctx, "admin")
	bob := &User{Name: "bob", Role: "user", Enabled: true}
	s.AddUser(ctx, bob, "h")
	d := &Destination{UserID: admin.ID, Name: "d", Kind: "agent", Config: json.RawMessage(`{}`)}
	s.AddDestination(ctx, d)
	admin.DestinationID = d.ID
	s.UpdateUser(ctx, admin, "")
	s.CreateJob(ctx, admin.ID, "https://h/a", 0)
	mine, _ := s.CreateJob(ctx, bob.ID, "https://h/b", 0)

	src, _ := migrations.ReadFile("migrations/0009_admin_configures.sql")
	if _, err := s.db.Exec(string(src)); err != nil {
		t.Fatal(err)
	}
	jobs, _ := s.Jobs(ctx, 0, 10)
	if len(jobs) != 1 || jobs[0].ID != mine.ID {
		t.Fatalf("jobs left: %+v", jobs)
	}
	if _, err := s.DestinationFor(ctx, admin.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("admin destination kept: %v", err)
	}
}

func TestSettings(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	if v, err := s.Setting(ctx, "x"); err != nil || v != "" {
		t.Fatalf("unset: %q %v", v, err)
	}
	s.SetSetting(ctx, "x", "1")
	s.SetSetting(ctx, "x", "2")
	if v, _ := s.Setting(ctx, "x"); v != "2" {
		t.Fatalf("set: %q", v)
	}
	if err := s.SetSecretSetting(ctx, "k", "secret"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := s.Setting(ctx, "k"); raw == "secret" || raw == "" {
		t.Fatalf("stored in clear: %q", raw)
	}
	if v, err := s.SecretSetting(ctx, "k"); err != nil || v != "secret" {
		t.Fatalf("secret: %q %v", v, err)
	}
	s.SetSecretSetting(ctx, "k", "")
	if v, _ := s.SecretSetting(ctx, "k"); v != "" {
		t.Fatalf("removed: %q", v)
	}
}

func TestSplitTorrent(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	u, _ := s.EnsureAdmin(ctx, "admin")
	acct := &Account{UserID: u.ID, Plugin: "rd", Enabled: true, Credentials: map[string]string{"token": "x"}}
	if err := s.AddAccount(ctx, acct); err != nil {
		t.Fatal(err)
	}
	j, err := s.CreateJob(ctx, u.ID, "magnet:?xt=urn:btih:00", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetRemote(ctx, j.ID, "rd", acct.ID, "ABC"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMeta(ctx, j.ID, "Show", 30); err != nil {
		t.Fatal(err)
	}
	j, _ = s.Job(ctx, j.ID)
	if j.RemoteID != "ABC" || j.Plugin != "rd" || j.AccountID != acct.ID || j.Name != "Show" || j.Size != 30 {
		t.Fatalf("job %+v", j)
	}
	kids, err := s.SplitTorrent(ctx, j, []Child{{URL: "https://h/d/1", Name: "a.mkv", Size: 10}, {URL: "https://h/d/2"}})
	if err != nil || len(kids) != 2 {
		t.Fatalf("split %v %v", kids, err)
	}
	if k := kids[0]; !k.Pinned || k.AccountID != acct.ID || k.Plugin != "rd" || k.Name != "a.mkv" || k.Size != 10 ||
		k.State != StateQueued || k.RemoteID != "ABC" {
		t.Fatalf("child %+v", k)
	}
	if _, err := s.Job(ctx, j.ID); err != ErrNotFound {
		t.Fatalf("torrent job still there: %v", err)
	}
	if n, err := s.TorrentPending(ctx, acct.ID, "ABC"); err != nil || n != 2 {
		t.Fatalf("pending %d %v", n, err)
	}
	s.Done(ctx, kids[0].ID, 12, "/a.mkv", 4096)
	s.Done(ctx, kids[1].ID, 77, "/b.mkv", 0)
	// the size announced stays, a size unknown becomes the bytes written
	if k, _ := s.Job(ctx, kids[0].ID); k.Size != 10 || k.BytesDone != 12 || k.AvgSpeed != 4096 {
		t.Fatalf("done with size: %+v", k)
	}
	if k, _ := s.Job(ctx, kids[1].ID); k.Size != 77 {
		t.Fatalf("done without size: %+v", k)
	}
	if n, _ := s.TorrentPending(ctx, acct.ID, "ABC"); n != 0 {
		t.Fatalf("pending %d after done and canceled", n)
	}
	j3, _ := s.CreateJob(ctx, u.ID, "magnet:?xt=urn:btih:02", 0)
	s.SetRemote(ctx, j3.ID, "rd", acct.ID, "DEF")
	if ids, err := s.TorrentsInUse(ctx, acct.ID); err != nil || len(ids) != 1 || ids[0] != "DEF" {
		t.Fatalf("in use %v %v", ids, err)
	}
	// a torrent canceled meanwhile is not split
	j2, _ := s.CreateJob(ctx, u.ID, "magnet:?xt=urn:btih:01", 0)
	s.Cancel(ctx, j2.ID)
	if _, err := s.SplitTorrent(ctx, j2, []Child{{URL: "https://h/d/3"}}); err != ErrFinal {
		t.Fatalf("split of a canceled job: %v", err)
	}
	if list, _ := s.Jobs(ctx, u.ID, 10); len(list) != 4 {
		t.Fatalf("jobs %d", len(list))
	}
}
