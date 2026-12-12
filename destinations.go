package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/engine"
	"github.com/himred/wdd/internal/store"
	"github.com/himred/wdd/internal/unpack"
)

// destView is a destination with its live state.
type destView struct {
	*store.Destination
	Status dest.Status `json:"status"`
	// Since and Remote describe the tunnel of a connected client, Version
	// its version, Beat its last sign of life and BeatMs its round trip.
	Since   string `json:"since,omitempty"`
	Remote  string `json:"remote,omitempty"`
	Version string `json:"version,omitempty"`
	Beat    string `json:"beat,omitempty"`
	BeatMs  int64  `json:"beat_ms,omitempty"`
	// Archives: the disks of the archives of a client
	Archives []diskView `json:"archives,omitempty"`
	// Ms: the time the destination took to give its state
	Ms int64 `json:"ms,omitempty"`
}

// diskView is the space of a disk of a destination.
type diskView struct {
	Name  string `json:"name"`
	Free  int64  `json:"free,omitempty"`
	Total int64  `json:"total,omitempty"`
	Error string `json:"error,omitempty"`
}

// handleDestinations returns the destinations with their state: all for the
// admin, his own (without its settings) for a user.
func (a *app) handleDestinations(w http.ResponseWriter, r *http.Request) {
	var ds []*store.Destination
	var err error
	if u := me(r); u.IsAdmin() {
		ds, err = a.db.Destinations(r.Context(), a.admin.ID)
	} else {
		var d *store.Destination
		d, err = a.db.DestinationFor(r.Context(), u.ID)
		if err == nil {
			ds = []*store.Destination{d}
		} else if errors.Is(err, store.ErrNotFound) {
			ds, err = []*store.Destination{}, nil
		}
	}
	if err != nil {
		serverError(w, err)
		return
	}
	out := make([]destView, len(ds))
	fresh := r.URL.Query().Get("fresh") == "1"
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, d := range ds {
		out[i].Destination = d
		wg.Add(1)
		go func(v *destView) {
			defer wg.Done()
			a.inspect(ctx, v, fresh)
		}(&out[i])
	}
	wg.Wait()
	// the secrets stay on the server
	for i := range out {
		out[i].Destination = publicDest(out[i].Destination)
	}
	if !me(r).IsAdmin() {
		for i := range out {
			d := *out[i].Destination
			d.Config = nil
			out[i].Destination = &d
			out[i].Remote = ""
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// destFresh: how long the space a destination gave is shown again without
// asking it, so that changing page does not reach the client each time; an
// action on its files asks again (fresh).
const destFresh = 30 * time.Second

// destSeen is the last state a destination gave, for a tunnel (since).
type destSeen struct {
	at       time.Time
	since    string
	status   dest.Status
	archives []diskView
	ms       int64
}

var destCache = struct {
	sync.Mutex
	m map[int64]destSeen
}{m: map[int64]destSeen{}}

// inspect fills the state of a destination, from the cache unless fresh.
func (a *app) inspect(ctx context.Context, v *destView, fresh bool) {
	// the browser of the user: always there
	if v.Kind == dest.KindDirect {
		v.Status.Online = true
		return
	}
	dst, err := dest.New(v.Kind, v.Config)
	if err != nil {
		v.Status.Error = err.Error()
		return
	}
	ag, _ := dst.(*dest.Agent)
	if ag != nil {
		in, online := dest.Agents.Online(ag.Fingerprint())
		if !online {
			v.Status.Error = dest.ErrOffline.Error()
			return
		}
		v.Since, v.Remote, v.Version = in.Since.UTC().Format(time.RFC3339), in.Remote, in.Version
		v.Beat, v.BeatMs = in.Beat.UTC().Format(time.RFC3339), in.RTT.Milliseconds()
	}
	b, ok := dst.(dest.Browser)
	if !ok {
		return
	}
	destCache.Lock()
	seen, hit := destCache.m[v.ID]
	destCache.Unlock()
	if hit && !fresh && seen.since == v.Since && time.Since(seen.at) < destFresh {
		v.Status, v.Archives, v.Ms = seen.status, seen.archives, seen.ms
		return
	}
	defer func() {
		destCache.Lock()
		destCache.m[v.ID] = destSeen{time.Now(), v.Since, v.Status, v.Archives, v.Ms}
		destCache.Unlock()
	}()
	start := time.Now()
	done := make(chan dest.Status, 1)
	go func() { done <- b.Status(ctx) }()
	select {
	case v.Status = <-done:
		v.Ms = max(1, time.Since(start).Milliseconds())
	case <-ctx.Done():
		v.Status.Error = dest.ErrNoAnswer.Error()
		return
	}
	// the archives are on disks of their own, known from client 0.3.6
	if ag == nil || !v.Status.Online || versionBefore(v.Version, "0.3.6") {
		return
	}
	as, err := ag.ArchiveStatus(ctx)
	if err != nil {
		return
	}
	for _, name := range as.Archives {
		st := ag.StatusOf(ctx, name)
		v.Archives = append(v.Archives, diskView{Name: name, Free: st.Free, Total: st.Total, Error: st.Error})
	}
}

// versionBefore compares two versions a.b.c; an unknown one is before any.
func versionBefore(v, than string) bool {
	num := func(s string) (n [3]int, ok bool) {
		parts := strings.Split(s, ".")
		if len(parts) != 3 {
			return n, false
		}
		for i, p := range parts {
			x, err := strconv.Atoi(p)
			if err != nil {
				return n, false
			}
			n[i] = x
		}
		return n, true
	}
	a, ok := num(v)
	b, _ := num(than)
	if !ok {
		return true
	}
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func (a *app) destination(w http.ResponseWriter, r *http.Request) *store.Destination {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{"bad id"})
		return nil
	}
	d, err := a.db.Destination(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && d.UserID != a.admin.ID) {
		writeJSON(w, http.StatusNotFound, apiError{"no such destination"})
		return nil
	}
	if err != nil {
		serverError(w, err)
		return nil
	}
	return d
}

// destLimits are the limits of a destination, all its users together
// (0: none).
type destLimits struct {
	MaxJobs   int   `json:"max_jobs"`
	RateLimit int64 `json:"rate_limit"`
}

// maxDestJobs bounds the jobs at once of a destination.
const maxDestJobs = 100

func (l destLimits) check() string {
	switch {
	case l.MaxJobs < 0 || l.MaxJobs > maxDestJobs:
		return fmt.Sprintf("max_jobs: 0 (no limit) to %d", maxDestJobs)
	case l.RateLimit < 0:
		return "rate_limit: bytes per second, 0 for no limit"
	}
	return ""
}

// handleDestinationLimits changes the limits of a destination, and for a
// wdd-client or a local disk whether it extracts the archives ("unpack",
// optional); its
// running transfers take the new rate at once.
func (a *app) handleDestinationLimits(w http.ResponseWriter, r *http.Request) {
	d := a.destination(w, r)
	if d == nil {
		return
	}
	var in struct {
		destLimits
		Unpack *bool `json:"unpack"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"max_jobs", "rate_limit", "unpack"}`})
		return
	}
	if msg := in.check(); msg != "" {
		writeJSON(w, http.StatusBadRequest, apiError{msg})
		return
	}
	if in.Unpack != nil && *in.Unpack && d.Kind != "agent" && d.Kind != dest.KindLocal {
		writeJSON(w, http.StatusBadRequest, apiError{"unpack: wdd-client and local disk destinations only"})
		return
	}
	if err := a.db.SetDestinationLimits(r.Context(), a.admin.ID, d.ID, in.MaxJobs, in.RateLimit); err != nil {
		serverError(w, err)
		return
	}
	d.MaxJobs, d.RateLimit = in.MaxJobs, in.RateLimit
	if in.Unpack != nil && *in.Unpack != d.Unpack {
		if err := a.db.SetDestinationUnpack(r.Context(), a.admin.ID, d.ID, *in.Unpack); err != nil {
			serverError(w, err)
			return
		}
		d.Unpack = *in.Unpack
		log.Printf("destination %q: unpack %v", d.Name, d.Unpack)
		if d.Kind == dest.KindLocal {
			go a.syncUnpack(context.Background())
		} else {
			go a.pushUnpack(d)
		}
	}
	a.engine.SetDestinationRate(d.ID, d.RateLimit)
	// a higher limit lets queued jobs start
	a.engine.Wake()
	log.Printf("destination %q: max_jobs %d, rate_limit %d", d.Name, d.MaxJobs, d.RateLimit)
	a.events.publish("destinations", map[string]int64{"id": d.ID})
	writeJSON(w, http.StatusOK, publicDest(d))
}

