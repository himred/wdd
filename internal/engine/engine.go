// Package engine runs the queued jobs: unrestrict the link, then stream the
// file from the debrid service to the destination, without local storage.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/plugin"
	"github.com/himred/wdd/internal/store"
	"github.com/himred/wdd/internal/torrent"
)

// Unrestricter tries the user's accounts and returns the first direct link,
// with the errors of the accounts tried before it. Only the accounts of only
// are asked (nil: all); one is used only if take accepts it (a download
// slot of the account, see Account.MaxJobs).
type Unrestricter func(ctx context.Context, userID int64, url string, only []int64, take func(*store.Account) bool) (*store.Account, *plugin.Link, []*plugin.Error, error)

// StateBrowser is the live state of a direct download waiting for the page
// of its user to ask for the file.
const StateBrowser = "browser"

// StateFinishing is the live state of a transfer done, its file being
// completed at the destination.
const StateFinishing = "finishing"

// Live is the progress of a running job, kept in memory only.
type Live struct {
	UserID    int64   `json:"-"`
	State     string  `json:"state"`
	BytesDone int64   `json:"bytes_done"`
	Size      int64   `json:"size"`
	Speed     float64 `json:"speed"` // bytes per second, over the last seconds
}

type Engine struct {
	db         *store.Store
	unrestrict Unrestricter
	parallel   int // jobs at once, all users together (0: no limit)
	client     *http.Client

	// MaxAttempts bounds the retries of a job on temporary errors.
	MaxAttempts int
	// StallTimeout cancels a transfer that receives nothing for that long.
	StallTimeout time.Duration
	// OfflineRetry is the wait of a job whose destination is offline (the
	// connection of its client also wakes it).
	OfflineRetry time.Duration
	// RateLimit caps the speed of each transfer, in bytes per second (0: none).
	RateLimit int64
	// NewDestination builds a destination (replaced in tests).
	NewDestination func(d *store.Destination) (dest.Destination, error)
	// OnChange is called after a job changes state (may be nil).
	OnChange func(id int64)
	// OnDone is called after a file reached its destination (may be nil).
	OnDone func(userID int64)
	// OnWritten is called after the file of a job is written, with its
	// path at the destination (may be nil).
	OnWritten func(j *store.Job, path string)
	// Rename gives the new name of the file of a job from its original
	// name, or that name (may be nil); the answer is cleaned as any name.
	Rename func(ctx context.Context, jobID int64, name string) string
	// BrowserOnline tells whether a page of the user is open, for his
	// direct downloads (nil: always).
	BrowserOnline func(userID int64) bool
	// Debrid gives the accounts and plugins for the torrents (nil: no
	// torrent).
	Debrid Debrid
	// TorrentPoll is the wait between two looks at a torrent downloaded by
	// a debrid service; TorrentStall gives it up when its progress has not
	// moved for that long.
	TorrentPoll  time.Duration
	TorrentStall time.Duration
	// TorrentConfig gives the settings of the torrents (nil: the defaults).
	TorrentConfig func(ctx context.Context) TorrentSettings
	torrentLook   time.Duration // between the first looks, right after a change

	// nameMu makes the check of a name in progress and the start of the
	// transfer one step: two jobs of the same file do not both start
	nameMu sync.Mutex

	mu       sync.Mutex
	running  map[int64]*run
	torrents map[int64]*TorrentLive
	dirty    map[int64]bool   // accounts to clean once idle
	cleaning map[int64]bool   // accounts being cleaned
	pacers   map[int64]*pacer // per user, shared by his transfers
	dpacers  map[int64]*pacer // per destination, shared by its transfers
	wake     chan struct{}
	wg       sync.WaitGroup
}

// New makes an engine. Each user runs up to his max_jobs jobs at once;
// parallel bounds them all together (0: no bound).
func New(db *store.Store, u Unrestricter, parallel int) *Engine {
	return &Engine{
		db:           db,
		unrestrict:   u,
		parallel:     parallel,
		client:       newClient(),
		MaxAttempts:  8,
		StallTimeout: 60 * time.Second,
		OfflineRetry: 10 * time.Minute,
		TorrentPoll:  15 * time.Second,
		TorrentStall: 3 * time.Hour,
		torrentLook:  2 * time.Second,
		NewDestination: func(d *store.Destination) (dest.Destination, error) {
			return dest.New(d.Kind, d.Config)
		},
		running:  map[int64]*run{},
		torrents: map[int64]*TorrentLive{},
		dirty:    map[int64]bool{},
		cleaning: map[int64]bool{},
		pacers:   map[int64]*pacer{},
		dpacers:  map[int64]*pacer{},
		wake:     make(chan struct{}, 1),
	}
}

