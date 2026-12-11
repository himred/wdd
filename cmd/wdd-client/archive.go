package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Archiving: a folder at the top of the directory that is mounted from
// elsewhere (another disk, e.g. -v /mnt/archive/alice:/downloads/alice)
// is an archive. Archiving a file moves it there; across two mounts a
// move is a copy then a removal, minutes for a big file: the client does it
// in the background, one file at a time, and the server only asks and
// follows. The queue is kept in the state directory: it goes on after a
// restart.
//
// A file is copied under a hidden name in the archive, given its final name
// once complete, and only then removed from where it was. A name taken in
// the archive is never replaced: the file becomes "name_1.ext".

// partPrefix marks the copies in progress in an archive.
const partPrefix = ".wdd-archive-"

// archiveItem is a file waiting to be archived: From under the directory,
// To a folder of an archive (the archive itself or one of its folders).
type archiveItem struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// archiveFail is a file that could not be archived.
type archiveFail struct {
	archiveItem
	Error string    `json:"error"`
	At    time.Time `json:"at"`
}

// archiveStatus is the answer to "archive-status@wdd".
type archiveStatus struct {
	Archives []string      `json:"archives"`
	Current  *archiveNow   `json:"current,omitempty"`
	Pending  []archiveItem `json:"pending"`
	Waiting  int           `json:"waiting"` // all the pending files, those listed or not
	Done     int           `json:"done"`    // archived since the client started
	Failed   []archiveFail `json:"failed"`  // the last failures
	Unpack   *unpackStatus `json:"unpack,omitempty"`
}

// archiveNow is the file being copied.
type archiveNow struct {
	archiveItem
	Size   int64 `json:"size"`
	Copied int64 `json:"copied"`
}

const (
	maxFailed   = 20
	maxListed   = 200
	maxQueue    = 10000
	copyBufSize = 1 << 20
)

type archiver struct {
	fs   *fsys
	file string // the queue on disk

	mu      sync.Mutex
	queue   []archiveItem
	current *archiveNow
	copied  atomic.Int64
	done    int
	failed  []archiveFail
	wake    chan struct{}

	// isArchive tells whether a top folder is mounted from elsewhere;
	// a variable for the tests
	isArchive func(name string) bool
	// noRename makes every move a copy, for the tests
	noRename bool
	// unpack: the extraction of the archives received, told in the status
	unpack *unpacker
}

func newArchiver(f *fsys, stateDir string) *archiver {
	a := &archiver{fs: f, file: filepath.Join(stateDir, "archive.json"), wake: make(chan struct{}, 1)}
	a.isArchive = func(name string) bool { return mounted(filepath.Join(f.dir, name), f.dir) }
	return a
}

// archives lists the archives: the folders at the top that are mounts.
func (a *archiver) archives() []string {
	d, err := a.fs.root.Open(".")
	if err != nil {
		return []string{}
	}
	defer d.Close()
	ents, err := d.ReadDir(-1)
	if err != nil {
		return []string{}
	}
	out := []string{}
	for _, e := range ents {
		n := e.Name()
		if !e.IsDir() || strings.HasPrefix(n, ".") || n == a.fs.hidden {
			continue
		}
		if a.isArchive(n) {
			out = append(out, n)
		}
	}
	return out
}

// load reads the queue left by the last run and removes the copies it left
// unfinished.
func (a *archiver) load() {
	b, err := os.ReadFile(a.file)
	if err == nil {
		var q []archiveItem
		if json.Unmarshal(b, &q) == nil {
			a.queue = q
		}
	}
	for _, arc := range a.archives() {
		d, err := a.fs.root.Open(arc)
		if err != nil {
			continue
		}
		ents, _ := d.ReadDir(-1)
		d.Close()
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), partPrefix) && !e.IsDir() {
				a.fs.root.Remove(path.Join(arc, e.Name()))
			}
		}
	}
	if len(a.queue) > 0 {
		log.Printf("archive: %d file(s) to archive from the last run", len(a.queue))
	}
}

// save writes the queue, the file being copied first; the caller holds mu.
func (a *archiver) save() {
	q := a.queue
	if a.current != nil {
		q = append([]archiveItem{a.current.archiveItem}, q...)
	}
	b, _ := json.Marshal(q)
	tmp := a.file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		os.Rename(tmp, a.file)
	}
}

