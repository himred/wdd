package main

import (
	"archive/zip"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bodgit/sevenzip"
	"github.com/nwaples/rardecode/v2"
	"golang.org/x/crypto/ssh"
)

// Unpacking: once the server has written an archive (zip, rar, 7z, rar and
// 7z in volumes too) and every volume is there, the client extracts it in
// the background, then removes the archive. An archive holding one file
// gives that file next to it; one holding more gives a folder named after
// the archive, everything inside. An archive with a password stays as it
// is, and so does one still missing a volume until it comes. The admin
// turns it on per destination; the server tells the client at each
// connection, the client keeps it.
//
// The extraction goes to a hidden folder next to the archive, renamed once
// complete: nothing half written is ever seen.

const (
	// tempPrefix starts the names of the files the server is writing:
	// renamed from one, a file is complete
	tempPrefix = ".down-"
	// unpackPrefix marks the extractions in progress
	unpackPrefix = ".wdd-unpack-"
	// unpackQuiet: time left to the other volumes after one is written
	unpackQuiet = 20 * time.Second
	// unpackMargin: space kept free on the disk
	unpackMargin = 64 << 20
)

var (
	// errIncomplete: a volume is missing, the archive waits for it
	errIncomplete = errors.New("volume missing")
	errPassword   = errors.New("password protected")
)

// unpackFail is an archive that could not be extracted.
type unpackFail struct {
	File  string    `json:"file"`
	Error string    `json:"error"`
	At    time.Time `json:"at"`
}

// unpackNow is the archive being extracted.
type unpackNow struct {
	File string `json:"file"`
	Size int64  `json:"size"` // all its files, unpacked
	Done int64  `json:"done"`
}

// unpackStatus is the unpacking part of "archive-status@wdd".
type unpackStatus struct {
	Enabled bool         `json:"enabled"`
	Current *unpackNow   `json:"current,omitempty"`
	Waiting int          `json:"waiting"`
	Done    int          `json:"done"` // since the client started
	Failed  []unpackFail `json:"failed"`
}

// unpackEvent tells the server what becomes of an archive: Files are its
// volumes (the files the server wrote), State "waiting", "running",
// "done", "failed" (Error says why) or "" (nothing: waits for a volume).
type unpackEvent struct {
	Files []string `json:"files"`
	State string   `json:"state"`
	Error string   `json:"error,omitempty"`
}

// maxOutbox bounds the events kept while the server is away.
const maxOutbox = 500

// unpackState is what the client keeps on disk.
type unpackState struct {
	Enabled bool         `json:"enabled"`
	Due     []string     `json:"due"`
	Failed  []unpackFail `json:"failed"`
	Partial string       `json:"partial,omitempty"` // folder of the extraction cut short
}

type unpacker struct {
	fs   *fsys
	file string

	mu        sync.Mutex
	enabled   bool
	due       map[string]time.Time // first volume: when to look at it
	current   *unpackNow
	partial   string
	extracted atomic.Int64
	done      int
	failed    []unpackFail
	wake      chan struct{}

	// the events for the server, sent while connected
	outMu  sync.Mutex
	outbox []unpackEvent
	conn   ssh.Conn
	flush  chan struct{}

	quiet time.Duration // a variable for the tests
}

func newUnpacker(f *fsys, stateDir string) *unpacker {
	return &unpacker{fs: f, file: filepath.Join(stateDir, "unpack.json"), due: map[string]time.Time{},
		wake: make(chan struct{}, 1), flush: make(chan struct{}, 1), quiet: unpackQuiet}
}

// load reads the state left by the last run: the archives it had to look
// at are looked at again, the extraction it cut short is removed.
func (u *unpacker) load() {
	b, err := os.ReadFile(u.file)
	if err != nil {
		return
	}
	var st unpackState
	if json.Unmarshal(b, &st) != nil {
		return
	}
	u.enabled, u.failed = st.Enabled, st.Failed
	for _, f := range st.Due {
		u.due[f] = time.Now().Add(u.quiet)
	}
	if st.Partial != "" && strings.HasPrefix(path.Base(st.Partial), unpackPrefix) {
		u.fs.root.RemoveAll(st.Partial)
	}
	if len(u.due) > 0 {
		log.Printf("unpack: %d archive(s) to look at from the last run", len(u.due))
	}
}

// save writes the state; the caller holds mu.
func (u *unpacker) save() {
	st := unpackState{Enabled: u.enabled, Failed: u.failed, Partial: u.partial, Due: []string{}}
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

func (u *unpacker) setEnabled(on bool) {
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
		u.tell(u.members(f), "", "")
	}
}

