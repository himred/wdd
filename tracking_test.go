package main

import (
	"slices"
	"testing"
	"time"

	"github.com/himred/wdd/internal/store"
)

func TestTrackOf(t *testing.T) {
	for _, c := range []struct {
		name, group string
		s, e        int
	}{
		{"The.Show.S02E05.1080p.WEB.mkv", "the show", 2, 5},
		{"the show s02ep05.mkv", "the show", 2, 5},
		{"The_Show - S10E101 - Title.mkv", "the show", 10, 101},
		{"Folder/The.Show.S01E02.mkv", "the show", 1, 2},
		{"Show.S01E01E02.mkv", "show", 1, 1},
		{"S01E01.mkv", "", 0, 0},
		{"Show.S01.Complete.mkv", "", 0, 0},
		{"BossE01.mkv", "", 0, 0},
		{"Movies2021E01.mkv", "", 0, 0},
		{"Film.mkv", "", 0, 0},
	} {
		g, s, e, ok := trackOf(c.name)
		if g != c.group || s != c.s || e != c.e || ok != (c.group != "") {
			t.Errorf("trackOf(%q) = %q %d %d %v", c.name, g, s, e, ok)
		}
	}
}

func TestLastTracked(t *testing.T) {
	jobs := []*store.Job{
		{ID: 1, Name: "The.Show.S02E55.mkv"},
		{ID: 2, Name: "The Show S03E01.mkv"},
		{ID: 3, Name: "the.show.s02e60.mkv"},
		{ID: 4, Name: "Other.S01E04.mkv"},
		{ID: 5, Name: "Other.S01E05.mkv"},
		{ID: 6, Name: "Other.S01E05.mkv"}, // downloaded again: the last job
		{ID: 7, Name: "Film.2021.mkv"},
	}
	ids := func(ts []tracked) []int64 {
		out := []int64{}
		for _, t := range ts {
			out = append(out, t.Job.ID)
		}
		return out
	}
	// all unfinished: the last added first
	if got := ids(lastTracked(jobs)); !slices.Equal(got, []int64{6, 2}) {
		t.Errorf("last tracked %v, want [6 2]", got)
	}
	// finished: the last finished first, the unfinished before
	at := time.Now()
	for _, j := range jobs {
		j.State = store.StateDone
		f := at.Add(-time.Duration(j.ID) * time.Hour)
		j.FinishedAt = &f
	}
	jobs[1].FinishedAt = nil // done before finished_at was kept
	jobs[1].UpdatedAt = at.Add(-time.Minute)
	jobs = append(jobs, &store.Job{ID: 8, Name: "Third.S01E01.mkv", State: store.StateQueued})
	if got := ids(lastTracked(jobs)); !slices.Equal(got, []int64{8, 2, 6}) {
		t.Errorf("last tracked %v, want [8 2 6]", got)
	}
	// an older number downloaded again puts its title first, the tile
	// still on the last number
	f := at.Add(time.Minute)
	jobs = append(jobs, &store.Job{ID: 9, Name: "Other.S01E04.mkv", State: store.StateDone, FinishedAt: &f})
	jobs[7].State = store.StateDone
	jobs[7].FinishedAt = &at
	got := lastTracked(jobs)
	if !slices.Equal(ids(got), []int64{6, 8, 2}) {
		t.Errorf("downloaded again: %v, want [6 8 2]", ids(got))
	}
	// the last downloads of the other numbers of a title, the last first,
	// one per number: S01E05 is the tile, S01E04 twice (9 and 4), the last kept
	if r := got[0].Recent; len(r) != 1 || r[0].ID != 9 {
		t.Errorf("recent of Other: %v", ids([]tracked{{Job: r[0]}}))
	}
	// the tile tells when its title was last downloaded
	if !got[0].Last.Equal(f) || !got[1].Last.Equal(at) {
		t.Errorf("last downloads %v %v, want %v %v", got[0].Last, got[1].Last, f, at)
	}
}