// newClient has no global timeout (files are large: the stall watchdog
// handles a dead transfer) but bounds the wait for the response headers.
func newClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = 60 * time.Second
	return &http.Client{Transport: t}
}

// Wake makes the engine look at the queue now (after a job was added).
func (e *Engine) Wake() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// wakeAt makes the engine look at the queue when a job postponed until t
// is due: the queue is otherwise looked at every few seconds.
func (e *Engine) wakeAt(t time.Time) {
	if d := time.Until(t); d < time.Hour {
		time.AfterFunc(max(d, 0)+10*time.Millisecond, e.Wake)
	}
}

var errCanceled = errors.New("canceled by user")

// errPaused stops a run paused by its user: the partial file is kept.
var errPaused = errors.New("paused by user")

// Pause stops a running job, recorded as paused once it has stopped. It
// tells whether the job was running.
func (e *Engine) Pause(id int64) bool {
	e.mu.Lock()
	r := e.running[id]
	e.mu.Unlock()
	if r != nil {
		r.cancel(errPaused)
	}
	return r != nil
}

// AlreadyThere tells whether downloading a finished job again would find
// its file at the destination while its user refuses to replace it: the
// same name with the same size. An unreachable destination says no, the
// transfer decides then.
func (e *Engine) AlreadyThere(ctx context.Context, j *store.Job) bool {
	if j.State != store.StateDone || j.Name == "" {
		return false
	}
	u, err := e.db.User(ctx, j.UserID)
	if err != nil || u.OnExists != store.OnExistsRefuse {
		return false
	}
	var d *store.Destination
	if j.DestinationID != 0 {
		d, err = e.db.Destination(ctx, j.DestinationID)
	} else {
		d, err = e.db.DestinationFor(ctx, j.UserID)
	}
	if err != nil {
		return false
	}
	dst, err := e.NewDestination(d)
	if err != nil {
		return false
	}
	st, ok := dst.(dest.Stater)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	fi, err := st.Stat(ctx, j.Name)
	return err == nil && !fi.Dir && (j.Size <= 0 || fi.Size == j.Size)
}

// Cancel stops a running job. The job must already be canceled in the store.
// The channel returned is closed once no run of the job is left: at once
// when none was running.
func (e *Engine) Cancel(id int64) <-chan struct{} {
	e.mu.Lock()
	r := e.running[id]
	e.mu.Unlock()
	if r == nil {
		done := make(chan struct{})
		close(done)
		return done
	}
	r.cancel(errCanceled)
	return r.done
}

// Live returns the progress of the running jobs.
func (e *Engine) Live() map[int64]Live {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[int64]Live, len(e.running))
	for id, r := range e.running {
		out[id] = r.live()
	}
	return out
}

// Run processes the queue until ctx ends, then waits for the running jobs to
// stop. Jobs interrupted this way stay in their state: the next start puts
// them back in the queue (store.ResetInterrupted) and they resume.
func (e *Engine) Run(ctx context.Context) {
	for {
		for e.parallel <= 0 || e.count() < e.parallel {
			j, err := e.db.ClaimNext(ctx)
			if errors.Is(err, store.ErrNotFound) || ctx.Err() != nil {
				break
			}
			if err != nil {
				log.Printf("engine: claim: %v", err)
				break
			}
			e.start(ctx, j)
		}
		e.cleanups(ctx)
		select {
		case <-ctx.Done():
			e.wg.Wait()
			return
		case <-e.wake:
		case <-time.After(5 * time.Second):
		}
	}
}

func (e *Engine) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.running)
}

func (e *Engine) changed(id int64) {
	if e.OnChange != nil {
		e.OnChange(id)
	}
}

