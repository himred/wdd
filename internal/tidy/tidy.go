// Package tidy applies the cleanup rules of a user to his destination: what
// to do with the files of a folder there for more than some days.
package tidy

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"time"

	"github.com/himred/wdd/internal/dest"
)

// Actions of a rule.
const (
	Delete = "delete"
	Move   = "move"
)

// Rule: the files of From (the top of the destination when empty), not its
// sub-folders, older than Days are deleted, or moved into Folder (made if
// missing).
type Rule struct {
	From   string `json:"from"`
	Days   int    `json:"days"`
	Action string `json:"action"`
	Folder string `json:"folder,omitempty"`
}

// Limits of the rules.
const (
	MaxRules  = 10
	MaxDays   = 3650
	maxFolder = 200
)

// Check validates the rules and cleans their folders. A move into the
// folder it takes from, or moves that would bring a file back where it was,
// are refused.
func Check(rules []Rule) ([]Rule, error) {
	if len(rules) > MaxRules {
		return nil, fmt.Errorf("%d rules at most", MaxRules)
	}
	out := make([]Rule, len(rules))
	for i, r := range rules {
		from, err := cleanSource(r.From)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %v", i+1, err)
		}
		r.From = from
		if r.Days < 1 || r.Days > MaxDays {
			return nil, fmt.Errorf("rule %d: days from 1 to %d", i+1, MaxDays)
		}
		switch r.Action {
		case Delete:
			r.Folder = ""
		case Move:
			if to, _ := cleanSource(r.Folder); to == "" && strings.TrimSpace(r.Folder) != "" {
				return nil, fmt.Errorf("rule %d: a move goes into a folder, not the top of the destination", i+1)
			}
			f, err := cleanFolder(r.Folder)
			if err != nil {
				return nil, fmt.Errorf("rule %d: %v", i+1, err)
			}
			if f == r.From {
				return nil, fmt.Errorf("rule %d: move into the folder it takes from", i+1)
			}
			r.Folder = f
		default:
			return nil, fmt.Errorf("rule %d: action is delete or move", i+1)
		}
		out[i] = r
	}
	if f := loop(out); f != "" {
		return nil, fmt.Errorf("moves come back to %s", show(f))
	}
	return out, nil
}

// cleanSource is the folder a rule takes from: "" for the top of the
// destination ("" or "/"), else a clean folder.
func cleanSource(f string) (string, error) {
	if strings.Trim(strings.TrimSpace(strings.ReplaceAll(f, "\\", "/")), "/") == "" {
		return "", nil
	}
	return cleanFolder(f)
}

// loop returns a folder that the moves of the rules bring files back to,
// "" when there is none.
func loop(rules []Rule) string {
	next := map[string][]string{}
	for _, r := range rules {
		if r.Action == Move {
			next[r.From] = append(next[r.From], r.Folder)
		}
	}
	// 1: being walked, 2: done
	state := map[string]int{}
	var visit func(f string) string
	visit = func(f string) string {
		state[f] = 1
		for _, n := range next[f] {
			switch state[n] {
			case 1:
				return n
			case 0:
				if c := visit(n); c != "" {
					return c
				}
			}
		}
		state[f] = 2
		return ""
	}
	for f := range next {
		if state[f] == 0 {
			if c := visit(f); c != "" {
				return c
			}
		}
	}
	return ""
}

// cleanFolder makes a folder relative to the destination directory, under
// it: "a/b", never "", "..", or a hidden name.
func cleanFolder(f string) (string, error) {
	f = strings.TrimSpace(strings.ReplaceAll(f, "\\", "/"))
	if f == "" {
		return "", errors.New("folder missing")
	}
	if len(f) > maxFolder {
		return "", fmt.Errorf("folder: %d characters at most", maxFolder)
	}
	parts := []string{}
	for _, p := range strings.Split(f, "/") {
		p = strings.TrimSpace(p)
		switch {
		case p == "":
			continue
		case p == "." || p == "..":
			return "", errors.New("folder: no . or ..")
		case strings.HasPrefix(p, "."):
			return "", errors.New("folder: no hidden name")
		case strings.ContainsAny(p, "\x00:*?\"<>|"):
			return "", errors.New("folder: invalid character")
		}
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		return "", errors.New("folder missing")
	}
	return path.Join(parts...), nil
}