// add queues files for a folder, an archive or out of one; it answers what
// was refused.
func (a *archiver) add(files []string, to string) (int, []string) {
	refused := []string{}
	to, err := a.fs.rel(to)
	// "." is the top of the directory
	if err != nil || (to != "." && hiddenPath(to)) {
		return 0, []string{fmt.Sprintf("%s: invalid folder", to)}
	}
	if fi, err := a.fs.root.Stat(to); err != nil || !fi.IsDir() {
		return 0, []string{fmt.Sprintf("%s: no such folder", to)}
	}
	// a move that touches no archive stays on one disk: not for here
	isArc := map[string]bool{}
	for _, n := range a.archives() {
		isArc[n] = true
	}
	toTop, _, _ := strings.Cut(to, "/")
	a.mu.Lock()
	defer a.mu.Unlock()
	queued := map[string]bool{}
	for _, it := range a.queue {
		queued[it.From] = true
	}
	if a.current != nil {
		queued[a.current.From] = true
	}
	n := 0
	for _, f := range files {
		rel, err := a.fs.rel(f)
		if err != nil || rel == "." || hiddenPath(rel) {
			refused = append(refused, f+": invalid name")
			continue
		}
		if path.Dir(rel) == to {
			refused = append(refused, f+": already in "+to)
			continue
		}
		if fromTop, _, _ := strings.Cut(rel, "/"); !isArc[fromTop] && !isArc[toTop] {
			refused = append(refused, f+": no archive on the way")
			continue
		}
		if queued[rel] {
			continue
		}
		fi, err := a.fs.root.Lstat(rel)
		if err != nil {
			refused = append(refused, f+": "+errText(err))
			continue
		}
		if !fi.Mode().IsRegular() {
			refused = append(refused, f+": not a file")
			continue
		}
		if len(a.queue) >= maxQueue {
			refused = append(refused, f+": queue full")
			continue
		}
		a.queue = append(a.queue, archiveItem{From: rel, To: to})
		queued[rel] = true
		n++
	}
	if n > 0 {
		a.save()
		select {
		case a.wake <- struct{}{}:
		default:
		}
	}
	return n, refused
}

// cancel takes files out of the queue (all when files is empty); the file
// being copied is not in the queue, it goes on.
func (a *archiver) cancel(files []string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	drop := map[string]bool{}
	for _, f := range files {
		if rel, err := a.fs.rel(f); err == nil {
			drop[rel] = true
		}
	}
	kept := a.queue[:0]
	n := 0
	for _, it := range a.queue {
		if len(files) == 0 || drop[it.From] {
			n++
			continue
		}
		kept = append(kept, it)
	}
	a.queue = kept
	if n > 0 {
		a.save()
	}
	return n
}

func (a *archiver) status() archiveStatus {
	arcs := a.archives()
	a.mu.Lock()
	defer a.mu.Unlock()
	st := archiveStatus{Archives: arcs, Waiting: len(a.queue), Done: a.done,
		Pending: append([]archiveItem{}, a.queue[:min(len(a.queue), maxListed)]...),
		Failed:  append([]archiveFail{}, a.failed...)}
	if a.current != nil {
		c := *a.current
		c.Copied = a.copied.Load()
		st.Current = &c
	}
	if a.unpack != nil {
		st.Unpack = a.unpack.status()
	}
	return st
}

// run archives the queue, until stop closes.
func (a *archiver) run(stop <-chan struct{}) {
	for {
		a.mu.Lock()
		if len(a.queue) == 0 {
			a.mu.Unlock()
			select {
			case <-stop:
				return
			case <-a.wake:
			}
			continue
		}
		it := a.queue[0]
		a.queue = a.queue[1:]
		a.current = &archiveNow{archiveItem: it}
		a.copied.Store(0)
		a.mu.Unlock()

		start := time.Now()
		final, size, err := a.move(it, stop)

		a.mu.Lock()
		a.current = nil
		if errors.Is(err, errStopped) {
			// the next run starts this file again
			a.queue = append([]archiveItem{it}, a.queue...)
			a.save()
			a.mu.Unlock()
			return
		}
		if err != nil {
			a.failed = append(a.failed, archiveFail{archiveItem: it, Error: errText(err), At: time.Now()})
			if len(a.failed) > maxFailed {
				a.failed = a.failed[len(a.failed)-maxFailed:]
			}
			log.Printf("archive: %s -> %s: %v", it.From, it.To, err)
		} else {
			a.done++
			log.Printf("archive: %s -> %s (%d bytes, %s)", it.From, final, size, time.Since(start).Round(time.Second))
		}
		a.save()
		a.mu.Unlock()
	}
}

var errStopped = errors.New("stopped")