// start runs a claimed job. A job retried while its previous run is still
// stopping (canceled during a write) waits for that run to end: both would
// use the same temporary file.
func (e *Engine) start(parent context.Context, j *store.Job) {
	ctx, cancel := context.WithCancelCause(parent)
	r := &run{job: j, cancel: cancel, state: store.StateUnrestricting, done: make(chan struct{})}
	e.mu.Lock()
	prev := e.running[j.ID]
	e.running[j.ID] = r
	e.mu.Unlock()
	e.changed(j.ID)
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer func() {
			cancel(nil)
			e.mu.Lock()
			// a newer run of the job may have taken the slot
			if e.running[j.ID] == r {
				delete(e.running, j.ID)
			}
			e.mu.Unlock()
			close(r.done)
			e.changed(j.ID)
			if r.holdsSlot() {
				e.wakeBusy()
			}
			e.Wake()
		}()
		if prev != nil {
			select {
			case <-prev.done:
			case <-ctx.Done():
				return
			}
		}
		e.process(ctx, r)
	}()
}

// errBusy is the kind of a job waiting for a free download slot of a debrid
// account.
const errBusy = "account_busy"

// busyRetry is the longest wait of a job for a slot of an account.
const busyRetry = 30 * time.Second

// take gives run r a download slot of an account: false when the account
// already runs its MaxJobs downloads, all users together.
func (e *Engine) take(r *run, a *store.Account) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if a.MaxJobs > 0 {
		n := 0
		for _, o := range e.running {
			if o != r && o.slotOf() == a.ID {
				n++
			}
		}
		if n >= a.MaxJobs {
			return false
		}
	}
	r.mu.Lock()
	r.account, r.slot = a.ID, true
	r.mu.Unlock()
	return true
}

// AccountsBusy gives the downloads running with each debrid account.
func (e *Engine) AccountsBusy() map[int64]int {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := map[int64]int{}
	for _, r := range e.running {
		if id := r.slotOf(); id != 0 {
			out[id]++
		}
	}
	return out
}

// wakeBusy lets the jobs waiting for a slot of an account try again.
func (e *Engine) wakeBusy() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if ids, err := e.db.WakePostponed(ctx, errBusy); err != nil {
		log.Printf("engine: wake %s: %v", errBusy, err)
	} else {
		for _, id := range ids {
			e.changed(id)
		}
	}
}

// AccountLimitChanged lets the jobs waiting for a slot try again, after the
// limit of an account changed.
func (e *Engine) AccountLimitChanged() {
	e.wakeBusy()
	e.Wake()
}

// pacerFor returns the pacer of a user, set to his rate.
func (e *Engine) pacerFor(userID, rate int64) *pacer {
	return e.pacerIn(e.pacers, userID, rate)
}

// destPacerFor returns the pacer of a destination, set to its rate.
func (e *Engine) destPacerFor(destID, rate int64) *pacer {
	return e.pacerIn(e.dpacers, destID, rate)
}

func (e *Engine) pacerIn(m map[int64]*pacer, id, rate int64) *pacer {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := m[id]
	if p == nil {
		p = &pacer{}
		m[id] = p
	}
	p.setRate(rate)
	return p
}

// SetUserRate changes the rate limit of a user, his running transfers included.
func (e *Engine) SetUserRate(userID, rate int64) {
	e.setRate(e.pacers, userID, rate)
}

// SetDestinationRate changes the rate limit of a destination, its running
// transfers included.
func (e *Engine) SetDestinationRate(destID, rate int64) {
	e.setRate(e.dpacers, destID, rate)
}

func (e *Engine) setRate(m map[int64]*pacer, id, rate int64) {
	e.mu.Lock()
	p := m[id]
	e.mu.Unlock()
	if p != nil {
		p.setRate(rate)
	}
}

// run is one job being processed.
type run struct {
	job    *store.Job
	cancel context.CancelCauseFunc
	done   chan struct{} // closed when the run has ended
	pacer  *pacer        // rate limit of the user (nil: none)
	dpacer *pacer        // rate limit of the destination (nil: none)
	got    atomic.Int64  // received in this attempt, for the quotas

	mu      sync.Mutex
	state   string
	size    int64
	account int64        // account in use, 0 while not known
	slot    bool         // the run holds a download slot of the account
	sending time.Time    // start of the transfer
	bytes   atomic.Int64 // received from the server (live display only)
	samples []sample     // recent progress, for the speed
}

type sample struct {
	t time.Time
	b int64
}