// pushUnpack tells the client of a destination whether to extract the
// archives it receives; it keeps it. An offline client is told when it
// connects.
func (a *app) pushUnpack(d *store.Destination) {
	dst, err := dest.New(d.Kind, d.Config)
	if err != nil {
		return
	}
	ag, ok := dst.(*dest.Agent)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	switch err := ag.SetUnpack(ctx, d.Unpack); {
	case err == nil, errors.Is(err, dest.ErrOffline):
	case errors.Is(err, dest.ErrNoArchive):
		if d.Unpack {
			log.Printf("destination %q: its client is too old to extract archives", d.Name)
		}
	default:
		log.Printf("destination %q: unpack setting: %v", d.Name, err)
	}
}

// handleDeleteDestination removes a destination; the tunnel of its client,
// if any, is closed.
func (a *app) handleDeleteDestination(w http.ResponseWriter, r *http.Request) {
	d := a.destination(w, r)
	if d == nil {
		return
	}
	if d.Kind == dest.KindDirect {
		writeJSON(w, http.StatusBadRequest, apiError{"Direct Download is built in"})
		return
	}
	if err := a.db.DeleteDestination(r.Context(), a.admin.ID, d.ID); err != nil {
		serverError(w, err)
		return
	}
	log.Printf("destination %q deleted by %s", d.Name, me(r).Name)
	destCache.Lock()
	delete(destCache.m, d.ID)
	destCache.Unlock()
	if dst, err := dest.New(d.Kind, d.Config); err == nil {
		if ag, ok := dst.(*dest.Agent); ok {
			dest.Agents.Drop(ag.Fingerprint())
		}
	}
	if d.Kind == dest.KindLocal {
		go a.syncUnpack(context.Background())
	}
	a.events.publish("destinations", map[string]int64{"id": d.ID})
	w.WriteHeader(http.StatusNoContent)
}

