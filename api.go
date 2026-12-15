package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/engine"
	"github.com/himred/wdd/internal/plugin"
	"github.com/himred/wdd/internal/rename"
	"github.com/himred/wdd/internal/store"
	"github.com/himred/wdd/internal/torrent"
)

type app struct {
	db *store.Store
	// i18n translates the pages; nil serves them as they are
	i18n    *i18n
	plugins *plugin.Manager
	engine  *engine.Engine
	events  *hub
	// tidier runs the cleanup rules of the users
	tidier *tidier
	// alerts keeps the last measure of the size alerts of the users
	alerts *alertBook
	admin  *store.User // owner of the debrid accounts and destinations
	// agentKey signs wdd in to the wdd-clients
	agentKey ssh.Signer
	// accts keeps the last reading of each debrid account; acctMu makes
	// the readings one at a time
	accts  *accountStates
	acctMu sync.Mutex
	// renamer asks the AI for the names of the files
	renamer *rename.Renamer
	// skinsDir holds the skins, themes kept apart from the code
	skinsDir string
	// unpack: the local destinations that extract the archives
	unpack *unpackers
}

// jobView is a job with the live progress of the engine when it runs.
type jobView struct {
	*store.Job
	Host  string  `json:"host"` // host of the original link
	Speed float64 `json:"speed,omitempty"`
	// Torrent is the state of a torrent being downloaded by the debrid
	// service, before its files are queued.
	Torrent *engine.TorrentLive `json:"torrent,omitempty"`
	// TrackedAt is when the title of a tracked job was last downloaded, its
	// other numbers counted (tab of the tracked titles).
	TrackedAt *time.Time `json:"tracked_at,omitempty"`
	// Recent are the last downloads of that title, the last first.
	Recent []trackedFile `json:"recent,omitempty"`
}

