package store

import (
	"context"
	"testing"
	"time"
)

func TestTrackJobs(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	u, _ := s.EnsureAdmin(ctx, "admin")
	add := func(name string, done bool, age time.Duration) int64 {
		j, _ := s.CreateJob(ctx, u.ID, "https://example.com/"+name, 0)
		s.db.Exec(`UPDATE jobs SET name = ? WHERE id = ?`, name, j.ID)
		if done {
			s.Done(ctx, j.ID, 1, "/x/"+name, 0)
			s.db.Exec(`UPDATE jobs SET finished_at = ? WHERE id = ?`, time.Now().Add(-age).Unix(), j.ID)
		}
		return j.ID
	}
	recent := add("Show.S01E02.mkv", true, 24*time.Hour)
	add("Show.S01E01.mkv", true, 40*24*time.Hour)
	queued := add("Other.S01E01.mkv", false, 0)
	add("Film.mkv", true, time.Hour)
	jobs, err := s.TrackJobs(ctx, u.ID, time.Now().AddDate(0, 0, -28))
	if err != nil {
		t.Fatal(err)
	}
	got := []int64{}
	for _, j := range jobs {
		got = append(got, j.ID)
	}
	// the old download is left out, the unfinished one kept
	if len(got) != 2 || got[0] != recent || got[1] != queued {
		t.Errorf("track jobs %v, want [%d %d]", got, recent, queued)
	}
}
