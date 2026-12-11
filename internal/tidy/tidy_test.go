package tidy

import (
	"io/fs"
	"path"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/himred/wdd/internal/dest"
)

// memTree is a destination in memory: files by path, with their mtime.
type memTree struct {
	files map[string]int64
	dirs  map[string]bool
}

func (m *memTree) List(dir string) ([]dest.Entry, error) {
	if dir != "" && !m.dirs[dir] {
		return nil, fs.ErrNotExist
	}
	var out []dest.Entry
	for p, mt := range m.files {
		if path.Dir(p) == dir || (dir == "" && !strings.Contains(p, "/")) {
			out = append(out, dest.Entry{Name: path.Base(p), Size: 10, Mtime: mt})
		}
	}
	for d := range m.dirs {
		if path.Dir(d) == dir || (dir == "" && !strings.Contains(d, "/")) {
			out = append(out, dest.Entry{Name: path.Base(d), Dir: true})
		}
	}
	return out, nil
}

func (m *memTree) Remove(name string) error {
	if _, ok := m.files[name]; !ok {
		return fs.ErrNotExist
	}
	delete(m.files, name)
	return nil
}

func (m *memTree) Move(from, to string) error {
	if _, ok := m.files[to]; ok {
		return fs.ErrExist
	}
	if !m.dirs[path.Dir(to)] {
		return fs.ErrNotExist
	}
	m.files[to] = m.files[from]
	delete(m.files, from)
	return nil
}

func (m *memTree) MkdirAll(dir string) error {
	for d := dir; d != "."; d = path.Dir(d) {
		m.dirs[d] = true
	}
	return nil
}

func (m *memTree) Close() error { return nil }