// Result tells what a run did.
type Result struct {
	Deleted int      `json:"deleted"`
	Moved   int      `json:"moved"`
	Freed   int64    `json:"freed"` // bytes deleted
	Errors  []string `json:"errors"`
	// Files: each file deleted or moved, for the log
	Files []Done `json:"-"`
}

// Done is a file a run deleted (To empty) or moved.
type Done struct {
	From string
	To   string
	Size int64
}

// Run applies the rules, folder by folder. In a folder, a file follows
// the rule with the most days among those it is old enough for. The
// sub-folders, hidden files (the downloads in progress among them) and the
// folders without a rule are left alone. A file moved by the run is not
// looked at again before the next one.
func Run(t dest.Tree, rules []Rule, now time.Time) Result {
	res := Result{Errors: []string{}}
	if len(rules) == 0 {
		return res
	}
	fail := func(format string, a ...any) {
		if len(res.Errors) < 20 {
			res.Errors = append(res.Errors, fmt.Sprintf(format, a...))
		}
	}

	// the folders, in the order of their first rule
	var froms []string
	byFrom := map[string][]*Rule{}
	for i := range rules {
		r := &rules[i]
		if _, ok := byFrom[r.From]; !ok {
			froms = append(froms, r.From)
		}
		byFrom[r.From] = append(byFrom[r.From], r)
	}
	// pick is the rule of a folder for a file of that age
	pick := func(from string, age time.Duration) *Rule {
		var best *Rule
		for _, r := range byFrom[from] {
			if age >= time.Duration(r.Days)*24*time.Hour && (best == nil || r.Days > best.Days) {
				best = r
			}
		}
		return best
	}
	made := map[string]bool{}
	// arrived: the files moved by this run
	arrived := map[string]bool{}
	apply := func(r *Rule, e dest.Entry) {
		name := path.Join(r.From, e.Name)
		switch r.Action {
		case Delete:
			if err := t.Remove(name); err != nil {
				fail("delete %s: %v", name, err)
				return
			}
			res.Deleted++
			res.Freed += e.Size
			res.Files = append(res.Files, Done{From: name, Size: e.Size})
		case Move:
			if !made[r.Folder] {
				if err := t.MkdirAll(r.Folder); err != nil {
					fail("folder %s: %v", r.Folder, err)
					return
				}
				made[r.Folder] = true
			}
			for _, n := range Candidates(e.Name, 100) {
				to := path.Join(r.Folder, n)
				err := t.Move(name, to)
				if errors.Is(err, fs.ErrExist) {
					continue
				}
				if err != nil {
					fail("move %s: %v", name, err)
					return
				}
				res.Moved++
				res.Files = append(res.Files, Done{From: name, To: to, Size: e.Size})
				arrived[to] = true
				return
			}
			fail("move %s: no free name in %s", name, r.Folder)
		}
	}

	for _, from := range froms {
		entries, err := t.List(from)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			fail("list %s: %v", show(from), err)
			continue
		}
		for _, e := range entries {
			if e.Dir || strings.HasPrefix(e.Name, ".") || arrived[path.Join(from, e.Name)] {
				continue
			}
			if r := pick(from, now.Sub(time.Unix(e.Mtime, 0))); r != nil {
				apply(r, e)
			}
		}
	}
	return res
}

// Candidates returns the names to try in a folder: name, then
// "base_1.ext" up to n.
func Candidates(name string, n int) []string {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if base == "" {
		base, ext = name, ""
	}
	out := []string{name}
	for i := 1; i <= n; i++ {
		out = append(out, fmt.Sprintf("%s_%d%s", base, i, ext))
	}
	return out
}
