// Package unpack extracts the archives written in a directory: once a file
// of an archive (zip, rar, 7z, rar and 7z in volumes too) is complete and
// every volume is there, it is extracted in the background, then the
// archive is removed. An archive holding one file gives that file next to
// it; one holding more gives a folder named after the archive, everything
// inside. An archive with a password stays as it is, and so does one still
// missing a volume until it comes.
//
// The extraction goes to a hidden folder next to the archive, renamed once
// complete: nothing half written is ever seen.
//
// The wdd client runs one on the directory it serves, the server one on
// each local destination that extracts.
package unpack

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// Prefix marks the extractions in progress: a folder to leave out of
	// the listings
	Prefix = ".wdd-unpack-"
	// quiet: time left to volumes finished together before a look
	quiet = 2 * time.Second
	// margin: space kept free on the disk
	margin = 64 << 20

	maxFailed   = 20
	maxQueue    = 10000
	copyBufSize = 1 << 20
)

var (
	// errIncomplete: a volume is missing, the archive waits for it
	errIncomplete = errors.New("volume missing")
	errPassword   = errors.New("password protected")
	errStopped    = errors.New("stopped")
)

// Fail is an archive that could not be extracted.
type Fail struct {
	File  string    `json:"file"`
	Error string    `json:"error"`
	At    time.Time `json:"at"`
}

// Now is the archive being extracted.
type Now struct {
	File string `json:"file"`
	Size int64  `json:"size"` // all its files, unpacked
	Done int64  `json:"done"`
}

// Status is the state of an unpacker.
type Status struct {
	Enabled bool   `json:"enabled"`
	Current *Now   `json:"current,omitempty"`
	Waiting int    `json:"waiting"`
	Done    int    `json:"done"` // since the start
	Failed  []Fail `json:"failed"`
}

// Event tells what becomes of an archive: Files are its volumes (the files
// that were written), State "waiting", "running", "done", "failed" (Error
// says why) or "" (nothing more to say).
type Event struct {
	Files []string `json:"files"`
	State string   `json:"state"`
	Error string   `json:"error,omitempty"`
}

// state is what is kept on disk.
type state struct {
	Enabled bool     `json:"enabled"`
	Due     []string `json:"due"`
	Failed  []Fail   `json:"failed"`
	Partial string   `json:"partial,omitempty"` // folder of the extraction cut short
}

// Unpacker extracts the archives of one directory, one at a time.
type Unpacker struct {
	root *os.Root
	dir  string // the directory on disk, for its free space
	file string
	tell func(Event)

	mu        sync.Mutex
	enabled   bool
	due       map[string]time.Time // first volume: when to look at it
	current   *Now
	partial   string
	extracted atomic.Int64
	done      int
	failed    []Fail
	wake      chan struct{}

	// Quiet is the wait after a file is written, before the archive is
	// looked at: a variable for the tests.
	Quiet time.Duration
}

// New gives the unpacker of the directory open as root, at dir on disk; it
// keeps its state in the file stateFile and tells each change to tell
// (nil: to no one), maybe with its own lock held: tell must not call it.
func New(root *os.Root, dir, stateFile string, tell func(Event)) *Unpacker {
	if tell == nil {
		tell = func(Event) {}
	}
	return &Unpacker{root: root, dir: dir, file: stateFile, tell: tell, due: map[string]time.Time{},
		wake: make(chan struct{}, 1), Quiet: quiet}
}

// Load reads the state left by the last run: the archives it had to look
// at are looked at again, the extraction it cut short is removed.
func (u *Unpacker) Load() {
	b, err := os.ReadFile(u.file)
	if err != nil {
		return
	}
	var st state
	if json.Unmarshal(b, &st) != nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.enabled, u.failed = st.Enabled, st.Failed
	for _, f := range st.Due {
		u.due[f] = time.Now().Add(u.Quiet)
	}
	if st.Partial != "" && strings.HasPrefix(path.Base(st.Partial), Prefix) {
		u.root.RemoveAll(st.Partial)
	}
	if len(u.due) > 0 {
		log.Printf("unpack: %d archive(s) to look at from the last run", len(u.due))
	}
}

// save writes the state; the caller holds mu.
func (u *Unpacker) save() {
	st := state{Enabled: u.enabled, Failed: u.failed, Partial: u.partial, Due: []string{}}
	for f := range u.due {
		st.Due = append(st.Due, f)
	}
	if u.current != nil {
		st.Due = append(st.Due, u.current.File)
	}
	slices.Sort(st.Due)
	b, _ := json.Marshal(st)
	tmp := u.file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		os.Rename(tmp, u.file)
	}
}