// browsable returns the destination named in the path as a Browser, if the
// user may see its files: the admin all of his, a user his own.
func (a *app) browsable(w http.ResponseWriter, r *http.Request) (*store.Destination, dest.Browser) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{"bad id"})
		return nil, nil
	}
	var d *store.Destination
	if u := me(r); u.IsAdmin() {
		d, err = a.db.Destination(r.Context(), id)
		if err == nil && d.UserID != a.admin.ID {
			err = store.ErrNotFound
		}
	} else {
		d, err = a.db.DestinationFor(r.Context(), u.ID)
		if err == nil && d.ID != id {
			err = store.ErrNotFound
		}
	}
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, apiError{"no such destination"})
		return nil, nil
	}
	if err != nil {
		serverError(w, err)
		return nil, nil
	}
	dst, err := dest.New(d.Kind, d.Config)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, apiError{err.Error()})
		return nil, nil
	}
	b, ok := dst.(dest.Browser)
	if !ok {
		writeJSON(w, http.StatusNotImplemented, apiError{"this destination cannot be listed"})
		return nil, nil
	}
	return d, b
}

// errBadPath is the answer to a path relPath refuses.
const errBadPath = "path: names of the destination separated by /, without . or .., empty name, \\ or control character"

// relPath checks a path of the files of a destination, relative to its
// directory: "" (or "/") for the top, else names separated by single "/",
// none of them empty, "." or "..", without "\", control character or invalid
// UTF-8. It is refused rather than cleaned: a path going up or around is
// never a path the interface makes. The destinations still clamp what they
// are given under their directory.
func relPath(p string) (string, bool) {
	if p == "" || p == "/" {
		return "", true
	}
	if len(p) > 1000 || !utf8.ValidString(p) {
		return "", false
	}
	for _, s := range strings.Split(p, "/") {
		if s == "" || s == "." || s == ".." || strings.ContainsRune(s, '\\') {
			return "", false
		}
		for _, c := range s {
			if c < 0x20 || c == 0x7f {
				return "", false
			}
		}
	}
	return p, true
}