// trackedFile is one of the last downloads of a tracked title.
type trackedFile struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	State      string     `json:"state"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

func (a *app) view(jobs ...*store.Job) []jobView {
	live := a.engine.Live()
	torrents := a.engine.Torrents()
	out := make([]jobView, len(jobs))
	for i, j := range jobs {
		out[i].Job = j
		if torrent.IsMagnet(j.URL) {
			out[i].Host = "torrent"
			if t, ok := torrents[j.ID]; ok && !store.Final(j.State) {
				out[i].Torrent = &t
			}
		} else if u, err := url.Parse(j.URL); err == nil {
			out[i].Host = strings.TrimPrefix(u.Hostname(), "www.")
		}
		if l, ok := live[j.ID]; ok {
			j.State, j.BytesDone, out[i].Speed = l.State, l.BytesDone, l.Speed
			if l.Size > 0 {
				j.Size = l.Size
			}
		}
	}
	return out
}

type apiError struct {
	Error string `json:"error"`
}

func (a *app) routes(mux *http.ServeMux) {
	user, admin := a.authed, a.adminOnly
	mux.HandleFunc("POST /api/login", a.handleLogin)
	mux.HandleFunc("POST /api/logout", a.handleLogout)
	mux.HandleFunc("GET /api/me", user(a.handleMe))
	mux.HandleFunc("PATCH /api/me", user(a.handleUpdateMe))
	mux.HandleFunc("GET /api/me/quota", user(a.handleMyQuota))
	mux.HandleFunc("PUT /api/me/password", user(a.handleMyPassword))
	mux.HandleFunc("GET /api/tidy", user(a.handleTidy))
	mux.HandleFunc("PUT /api/tidy", user(a.handleSetTidy))
	mux.HandleFunc("POST /api/tidy/run", user(a.handleRunTidy))
	mux.HandleFunc("GET /api/alerts", user(a.handleAlerts))
	mux.HandleFunc("PUT /api/alerts", user(a.handleSetAlerts))
	mux.HandleFunc("POST /api/alerts/check", user(a.handleCheckAlerts))
	mux.HandleFunc("GET /api/token", user(a.handleToken))
	mux.HandleFunc("POST /api/token", user(a.handleNewToken))
	mux.HandleFunc("DELETE /api/token", user(a.handleDeleteToken))
	mux.HandleFunc("GET /api/favorites", user(a.handleFavorites))
	mux.HandleFunc("PUT /api/favorites", user(a.handleSetFavorites))
	mux.HandleFunc("POST /api/switch", a.handleSwitch) // checks both logins itself
	mux.HandleFunc("GET /api/plugins", admin(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, a.plugins.Infos())
	}))
	mux.HandleFunc("GET /api/accounts", user(a.handleAccounts))
	mux.HandleFunc("GET /api/publicip", user(a.handlePublicIP))
	mux.HandleFunc("POST /api/accounts", admin(a.handleAddAccount))
	mux.HandleFunc("PATCH /api/accounts/{id}", admin(a.handleUpdateAccount))
	mux.HandleFunc("DELETE /api/accounts/{id}", admin(a.handleDeleteAccount))
	mux.HandleFunc("POST /api/accounts/order", admin(a.handleOrderAccounts))
	mux.HandleFunc("POST /api/accounts/{id}/users", admin(a.handleGiveAccountToAll))
	mux.HandleFunc("GET /api/jobs", user(a.handleJobs))
	mux.HandleFunc("POST /api/jobs", a.tokenOrUser(a.handleAddJob))
	mux.HandleFunc("GET /api/jobs/{id}", user(a.handleJob))
	mux.HandleFunc("DELETE /api/jobs/{id}", user(a.handleDeleteJob))
	mux.HandleFunc("POST /api/jobs/{id}/retry", user(a.handleRetryJob))
	mux.HandleFunc("POST /api/jobs/{id}/pause", user(a.handlePauseJob))
	mux.HandleFunc("POST /api/jobs/{id}/resume", user(a.handleResumeJob))
	mux.HandleFunc("POST /api/jobs/{id}/unhide", user(a.handleUnhideJob))
	mux.HandleFunc("GET /api/jobs/{id}/stream", user(a.handleStreamJob))
	mux.HandleFunc("GET /api/history", user(a.handleHistory))
	mux.HandleFunc("GET /api/stats", user(a.handleStats))
	mux.HandleFunc("GET /api/destinations", user(a.handleDestinations))
	mux.HandleFunc("POST /api/destinations", admin(a.handleAddDestination))
	mux.HandleFunc("POST /api/destinations/sftp/key", admin(a.handleSFTPKey))
	mux.HandleFunc("PATCH /api/destinations/{id}", admin(a.handleDestinationLimits))
	mux.HandleFunc("DELETE /api/destinations/{id}", admin(a.handleDeleteDestination))
	mux.HandleFunc("POST /api/destinations/{id}/speedtest", admin(a.handleSpeedTest))
	mux.HandleFunc("GET /api/destinations/{id}/log", user(a.handleDestinationLog))
	mux.HandleFunc("GET /api/log", admin(a.handleLog))
	mux.HandleFunc("GET /api/destinations/{id}/files", user(a.handleDestinationFiles))
	mux.HandleFunc("DELETE /api/destinations/{id}/files", user(a.handleDeleteDestinationFile))
	mux.HandleFunc("GET /api/destinations/{id}/archive", user(a.handleArchiveStatus))
	mux.HandleFunc("GET /api/destinations/{id}/folders", user(a.handleFolders))
	mux.HandleFunc("POST /api/destinations/{id}/archive", user(a.handleArchive))
	mux.HandleFunc("GET /api/skins", a.handleSkins)
	mux.HandleFunc("GET /skins/{file}", a.handleSkinFile)
	mux.HandleFunc("GET /api/rename", admin(a.handleRename))
	mux.HandleFunc("PUT /api/rename", admin(a.handleUpdateRename))
	mux.HandleFunc("POST /api/rename/test", admin(a.handleTestRename))
	mux.HandleFunc("GET /api/useragent", admin(a.handleUserAgent))
	mux.HandleFunc("PUT /api/useragent", admin(a.handleUpdateUserAgent))
	mux.HandleFunc("GET /api/retention", admin(a.handleRetention))
	mux.HandleFunc("PUT /api/retention", admin(a.handleUpdateRetention))
	mux.HandleFunc("GET /api/retention/preview", admin(a.handleRetentionPreview))
	mux.HandleFunc("POST /api/retention/clean", admin(a.handleRetentionClean))
	mux.HandleFunc("GET /api/torrents", admin(a.handleTorrents))
	mux.HandleFunc("PUT /api/torrents", admin(a.handleUpdateTorrents))
	mux.HandleFunc("GET /api/users", admin(a.handleUsers))
	mux.HandleFunc("POST /api/users", admin(a.handleAddUser))
	mux.HandleFunc("PATCH /api/users/{id}", admin(a.handleUpdateUser))
	mux.HandleFunc("DELETE /api/users/{id}", admin(a.handleDeleteUser))
	mux.HandleFunc("GET /events", user(a.handleEvents))
	mux.HandleFunc("POST /api/agents/pair", admin(a.handleNewPairing))
	mux.HandleFunc("GET /api/agents/pairings", admin(a.handlePairings))
	mux.HandleFunc("DELETE /api/agents/pairings/{id}", admin(a.handleDeletePairing))
	mux.HandleFunc("POST /agent/pair", a.handlePair)
	mux.HandleFunc("GET /agent", a.handleAgent)
}

// notify publishes the new state of a job to the event clients.
func (a *app) notify(id int64) {
	j, err := a.db.Job(context.Background(), id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && j.Hidden) {
		a.events.publish("removed", map[string]int64{"id": id})
		return
	}
	if err != nil {
		log.Printf("notify %d: %v", id, err)
		return
	}
	a.events.publishTo(j.UserID, "job", a.view(j)[0])
}

// publishProgress sends the live progress of the running jobs every second.
func (a *app) publishProgress(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			byUser := map[int64]map[int64]engine.Live{}
			for id, l := range a.engine.Live() {
				if byUser[l.UserID] == nil {
					byUser[l.UserID] = map[int64]engine.Live{}
				}
				byUser[l.UserID][id] = l
			}
			all := map[int64]engine.Live{}
			for uid, live := range byUser {
				a.events.publishSub(uid, "progress", live)
				maps.Copy(all, live)
			}
			if len(all) > 0 {
				a.events.publishSub(allUsers, "progress", all)
			}
		}
	}
}

func serverError(w http.ResponseWriter, err error) {
	log.Printf("api: %v", err)
	writeJSON(w, http.StatusInternalServerError, apiError{"internal error"})
}

// unrestrict tries the user's enabled accounts by priority and returns the
// first direct link, with the errors of the accounts tried before.
func (a *app) unrestrict(ctx context.Context, userID int64, link string, only []int64, take func(*store.Account) bool) (*store.Account, *plugin.Link, []*plugin.Error, error) {
	accts, err := a.db.UsableAccounts(ctx, userID)
	if err != nil {
		return nil, nil, nil, err
	}
	errs := []*plugin.Error{}
	for _, acct := range accts {
		if only != nil && !slices.Contains(only, acct.ID) {
			continue
		}
		p := a.plugins.Get(acct.Plugin)
		if p == nil {
			errs = append(errs, &plugin.Error{Plugin: acct.Plugin, Kind: plugin.ErrInternal, Msg: "plugin not loaded"})
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		ok, err := p.Supports(cctx, link)
		if err == nil && !ok {
			err = &plugin.Error{Plugin: p.ID, Kind: plugin.ErrUnsupported, Msg: "link not supported"}
		}
		if err == nil && !take(acct) {
			// at its limit of downloads at once: the next account
			cancel()
			continue
		}
		var l *plugin.Link
		if err == nil {
			l, err = p.Unrestrict(cctx, link, plugin.Account(acct.Credentials))
		}
		cancel()
		if err != nil {
			errs = append(errs, asPluginErr(p.ID, err))
			continue
		}
		return acct, l, errs, nil
	}
	return nil, nil, errs, nil
}

// noDownload refuses the downloads of the admin, who only configures.
func noDownload(w http.ResponseWriter, r *http.Request) bool {
	if me(r).IsAdmin() {
		writeJSON(w, http.StatusForbidden, apiError{"the admin configures, he does not download"})
		return true
	}
	return false
}

// viewedUser is the user whose jobs a request asks for: the caller, or for
// an admin the one given by ?user=<id>, or 0 for ?user=all.
func viewedUser(w http.ResponseWriter, r *http.Request) (int64, bool) {
	v := r.URL.Query().Get("user")
	u := me(r)
	if v == "" {
		return u.ID, true
	}
	if !u.IsAdmin() {
		writeJSON(w, http.StatusForbidden, apiError{"admin only"})
		return 0, false
	}
	if v == "all" {
		return 0, true
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, apiError{"user must be an id or all"})
		return 0, false
	}
	return id, true
}

func (a *app) handleJobs(w http.ResponseWriter, r *http.Request) {
	// every unfinished job, and the last finished ones (history=n)
	history := 20
	if v, err := strconv.Atoi(r.URL.Query().Get("history")); err == nil && v >= 0 && v <= 500 {
		history = v
	}
	uid, ok := viewedUser(w, r)
	if !ok {
		return
	}
	// groups=1: the last number of each tracked title, from the downloads
	// of the last weeks (weeks=n, 4 by default) (tracking.go)
	if r.URL.Query().Get("groups") == "1" {
		weeks := 4
		if v, err := strconv.Atoi(r.URL.Query().Get("weeks")); err == nil && v >= 1 && v <= 520 {
			weeks = v
		}
		since := time.Now().AddDate(0, 0, -7*weeks)
		jobs, err := a.db.TrackJobs(r.Context(), uid, since)
		if err != nil {
			serverError(w, err)
			return
		}
		last := lastTracked(jobs)
		js := make([]*store.Job, len(last))
		for i, t := range last {
			js[i] = t.Job
		}
		views := a.view(js...)
		for i, t := range last {
			if !t.Last.IsZero() {
				views[i].TrackedAt = &last[i].Last
			}
			for _, j := range t.Recent {
				views[i].Recent = append(views[i].Recent, trackedFile{j.ID, j.Name, j.State, j.FinishedAt})
			}
		}
		writeJSON(w, http.StatusOK, views)
		return
	}
	// hidden=1: the jobs taken off the list, the last 200
	if r.URL.Query().Get("hidden") == "1" {
		jobs, err := a.db.HiddenJobs(r.Context(), uid, maxHiddenList)
		if err != nil {
			serverError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, a.view(jobs...))
		return
	}
	jobs, err := a.db.Jobs(r.Context(), uid, history)
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.view(jobs...))
}

// handleAddJob queues links: {"url": "..."} or {"urls": ["...", ...]}, links
// of file hosts or magnet links, and .torrent files: {"torrents": [{"name",
// "data" (base64)}]}. Invalid links and files are reported, the valid ones
// are queued.
func (a *app) handleAddJob(w http.ResponseWriter, r *http.Request) {
	if noDownload(w, r) {
		return
	}
	var req struct {
		URL      string   `json:"url"`
		URLs     []string `json:"urls"`
		Torrents []struct {
			Name string `json:"name"`
			Data []byte `json:"data"`
		} `json:"torrents"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"urls": [...], "torrents": [{"name", "data"}]}`})
		return
	}
	links := req.URLs
	if req.URL != "" {
		links = append(links, req.URL)
	}
	if n := len(links) + len(req.Torrents); n == 0 || n > 1000 {
		writeJSON(w, http.StatusBadRequest, apiError{"1 to 1000 links"})
		return
	}
	type result struct {
		Jobs    []*store.Job `json:"jobs"`
		Invalid []string     `json:"invalid"`
		// links already being downloaded by the user: not queued again
		Active []string `json:"active"`
	}
	res := result{Jobs: []*store.Job{}, Invalid: []string{}, Active: []string{}}
	seen := map[string]bool{}
	torrents := a.torrentsEnabled(r.Context())
	queue := func(l, name string) bool {
		if seen[l] {
			return true
		}
		seen[l] = true
		if busy, err := a.db.ActiveURL(r.Context(), me(r).ID, l, 0); err != nil {
			serverError(w, err)
			return false
		} else if busy {
			res.Active = append(res.Active, l)
			return true
		}
		j, err := a.db.CreateJob(r.Context(), me(r).ID, l, 0)
		if err == nil && name != "" {
			// the name of the torrent, until the service tells it
			j.Name = name
			err = a.db.SetMeta(r.Context(), j.ID, name, 0)
		}
		if err != nil {
			serverError(w, err)
			return false
		}
		res.Jobs = append(res.Jobs, j)
		log.Printf("job %d: added by %s: %s", j.ID, me(r).Name, shortLink(l))
		a.notify(j.ID)
		return true
	}
	for _, l := range links {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		name := ""
		if torrent.IsMagnet(l) {
			m, err := torrent.ParseMagnet(l)
			if err != nil || !torrents {
				res.Invalid = append(res.Invalid, l)
				continue
			}
			l, name = m.String(), m.Name
		} else if !validLink(l) {
			res.Invalid = append(res.Invalid, l)
			continue
		}
		if !queue(l, name) {
			return
		}
	}
	for _, f := range req.Torrents {
		m, err := torrent.FromFile(f.Data)
		if err != nil || !torrents {
			res.Invalid = append(res.Invalid, f.Name)
			continue
		}
		if !queue(m.String(), m.Name) {
			return
		}
	}
	a.engine.Wake()
	status := http.StatusCreated
	if len(res.Jobs) == 0 {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, res)
}

// shortLink: a link for the log, a magnet without its trackers.
func shortLink(l string) string {
	if torrent.IsMagnet(l) {
		l, _, _ = strings.Cut(l, "&tr=")
	}
	if r := []rune(l); len(r) > 300 {
		l = string(r[:300]) + "..."
	}
	return l
}

func validLink(l string) bool {
	u, err := url.Parse(l)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// jobOf returns the job named in the path if it belongs to the user; the
// admin reaches the jobs of everyone.
func (a *app) jobOf(w http.ResponseWriter, r *http.Request) (*store.Job, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusNotFound, apiError{"no such job"})
		return nil, false
	}
	j, err := a.db.Job(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && j.UserID != me(r).ID && !me(r).IsAdmin()) {
		writeJSON(w, http.StatusNotFound, apiError{"no such job"})
		return nil, false
	}
	if err != nil {
		serverError(w, err)
		return nil, false
	}
	return j, true
}

func (a *app) handleJob(w http.ResponseWriter, r *http.Request) {
	if j, ok := a.jobOf(w, r); ok {
		writeJSON(w, http.StatusOK, a.view(j)[0])
	}
}

// handleDeleteJob cancels a job that is not finished, or takes a finished
// one off the list (it stays in the database, hidden).
func (a *app) handleDeleteJob(w http.ResponseWriter, r *http.Request) {
	j, ok := a.jobOf(w, r)
	if !ok {
		return
	}
	switch j.State {
	case store.StateDone, store.StateFailed, store.StateCanceled:
		if err := a.db.Hide(r.Context(), j.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
			serverError(w, err)
			return
		}
		// a failed job keeps its partial file for a retry: taken off the
		// list, it will not be retried. A canceled one may still have it when
		// its destination was out of reach at the cancel.
		if j.State == store.StateFailed || j.State == store.StateCanceled {
			a.removeTemp(r.Context(), j)
		}
		log.Printf("job %d: removed from the list by %s", j.ID, me(r).Name)
		a.notify(j.ID)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := a.db.Cancel(r.Context(), j.ID); errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusConflict, apiError{"job already finished"})
		return
	} else if err != nil {
		serverError(w, err)
		return
	}
	log.Printf("job %d: canceled by %s", j.ID, me(r).Name)
	a.dropTempAfter(j, a.engine.Cancel(j.ID))
	a.engine.DropTorrent(j)
	a.notify(j.ID)
	j, _ = a.db.Job(r.Context(), j.ID)
	writeJSON(w, http.StatusOK, a.view(j)[0])
}

// handlePauseJob stops a job not finished, its partial file kept: a running
// one stops first, then shows paused. Not while its file is processed.
func (a *app) handlePauseJob(w http.ResponseWriter, r *http.Request) {
	j, ok := a.jobOf(w, r)
	if !ok {
		return
	}
	if l, ok := a.engine.Live()[j.ID]; ok && (l.State == store.StatePostprocessing || l.State == engine.StateFinishing) {
		writeJSON(w, http.StatusConflict, apiError{"the file is being processed"})
		return
	}
	switch j.State {
	case store.StateDone, store.StateFailed, store.StateCanceled:
		writeJSON(w, http.StatusConflict, apiError{"job already finished"})
		return
	case store.StatePaused:
		writeJSON(w, http.StatusOK, a.view(j)[0])
		return
	}
	if !a.engine.Pause(j.ID) {
		err := a.db.PauseQueued(r.Context(), j.ID)
		// claimed meanwhile: it is running now
		if errors.Is(err, store.ErrFinal) && !a.engine.Pause(j.ID) {
			writeJSON(w, http.StatusConflict, apiError{"job is starting, try again"})
			return
		} else if err != nil && !errors.Is(err, store.ErrFinal) {
			serverError(w, err)
			return
		}
		a.notify(j.ID)
	}
	log.Printf("job %d: paused by %s", j.ID, me(r).Name)
	j, _ = a.db.Job(r.Context(), j.ID)
	writeJSON(w, http.StatusOK, a.view(j)[0])
}

// handleResumeJob puts a paused job back in the queue.
func (a *app) handleResumeJob(w http.ResponseWriter, r *http.Request) {
	j, ok := a.jobOf(w, r)
	if !ok {
		return
	}
	if err := a.db.Resume(r.Context(), j.ID); errors.Is(err, store.ErrFinal) {
		writeJSON(w, http.StatusConflict, apiError{"job is not paused"})
		return
	} else if err != nil {
		serverError(w, err)
		return
	}
	log.Printf("job %d: resumed by %s", j.ID, me(r).Name)
	a.notify(j.ID)
	a.engine.Wake()
	j, _ = a.db.Job(r.Context(), j.ID)
	writeJSON(w, http.StatusOK, a.view(j)[0])
}

// maxHiddenList bounds the jobs taken off the list that are shown.
const maxHiddenList = 200

// handleUnhideJob puts a job taken off the list back on it.
func (a *app) handleUnhideJob(w http.ResponseWriter, r *http.Request) {
	j, ok := a.jobOf(w, r)
	if !ok {
		return
	}
	if err := a.db.Unhide(r.Context(), j.ID); errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusConflict, apiError{"the job is on the list"})
		return
	} else if err != nil {
		serverError(w, err)
		return
	}
	log.Printf("job %d: back on the list by %s", j.ID, me(r).Name)
	a.notify(j.ID)
	j, _ = a.db.Job(r.Context(), j.ID)
	writeJSON(w, http.StatusOK, a.view(j)[0])
}

// handleRetryJob puts a failed or canceled job back in the queue.
func (a *app) handleRetryJob(w http.ResponseWriter, r *http.Request) {
	j, ok := a.jobOf(w, r)
	if !ok {
		return
	}
	// the file of a finished job still at the destination, which its user
	// does not replace: the job is left as it is
	if a.engine.AlreadyThere(r.Context(), j) {
		writeJSON(w, http.StatusConflict, struct {
			Error string `json:"error"`
			Kind  string `json:"kind"`
		}{"exists", "exists"})
		return
	}
	// the same link already on its way
	if busy, err := a.db.ActiveURL(r.Context(), j.UserID, j.URL, j.ID); err != nil {
		serverError(w, err)
		return
	} else if busy {
		writeJSON(w, http.StatusConflict, struct {
			Error string `json:"error"`
			Kind  string `json:"kind"`
		}{"already being downloaded", "in_progress"})
		return
	}
	// a done job stays in the history: a new job downloads its link again
	if j.State == store.StateDone {
		n, err := a.db.Redownload(r.Context(), j.ID)
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusConflict, apiError{"only a finished job can be retried"})
			return
		} else if err != nil {
			serverError(w, err)
			return
		}
		log.Printf("job %d: added again by %s, from job %d", n.ID, me(r).Name, j.ID)
		a.notify(n.ID)
		a.engine.Wake()
		writeJSON(w, http.StatusOK, a.view(n)[0])
		return
	}
	if err := a.db.Retry(r.Context(), j.ID); errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusConflict, apiError{"only a finished job can be retried"})
		return
	} else if err != nil {
		serverError(w, err)
		return
	}
	log.Printf("job %d: retried by %s", j.ID, me(r).Name)
	a.notify(j.ID)
	a.engine.Wake()
	j, _ = a.db.Job(r.Context(), j.ID)
	writeJSON(w, http.StatusOK, a.view(j)[0])
}

// handleAddDestination adds a destination after checking its config.
func (a *app) handleAddDestination(w http.ResponseWriter, r *http.Request) {
	var d store.Destination
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&d); err != nil || d.Name == "" {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"name", "kind", "config"}`})
		return
	}
	if d.Kind == dest.KindDirect {
		writeJSON(w, http.StatusBadRequest, apiError{"Direct Download is built in"})
		return
	}
	if d.Kind == dest.KindSFTP && !a.prepareSFTP(w, r, &d) {
		return
	}
	if d.Kind == dest.KindSMB && !a.prepareSMB(w, r, &d) {
		return
	}
	if d.Kind == dest.KindWebDAV && !a.prepareWebDAV(w, r, &d) {
		return
	}
	if d.Kind == dest.KindFTP && !a.prepareFTP(w, r, &d) {
		return
	}
	if _, err := dest.New(d.Kind, d.Config); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{err.Error()})
		return
	}
	// a local disk: its sub-directory as it is used
	if d.Kind == dest.KindLocal {
		var c dest.LocalConfig
		json.Unmarshal(d.Config, &c)
		d.Config, _ = json.Marshal(c.Clean())
	}
	if msg := (destLimits{d.MaxJobs, d.RateLimit}).check(); msg != "" {
		writeJSON(w, http.StatusBadRequest, apiError{msg})
		return
	}
	d.ID, d.UserID = 0, a.admin.ID
	// the archives are extracted from the start where they can be
	d.Unpack = d.Kind == dest.KindLocal || d.Kind == "agent"
	if err := a.db.AddDestination(r.Context(), &d); err != nil {
		writeJSON(w, http.StatusConflict, apiError{err.Error()})
		return
	}
	if d.Unpack && d.Kind == dest.KindLocal {
		go a.syncUnpack(context.Background())
	}
	switch d.Kind {
	case dest.KindLocal:
		dst, _ := dest.New(d.Kind, d.Config)
		log.Printf("destination %q added by %s (%s, %s)", d.Name, me(r).Name, d.Kind, dst.(*dest.Local).Dir())
	case dest.KindSFTP:
		var c dest.SFTPConfig
		json.Unmarshal(d.Config, &c)
		log.Printf("destination %q added by %s (%s, %s@%s:%s, host key %s)", d.Name, me(r).Name, d.Kind, c.User, c.Host, c.Dir, c.HostKeys[0])
	case dest.KindFTP:
		dst, _ := dest.New(d.Kind, d.Config)
		var c dest.FTPConfig
		json.Unmarshal(d.Config, &c)
		pin := ""
		if c.TLSFingerprint != "" {
			pin = ", certificate " + c.TLSFingerprint
		}
		log.Printf("destination %q added by %s (%s, %s as %s%s)", d.Name, me(r).Name, d.Kind, dst.(*dest.FTP).Place(), c.User, pin)
	case dest.KindWebDAV:
		dst, _ := dest.New(d.Kind, d.Config)
		var c dest.WebDAVConfig
		json.Unmarshal(d.Config, &c)
		pin := ""
		if c.TLSFingerprint != "" {
			pin = ", certificate " + c.TLSFingerprint
		}
		log.Printf("destination %q added by %s (%s, %s as %s%s)", d.Name, me(r).Name, d.Kind, dst.(*dest.WebDAV).Place(), c.User, pin)
	case dest.KindSMB:
		dst, _ := dest.New(d.Kind, d.Config)
		var c dest.SMBConfig
		json.Unmarshal(d.Config, &c)
		log.Printf("destination %q added by %s (%s, %s as %s)", d.Name, me(r).Name, d.Kind, dst.(*dest.SMB).Place(), c.User)
	default:
		log.Printf("destination %q added by %s (%s)", d.Name, me(r).Name, d.Kind)
	}
	writeJSON(w, http.StatusCreated, publicDest(&d))
}

func asPluginErr(id string, err error) *plugin.Error {
	var pe *plugin.Error
	if errors.As(err, &pe) {
		return pe
	}
	return &plugin.Error{Plugin: id, Kind: plugin.ErrInternal, Msg: err.Error()}
}

// importAccountsFile moves the accounts of a development file
// ({"plugin": {"token": "..."}}) into the database, then deletes the file:
// the credentials must not stay in clear next to the encrypted copy.
func importAccountsFile(ctx context.Context, db *store.Store, userID int64, file string) error {
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	in := map[string]map[string]string{}
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	have, err := db.Accounts(ctx, userID, false)
	if err != nil {
		return err
	}
	for id, cred := range in {
		dup := false
		for _, a := range have {
			dup = dup || a.Plugin == id
		}
		if dup {
			continue
		}
		if err := db.AddAccount(ctx, &store.Account{UserID: userID, Plugin: id, Enabled: true, Credentials: cred}); err != nil {
			return err
		}
		log.Printf("account %s imported from %s", id, file)
	}
	return os.Remove(file)
}