// SetEnabled turns the extraction on or off; off, the archives waiting
// stay as they are.
func (u *Unpacker) SetEnabled(on bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if on == u.enabled {
		return
	}
	u.enabled = on
	var dropped []string
	if !on {
		for f := range u.due {
			dropped = append(dropped, f)
		}
		clear(u.due)
	}
	u.save()
	log.Printf("unpack: %s", map[bool]string{true: "on", false: "off"}[on])
	for _, f := range dropped {
		u.event(u.members(f), "", "")
	}
}

// Written is told of each file finished, its path under the directory.
func (u *Unpacker) Written(rel string) {
	first, _, ok := archiveOf(rel)
	if !ok {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.enabled || len(u.due) >= maxQueue {
		return
	}
	// volumes finished together are looked at once
	u.due[first] = time.Now().Add(u.Quiet)
	// a failure of the archive is tried again with the new volume
	u.failed = slices.DeleteFunc(u.failed, func(f Fail) bool { return f.File == first })
	u.save()
	select {
	case u.wake <- struct{}{}:
	default:
	}
	u.event(u.members(first), "waiting", "")
}

// members lists the volumes of an archive that are there.
func (u *Unpacker) members(first string) []string {
	dir := path.Dir(first)
	out := []string{}
	d, err := u.root.Open(dir)
	if err != nil {
		return out
	}
	defer d.Close()
	ents, _ := d.ReadDir(-1)
	for _, e := range ents {
		p := path.Join(dir, e.Name())
		if f, _, ok := archiveOf(p); ok && f == first && e.Type().IsRegular() {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

func (u *Unpacker) event(files []string, state, msg string) {
	if len(files) > 0 {
		u.tell(Event{Files: files, State: state, Error: msg})
	}
}

// Status gives what the unpacker does.
func (u *Unpacker) Status() *Status {
	u.mu.Lock()
	defer u.mu.Unlock()
	st := &Status{Enabled: u.enabled, Waiting: len(u.due), Done: u.done, Failed: append([]Fail{}, u.failed...)}
	if u.current != nil {
		c := *u.current
		c.Done = u.extracted.Load()
		st.Current = &c
	}
	return st
}

// next gives the archive to look at now, or the time until the next one
// (0: none).
func (u *Unpacker) next() (string, time.Duration) {
	if !u.enabled {
		return "", 0
	}
	var first string
	var at time.Time
	for f, t := range u.due {
		if first == "" || t.Before(at) || (t.Equal(at) && f < first) {
			first, at = f, t
		}
	}
	if first == "" {
		return "", 0
	}
	if d := time.Until(at); d > 0 {
		return "", d
	}
	return first, 0
}

// Run extracts the archives, one at a time, until stop closes.
func (u *Unpacker) Run(stop <-chan struct{}) {
	for {
		u.mu.Lock()
		first, wait := u.next()
		if first == "" {
			u.mu.Unlock()
			var timer <-chan time.Time
			if wait > 0 {
				timer = time.After(wait)
			}
			select {
			case <-stop:
				return
			case <-u.wake:
			case <-timer:
			}
			continue
		}
		delete(u.due, first)
		u.current = &Now{File: first}
		u.extracted.Store(0)
		u.mu.Unlock()

		// the volumes, before they go
		files := u.members(first)
		start := time.Now()
		final, err := u.unpack(first, stop, func() { u.event(files, "running", "") })

		u.mu.Lock()
		u.current, u.partial = nil, ""
		switch {
		case errors.Is(err, errStopped):
			u.due[first] = time.Now()
			u.save()
			u.mu.Unlock()
			return
		case errors.Is(err, errIncomplete):
			// still waiting: the next volume puts it back
			log.Printf("unpack: %s: waiting for its other volumes", first)
		case err != nil:
			u.failed = append(u.failed, Fail{File: first, Error: ErrText(err), At: time.Now()})
			if len(u.failed) > maxFailed {
				u.failed = u.failed[len(u.failed)-maxFailed:]
			}
			log.Printf("unpack: %s: %v", first, err)
			u.event(files, "failed", ErrText(err))
		default:
			u.event(files, "done", "")
			u.done++
			log.Printf("unpack: %s -> %s (%s)", first, final, time.Since(start).Round(time.Second))
		}
		u.save()
		u.mu.Unlock()
	}
}

// ErrText is an error without the path it names.
func ErrText(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err.Error()
	}
	return err.Error()
}