// avgSpeed is the rate of the transfer of this attempt, bytes per second.
func (r *run) avgSpeed() int64 {
	r.mu.Lock()
	start := r.sending
	r.mu.Unlock()
	d := time.Since(start)
	if start.IsZero() || d < 50*time.Millisecond {
		return 0
	}
	return int64(float64(r.got.Load()) / d.Seconds())
}

// slotOf is the account whose download slot the run holds (0: none).
func (r *run) slotOf() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.slot {
		return 0
	}
	return r.account
}

func (r *run) holdsSlot() bool { return r.slotOf() != 0 }

func (r *run) setAccount(id int64) {
	r.mu.Lock()
	r.account = id
	r.mu.Unlock()
}

func (r *run) setState(s string) {
	r.mu.Lock()
	r.state = s
	r.mu.Unlock()
}

// progress records a sample of the received bytes for the speed.
func (r *run) progress(b int64) {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := len(r.samples); n > 0 && now.Sub(r.samples[n-1].t) < time.Second {
		return
	}
	r.samples = append(r.samples, sample{now, b})
	if len(r.samples) > 6 {
		r.samples = r.samples[len(r.samples)-6:]
	}
}

func (r *run) live() Live {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := Live{UserID: r.job.UserID, State: r.state, BytesDone: r.bytes.Load(), Size: r.size}
	if n := len(r.samples); n >= 2 {
		a, b := r.samples[0], r.samples[n-1]
		if dt := b.t.Sub(a.t).Seconds(); dt > 0 {
			l.Speed = float64(b.b-a.b) / dt
		}
		// nothing received for a while: no speed
		if time.Since(b.t) > 5*time.Second {
			l.Speed = 0
		}
	}
	return l
}

// jobError is an error with its kind and whether a retry may help.
type jobError struct {
	kind  string
	msg   string
	retry bool
	wait  bool      // the job could not start: retry later without counting it
	until time.Time // with wait: when to retry (zero: OfflineRetry)
}

func (e *jobError) Error() string { return e.kind + ": " + e.msg }

func retryable(kind, format string, a ...any) *jobError {
	return &jobError{kind: kind, msg: fmt.Sprintf(format, a...), retry: true}
}

func fatal(kind, format string, a ...any) *jobError {
	return &jobError{kind: kind, msg: fmt.Sprintf(format, a...)}
}

// backoff is the wait before attempt n+1.
func backoff(attempts int) time.Duration {
	steps := []time.Duration{30 * time.Second, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour}
	if attempts-1 < len(steps) && attempts >= 1 {
		return steps[attempts-1]
	}
	return 2 * time.Hour
}

func (e *Engine) process(ctx context.Context, r *run) {
	j := r.job
	written, path, err := e.attempt(ctx, r)
	if errors.Is(err, errSplit) {
		return
	}
	// a fresh context: the job context may be canceled already
	bg, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := e.db.AddUsage(bg, j.UserID, r.got.Load(), time.Now()); err != nil {
		log.Printf("job %d: usage not recorded: %v", j.ID, err)
	}

	if err == nil {
		if err := e.db.Done(bg, j.ID, written, path, r.avgSpeed()); err != nil {
			log.Printf("job %d: done but not recorded: %v", j.ID, err)
		}
		log.Printf("job %d: done, %d bytes -> %s", j.ID, written, path)
		if e.OnWritten != nil {
			e.OnWritten(j, path)
		}
		e.releaseTorrent(j)
		e.markCleanup(j.AccountID)
		if e.OnDone != nil {
			e.OnDone(j.UserID)
		}
		return
	}
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, errCanceled):
		log.Printf("job %d: canceled", j.ID)
		return
	case errors.Is(cause, errPaused):
		if err := e.db.Pause(bg, j.ID, written); err != nil && !errors.Is(err, store.ErrFinal) {
			log.Printf("job %d: pause: %v", j.ID, err)
		}
		log.Printf("job %d: paused at %d bytes", j.ID, written)
		return
	case ctx.Err() != nil:
		// daemon stopping: keep the state, resumed at next start
		e.db.SetProgress(bg, j.ID, written)
		log.Printf("job %d: interrupted at %d bytes", j.ID, written)
		return
	}

	var je *jobError
	if !errors.As(err, &je) {
		je = retryable("temporary", "%v", err)
	}
	if je.wait {
		at := je.until
		if at.IsZero() {
			at = time.Now().Add(e.OfflineRetry)
		}
		// once per cause: a job waits again and again for the same one
		if j.ErrorKind != je.kind {
			log.Printf("job %d: waiting (%v), next try at %s", j.ID, je, at.Format("15:04:05"))
		}
		if err := e.db.Postpone(bg, j.ID, je.kind, je.msg, at); err != nil && !errors.Is(err, store.ErrFinal) {
			log.Printf("job %d: postpone: %v", j.ID, err)
		}
		e.wakeAt(at)
		return
	}
	if je.retry && j.Attempts < e.MaxAttempts {
		at := time.Now().Add(backoff(j.Attempts))
		log.Printf("job %d: attempt %d failed (%v), retry at %s", j.ID, j.Attempts, je, at.Format("15:04:05"))
		if err := e.db.Requeue(bg, j.ID, written, je.kind, je.msg, at); err != nil && !errors.Is(err, store.ErrFinal) {
			log.Printf("job %d: requeue: %v", j.ID, err)
		}
		e.wakeAt(at)
		return
	}
	log.Printf("job %d: failed (%v)", j.ID, je)
	e.forgetTorrent(j.ID)
	if err := e.db.Fail(bg, j.ID, written, je.kind, je.msg); err != nil && !errors.Is(err, store.ErrFinal) {
		log.Printf("job %d: fail: %v", j.ID, err)
	}
}

