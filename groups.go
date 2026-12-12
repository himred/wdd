package main

import (
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/himred/wdd/internal/store"
)

// Groups: the downloads whose name holds a season and an episode (S02E05,
// S02EP05) form a group per title, the part of the name before them; a
// group shows its last episode only.

var episodeRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s(\d{1,4})(?:e|ep)(\d{1,5})(?:[^0-9]|$)`)

// episodeOf gives the group of a file name, its season and episode; ok is
// false for a name without an episode or without a title before it.
func episodeOf(name string) (group string, season, episode int, ok bool) {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	m := episodeRe.FindStringSubmatchIndex(name)
	if m == nil {
		return "", 0, 0, false
	}
	// the title, without case nor separators: "The.Show." is "the show"
	title := strings.Map(func(r rune) rune {
		switch r {
		case '.', '_', '-', '[', ']', '(', ')':
			return ' '
		}
		return r
	}, name[:m[2]-1])
	group = strings.ToLower(strings.Join(strings.Fields(title), " "))
	if group == "" {
		return "", 0, 0, false
	}
	season, _ = strconv.Atoi(name[m[2]:m[3]])
	episode, _ = strconv.Atoi(name[m[4]:m[5]])
	return group, season, episode, true
}

// lastEpisodes keeps the last episode of each group: the highest season,
// then the highest episode, then the last job of that episode. The groups
// come as the list does, the unfinished ones then the last finished, limit
// of them at most.
func lastEpisodes(jobs []*store.Job, limit int) []*store.Job {
	type best struct {
		job             *store.Job
		season, episode int
	}
	groups := map[string]*best{}
	for _, j := range jobs {
		g, s, e, ok := episodeOf(j.Name)
		if !ok {
			continue
		}
		b := groups[g]
		if b == nil || s > b.season || (s == b.season && e > b.episode) ||
			(s == b.season && e == b.episode && j.ID > b.job.ID) {
			groups[g] = &best{j, s, e}
		}
	}
	out := make([]*store.Job, 0, len(groups))
	for _, b := range groups {
		out = append(out, b.job)
	}
	// the time a job finished, zero for one not finished
	finished := func(j *store.Job) time.Time {
		switch {
		case j.State != store.StateDone:
			return time.Time{}
		case j.FinishedAt != nil:
			return *j.FinishedAt
		}
		return j.UpdatedAt
	}
	sort.Slice(out, func(i, k int) bool {
		fa, fb := finished(out[i]), finished(out[k])
		if fa.IsZero() != fb.IsZero() {
			return fa.IsZero()
		}
		if !fa.Equal(fb) {
			return fa.After(fb)
		}
		return out[i].ID > out[k].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