// written is called for each file the server has finished writing.
func (u *unpacker) written(rel string) {
	first, _, ok := archiveOf(rel)
	if !ok {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.enabled || len(u.due) >= maxQueue {
		return
	}
	// waits for the other volumes: each one puts it off again
	u.due[first] = time.Now().Add(u.quiet)
	// a failure of the archive is tried again with the new volume
	u.failed = slices.DeleteFunc(u.failed, func(f unpackFail) bool { return f.File == first })
	u.save()
	select {
	case u.wake <- struct{}{}:
	default:
	}
	u.tell(u.members(first), "waiting", "")
}

// members lists the volumes of an archive that are there.
func (u *unpacker) members(first string) []string {
	dir := path.Dir(first)
	out := []string{}
	d, err := u.fs.root.Open(dir)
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
	return out
}

// tell queues an event for the server; the caller may hold mu or not, the
// outbox has its own turn.
func (u *unpacker) tell(files []string, state, msg string) {
	if len(files) == 0 {
		return
	}
	u.outMu.Lock()
	u.outbox = append(u.outbox, unpackEvent{Files: files, State: state, Error: msg})
	if len(u.outbox) > maxOutbox {
		u.outbox = u.outbox[len(u.outbox)-maxOutbox:]
	}
	u.outMu.Unlock()
	select {
	case u.flush <- struct{}{}:
	default:
	}
}

// connected gives the tunnel to the server (nil once closed): the events
// waiting are sent.
func (u *unpacker) connected(c ssh.Conn) {
	u.outMu.Lock()
	u.conn = c
	u.outMu.Unlock()
	select {
	case u.flush <- struct{}{}:
	default:
	}
}

// send gives the events to the server, until stop closes. A server too old
// to know them drops them; a closed tunnel keeps them for the next one.
func (u *unpacker) send(stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-u.flush:
		}
		for {
			u.outMu.Lock()
			c, batch := u.conn, append([]unpackEvent{}, u.outbox[:min(len(u.outbox), 50)]...)
			u.outMu.Unlock()
			if c == nil || len(batch) == 0 {
				break
			}
			b, _ := json.Marshal(map[string]any{"events": batch})
			if _, _, err := c.SendRequest("unpack-events@wdd", true, b); err != nil {
				break
			}
			u.outMu.Lock()
			u.outbox = u.outbox[min(len(batch), len(u.outbox)):]
			u.outMu.Unlock()
		}
	}
}

func (u *unpacker) status() *unpackStatus {
	u.mu.Lock()
	defer u.mu.Unlock()
	st := &unpackStatus{Enabled: u.enabled, Waiting: len(u.due), Done: u.done, Failed: append([]unpackFail{}, u.failed...)}
	if u.current != nil {
		c := *u.current
		c.Done = u.extracted.Load()
		st.Current = &c
	}
	return st
}

// next gives the archive to look at now, or the time until the next one
// (0: none).
func (u *unpacker) next() (string, time.Duration) {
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

// run extracts the archives, one at a time, until stop closes.
func (u *unpacker) run(stop <-chan struct{}) {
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
		u.current = &unpackNow{File: first}
		u.extracted.Store(0)
		u.mu.Unlock()

		// the volumes, before they go
		files := u.members(first)
		u.tell(files, "running", "")
		start := time.Now()
		final, err := u.unpack(first, stop)

		u.mu.Lock()
		u.current, u.partial = nil, ""
		switch {
		case errors.Is(err, errStopped):
			u.due[first] = time.Now()
			u.save()
			u.mu.Unlock()
			return
		case errors.Is(err, errIncomplete):
			// the next volume puts it back
			log.Printf("unpack: %s: waiting for its other volumes", first)
			u.tell(files, "", "")
		case err != nil:
			u.failed = append(u.failed, unpackFail{File: first, Error: errText(err), At: time.Now()})
			if len(u.failed) > maxFailed {
				u.failed = u.failed[len(u.failed)-maxFailed:]
			}
			log.Printf("unpack: %s: %v", first, err)
			u.tell(files, "failed", errText(err))
		default:
			u.tell(files, "done", "")
			u.done++
			log.Printf("unpack: %s -> %s (%s)", first, final, time.Since(start).Round(time.Second))
		}
		u.save()
		u.mu.Unlock()
	}
}

// -- Archives and their volumes --------------------------------------------