// logAnswers tells what the debrid accounts answered for a link: each one
// that refused it and why, those at their limit, the one that gave it.
// A job already waiting for an account at its limit asks again every 30 s:
// only the account that finally gives the link is told.
func logAnswers(j *store.Job, acct *store.Account, link *plugin.Link, perrs []*plugin.Error, busy []*store.Account) {
	if link == nil && j.ErrorKind == errBusy {
		return
	}
	for _, pe := range perrs {
		log.Printf("job %d: %s refused: %s: %s", j.ID, pe.Plugin, pe.Kind, pe.Msg)
	}
	for _, a := range busy {
		log.Printf("job %d: %s busy, at its limit of downloads", j.ID, acctName(a))
	}
	if acct != nil && link != nil {
		log.Printf("job %d: %s accepted: %s (%d bytes)", j.ID, acctName(acct), link.Name, link.Size)
	}
}

// acctName is the plugin of an account, with its label when it has one (two
// accounts of the same service).
func acctName(a *store.Account) string {
	if a.Label != "" {
		return a.Plugin + " (" + a.Label + ")"
	}
	return a.Plugin
}

// attempt runs one try: unrestrict, open the destination, transfer. It returns
// the bytes written and the final path.
func (e *Engine) attempt(ctx context.Context, r *run) (int64, string, error) {
	j := r.job

	u, err := e.db.User(ctx, j.UserID)
	if err != nil {
		return j.BytesDone, "", retryable("internal", "user: %v", err)
	}
	if !u.Enabled {
		return j.BytesDone, "", &jobError{kind: "user_disabled", msg: u.Name, wait: true}
	}
	if je := e.checkQuota(ctx, u, 0); je != nil {
		return j.BytesDone, "", je
	}
	r.pacer = e.pacerFor(u.ID, u.RateLimit)

	// destination first: no debrid call for a job that cannot be written
	var d *store.Destination
	if j.DestinationID != 0 {
		d, err = e.db.Destination(ctx, j.DestinationID)
	} else {
		d, err = e.db.DestinationFor(ctx, j.UserID)
	}
	if errors.Is(err, store.ErrNotFound) {
		return j.BytesDone, "", fatal("destination", "no destination configured")
	}
	if err != nil {
		return j.BytesDone, "", retryable("internal", "destination: %v", err)
	}
	dst, err := e.NewDestination(d)
	if err != nil {
		return j.BytesDone, "", fatal("destination", "%v", err)
	}
	r.dpacer = e.destPacerFor(d.ID, d.RateLimit)
	// a web link to a .torrent file is a torrent too
	if !j.Pinned && e.Debrid != nil && torrentFileLink(j.URL) {
		if err := e.torrentFromLink(ctx, j); err != nil {
			return j.BytesDone, "", err
		}
	}
	// a torrent is downloaded by the debrid service first, the destination
	// may be offline meanwhile
	if torrent.IsMagnet(j.URL) {
		if e.Debrid == nil {
			return j.BytesDone, "", fatal("unsupported", "torrents are not supported")
		}
		return j.BytesDone, "", e.torrentStep(ctx, r)
	}
	// a direct download goes to a page of the user: none open, the job waits
	// (the opening of a page wakes it), the link is not unrestricted for
	// nothing
	if d.Kind == dest.KindDirect && e.BrowserOnline != nil && !e.BrowserOnline(j.UserID) {
		return j.BytesDone, "", &jobError{kind: "browser", msg: "waiting for a page of the user", wait: true, until: time.Now().Add(e.OfflineRetry)}
	}
	if c, ok := dst.(dest.Checker); ok {
		if err := c.Ready(); err != nil {
			return j.BytesDone, "", &jobError{kind: "offline", msg: d.Name, retry: true, wait: true}
		}
	}

	var acct *store.Account
	var link *plugin.Link
	var perrs []*plugin.Error
	// an account at its limit is skipped; if no other one gives the link,
	// the job waits for those accounts and asks only them meanwhile
	var busy []*store.Account
	take := func(a *store.Account) bool {
		ok := e.take(r, a)
		if !ok {
			busy = append(busy, a)
		}
		return ok
	}
	if j.Pinned {
		r.setAccount(j.AccountID)
		acct, link, perrs, err = e.pinnedUnrestrict(ctx, j, take)
		logAnswers(j, acct, link, perrs, busy)
	} else {
		acct, link, perrs, err = e.unrestrict(ctx, j.UserID, j.URL, j.OnlyAccounts, take)
		logAnswers(j, acct, link, perrs, busy)
		// the accounts waited for answered without a link, or are gone:
		// all of them again
		if err == nil && link == nil && len(busy) == 0 && len(j.OnlyAccounts) > 0 {
			acct, link, perrs, err = e.unrestrict(ctx, j.UserID, j.URL, nil, take)
			logAnswers(j, acct, link, perrs, busy)
		}
	}
	if je, ok := err.(*jobError); ok {
		return j.BytesDone, "", je
	}
	if err != nil {
		return j.BytesDone, "", retryable("internal", "unrestrict: %v", err)
	}
	if link == nil && len(busy) > 0 {
		if je := unrestrictError(perrs); je.kind != string(plugin.ErrNotFound) {
			ids, names := make([]int64, len(busy)), make([]string, len(busy))
			for i, a := range busy {
				ids[i], names[i] = a.ID, a.Plugin
			}
			if !j.Pinned {
				if err := e.db.SetOnlyAccounts(ctx, j.ID, ids); err != nil {
					return j.BytesDone, "", retryable("internal", "%v", err)
				}
			}
			// woken when a download ends; the wait covers a slot freed
			// before the job is put back in the queue
			return j.BytesDone, "", &jobError{kind: errBusy, msg: strings.Join(names, ", "), wait: true, until: time.Now().Add(busyRetry)}
		}
	}
	if len(j.OnlyAccounts) > 0 {
		j.OnlyAccounts = nil
		e.db.SetOnlyAccounts(ctx, j.ID, nil)
	}
	if link == nil {
		return j.BytesDone, "", unrestrictError(perrs)
	}
	r.setAccount(acct.ID)
	if link.Size > j.BytesDone {
		if je := e.checkQuota(ctx, u, link.Size-j.BytesDone); je != nil {
			return j.BytesDone, "", je
		}
	}

	j.Plugin, j.AccountID, j.DestinationID = acct.Plugin, acct.ID, d.ID
	ln := link.Name
	if j.Pinned {
		// a file of a torrent: its name and size come from the torrent
		if ln == "" {
			ln = j.Name
		}
		if link.Size <= 0 {
			link.Size = j.Size
		}
	}
	name := SafeName(ln, j.URL)
	if e.Rename != nil {
		if j.BytesDone > 0 && j.Name != "" {
			// a resumed transfer keeps the name given at its start
			name = j.Name
		} else if n, _ := cleanName(e.Rename(ctx, j.ID, originalName(link.Name, name))); n != "" {
			name = n
		}
	}
	j.Name = name
	j.Size, j.DirectURL, j.DestPath = link.Size, link.URL, j.Name
	// a file already at the destination: by the user's choice, the job fails,
	// the file is replaced, or the new one takes a free name. In the first
	// case, the same name with another size is another file, kept apart.
	if st, ok := dst.(dest.Stater); ok && u.OnExists == store.OnExistsRefuse {
		fi, err := st.Stat(ctx, j.Name)
		switch {
		case err == nil && !fi.Dir && (link.Size <= 0 || fi.Size == link.Size):
			return j.BytesDone, "", fatal("exists", "%s", j.Name)
		case err != nil && !errors.Is(err, os.ErrNotExist):
			return j.BytesDone, "", retryable("destination", "%v", err)
		}
	}
	// the same file already on its way to this destination (another job,
	// running or paused): this one is refused, whatever the user's choice
	e.nameMu.Lock()
	inProgress, err := e.db.NameInProgress(ctx, d.ID, j.Name, j.ID)
	if err == nil && !inProgress {
		err = e.db.SetTransferring(ctx, j)
	}
	e.nameMu.Unlock()
	if inProgress {
		return j.BytesDone, "", fatal("in_progress", "%s", j.Name)
	}
	if err != nil {
		if errors.Is(err, store.ErrFinal) {
			return j.BytesDone, "", fatal("canceled", "job finished meanwhile")
		}
		return j.BytesDone, "", retryable("internal", "%v", err)
	}
	log.Printf("job %d: transfer of %s (%d bytes) from %s to %q", j.ID, j.Name, link.Size, j.Plugin, d.Name)
	r.mu.Lock()
	r.state, r.size, r.sending = store.StateTransferring, link.Size, time.Now()
	r.mu.Unlock()
	e.changed(j.ID)

	return e.transfer(ctx, r, link, dst, u.OnExists == store.OnExistsOverwrite)
}