// handleDestinationFiles lists a directory of a destination (?path=, relative
// to the destination directory).
func (a *app) handleDestinationFiles(w http.ResponseWriter, r *http.Request) {
	dir, ok := relPath(r.URL.Query().Get("path"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, apiError{errBadPath})
		return
	}
	_, b := a.browsable(w, r)
	if b == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	entries, err := b.List(ctx, dir)
	if errors.Is(err, fs.ErrNotExist) {
		writeJSON(w, http.StatusNotFound, apiError{"no such directory"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, apiError{err.Error()})
		return
	}
	// a temporary file is named after the file it becomes
	writing, err := a.writing(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	out := make([]fileView, 0, len(entries))
	for _, e := range entries {
		// an extraction in progress
		if strings.HasPrefix(e.Name, unpack.Prefix) {
			continue
		}
		v := fileView{Entry: e}
		if j := writing[e.Name]; j != nil && !e.Dir {
			v.Target = j.Name
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

// fileView is a file of a destination; Target is set on the temporary file
// of a job not finished: the name of the file being downloaded.
type fileView struct {
	dest.Entry
	Target string `json:"target,omitempty"`
}

// writing maps the temporary files of the unfinished jobs to their job.
func (a *app) writing(ctx context.Context) (map[string]*store.Job, error) {
	jobs, err := a.db.Unfinished(ctx)
	if err != nil {
		return nil, err
	}
	m := make(map[string]*store.Job, len(jobs))
	for _, j := range jobs {
		m[engine.TempName(j)] = j
	}
	return m, nil
}

// handleDeleteDestinationFile deletes a file or a directory (?path=) of a
// destination. The temporary file of an unfinished job is refused.
func (a *app) handleDeleteDestinationFile(w http.ResponseWriter, r *http.Request) {
	rel, ok := relPath(r.URL.Query().Get("path"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, apiError{errBadPath})
		return
	}
	if rel == "" {
		writeJSON(w, http.StatusBadRequest, apiError{dest.ErrRoot.Error()})
		return
	}
	d, b := a.browsable(w, r)
	if b == nil {
		return
	}
	name := "/" + rel
	if strings.HasPrefix(path.Base(name), engine.TempPrefix) {
		writing, err := a.writing(r.Context())
		if err != nil {
			serverError(w, err)
			return
		}
		if writing[path.Base(name)] != nil {
			writeJSON(w, http.StatusConflict, apiError{"file being written"})
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	err := b.Remove(ctx, name)
	if errors.Is(err, fs.ErrNotExist) {
		writeJSON(w, http.StatusNotFound, apiError{"no such file"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, apiError{err.Error()})
		return
	}
	log.Printf("%s deleted %s on %q", me(r).Name, name, d.Name)
	a.events.publish("destinations", map[string]int64{"id": d.ID})
	w.WriteHeader(http.StatusNoContent)
}

// dropTempAfter deletes the partial file of a canceled job once its run has
// ended. A running transfer removes it itself; a paused or waiting job has
// no run, its file would stay.
func (a *app) dropTempAfter(j *store.Job, done <-chan struct{}) {
	go func() {
		<-done
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		// started again meanwhile: the file is in use
		if cur, err := a.db.Job(ctx, j.ID); err != nil || cur.State != store.StateCanceled {
			return
		}
		a.removeTemp(ctx, j)
	}()
}

// tempFile is the temporary file of a job at its destination.
type tempFile struct {
	job  *store.Job
	dest *store.Destination
	b    dest.Browser
}

// tempOf finds where the temporary file of a job would be: nil when the job
// never reached a destination or that one cannot hold it.
func (a *app) tempOf(ctx context.Context, j *store.Job) *tempFile {
	if j.DestinationID == 0 {
		return nil
	}
	d, err := a.db.Destination(ctx, j.DestinationID)
	if err != nil {
		return nil
	}
	dst, err := dest.New(d.Kind, d.Config)
	if err != nil {
		return nil
	}
	b, ok := dst.(dest.Browser)
	if !ok {
		return nil
	}
	return &tempFile{job: j, dest: d, b: b}
}

// removeTemp deletes the temporary file of a job at its destination, if it
// is there and the destination can be reached; it stays otherwise.
func (a *app) removeTemp(ctx context.Context, j *store.Job) {
	if t := a.tempOf(ctx, j); t != nil {
		a.dropTemp(ctx, t)
	}
}

func (a *app) dropTemp(ctx context.Context, t *tempFile) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	tmp := engine.TempName(t.job)
	switch err := t.b.Remove(ctx, tmp); {
	case err == nil:
		log.Printf("job %d: temporary file %s removed from %q", t.job.ID, tmp, t.dest.Name)
		a.events.publish("destinations", map[string]int64{"id": t.dest.ID})
	case !errors.Is(err, fs.ErrNotExist):
		log.Printf("job %d: temporary file %s kept on %q: %v", t.job.ID, tmp, t.dest.Name, err)
	}
}
