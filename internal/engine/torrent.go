package engine

import (
	"context"
	"errors"
	"log"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/himred/wdd/internal/plugin"
	"github.com/himred/wdd/internal/store"
	"github.com/himred/wdd/internal/torrent"
)

// A torrent (magnet link) is downloaded by a debrid service. Its job gives
// the magnet to the first account whose plugin takes torrents, chooses the
// files, then looks at the torrent every TorrentPoll without holding a slot
// (the job waits in the queue meanwhile). Once the service has the files,
// the job is replaced by one job per file, pinned to that account.

// Debrid gives the engine the debrid accounts and their plugins.
type Debrid interface {
	// Accounts returns the usable accounts of a user, by priority.
	Accounts(ctx context.Context, userID int64) ([]*store.Account, error)
	// Account returns an account by id.
	Account(ctx context.Context, id int64) (*store.Account, error)
	// Plugin returns a loaded plugin, nil if none.
	Plugin(id string) *plugin.Plugin
}

// TorrentSettings are the choices of the admin for the torrents.
type TorrentSettings struct {
	Enabled bool
	// Extensions are the files of a torrent to download.
	Extensions []string
	// DeleteDone removes a torrent from the debrid service once all its
	// files are downloaded.
	DeleteDone bool
}

// DefaultTorrentSettings apply when the admin never chose.
func DefaultTorrentSettings() TorrentSettings {
	return TorrentSettings{Enabled: true, Extensions: torrent.DefaultExtensions}
}

func (e *Engine) torrentSettings(ctx context.Context) TorrentSettings {
	if e.TorrentConfig == nil {
		return DefaultTorrentSettings()
	}
	return e.TorrentConfig(ctx)
}

// TorrentLive is the state of a torrent at the debrid service, in memory.
type TorrentLive struct {
	Status   string    `json:"status"`
	Progress float64   `json:"progress"`
	Speed    int64     `json:"speed,omitempty"`
	Seeders  int       `json:"seeders,omitempty"`
	Size     int64     `json:"size,omitempty"`
	moved    time.Time // last change of the progress
}

// Torrents returns the state of the torrents being downloaded by a service.
func (e *Engine) Torrents() map[int64]TorrentLive {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[int64]TorrentLive, len(e.torrents))
	for id, t := range e.torrents {
		out[id] = *t
	}
	return out
}

// trackTorrent records the state read and tells since when the progress has
// not moved.
func (e *Engine) trackTorrent(id int64, t *plugin.Torrent) time.Duration {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	l := e.torrents[id]
	if l == nil || l.Status != t.Status || l.Progress != t.Progress {
		l = &TorrentLive{moved: now}
		e.torrents[id] = l
	}
	l.Status, l.Progress, l.Speed, l.Seeders, l.Size = t.Status, t.Progress, t.Speed, t.Seeders, t.Size
	return now.Sub(l.moved)
}

func (e *Engine) forgetTorrent(id int64) {
	e.mu.Lock()
	delete(e.torrents, id)
	e.mu.Unlock()
}

// errSplit ends the run of a torrent job replaced by the jobs of its files.
var errSplit = errors.New("torrent split into its files")

// torrentAccount returns the account and plugin a torrent job is bound to.
func (e *Engine) torrentAccount(ctx context.Context, id int64) (*store.Account, *plugin.Plugin, *jobError) {
	if id == 0 {
		return nil, nil, fatal("no_account", "the debrid account was removed")
	}
	acct, err := e.Debrid.Account(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, fatal("no_account", "the debrid account was removed")
	}
	if err != nil {
		return nil, nil, retryable("internal", "account: %v", err)
	}
	p := e.Debrid.Plugin(acct.Plugin)
	if p == nil {
		return nil, nil, retryable("internal", "plugin %s not loaded", acct.Plugin)
	}
	return acct, p, nil
}

