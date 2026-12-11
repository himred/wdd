package tidy

import (
	"errors"
	"fmt"
	"io/fs"
	"path"

	"github.com/himred/wdd/internal/dest"
)

// Alert: the user is warned when Folder (empty: the whole destination)
// holds more than Limit bytes, its sub-folders included.
type Alert struct {
	Folder string `json:"folder"`
	Limit  int64  `json:"limit"`
}

// MaxAlerts bounds the alerts of a user.
const MaxAlerts = 10

// CheckAlerts validates the alerts and cleans their folders.
func CheckAlerts(alerts []Alert) ([]Alert, error) {
	if len(alerts) > MaxAlerts {
		return nil, fmt.Errorf("%d alerts at most", MaxAlerts)
	}
	out := make([]Alert, len(alerts))
	for i, a := range alerts {
		if a.Limit < 1<<20 || a.Limit > 1<<50 {
			return nil, fmt.Errorf("alert %d: limit from 1 MiB to 1 PiB", i+1)
		}
		if a.Folder != "" && a.Folder != "/" {
			f, err := cleanFolder(a.Folder)
			if err != nil {
				return nil, fmt.Errorf("alert %d: %v", i+1, err)
			}
			a.Folder = f
		} else {
			a.Folder = ""
		}
		out[i] = a
	}
	return out, nil
}

// Hit is an alert whose folder is over its limit.
type Hit struct {
	Folder string `json:"folder"`
	Size   int64  `json:"size"`
	Limit  int64  `json:"limit"`
}

// Limits of a walk, against a destination too big to be read.
const (
	maxDepth   = 32
	maxEntries = 200000
)

// Size adds up the files of dir and its sub-folders, but the folders skip
// at the top of the destination (the archives, on other disks). A missing
// folder weighs 0.
func Size(t dest.Tree, dir string, skip []string) (int64, error) {
	skipped := map[string]bool{}
	for _, s := range skip {
		skipped[s] = true
	}
	var total int64
	n := 0
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		entries, err := t.List(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if n++; n > maxEntries {
				return fmt.Errorf("more than %d files", maxEntries)
			}
			if !e.Dir {
				total += e.Size
				continue
			}
			if dir == "" && skipped[e.Name] {
				continue
			}
			if depth < maxDepth {
				if err := walk(path.Join(dir, e.Name), depth+1); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
		}
		return nil
	}
	err := walk(dir, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	return total, err
}

// Watch measures the folders of the alerts: the hits are those over their
// limit. The whole destination is measured without the folders skip (the
// archives); an alert on one of them measures it. A folder that cannot be
// measured is an error, the others go on.
func Watch(t dest.Tree, alerts []Alert, skip []string) ([]Hit, []string) {
	hits := []Hit{}
	errs := []string{}
	sizes := map[string]int64{}
	for _, a := range alerts {
		size, ok := sizes[a.Folder]
		if !ok {
			var err error
			if size, err = Size(t, a.Folder, skip); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", show(a.Folder), err))
				continue
			}
			sizes[a.Folder] = size
		}
		if size > a.Limit {
			hits = append(hits, Hit{Folder: a.Folder, Size: size, Limit: a.Limit})
		}
	}
	return hits, errs
}

func show(folder string) string {
	if folder == "" {
		return "/"
	}
	return folder
}