var (
	rarPartRe  = regexp.MustCompile(`(?i)^(.+)\.part(\d+)\.rar$`)
	rarOldRe   = regexp.MustCompile(`(?i)^(.+)\.r(\d\d)$`)
	sevenVolRe = regexp.MustCompile(`(?i)^(.+)\.7z\.(\d{3,})$`)
)

// archiveOf tells whether a file is an archive or a volume of one, and
// gives the first volume and the kind: "zip", "rar" or "7z".
func archiveOf(rel string) (first, kind string, ok bool) {
	dir, base := path.Split(rel)
	if strings.HasPrefix(base, ".") {
		return "", "", false
	}
	lower := strings.ToLower(base)
	if m := rarPartRe.FindStringSubmatch(base); m != nil {
		return dir + base[:len(m[1])+len(".part")] + one(m[2]) + base[len(base)-len(".rar"):], "rar", true
	}
	if m := rarOldRe.FindStringSubmatch(base); m != nil {
		ext := ".rar"
		if base[len(base)-3] == 'R' {
			ext = ".RAR"
		}
		return dir + m[1] + ext, "rar", true
	}
	if m := sevenVolRe.FindStringSubmatch(base); m != nil {
		return dir + base[:len(base)-len(m[2])] + one(m[2]), "7z", true
	}
	switch {
	case strings.HasSuffix(lower, ".rar"):
		return rel, "rar", true
	case strings.HasSuffix(lower, ".7z"):
		return rel, "7z", true
	case strings.HasSuffix(lower, ".zip"):
		return rel, "zip", true
	}
	return "", "", false
}

// one is the number 1 written as wide as n.
func one(n string) string { return fmt.Sprintf("%0*d", len(n), 1) }

// archiveName is the name of the folder of an archive: its name without the
// extension and the volume number.
func archiveName(first string) string {
	base := path.Base(first)
	if m := rarPartRe.FindStringSubmatch(base); m != nil {
		return m[1]
	}
	if m := sevenVolRe.FindStringSubmatch(base); m != nil {
		return m[1]
	}
	if i := strings.LastIndex(base, "."); i > 0 {
		return base[:i]
	}
	return base
}

// entry is a file or folder of an archive.
type entry struct {
	name string // cleaned, relative, "" for a name to leave out
	dir  bool
	link bool // links are left out
	size int64
}

// opened is an archive ready to extract.
type opened struct {
	entries []entry
	// extract gives the contents of each entry, in their order
	extract func(put func(e entry, r io.Reader) error) error
	// volumes are the files of the archive, under the root; known once
	// extract is done
	volumes func() []string
	close   func()
}

// cleanEntry turns a name in an archive into a path that stays inside the
// folder of the extraction.
func cleanEntry(n string) string {
	n = strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(n, "\\", "/")), "/")
	if n == "." {
		return ""
	}
	return n
}

func openArchive(r *os.Root, first, kind string) (*opened, error) {
	switch kind {
	case "zip":
		return openZip(r, first)
	case "rar":
		return openRar(r, first)
	case "7z":
		return open7z(r, first)
	}
	return nil, fmt.Errorf("unknown archive kind %s", kind)
}

func openZip(r *os.Root, first string) (*opened, error) {
	// a zip in volumes ends in .zip, the others are .z01...
	if _, err := r.Lstat(strings.TrimSuffix(first, path.Ext(first)) + ".z01"); err == nil {
		return nil, errors.New("zip in volumes: not supported")
	}
	f, err := r.Open(first)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	zr, err := zip.NewReader(f, fi.Size())
	if err != nil {
		f.Close()
		return nil, err
	}
	o := &opened{close: func() { f.Close() }, volumes: func() []string { return []string{first} }}
	for _, zf := range zr.File {
		if zf.Flags&0x1 != 0 {
			f.Close()
			return nil, errPassword
		}
		m := zf.Mode()
		o.entries = append(o.entries, entry{name: cleanEntry(zf.Name), dir: m.IsDir() || strings.HasSuffix(zf.Name, "/"),
			link: m&fs.ModeSymlink != 0, size: int64(zf.UncompressedSize64)})
	}
	o.extract = func(put func(e entry, r io.Reader) error) error {
		for i, zf := range zr.File {
			e := o.entries[i]
			if e.dir || e.link || e.name == "" {
				if err := put(e, nil); err != nil {
					return err
				}
				continue
			}
			rc, err := zf.Open()
			if err != nil {
				return err
			}
			err = put(e, rc)
			rc.Close()
			if err != nil {
				return err
			}
		}
		return nil
	}
	return o, nil
}