// addTorrent gives the magnet link to the first account that takes it.
func (e *Engine) addTorrent(ctx context.Context, j *store.Job) (*store.Account, *plugin.Plugin, *jobError) {
	accts, err := e.Debrid.Accounts(ctx, j.UserID)
	if err != nil {
		return nil, nil, retryable("internal", "accounts: %v", err)
	}
	var perrs []*plugin.Error
	for _, acct := range accts {
		p := e.Debrid.Plugin(acct.Plugin)
		if p == nil || !p.HasTorrents() {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		id, err := p.TorrentAdd(cctx, j.URL, plugin.Account(acct.Credentials))
		cancel()
		if err != nil {
			perrs = append(perrs, pluginErr(p.ID, err))
			continue
		}
		j.Plugin, j.AccountID, j.RemoteID = acct.Plugin, acct.ID, id
		if err := e.db.SetRemote(ctx, j.ID, j.Plugin, j.AccountID, j.RemoteID); err != nil {
			// not recorded: the torrent would be added again, remove it
			e.deleteRemote(acct, p, id)
			return nil, nil, retryable("internal", "%v", err)
		}
		log.Printf("job %d: torrent added to %s (%s)", j.ID, acct.Plugin, id)
		return acct, p, nil
	}
	if len(perrs) == 0 {
		return nil, nil, fatal("no_account", "no debrid account takes torrents")
	}
	return nil, nil, unrestrictError(perrs)
}

// torrentStep follows the torrent of a job at the debrid service: added,
// files chosen, downloaded by the service, then split into jobs. Until then
// the job waits in the queue.
func (e *Engine) torrentStep(ctx context.Context, r *run) error {
	j := r.job
	var acct *store.Account
	var p *plugin.Plugin
	var je *jobError
	set := e.torrentSettings(ctx)
	fresh := j.RemoteID == ""
	if fresh && !set.Enabled {
		return fatal("unsupported", "torrents are disabled")
	}
	if fresh {
		acct, p, je = e.addTorrent(ctx, j)
	} else {
		acct, p, je = e.torrentAccount(ctx, j.AccountID)
	}
	if je != nil {
		return je
	}
	r.setAccount(acct.ID)
	creds := plugin.Account(acct.Credentials)
	// a few looks in a row: a torrent the service already has is ready at once
	for look := 0; ; look++ {
		cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		t, err := p.TorrentInfo(cctx, j.RemoteID, creds)
		cancel()
		if err != nil {
			pe := pluginErr(p.ID, err)
			if pe.Kind == plugin.ErrNotFound {
				// removed at the service: added again at the next attempt
				e.db.SetRemote(ctx, j.ID, "", 0, "")
				e.forgetTorrent(j.ID)
				return retryable("not_found", "the torrent was removed from %s", acct.Plugin)
			}
			return unrestrictError([]*plugin.Error{pe})
		}
		still := e.trackTorrent(j.ID, t)
		if t.Name != "" && (t.Name != j.Name || t.Size != j.Size) {
			j.Name, j.Size = t.Name, t.Size
			e.db.SetMeta(ctx, j.ID, j.Name, j.Size)
		}
		switch t.Status {
		case plugin.TorrentDone:
			if !p.CanSelect() {
				// the service took every file: the choice is made now
				t.Links = pickLinks(t.Links, set.Extensions)
				log.Printf("job %d: %d file(s) chosen", j.ID, len(t.Links))
			}
			return e.splitTorrent(ctx, j, t)
		case plugin.TorrentError:
			e.deleteRemote(acct, p, j.RemoteID)
			e.db.SetRemote(ctx, j.ID, "", 0, "")
			msg := t.Message
			if msg == "" {
				msg = "refused by " + acct.Plugin
			}
			return fatal("torrent", "%s", msg)
		case plugin.TorrentSelect:
			files := make([]torrent.File, len(t.Files))
			for i, f := range t.Files {
				files[i] = torrent.File{ID: f.ID, Path: f.Path, Size: f.Size}
			}
			picked := torrent.Pick(files, set.Extensions)
			if len(picked) == 0 {
				e.deleteRemote(acct, p, j.RemoteID)
				e.db.SetRemote(ctx, j.ID, "", 0, "")
				return fatal("torrent", "no file in the torrent")
			}
			ids := make([]string, len(picked))
			for i, f := range picked {
				ids[i] = f.ID
			}
			cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
			err := p.TorrentSelect(cctx, j.RemoteID, ids, creds)
			cancel()
			if err != nil {
				return unrestrictError([]*plugin.Error{pluginErr(p.ID, err)})
			}
			log.Printf("job %d: %d of %d file(s) chosen", j.ID, len(ids), len(files))
		default:
			if still > e.TorrentStall {
				e.deleteRemote(acct, p, j.RemoteID)
				e.db.SetRemote(ctx, j.ID, "", 0, "")
				e.forgetTorrent(j.ID)
				return fatal("torrent_stalled", "no progress at %s for %s", acct.Plugin, e.TorrentStall)
			}
			if !fresh || look >= 2 {
				return &jobError{kind: "torrent", msg: t.Status, wait: true, until: time.Now().Add(e.TorrentPoll)}
			}
		}
		select {
		case <-ctx.Done():
			return retryable("temporary", "%v", ctx.Err())
		case <-time.After(e.torrentLook):
		}
		fresh = true // a choice made: look again soon
	}
}

// pickLinks keeps the links of the files to download, as the choice of the
// files does (videos, archives, subtitles..., no sample).
func pickLinks(links []plugin.Link, exts []string) []plugin.Link {
	files := make([]torrent.File, len(links))
	for i, l := range links {
		p := l.Path
		if p == "" {
			p = l.Name
		}
		files[i] = torrent.File{ID: strconv.Itoa(i), Path: p, Size: l.Size}
	}
	picked := torrent.Pick(files, exts)
	out := make([]plugin.Link, 0, len(picked))
	for _, f := range picked {
		i, _ := strconv.Atoi(f.ID)
		out = append(out, links[i])
	}
	return out
}

// splitTorrent replaces the torrent job by the jobs of its files.
func (e *Engine) splitTorrent(ctx context.Context, j *store.Job, t *plugin.Torrent) error {
	files := make([]store.Child, len(t.Links))
	for i, l := range t.Links {
		n := l.Name
		if n == "" {
			n = l.Path
		}
		name := strings.TrimSpace(path.Base(strings.ReplaceAll(n, "\\", "/")))
		if name == "." || name == "/" {
			name = ""
		}
		files[i] = store.Child{URL: l.URL, Name: name, Size: l.Size}
	}
	kids, err := e.db.SplitTorrent(ctx, j, files)
	if errors.Is(err, store.ErrFinal) {
		return fatal("canceled", "job finished meanwhile")
	}
	if err != nil {
		return retryable("internal", "%v", err)
	}
	e.forgetTorrent(j.ID)
	log.Printf("job %d: torrent ready at %s, %d file(s) queued", j.ID, j.Plugin, len(kids))
	for _, k := range kids {
		e.changed(k.ID)
	}
	return errSplit
}

// deleteRemote removes a torrent from the service, in the background.
func (e *Engine) deleteRemote(acct *store.Account, p *plugin.Plugin, id string) {
	if id == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		if err := p.TorrentDelete(ctx, id, plugin.Account(acct.Credentials)); err != nil {
			log.Printf("torrent %s at %s not removed: %v", id, acct.Plugin, err)
		}
	}()
}

