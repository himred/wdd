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
	"slices"
	"strings"
	"time"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/tidy"
)

// Archiving from the file browser: the files picked in a folder of a
// destination move into another of its folders. Into an archive of a
// wdd-client (a folder mounted from another disk) or one of its folders,
// the client copies them in the background; into any other folder they are
// renamed at once.

// archiveView is the body of GET /api/destinations/{id}/archive.
type archiveView struct {
	// Available: the client archives in the background
	Available bool `json:"available"`
	*dest.ArchiveStatus
}

func (a *app) handleArchiveStatus(w http.ResponseWriter, r *http.Request) {
	d, b := a.browsable(w, r)
	if b == nil {
		return
	}
	v := archiveView{ArchiveStatus: &dest.ArchiveStatus{Archives: []string{}, Pending: []dest.ArchiveItem{}, Failed: []dest.ArchiveFail{}}}
	if ar, ok := b.(dest.Archiver); ok {
		st, err := ar.ArchiveStatus(r.Context())
		switch {
		case err == nil:
			v.Available, v.ArchiveStatus = true, st
		case errors.Is(err, dest.ErrNoArchive):
		default:
			writeJSON(w, http.StatusBadGateway, apiError{err.Error()})
			return
		}
	}
	// a local destination: the server extracts
	if d.Kind == dest.KindLocal {
		v.Unpack = a.unpackStatus(d.ID)
	}
	writeJSON(w, http.StatusOK, v)
}

// maxArchive bounds the files of one request.
const maxArchive = 2000

// validName: a file or folder name of the browser, never a path.
func validName(n string) bool {
	return n != "" && n != "." && n != ".." && !strings.ContainsAny(n, "/\\\x00") && !strings.HasPrefix(n, ".")
}

// validFolder: a folder under the destination, "a/b", without hidden name.
func validFolder(f string) bool {
	if f == "" || len(f) > 1000 {
		return false
	}
	for _, p := range strings.Split(f, "/") {
		if !validName(p) {
			return false
		}
	}
	return true
}

// Limits of the list of folders.
const (
	folderDepth = 4
	maxFolders  = 3000
)