func rarEntry(h *rardecode.FileHeader) entry {
	e := entry{name: cleanEntry(h.Name), dir: h.IsDir, link: h.LinkType != 0 || h.Mode()&fs.ModeSymlink != 0}
	if !h.UnKnownSize {
		e.size = h.UnPackedSize
	}
	return e
}

func openRar(r *os.Root, first string) (*opened, error) {
	opts := []rardecode.Option{rardecode.FileSystem(r.FS())}
	files, err := rardecode.List(first, opts...)
	if err != nil {
		return nil, rarError(err)
	}
	o := &opened{close: func() {}}
	for _, f := range files {
		if f.Encrypted || f.HeaderEncrypted {
			return nil, errPassword
		}
		o.entries = append(o.entries, rarEntry(&f.FileHeader))
	}
	var vols []string
	o.volumes = func() []string { return vols }
	o.extract = func(put func(e entry, r io.Reader) error) error {
		rc, err := rardecode.OpenReader(first, opts...)
		if err != nil {
			return rarError(err)
		}
		defer rc.Close()
		for {
			h, err := rc.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return rarError(err)
			}
			if err := put(rarEntry(h), rc); err != nil {
				return rarError(err)
			}
		}
		dir := path.Dir(first)
		for _, v := range rc.Volumes() {
			vols = append(vols, path.Join(dir, v))
		}
		return nil
	}
	return o, nil
}

func rarError(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return errIncomplete
	case errors.Is(err, rardecode.ErrArchiveEncrypted), errors.Is(err, rardecode.ErrArchivedFileEncrypted):
		return errPassword
	}
	return err
}

// readerAts reads volumes one after the other as one file.
type readerAts struct {
	files []*os.File
	sizes []int64
}

func (m *readerAts) ReadAt(p []byte, off int64) (int, error) {
	n := 0
	for i, f := range m.files {
		if off >= m.sizes[i] {
			off -= m.sizes[i]
			continue
		}
		for len(p) > 0 && off < m.sizes[i] {
			k, err := f.ReadAt(p[:min(int64(len(p)), m.sizes[i]-off)], off)
			n += k
			p, off = p[k:], off+int64(k)
			if err != nil && err != io.EOF {
				return n, err
			}
			if k == 0 {
				return n, io.ErrUnexpectedEOF
			}
		}
		if len(p) == 0 {
			return n, nil
		}
		off = 0
	}
	return n, io.EOF
}

func open7z(r *os.Root, first string) (*opened, error) {
	vols := []string{first}
	if m := sevenVolRe.FindStringSubmatch(path.Base(first)); m != nil {
		stem, width := strings.TrimSuffix(first, m[2]), len(m[2])
		for i := 2; ; i++ {
			v := fmt.Sprintf("%s%0*d", stem, width, i)
			if _, err := r.Lstat(v); err != nil {
				break
			}
			vols = append(vols, v)
		}
	}
	ra := &readerAts{}
	closeAll := func() {
		for _, f := range ra.files {
			f.Close()
		}
	}
	var total int64
	for _, v := range vols {
		f, err := r.Open(v)
		if err != nil {
			closeAll()
			if errors.Is(err, fs.ErrNotExist) {
				return nil, errIncomplete
			}
			return nil, err
		}
		fi, err := f.Stat()
		if err != nil {
			f.Close()
			closeAll()
			return nil, err
		}
		ra.files, ra.sizes = append(ra.files, f), append(ra.sizes, fi.Size())
		total += fi.Size()
	}
	// the start header gives the size of the archive: shorter, a volume is
	// missing
	var sh [32]byte
	if _, err := ra.ReadAt(sh[:], 0); err != nil || string(sh[:6]) != "7z\xbc\xaf\x27\x1c" {
		closeAll()
		return nil, errors.New("not a 7z archive")
	}
	need := 32 + int64(binary.LittleEndian.Uint64(sh[12:])) + int64(binary.LittleEndian.Uint64(sh[20:]))
	if total < need {
		closeAll()
		if len(vols) > 1 || sevenVolRe.MatchString(path.Base(first)) {
			return nil, errIncomplete
		}
		return nil, errors.New("archive truncated")
	}
	zr, err := sevenzip.NewReader(ra, total)
	if err != nil {
		closeAll()
		return nil, sevenError(err)
	}
	o := &opened{close: closeAll, volumes: func() []string { return vols }}
	for _, f := range zr.File {
		m := f.Mode()
		o.entries = append(o.entries, entry{name: cleanEntry(f.Name), dir: m.IsDir(), link: m&fs.ModeSymlink != 0,
			size: int64(f.UncompressedSize)})
	}
	o.extract = func(put func(e entry, r io.Reader) error) error {
		for i, f := range zr.File {
			e := o.entries[i]
			if e.dir || e.link || e.name == "" {
				if err := put(e, nil); err != nil {
					return err
				}
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return sevenError(err)
			}
			err = put(e, rc)
			rc.Close()
			if err != nil {
				return sevenError(err)
			}
		}
		return nil
	}
	return o, nil
}