// DropTorrent removes the torrent of a canceled job from the debrid service.
// For a file of a torrent, the torrent goes when it was the last file to
// download and the admin wants it.
func (e *Engine) DropTorrent(j *store.Job) {
	e.forgetTorrent(j.ID)
	if j.RemoteID == "" || e.Debrid == nil {
		return
	}
	if !torrent.IsMagnet(j.URL) {
		e.releaseTorrent(j)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	acct, p, je := e.torrentAccount(ctx, j.AccountID)
	if je != nil {
		return
	}
	e.deleteRemote(acct, p, j.RemoteID)
}

// pinnedUnrestrict unrestricts a file of a torrent with the account of the
// torrent, the only one that has it.
func (e *Engine) pinnedUnrestrict(ctx context.Context, j *store.Job, take func(*store.Account) bool) (*store.Account, *plugin.Link, []*plugin.Error, error) {
	acct, p, je := e.torrentAccount(ctx, j.AccountID)
	if je != nil {
		if je.retry {
			return nil, nil, nil, je
		}
		return nil, nil, nil, nil
	}
	if !take(acct) {
		return nil, nil, nil, nil
	}
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	l, err := p.Unrestrict(cctx, j.URL, plugin.Account(acct.Credentials))
	if err != nil {
		return nil, nil, []*plugin.Error{pluginErr(p.ID, err)}, nil
	}
	return acct, l, nil, nil
}

// pluginErr makes any plugin call error a typed one.
func pluginErr(id string, err error) *plugin.Error {
	var pe *plugin.Error
	if errors.As(err, &pe) {
		return pe
	}
	return &plugin.Error{Plugin: id, Kind: plugin.ErrTemporary, Msg: err.Error()}
}

// releaseTorrent removes the torrent of a file job from the debrid service
// when the admin wants it and no other file of the torrent is left to
// download (a failed one may be retried: the torrent stays).
func (e *Engine) releaseTorrent(j *store.Job) {
	if !j.Pinned || j.RemoteID == "" || e.Debrid == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !e.torrentSettings(ctx).DeleteDone {
		return
	}
	n, err := e.db.TorrentPending(ctx, j.AccountID, j.RemoteID)
	if err != nil || n > 0 {
		return
	}
	acct, p, je := e.torrentAccount(ctx, j.AccountID)
	if je != nil {
		return
	}
	log.Printf("job %d: last file of torrent %s, removed from %s", j.ID, j.RemoteID, acct.Plugin)
	e.deleteRemote(acct, p, j.RemoteID)
}
