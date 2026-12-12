package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestHistory(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	u, _ := s.EnsureAdmin(ctx, "admin")
	other := &User{Name: "bob", Role: "user"}
	if err := s.AddUser(ctx, other, "x"); err != nil {
		t.Fatal(err)
	}

	finish := func(uid int64, url, name string, size int64, fail bool) *Job {
		j, _ := s.CreateJob(ctx, uid, url, 0)
		s.db.Exec(`UPDATE jobs SET plugin = 'rd', name = ?, size = ? WHERE id = ?`, name, size, j.ID)
		if fail {
			s.Fail(ctx, j.ID, 0, "quota", "q")
		} else {
			s.Done(ctx, j.ID, size, "/x/"+name, 0)
		}
		return j
	}
	a := finish(u.ID, "https://1fichier.com/?aaa", "Film.Alpha.mkv", 300, false)
	finish(u.ID, "https://uploady.to/bbb", "Serie.S01E01.mkv", 100, false)
	finish(u.ID, "https://uploady.to/ccc", "", 0, true)
	finish(other.ID, "https://1fichier.com/?ddd", "Film.Beta.mkv", 50, false)
	queued, _ := s.CreateJob(ctx, u.ID, "https://1fichier.com/?eee", 0)
	if err := s.Hide(ctx, a.ID); err != nil {
		t.Fatal(err)
	}

	get := func(f HistoryFilter) *HistoryPage {
		t.Helper()
		p, err := s.History(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := get(HistoryFilter{}); p.Total != 4 || p.Bytes != 450 {
		t.Fatalf("all users: %d jobs, %d bytes", p.Total, p.Bytes)
	}
	for _, j := range get(HistoryFilter{}).Jobs {
		if j.ID == queued.ID {
			t.Fatal("unfinished job listed")
		}
	}
	if p := get(HistoryFilter{UserID: u.ID}); p.Total != 3 || p.Bytes != 400 {
		t.Fatalf("one user: %d jobs, %d bytes", p.Total, p.Bytes)
	}
	if p := get(HistoryFilter{Query: "film MKV"}); p.Total != 2 {
		t.Fatalf("words: %d", p.Total)
	}
	if p := get(HistoryFilter{Query: "uploady"}); p.Total != 2 {
		t.Fatalf("link: %d", p.Total)
	}
	if p := get(HistoryFilter{State: StateFailed}); p.Total != 1 || p.Bytes != 0 {
		t.Fatalf("failed: %d", p.Total)
	}
	// a job taken off the list of the home page stays in the history
	found := false
	for _, j := range get(HistoryFilter{}).Jobs {
		found = found || j.ID == a.ID
	}
	if !found {
		t.Fatal("the job taken off the list is not in the history")
	}
	if p := get(HistoryFilter{Sort: "size", Desc: true, Limit: 2}); len(p.Jobs) != 2 || p.Total != 4 || p.Jobs[0].Size != 300 {
		t.Fatalf("sort by size: %+v", p.Jobs)
	}
	if p := get(HistoryFilter{Sort: "size", Limit: 2, Offset: 2}); len(p.Jobs) != 2 || p.Jobs[1].Size != 300 {
		t.Fatalf("second page: %+v", p.Jobs)
	}
	// by start: a job that started long ago and ended now
	s.db.Exec(`UPDATE jobs SET started_at = ? WHERE id = ?`, time.Now().Add(-48*time.Hour).Unix(), a.ID)
	if p := get(HistoryFilter{ByStart: true, To: time.Now().Add(-24 * time.Hour)}); p.Total != 1 || p.Jobs[0].ID != a.ID {
		t.Fatalf("started before: %+v", p.Jobs)
	}
	if p := get(HistoryFilter{ByStart: true, Desc: true}); p.Jobs[len(p.Jobs)-1].ID != a.ID {
		t.Fatalf("by start, oldest last: %d", p.Jobs[len(p.Jobs)-1].ID)
	}
	if p := get(HistoryFilter{To: time.Now().Add(-time.Hour)}); p.Total != 0 {
		t.Fatalf("before: %d", p.Total)
	}
	if p := get(HistoryFilter{From: time.Now().Add(-time.Hour)}); p.Total != 4 {
		t.Fatalf("after: %d", p.Total)
	}
	if jobs, err := s.Finished(ctx, other.ID, time.Time{}); err != nil || len(jobs) != 1 {
		t.Fatalf("finished: %d %v", len(jobs), err)
	}
	if first, err := s.FirstFinished(ctx, 0); err != nil || time.Since(first) > time.Minute {
		t.Fatalf("first: %v %v", first, err)
	}
	if first, _ := s.FirstFinished(ctx, 999); !first.IsZero() {
		t.Fatalf("no job: %v", first)
	}
}

// TestJobsHistory checks the home list: every unfinished job, then only the
// last finished ones, hidden ones counted.
func TestJobsHistory(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	u := &User{Name: "bob", Role: "user"}
	if err := s.AddUser(ctx, u, "x"); err != nil {
		t.Fatal(err)
	}
	var done []*Job
	for i := range 5 {
		j, _ := s.CreateJob(ctx, u.ID, "https://h/d", 0)
		s.Done(ctx, j.ID, 1, "/x", 0)
		// finished in the reverse order of creation
		s.db.Exec(`UPDATE jobs SET finished_at = ? WHERE id = ?`, 1000-i, j.ID)
		done = append(done, j)
	}
	s.Hide(ctx, done[0].ID)
	q1, _ := s.CreateJob(ctx, u.ID, "https://h/q", 0)
	q2, _ := s.CreateJob(ctx, u.ID, "https://h/q", 0)

	list, err := s.Jobs(ctx, u.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, j := range list {
		ids = append(ids, j.ID)
	}
	want := []int64{q1.ID, q2.ID, done[0].ID, done[1].ID}
	if fmt.Sprint(ids) != fmt.Sprint(want) {
		t.Fatalf("jobs %v, want %v", ids, want)
	}
	if !list[2].Hidden || list[3].Hidden {
		t.Fatalf("hidden: %v %v", list[2].Hidden, list[3].Hidden)
	}
	if list, _ := s.Jobs(ctx, u.ID, 0); len(list) != 2 {
		t.Fatalf("history 0: %d jobs", len(list))
	}
}