// sevenError: without the password, an encrypted 7z reads as garbage; the
// library says encryption was involved.
func sevenError(err error) error {
	var re *sevenzip.ReadError
	if errors.As(err, &re) && re.Encrypted {
		return errPassword
	}
	return err
}

// -- Extraction --------------------------------------------------------------

// unpack extracts an archive next to it and removes it; it returns what
// it made, a file or a folder.
func (u *unpacker) unpack(first string, stop <-chan struct{}) (string, error) {
	r := u.fs.root
	_, kind, ok := archiveOf(first)
	if !ok {
		return "", errors.New("not an archive")
	}
	if _, err := r.Lstat(first); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", errIncomplete
		}
		return "", err
	}
	a, err := openArchive(r, first, kind)
	if err != nil {
		return "", err
	}
	defer a.close()

	var files []entry
	var size int64
	for _, e := range a.entries {
		if !e.dir && !e.link && e.name != "" {
			files = append(files, e)
			size += e.size
		}
	}
	if len(files) == 0 {
		return "", errors.New("nothing to extract")
	}
	u.mu.Lock()
	if u.current != nil {
		u.current.Size = size
	}
	u.mu.Unlock()
	dir := path.Dir(first)
	if st, err := statvfs(filepath.Join(u.fs.dir, dir)); err == nil {
		if free := int64(st.Bavail * st.Frsize); free < size+unpackMargin {
			return "", fmt.Errorf("not enough space: %d MB needed, %d MB free", (size+unpackMargin)>>20, free>>20)
		}
	}

	var rnd [6]byte
	rand.Read(rnd[:])
	tmp := path.Join(dir, unpackPrefix+hex.EncodeToString(rnd[:]))
	if err := r.Mkdir(tmp, 0o755); err != nil {
		return "", err
	}
	u.mu.Lock()
	u.partial = tmp
	u.save()
	u.mu.Unlock()
	single := len(files) == 1
	err = a.extract(func(e entry, src io.Reader) error {
		select {
		case <-stop:
			return errStopped
		default:
		}
		if e.link || e.name == "" || (e.dir && single) {
			return nil
		}
		if e.dir {
			return r.MkdirAll(path.Join(tmp, e.name), 0o755)
		}
		to := path.Join(tmp, "file")
		if !single {
			to = path.Join(tmp, e.name)
			if err := r.MkdirAll(path.Dir(to), 0o755); err != nil {
				return err
			}
		}
		return u.write(to, src, stop)
	})
	if err != nil {
		r.RemoveAll(tmp)
		return "", err
	}

	var final string
	if single {
		if final, err = freeName(r, dir, path.Base(files[0].name)); err == nil {
			if err = r.Rename(path.Join(tmp, "file"), final); err == nil {
				r.Remove(tmp)
			}
		}
	} else if final, err = freeName(r, dir, archiveName(first)); err == nil {
		err = r.Rename(tmp, final)
	}
	if err != nil {
		r.RemoveAll(tmp)
		return "", err
	}
	for _, v := range a.volumes() {
		if err := r.Remove(v); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("unpack: %s extracted, but %s not removed: %v", first, v, err)
		}
	}
	return final, nil
}

// write copies one file of an archive.
func (u *unpacker) write(to string, src io.Reader, stop <-chan struct{}) error {
	dst, err := u.fs.root.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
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
			u.extracted.Add(int64(n))
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			dst.Close()
			return rerr
		}
	}
	return dst.Close()
}

// -- Requests of the server --------------------------------------------------

// unpackRequest answers "unpack@wdd": {"enabled": bool}; false for any other
// request.
func (u *unpacker) unpackRequest(kind string, payload []byte) (reply []byte, ok bool) {
	if kind != "unpack@wdd" {
		return nil, false
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if json.Unmarshal(payload, &in) == nil && in.Enabled != nil {
		u.setEnabled(*in.Enabled)
	}
	b, _ := json.Marshal(u.status())
	return b, true
}
