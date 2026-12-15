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

// Tracking: the downloads whose name holds a number such as S02E05 (or
// S02EP05) form a group per title, the part of the name before it; a group
// shows its last number only.

var trackRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s(\d{1,4})(?:e|ep)(\d{1,5})(?:[^0-9]|$)`)

// trackOf gives the group of a file name and the two parts of its number;
// ok is false for a name without a number or without a title before it.
func trackOf(name string) (group string, major, minor int, ok bool) {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	m := trackRe.FindStringSubmatchIndex(name)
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
	major, _ = strconv.Atoi(name[m[2]:m[3]])
	minor, _ = strconv.Atoi(name[m[4]:m[5]])
	return group, major, minor, true
}

// tracked is the last number of a group, when the group was last
// downloaded (zero while one of its jobs is not finished), and its last
// downloads of its other numbers, the last first, one per number.
type tracked struct {
	Job    *store.Job
	Last   time.Time
	Recent []*store.Job
}

// recentFiles: how many of the last downloads of a group are told
const recentFiles = 3

// lastTracked keeps the last number of each group: the highest first part,
// then the highest second part, then the last job of that number. The groups
// come in the order of their last download, as the list has it: a group with
// an unfinished job first, then the one finished last.
func lastTracked(jobs []*store.Job) []tracked {
	type best struct {
		job          *store.Job
		major, minor int
		busy         bool      // a job of the group is not finished
		last         time.Time // the last finished job of the group
		lastID       int64     // the last job of the group
		jobs         []*store.Job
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
	groups := map[string]*best{}
	for _, j := range jobs {
		g, s, e, ok := trackOf(j.Name)
		if !ok {
			continue
		}
		b := groups[g]
		if b == nil {
			b = &best{job: j, major: s, minor: e}
			groups[g] = b
		} else if s > b.major || (s == b.major && e > b.minor) ||
			(s == b.major && e == b.minor && j.ID > b.job.ID) {
			b.job, b.major, b.minor = j, s, e
		}
		if f := finished(j); f.IsZero() {
			b.busy = true
		} else if f.After(b.last) {
			b.last = f
		}
		b.lastID = max(b.lastID, j.ID)
		b.jobs = append(b.jobs, j)
	}
	all := make([]*best, 0, len(groups))
	for _, b := range groups {
		all = append(all, b)
	}
	// the last downloads first: the unfinished ones, then the last finished
	newer := func(a, b *store.Job) bool {
		fa, fb := finished(a), finished(b)
		if fa.IsZero() != fb.IsZero() {
			return fa.IsZero()
		}
		if !fa.Equal(fb) {
			return fa.After(fb)
		}
		return a.ID > b.ID
	}
	sort.Slice(all, func(i, k int) bool {
		a, b := all[i], all[k]
		if a.busy != b.busy {
			return a.busy
		}
		if !a.busy && !a.last.Equal(b.last) {
			return a.last.After(b.last)
		}
		return a.lastID > b.lastID
	})
	out := make([]tracked, 0, len(all))
	for _, b := range all {
		sort.Slice(b.jobs, func(i, k int) bool { return newer(b.jobs[i], b.jobs[k]) })
		t := tracked{Job: b.job}
		seen := map[[2]int]bool{{b.major, b.minor}: true}
		for _, j := range b.jobs {
			_, s, e, _ := trackOf(j.Name)
			if len(t.Recent) == recentFiles || seen[[2]int{s, e}] {
				continue
			}
			seen[[2]int{s, e}] = true
			t.Recent = append(t.Recent, j)
		}
		if !b.busy {
			t.Last = b.last
		}
		out = append(out, t)
	}
	return out
}