func (m *memTree) names() string {
	var out []string
	for p := range m.files {
		out = append(out, p)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func TestRun(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	day := func(n int) int64 { return now.Add(-time.Duration(n)*24*time.Hour - time.Minute).Unix() }
	m := &memTree{
		files: map[string]int64{
			"new.mkv":        day(1),
			"week.mkv":       day(8),
			"old.mkv":        day(40),
			".down-abc":      day(50),
			"perso/keep.mkv": day(90),
			"Vus/a.mkv":      day(10),
			"Vus/b.mkv":      day(35),
			"Vus/week.mkv":   day(1),
		},
		dirs: map[string]bool{"perso": true, "Vus": true},
	}
	rules, err := Check([]Rule{
		{From: "/", Days: 7, Action: Move, Folder: " Vus/ "},
		{Days: 30, Action: Delete, Folder: "x"},
		{From: " /Vus/ ", Days: 30, Action: Delete},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rules[0].From != "" || rules[0].Folder != "Vus" || rules[1].Folder != "" || rules[2].From != "Vus" {
		t.Fatalf("checked %+v", rules)
	}
	res := Run(m, rules, now)
	// week.mkv goes to Vus under a free name, and stays there for this run;
	// old.mkv (40 days) is deleted, not moved; in Vus, only b.mkv is old
	// enough to go; perso has no rule
	want := ".down-abc Vus/a.mkv Vus/week.mkv Vus/week_1.mkv new.mkv perso/keep.mkv"
	if got := m.names(); got != want {
		t.Fatalf("files\n got %s\nwant %s", got, want)
	}
	if res.Moved != 1 || res.Deleted != 2 || res.Freed != 20 || len(res.Errors) != 0 {
		t.Fatalf("result %+v", res)
	}
	// each file is told, for the log
	moved, deleted := 0, int64(0)
	for _, f := range res.Files {
		if f.To == "" {
			deleted += f.Size
		} else if f.From == "week.mkv" && f.To == "Vus/week_1.mkv" {
			moved++
		}
	}
	if len(res.Files) != 3 || moved != 1 || deleted != 20 {
		t.Fatalf("files %+v", res.Files)
	}

	// a rule on a folder only: the top of the destination is left alone;
	// a chain of moves goes one step per run
	m = &memTree{
		files: map[string]int64{"top.mkv": day(90), "A/x.mkv": day(90), "A/y.mkv": day(2)},
		dirs:  map[string]bool{"A": true},
	}
	chain := []Rule{{From: "A", Days: 30, Action: Move, Folder: "B"}, {From: "B", Days: 30, Action: Delete}}
	Run(m, chain, now)
	if got := m.names(); got != "A/y.mkv B/x.mkv top.mkv" {
		t.Fatalf("first run %s", got)
	}
	Run(m, chain, now)
	if got := m.names(); got != "A/y.mkv top.mkv" {
		t.Fatalf("second run %s", got)
	}
	// a folder that does not exist is no error
	if res := Run(m, []Rule{{From: "absent", Days: 1, Action: Delete}}, now); len(res.Errors) != 0 {
		t.Fatalf("absent folder %+v", res)
	}

	// a folder made when missing, nested
	m = &memTree{files: map[string]int64{"f.bin": day(3)}, dirs: map[string]bool{}}
	res = Run(m, []Rule{{Days: 2, Action: Move, Folder: "a/b"}}, now)
	if m.names() != "a/b/f.bin" || res.Moved != 1 {
		t.Fatalf("nested %s %+v", m.names(), res)
	}
}

func TestCheck(t *testing.T) {
	for _, bad := range [][]Rule{
		{{Days: 0, Action: Delete}},
		{{Days: 3651, Action: Delete}},
		{{Days: 3, Action: "copy"}},
		{{Days: 3, Action: Move}},
		{{Days: 3, Action: Move, Folder: "../x"}},
		{{Days: 3, Action: Move, Folder: "/"}},
		{{Days: 3, Action: Move, Folder: ".cache"}},
		{{From: "../x", Days: 3, Action: Delete}},
		{{From: "Vus", Days: 3, Action: Move, Folder: "/Vus/"}},
		{{Days: 3, Action: Move, Folder: "A"}, {From: "A", Days: 3, Action: Move, Folder: "B"}, {From: "B", Days: 3, Action: Move, Folder: "/"}},
		{{From: "A", Days: 3, Action: Move, Folder: "B"}, {From: "B", Days: 9, Action: Move, Folder: "A"}},
	} {
		if _, err := Check(bad); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	r, err := Check([]Rule{{Days: 3, Action: Move, Folder: "/Archives//2026/"}})
	if err != nil || r[0].Folder != "Archives/2026" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestWatch(t *testing.T) {
	m := &memTree{
		files: map[string]int64{"a": 1, "Vus/b": 1, "Vus/2026/c": 1, "perso/d": 1},
		dirs:  map[string]bool{"Vus": true, "Vus/2026": true, "perso": true},
	}
	alerts, err := CheckAlerts([]Alert{{Folder: "/", Limit: 1 << 20}, {Folder: "Vus", Limit: 1 << 20}, {Folder: "absent", Limit: 1 << 20}})
	if err != nil || alerts[0].Folder != "" {
		t.Fatalf("%+v %v", alerts, err)
	}
	// every file of memTree weighs 10: no folder is over 1 MiB
	if s, _ := Size(m, "", nil); s != 40 {
		t.Fatalf("size of the destination %d", s)
	}
	// an archive is not in the destination, but measured on its own
	if s, _ := Size(m, "", []string{"Vus"}); s != 20 {
		t.Fatalf("size of the destination without Vus %d", s)
	}
	if s, _ := Size(m, "Vus", []string{"Vus"}); s != 20 {
		t.Fatalf("size of the archive Vus %d", s)
	}
	if s, _ := Size(m, "Vus", nil); s != 20 {
		t.Fatalf("size of Vus %d", s)
	}
	alerts[1].Limit = 15
	hits, errs := Watch(m, alerts, nil)
	if len(hits) != 1 || hits[0].Folder != "Vus" || hits[0].Size != 20 || len(errs) != 0 {
		t.Fatalf("hits %+v errs %v", hits, errs)
	}
	if _, err := CheckAlerts([]Alert{{Folder: "x", Limit: 100}}); err == nil {
		t.Fatal("tiny limit accepted")
	}
}
