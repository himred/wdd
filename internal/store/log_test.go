package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestLog(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	admin, _ := s.EnsureAdmin(ctx, "admin")
	home := &Destination{UserID: admin.ID, Name: "Maison", Kind: "agent", Config: json.RawMessage(`{}`)}
	if err := s.AddDestination(ctx, home); err != nil {
		t.Fatal(err)
	}
	bob := &User{Name: "bob", Enabled: true, DestinationID: home.ID}
	if err := s.AddUser(ctx, bob, "h"); err != nil {
		t.Fatal(err)
	}
	ann := &User{Name: "ann", Enabled: true, DestinationID: home.ID}
	s.AddUser(ctx, ann, "h")
	j, err := s.CreateJob(ctx, bob.ID, "https://h/1", home.ID)
	if err != nil {
		t.Fatal(err)
	}

	// not started: no destination yet, that of its user
	fresh, _ := s.CreateJob(ctx, ann.ID, "https://h/2", 0)
	if err := s.AddLogs(ctx, []LogLine{{At: time.Unix(1_700_000_000, 0), Kind: "job", Message: "job 2: added", JobID: fresh.ID}}); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Log(ctx, LogFilter{Kind: "job"}); p.Total != 1 || p.Entries[0].DestName != "Maison" || p.Entries[0].UserName != "ann" {
		t.Fatalf("job without destination %+v", p.Entries)
	}
	// a line about the files of a user: his destination; not without UserDest
	if err := s.AddLogs(ctx, []LogLine{
		{At: time.Unix(1_700_000_000, 0), Kind: "file", Message: "rules of ann", UserID: ann.ID, UserDest: true},
		{At: time.Unix(1_700_000_000, 0), Kind: "auth", Message: "login ann", UserName: "ann"},
	}); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Log(ctx, LogFilter{Kind: "file"}); p.Total != 1 || p.Entries[0].DestName != "Maison" {
		t.Fatalf("user destination %+v", p.Entries)
	}
	if p, _ := s.Log(ctx, LogFilter{Kind: "auth"}); p.Total != 1 || p.Entries[0].DestName != "" || p.Entries[0].UserName != "ann" {
		t.Fatalf("login %+v", p.Entries)
	}
	s.PurgeLog(ctx, time.Unix(1_700_000_001, 0))

	t0 := time.Unix(1_800_000_000, 0)
	err = s.AddLogs(ctx, []LogLine{
		{At: t0, Kind: "dest", Message: `agent "Maison" connected from 1.2.3.4`, DestName: "Maison"},
		{At: t0.Add(time.Second), Kind: "file", Message: `ann deleted /x on "Maison"`, UserName: "ann", DestName: "Maison"},
		{At: t0.Add(2 * time.Second), Kind: "job", Level: LogError, Message: "job 1: failed (x)", JobID: j.ID},
		{At: t0.Add(3 * time.Second), Kind: "server", Message: "stopped"},
		// names and ids that match nothing stay empty
		{At: t0.Add(4 * time.Second), Kind: "file", Message: `zed deleted /y on "Ailleurs"`, UserName: "zed", DestName: "Ailleurs", JobID: 999},
	})
	if err != nil {
		t.Fatal(err)
	}

	all, err := s.Log(ctx, LogFilter{})
	if err != nil || all.Total != 5 || all.Entries[0].Message != `zed deleted /y on "Ailleurs"` {
		t.Fatalf("all %+v %v", all, err)
	}
	if e := all.Entries[0]; e.UserID != nil || e.DestID != nil || e.JobID != nil {
		t.Fatalf("unknown names tied: %+v", e)
	}
	// the job gives its user and destination
	job := all.Entries[2]
	if job.UserName != "bob" || job.DestName != "Maison" || job.JobID == nil || *job.JobID != j.ID || job.Level != LogError {
		t.Fatalf("job line %+v", job)
	}

	// bob sees the connection and his job, not what ann did
	mine, _ := s.Log(ctx, LogFilter{DestID: home.ID, Viewer: bob.ID})
	if mine.Total != 2 || mine.Entries[0].Kind != "job" || mine.Entries[1].Kind != "dest" {
		t.Fatalf("bob %+v", mine.Entries)
	}
	if p, _ := s.Log(ctx, LogFilter{DestID: home.ID}); p.Total != 3 {
		t.Fatalf("destination %d", p.Total)
	}
	if p, _ := s.Log(ctx, LogFilter{Level: LogWarn}); p.Total != 1 {
		t.Fatalf("warnings %d", p.Total)
	}
	if p, _ := s.Log(ctx, LogFilter{Query: "CONNECTED 1.2"}); p.Total != 1 {
		t.Fatalf("query %d", p.Total)
	}
	if p, _ := s.Log(ctx, LogFilter{Kind: "file", Limit: 1, Offset: 1}); p.Total != 2 || len(p.Entries) != 1 || p.Entries[0].UserName != "ann" {
		t.Fatalf("page %+v", p)
	}

	if n, err := s.PurgeLog(ctx, t0.Add(2*time.Second)); err != nil || n != 2 {
		t.Fatalf("purge %d %v", n, err)
	}
}