// checkQuota tells whether a user may download need more bytes (0: unknown
// size). A quota reached makes the job wait for the next day or month.
func (e *Engine) checkQuota(ctx context.Context, u *store.User, need int64) *jobError {
	if u.QuotaDay <= 0 && u.QuotaMonth <= 0 {
		return nil
	}
	now := time.Now()
	day, month, err := e.db.Usage(ctx, u.ID, now)
	if err != nil {
		return retryable("internal", "usage: %v", err)
	}
	y, m, d := now.Date()
	for _, q := range []struct {
		name        string
		quota, used int64
		reset       time.Time
	}{
		{"daily", u.QuotaDay, day, time.Date(y, m, d+1, 0, 0, 0, 0, now.Location())},
		{"monthly", u.QuotaMonth, month, time.Date(y, m+1, 1, 0, 0, 0, 0, now.Location())},
	} {
		if q.quota <= 0 {
			continue
		}
		if need > q.quota {
			return fatal("user_quota", "file larger than the %s quota", q.name)
		}
		if q.used >= q.quota || q.used+need > q.quota {
			return &jobError{kind: "user_quota", msg: q.name + " quota reached", wait: true, until: q.reset}
		}
	}
	return nil
}

// unrestrictError turns the errors of all accounts into one job error.
// Retry only when one of them may succeed later.
func unrestrictError(perrs []*plugin.Error) *jobError {
	if len(perrs) == 0 {
		return fatal("no_account", "no enabled debrid account")
	}
	msgs := make([]string, 0, len(perrs))
	var gone, refused, quota bool
	var other *plugin.Error
	for _, pe := range perrs {
		msgs = append(msgs, pe.Plugin+": "+pe.Msg)
		switch pe.Kind {
		case plugin.ErrNotFound:
			gone = true
		case plugin.ErrUnsupported, plugin.ErrHostDown:
			refused = true
		case plugin.ErrQuota:
			quota = true
		default:
			if other == nil {
				other = pe
			}
		}
	}
	msg := strings.Join(msgs, "; ")
	switch {
	// the file is gone: no account will get it
	case gone:
		return fatal(string(plugin.ErrNotFound), "%s", msg)
	// an account at its limit will not take it soon: the user starts it
	// again when he wants
	case quota:
		return fatal(string(plugin.ErrQuota), "%s", msg)
	// an error of the service may pass
	case other != nil && other.Kind != plugin.ErrAuth:
		return &jobError{kind: string(other.Kind), msg: msg, retry: true}
	// no service takes the link: trying again changes nothing
	case refused:
		return fatal(string(plugin.ErrUnsupported), "%s", msg)
	}
	return fatal(string(other.Kind), "%s", msg)
}