// move archives one file: a rename when the archive is on the same mount,
// a copy then a removal otherwise. It returns the new path.
func (a *archiver) move(it archiveItem, stop <-chan struct{}) (string, int64, error) {
	r := a.fs.root
	fi, err := r.Lstat(it.From)
	if err != nil {
		return "", 0, err
	}
	if !fi.Mode().IsRegular() {
		return "", 0, errors.New("not a file")
	}
	size := fi.Size()
	a.mu.Lock()
	if a.current != nil {
		a.current.Size = size
	}
	a.mu.Unlock()
	if afi, err := r.Stat(it.To); err != nil || !afi.IsDir() {
		return "", size, fmt.Errorf("archive %s is not there", it.To)
	}
	final, err := freeName(r, it.To, path.Base(it.From))
	if err != nil {
		return "", size, err
	}
	if !a.noRename {
		err := r.Rename(it.From, final)
		if err == nil {
			return final, size, nil
		}
		if !errors.Is(err, syscall.EXDEV) {
			return "", size, err
		}
	}
	if st, err := statvfs(filepath.Join(a.fs.dir, it.To)); err == nil && int64(st.Bavail*st.Frsize) < size {
		return "", size, fmt.Errorf("not enough space in %s", it.To)
	}
	part := path.Join(it.To, partPrefix+path.Base(final))
	if err := a.copy(it.From, part, fi, stop); err != nil {
		r.Remove(part)
		return "", size, err
	}
	// the name may have been taken during the copy
	if final, err = freeName(r, it.To, path.Base(it.From)); err != nil {
		r.Remove(part)
		return "", size, err
	}
	if err := r.Rename(part, final); err != nil {
		r.Remove(part)
		return "", size, err
	}
	if err := r.Remove(it.From); err != nil {
		// both copies are there: the archive keeps its own
		return final, size, fmt.Errorf("archived as %s, but not removed: %w", final, err)
	}
	return final, size, nil
}

// copy copies a file under the root, with its time, and syncs it.
func (a *archiver) copy(from, to string, fi fs.FileInfo, stop <-chan struct{}) error {
	r := a.fs.root
	src, err := r.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := r.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	buf := make([]byte, copyBufSize)
	for {
		select {
		case <-stop:
			dst.Close()
			return errStopped
		default:
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, err := dst.Write(buf[:n]); err != nil {
				dst.Close()
				return err
			}
			a.copied.Add(int64(n))
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			dst.Close()
			return rerr
		}
	}
	if err := dst.Sync(); err != nil {
		dst.Close()
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	if got, err := r.Stat(to); err != nil || got.Size() != fi.Size() {
		return errors.New("the copy is not complete")
	}
	r.Chtimes(to, fi.ModTime(), fi.ModTime())
	return nil
}

// freeName finds a name not taken in dir: name, then "base_1.ext"...
func freeName(r *os.Root, dir, name string) (string, error) {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if base == "" {
		base, ext = name, ""
	}
	for i := 0; i <= 999; i++ {
		n := name
		if i > 0 {
			n = fmt.Sprintf("%s_%d%s", base, i, ext)
		}
		p := path.Join(dir, n)
		if _, err := r.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			return p, nil
		}
	}
	return "", fmt.Errorf("no free name for %s in %s", name, dir)
}

// hiddenPath: a path with a hidden part (the downloads in progress, the
// copies in progress, the state of the client).
func hiddenPath(rel string) bool {
	for _, p := range strings.Split(rel, "/") {
		if strings.HasPrefix(p, ".") {
			return true
		}
	}
	return false
}

// errText gives an error without the absolute paths of the client.
func errText(err error) string {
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

// -- Requests of the server ------------------------------------------------

// archiveRequest answers the requests of the server about archiving; ok is
// false for a request that is not one of them.
func (a *archiver) archiveRequest(kind string, payload []byte) (reply []byte, ok bool) {
	switch kind {
	case "archive-status@wdd":
		b, _ := json.Marshal(a.status())
		return b, true
	case "archive@wdd":
		var in struct {
			Files []string `json:"files"`
			To    string   `json:"to"`
		}
		if err := json.Unmarshal(payload, &in); err != nil {
			b, _ := json.Marshal(map[string]any{"queued": 0, "refused": []string{"bad request"}})
			return b, true
		}
		n, refused := a.add(in.Files, in.To)
		b, _ := json.Marshal(map[string]any{"queued": n, "refused": refused})
		return b, true
	case "archive-cancel@wdd":
		var in struct {
			Files []string `json:"files"`
		}
		json.Unmarshal(payload, &in)
		b, _ := json.Marshal(map[string]any{"canceled": a.cancel(in.Files)})
		return b, true
	}
	return nil, false
}
