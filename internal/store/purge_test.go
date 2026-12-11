package store

import (
	"context"
	"testing"
	"time"
)

// PurgeHistory drops the old finished jobs only: not the recent ones, not
// those still to do.
func TestPurgeHistory(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	u, _ := s.EnsureAdmin(ctx, "admin")
	old, _ := s.CreateJob(ctx, u.ID, "https://h/old", 0)
	s.Done(ctx, old.ID, 10, "/old", 0)
	recent, _ := s.CreateJob(ctx, u.ID, "https://h/recent", 0)
	s.Done(ctx, recent.ID, 10, "/recent", 0)
	queued, _ := s.CreateJob(ctx, u.ID, "https://h/queued", 0)
	past := time.Now().AddDate(0, 0, -40).Unix()
	s.db.Exec(`UPDATE jobs SET finished_at = ?, updated_at = ? WHERE id = ?`, past, past, old.ID)
	s.db.Exec(`UPDATE jobs SET created_at = ?, updated_at = ? WHERE id = ?`, past, past, queued.ID)

	n, err := s.PurgeHistory(ctx, time.Now().AddDate(0, 0, -30))
	if err != nil || n != 1 {
		t.Fatalf("purged %d, %v", n, err)
	}
	for _, id := range []int64{recent.ID, queued.ID} {
		if _, err := s.Job(ctx, id); err != nil {
			t.Fatalf("job %d: %v", id, err)
		}
	}
	if _, err := s.Job(ctx, old.ID); err == nil {
		t.Fatal("old job kept")
	}
}