// handleFolders lists the folders of a destination, sub-folders included
// (4 levels), the places files can move to.
func (a *app) handleFolders(w http.ResponseWriter, r *http.Request) {
	_, b := a.browsable(w, r)
	if b == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	list := func(dir string) ([]dest.Entry, error) { return b.List(ctx, dir) }
	// one session for the whole walk, when the destination has one
	if o, ok := b.(dest.TreeOpener); ok {
		tr, err := o.OpenTree(ctx)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, apiError{err.Error()})
			return
		}
		stop := context.AfterFunc(ctx, func() { tr.Close() })
		defer func() { stop(); tr.Close() }()
		list = tr.List
	}
	out := []string{}
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		entries, err := list(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if !e.Dir || !validName(e.Name) || len(out) >= maxFolders {
				continue
			}
			p := path.Join(dir, e.Name)
			out = append(out, p)
			if depth+1 < folderDepth {
				// a folder that cannot be read keeps its place
				walk(p, depth+1)
			}
		}
		return nil
	}
	if err := walk("", 0); err != nil {
		writeJSON(w, http.StatusBadGateway, apiError{err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleArchive moves files of a folder (path) into a folder at the top of
// the destination (to).
func (a *app) handleArchive(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path  string   `json:"path"`
		Files []string `json:"files"`
		To    string   `json:"to"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil || len(in.Files) == 0 {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"path", "files": [names], "to"}`})
		return
	}
	if len(in.Files) > maxArchive {
		writeJSON(w, http.StatusBadRequest, apiError{fmt.Sprintf("%d files at most", maxArchive)})
		return
	}
	// "" is the top of the destination
	dir, ok := relPath(in.Path)
	if !ok {
		writeJSON(w, http.StatusBadRequest, apiError{errBadPath})
		return
	}
	to, ok := relPath(in.To)
	if !ok || to != "" && !validFolder(to) {
		writeJSON(w, http.StatusBadRequest, apiError{"to: a folder of the destination"})
		return
	}
	in.To = to
	d, b := a.browsable(w, r)
	if b == nil {
		return
	}
	if dir == in.To {
		writeJSON(w, http.StatusBadRequest, apiError{"the files are already in /" + in.To})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()

	// the folder must be there, and the names files of the folder
	parent, err := b.List(ctx, path.Dir("/" + in.To)[1:])
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		writeJSON(w, http.StatusBadGateway, apiError{err.Error()})
		return
	}
	found := in.To == ""
	for _, e := range parent {
		if e.Dir && e.Name == path.Base(in.To) {
			found = true
		}
	}
	if !found {
		writeJSON(w, http.StatusBadRequest, apiError{"no such folder: " + in.To})
		return
	}
	entries, err := b.List(ctx, dir)
	if errors.Is(err, fs.ErrNotExist) {
		writeJSON(w, http.StatusNotFound, apiError{"no such directory"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, apiError{err.Error()})
		return
	}
	isFile := map[string]bool{}
	for _, e := range entries {
		if !e.Dir {
			isFile[e.Name] = true
		}
	}
	refused := []string{}
	var rels []string
	// moved: the files moved here, from and to
	var moved [][2]string
	seen := map[string]bool{}
	for _, n := range in.Files {
		switch {
		case seen[n]:
			continue
		case !validName(n):
			refused = append(refused, n+": invalid name")
		case !isFile[n]:
			refused = append(refused, n+": no such file")
		default:
			rels = append(rels, path.Join(dir, n))
		}
		seen[n] = true
	}

	out := struct {
		Moved   int      `json:"moved"`
		Queued  int      `json:"queued"`
		Refused []string `json:"refused"`
	}{}
	// an archive of the client: in the background
	background := false
	if ar, ok := b.(dest.Archiver); ok && len(rels) > 0 {
		// in, out of or between archives: another disk, unless both
		// folders are in the same archive
		if st, err := ar.ArchiveStatus(ctx); err == nil {
			from, _, _ := strings.Cut(dir, "/")
			to, _, _ := strings.Cut(in.To, "/")
			for _, x := range st.Archives {
				if from != to && (x == from || x == to) {
					background = true
				}
			}
		}
		if background {
			n, ref, err := ar.Archive(ctx, rels, in.To)
			if err != nil {
				writeJSON(w, http.StatusBadGateway, apiError{err.Error()})
				return
			}
			out.Queued = n
			refused = append(refused, ref...)
		}
	}
	if !background && len(rels) > 0 {
		o, ok := b.(dest.TreeOpener)
		if !ok {
			writeJSON(w, http.StatusNotImplemented, apiError{"files cannot be moved on this destination"})
			return
		}
		tr, err := o.OpenTree(ctx)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, apiError{err.Error()})
			return
		}
		stop := context.AfterFunc(ctx, func() { tr.Close() })
		for _, rel := range rels {
			to, err := moveInto(tr, rel, in.To)
			if err != nil {
				refused = append(refused, path.Base(rel)+": "+err.Error())
				continue
			}
			out.Moved++
			moved = append(moved, [2]string{rel, to})
		}
		stop()
		tr.Close()
	}
	out.Refused = refused
	u := me(r)
	log.Printf("archive on %q by user %d: %d file(s) from /%s to /%s, %d moved, %d queued, %d refused",
		d.Name, u.ID, len(in.Files), dir, in.To, out.Moved, out.Queued, len(refused))
	for _, m := range moved {
		log.Printf("%s moved /%s to /%s on %q", u.Name, m[0], m[1], d.Name)
	}
	if background {
		// the client copies them in the background, under a free name
		for _, rel := range rels {
			// the client refuses a file by its path, as given
			if !slices.ContainsFunc(refused, func(x string) bool { return strings.HasPrefix(x, rel+": ") }) {
				log.Printf("%s queued /%s for /%s on %q", u.Name, rel, in.To, d.Name)
			}
		}
	}
	for _, x := range refused {
		log.Printf("archive on %q by user %d: refused %s", d.Name, u.ID, x)
	}
	if out.Moved > 0 {
		a.events.publish("destinations", map[string]int64{"id": d.ID})
		if u := me(r); !u.IsAdmin() {
			go a.alertsAfter(u.ID)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// moveInto renames a file into folder, under a free name, and says where
// it went.
func moveInto(t dest.Tree, rel, folder string) (string, error) {
	for _, n := range tidy.Candidates(path.Base(rel), 100) {
		to := path.Join(folder, n)
		err := t.Move(rel, to)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return to, err
	}
	return "", errors.New("no free name in " + folder)
}
