package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/plugin"
	"github.com/himred/wdd/internal/store"
)

// -- in-memory destination, same rules as the SFTP one ----------------------

type memDest struct {
	mu    sync.Mutex
	files map[string][]byte
	// writeDelay slows down each write (a slow destination)
	writeDelay atomic.Int64
}

func (m *memDest) get(name string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.files[name]
	return b, ok
}

func (m *memDest) Stat(ctx context.Context, name string) (dest.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.files[name]
	if !ok {
		return dest.Entry{}, fs.ErrNotExist
	}
	return dest.Entry{Name: name, Size: int64(len(b))}, nil
}

func (m *memDest) Begin(ctx context.Context, name, tmp string) (dest.Upload, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	part := tmp
	b := m.files[part]
	off := int64(0)
	if int64(len(b)) > dest.BlockSize {
		off = int64(len(b)) - dest.BlockSize
	}
	m.files[part] = b[:off]
	return &memUpload{m: m, name: name, part: part, off: off}, nil
}

type memUpload struct {
	m          *memDest
	name, part string
	off        int64
}

func (u *memUpload) Offset() int64 { return u.off }

func (u *memUpload) WriteAt(p []byte, off int64) (int, error) {
	time.Sleep(time.Duration(u.m.writeDelay.Load()))
	u.m.mu.Lock()
	defer u.m.mu.Unlock()
	b := u.m.files[u.part]
	if end := off + int64(len(p)); end > int64(len(b)) {
		b = append(b, make([]byte, end-int64(len(b)))...)
	}
	copy(b[off:], p)
	u.m.files[u.part] = b
	return len(p), nil
}

func (u *memUpload) Truncate(n int64) error {
	u.m.mu.Lock()
	defer u.m.mu.Unlock()
	u.m.files[u.part] = u.m.files[u.part][:n]
	return nil
}

func (u *memUpload) Finish(ctx context.Context, overwrite bool) (string, error) {
	u.m.mu.Lock()
	defer u.m.mu.Unlock()
	if overwrite {
		u.m.files[u.name] = u.m.files[u.part]
		delete(u.m.files, u.part)
		return "/d/" + u.name, nil
	}
	names := []string{u.name}
	for i := 1; i < 10; i++ {
		names = append(names, strings.Replace(u.name, ".", fmt.Sprintf("_%d.", i), 1))
	}
	for _, n := range names {
		if _, ok := u.m.files[n]; !ok {
			u.m.files[n] = u.m.files[u.part]
			delete(u.m.files, u.part)
			return "/d/" + n, nil
		}
	}
	return "", errors.New("no free name")
}

func (u *memUpload) Abort() error { return nil }

func (u *memUpload) Remove() error {
	u.m.mu.Lock()
	defer u.m.mu.Unlock()
	delete(u.m.files, u.part)
	return nil
}

// -- file server -----------------------------------------------------------

type fileServer struct {
	data       []byte
	noRange    bool
	stallAfter int           // send that many bytes then hang
	slow       time.Duration // pause between 64 KiB chunks
	mu         sync.Mutex
	ranges     []string
	agents     []string // User-Agent of each request
}

func (f *fileServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.ranges = append(f.ranges, r.Header.Get("Range"))
	f.agents = append(f.agents, r.Header.Get("User-Agent"))
	f.mu.Unlock()
	if f.noRange {
		r.Header.Del("Range")
	}
	if f.stallAfter > 0 || f.slow > 0 {
		w.Header().Set("Content-Length", fmt.Sprint(len(f.data)))
		w.WriteHeader(200)
		for i := 0; i < len(f.data); i += 64 << 10 {
			if f.stallAfter > 0 && i >= f.stallAfter {
				select {
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
				}
				return
			}
			w.Write(f.data[i:min(i+64<<10, len(f.data))])
			w.(http.Flusher).Flush()
			if f.slow > 0 {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(f.slow):
				}
			}
		}
		return
	}
	http.ServeContent(w, r, "f.bin", time.Time{}, bytes.NewReader(f.data))
}

// -- harness ---------------------------------------------------------------

type harness struct {
	t       *testing.T
	db      *store.Store
	user    *store.User
	md      *memDest
	eng     *Engine
	srv     *httptest.Server
	fs      *fileServer
	perr    *plugin.Error     // returned by the fake unrestrict when set
	headers map[string]string // given with the link by the fake unrestrict
	unique  bool              // each link gets its own file name
	links   atomic.Int32
	plugins *plugin.Manager // torrentHarness
}

func newHarness(t *testing.T, size int) *harness {
	t.Helper()
	key := make([]byte, 32)
	rand.Read(key)
	sl, _ := store.NewSealer(key)
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"), sl)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	u, _ := db.EnsureAdmin(ctx, "admin")
	db.AddAccount(ctx, &store.Account{UserID: u.ID, Plugin: "fake", Enabled: true, Credentials: map[string]string{}})
	d := &store.Destination{UserID: u.ID, Name: "mem", Kind: "mem", Config: []byte("{}")}
	db.AddDestination(ctx, d)
	// the engine does not care who downloads: the harness user is the admin
	u.DestinationID = d.ID
	db.UpdateUser(ctx, u, "")

	data := make([]byte, size)
	rand.Read(data)
	h := &harness{t: t, db: db, user: u, md: &memDest{files: map[string][]byte{}}, fs: &fileServer{data: data}}
	h.srv = httptest.NewServer(h.fs)
	t.Cleanup(h.srv.Close)

	h.eng = New(db, func(ctx context.Context, userID int64, url string, only []int64, take func(*store.Account) bool) (*store.Account, *plugin.Link, []*plugin.Error, error) {
		if h.perr != nil {
			return nil, nil, []*plugin.Error{h.perr}, nil
		}
		accts, _ := db.UsableAccounts(ctx, userID)
		if !take(accts[0]) {
			return nil, nil, nil, nil
		}
		name := "f.bin"
		if n := h.links.Add(1); h.unique {
			name = fmt.Sprintf("f%d.bin", n)
		}
		return accts[0], &plugin.Link{URL: h.srv.URL + "/f", Name: name, Size: int64(size), Headers: h.headers}, nil, nil
	}, 0)
	h.eng.NewDestination = func(*store.Destination) (dest.Destination, error) { return h.md, nil }
	return h
}

func (h *harness) run() context.CancelFunc {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.eng.Run(ctx); close(done) }()
	return func() { cancel(); <-done }
}

// wait polls the job until cond is true.
func (h *harness) wait(id int64, cond func(*store.Job) bool) *store.Job {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		j, err := h.db.Job(context.Background(), id)
		if err != nil {
			h.t.Fatal(err)
		}
		if cond(j) {
			return j
		}
		time.Sleep(20 * time.Millisecond)
	}
	j, _ := h.db.Job(context.Background(), id)
	h.t.Fatalf("timeout, job %+v", j)
	return nil
}

func final(j *store.Job) bool {
	return j.State == store.StateDone || j.State == store.StateFailed || j.State == store.StateCanceled
}

func (h *harness) setMaxJobs(n int) {
	h.t.Helper()
	u, err := h.db.User(context.Background(), h.user.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	u.MaxJobs = n
	if err := h.db.UpdateUser(context.Background(), u, ""); err != nil {
		h.t.Fatal(err)
	}
	h.user = u
}

func (h *harness) add() *store.Job {
	j, err := h.db.CreateJob(context.Background(), h.user.ID, "https://host/file", 0)
	if err != nil {
		h.t.Fatal(err)
	}
	h.eng.Wake()
	return j
}

// -- tests -----------------------------------------------------------------

func TestTransfer(t *testing.T) {
	h := newHarness(t, 10<<20+12345)
	stop := h.run()
	defer stop()
	j := h.wait(h.add().ID, final)
	if j.State != store.StateDone || j.BytesDone != int64(len(h.fs.data)) || j.DestPath != "/d/f.bin" || j.Plugin != "fake" {
		t.Fatalf("job %+v", j)
	}
	got, _ := h.md.get("f.bin")
	if !bytes.Equal(got, h.fs.data) {
		t.Fatal("content differs")
	}
	if _, ok := h.md.get(TempName(j)); ok {
		t.Fatal("temporary file left")
	}
	// the same file again: already there, refused
	j2 := h.wait(h.add().ID, final)
	if j2.State != store.StateFailed || j2.ErrorKind != "exists" || len(h.md.files) != 1 {
		t.Fatalf("second job %+v", j2)
	}
}

// A user runs up to his max_jobs jobs at once; the others wait their turn,
// whatever the jobs of the other users.
func TestMaxJobsPerUser(t *testing.T) {
	h := newHarness(t, 4<<20)
	h.fs.slow = 5 * time.Millisecond
	h.unique = true
	admin := h.user
	ids := []int64{h.add().ID, h.add().ID}
	h.addUser(&store.User{Name: "bob", MaxJobs: 2})
	ids = append(ids, h.add().ID, h.add().ID)

	peak := map[int64]int{}
	stop := h.run()
	defer stop()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		n := map[int64]int{}
		for _, l := range h.eng.Live() {
			n[l.UserID]++
		}
		for u, c := range n {
			peak[u] = max(peak[u], c)
		}
		doneAll := true
		for _, id := range ids {
			if j, _ := h.db.Job(context.Background(), id); !final(j) {
				doneAll = false
			}
		}
		if doneAll {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, id := range ids {
		if j, _ := h.db.Job(context.Background(), id); j.State != store.StateDone {
			t.Fatalf("job %+v", j)
		}
	}
	if peak[admin.ID] != 1 || peak[h.user.ID] != 2 {
		t.Fatalf("peaks: admin %d, bob %d", peak[admin.ID], peak[h.user.ID])
	}
}

// A debrid account limited to 2 downloads at once: the other jobs wait for
// a free slot, then all arrive.
func TestAccountMaxJobs(t *testing.T) {
	h := newHarness(t, 2<<20)
	h.fs.slow = 5 * time.Millisecond
	h.unique = true
	h.setMaxJobs(4)
	ctx := context.Background()
	accts, _ := h.db.Accounts(ctx, h.user.ID, false)
	acct := accts[0]
	acct.MaxJobs = 2
	if err := h.db.UpdateAccount(ctx, acct); err != nil {
		t.Fatal(err)
	}
	ids := []int64{h.add().ID, h.add().ID, h.add().ID, h.add().ID}
	peak, waited := 0, false
	stop := h.run()
	defer stop()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		peak = max(peak, h.eng.AccountsBusy()[acct.ID])
		doneAll := true
		for _, id := range ids {
			j, _ := h.db.Job(ctx, id)
			waited = waited || j.ErrorKind == errBusy
			doneAll = doneAll && final(j)
		}
		if doneAll {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, id := range ids {
		if j, _ := h.db.Job(ctx, id); j.State != store.StateDone {
			t.Fatalf("job %+v", j)
		}
	}
	if peak != 2 || !waited {
		t.Fatalf("peak %d, waited %v", peak, waited)
	}
}

// A cannot unrestrict the link, B can but runs its maximum, C cannot: the job
// waits for B and asks neither A nor C again meanwhile, then B gets it.
func TestWaitForBusyAccountOnly(t *testing.T) {
	h := newHarness(t, 2<<20)
	h.fs.slow = 5 * time.Millisecond
	h.unique = true
	h.setMaxJobs(2)
	ctx := context.Background()
	accts, _ := h.db.Accounts(ctx, h.user.ID, false)
	b := accts[0]
	b.MaxJobs = 1
	h.db.UpdateAccount(ctx, b)
	pa := &store.Account{UserID: h.user.ID, Plugin: "a", Enabled: true, Priority: -1, Credentials: map[string]string{}}
	pc := &store.Account{UserID: h.user.ID, Plugin: "c", Enabled: true, Priority: 5, Credentials: map[string]string{}}
	h.db.AddAccount(ctx, pa)
	h.db.AddAccount(ctx, pc)

	var mu sync.Mutex
	calls := map[string]int{}
	n := 0
	h.eng.unrestrict = func(ctx context.Context, userID int64, url string, only []int64, take func(*store.Account) bool) (*store.Account, *plugin.Link, []*plugin.Error, error) {
		all, _ := h.db.UsableAccounts(ctx, userID)
		var errs []*plugin.Error
		for _, a := range all {
			if only != nil && !slices.Contains(only, a.ID) {
				continue
			}
			mu.Lock()
			calls[a.Plugin]++
			mu.Unlock()
			if a.Plugin != "fake" {
				errs = append(errs, &plugin.Error{Plugin: a.Plugin, Kind: plugin.ErrUnsupported, Msg: "no"})
				continue
			}
			if !take(a) {
				continue
			}
			mu.Lock()
			n++
			name := fmt.Sprintf("f%d.bin", n)
			mu.Unlock()
			return a, &plugin.Link{URL: h.srv.URL + "/f", Name: name, Size: 2 << 20}, errs, nil
		}
		return nil, nil, errs, nil
	}
	stop := h.run()
	defer stop()
	j1 := h.add()
	h.wait(j1.ID, func(j *store.Job) bool { return j.State == store.StateTransferring })
	j2 := h.add()
	w := h.wait(j2.ID, func(j *store.Job) bool { return j.ErrorKind == errBusy })
	if len(w.OnlyAccounts) != 1 || w.OnlyAccounts[0] != b.ID || w.ErrorMsg != "fake" {
		t.Fatalf("waiting job %+v", w)
	}
	for _, id := range []int64{j1.ID, j2.ID} {
		if j := h.wait(id, final); j.State != store.StateDone || len(j.OnlyAccounts) != 0 {
			t.Fatalf("job %+v", j)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	// A: once for j1 (B answers before C), once for j2 before it waited;
	// C once, for j2 before it waited
	if calls["a"] != 2 || calls["c"] != 1 {
		t.Fatalf("calls %v", calls)
	}
}

// The same link twice at the same time: each job has its own temporary file,
// but only one of them goes to the destination, the other is refused.
func TestSameNameAtOnce(t *testing.T) {
	h := newHarness(t, 9<<20)
	h.fs.slow = 5 * time.Millisecond
	h.setMaxJobs(2)
	j1, j2 := h.add(), h.add()
	if TempName(j1) == TempName(j2) {
		t.Fatal("same temporary file for two jobs")
	}
	stop := h.run()
	defer stop()
	a, b := h.wait(j1.ID, final), h.wait(j2.ID, final)
	if a.State == b.State || (a.State != store.StateDone && b.State != store.StateDone) {
		t.Fatalf("jobs %+v / %+v", a, b)
	}
	if refused := map[bool]*store.Job{true: b, false: a}[a.State == store.StateDone]; refused.ErrorKind != "in_progress" {
		t.Fatalf("refused job %+v", refused)
	}
	if got, _ := h.md.get("f.bin"); !bytes.Equal(got, h.fs.data) {
		t.Fatal("f.bin differs")
	}
	h.md.mu.Lock()
	n := len(h.md.files)
	h.md.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d files", n)
	}
}

// A done job retried is refused while its file is still at the
// destination, and downloaded again once the file is gone.
func TestRedownloadDone(t *testing.T) {
	h := newHarness(t, 5<<20)
	stop := h.run()
	defer stop()
	j := h.wait(h.add().ID, final)
	if j.State != store.StateDone {
		t.Fatalf("job %+v", j)
	}
	first := *j
	// each download again is a new job, the first one stays as it is
	retry := func() *store.Job {
		t.Helper()
		n, err := h.db.Redownload(context.Background(), first.ID)
		if err != nil {
			t.Fatal(err)
		}
		if n.ID == first.ID || n.State != store.StateQueued || n.URL != first.URL || n.Name != first.Name {
			t.Fatalf("new job %+v", n)
		}
		h.eng.Wake()
		return h.wait(n.ID, final)
	}
	if j = retry(); j.State != store.StateFailed || j.ErrorKind != "exists" {
		t.Fatalf("file already there: %+v", j)
	}
	if len(h.md.files) != 1 {
		t.Fatalf("files: %d", len(h.md.files))
	}
	h.md.mu.Lock()
	delete(h.md.files, "f.bin")
	h.md.mu.Unlock()
	if j = retry(); j.State != store.StateDone || j.DestPath != "/d/f.bin" || j.BytesDone != int64(len(h.fs.data)) {
		t.Fatalf("again %+v", j)
	}
	if got, _ := h.db.Job(context.Background(), first.ID); got.State != store.StateDone || got.BytesDone != first.BytesDone ||
		got.DestPath != first.DestPath || !got.FinishedAt.Equal(*first.FinishedAt) {
		t.Fatalf("first job changed: %+v", got)
	}
	if _, err := h.db.Redownload(context.Background(), j.ID+1000); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing job: %v", err)
	}
	if got, _ := h.md.get("f.bin"); !bytes.Equal(got, h.fs.data) {
		t.Fatal("f.bin differs")
	}
	if h.fs.ranges[len(h.fs.ranges)-1] != "" {
		t.Fatalf("second download resumed: %q", h.fs.ranges)
	}
}

// A file of the same name but another size is another file: the download
// goes on under a free name.
func TestSameNameOtherSize(t *testing.T) {
	h := newHarness(t, 1<<20)
	h.md.files["f.bin"] = []byte("other")
	stop := h.run()
	defer stop()
	j := h.wait(h.add().ID, final)
	if j.State != store.StateDone || j.DestPath != "/d/f_1.bin" {
		t.Fatalf("job %+v", j)
	}
	if got, _ := h.md.get("f.bin"); string(got) != "other" {
		t.Fatal("existing file touched")
	}
}

func TestResume(t *testing.T) {
	h := newHarness(t, 10<<20)
	// partial file of 7 MiB whose last block has a hole (zeros)
	part := append([]byte{}, h.fs.data[:7<<20]...)
	for i := 6 << 20; i < 6<<20+1000; i++ {
		part[i] = 0
	}
	j := h.add()
	h.md.files[TempName(j)] = part
	stop := h.run()
	defer stop()
	j = h.wait(j.ID, final)
	if j.State != store.StateDone {
		t.Fatalf("job %+v", j)
	}
	if want := fmt.Sprintf("bytes=%d-", 7<<20-dest.BlockSize); h.fs.ranges[0] != want {
		t.Fatalf("range %q, want %q", h.fs.ranges[0], want)
	}
	got, _ := h.md.get("f.bin")
	if !bytes.Equal(got, h.fs.data) {
		t.Fatal("content differs after resume")
	}
}

func TestResumeWithoutRangeSupport(t *testing.T) {
	h := newHarness(t, 9<<20)
	h.fs.noRange = true
	j := h.add()
	h.md.files[TempName(j)] = bytes.Repeat([]byte{1}, 8<<20)
	stop := h.run()
	defer stop()
	j = h.wait(j.ID, final)
	got, _ := h.md.get("f.bin")
	if j.State != store.StateDone || !bytes.Equal(got, h.fs.data) {
		t.Fatalf("job %+v, content equal %v", j, bytes.Equal(got, h.fs.data))
	}
}

func TestStallRequeues(t *testing.T) {
	h := newHarness(t, 6<<20)
	h.fs.stallAfter = 1 << 20
	h.eng.StallTimeout = 300 * time.Millisecond
	stop := h.run()
	defer stop()
	j := h.wait(h.add().ID, func(j *store.Job) bool { return j.State == store.StateQueued && j.Attempts == 1 })
	if j.ErrorKind != "stall" || j.RetryAt == nil || time.Until(*j.RetryAt) < 20*time.Second {
		t.Fatalf("job %+v", j)
	}
	if _, ok := h.md.get(TempName(j)); !ok {
		t.Fatal("temporary file removed after a stall")
	}
}

func TestCancelRemovesPart(t *testing.T) {
	h := newHarness(t, 8<<20)
	h.fs.slow = 20 * time.Millisecond
	stop := h.run()
	defer stop()
	j := h.add()
	h.wait(j.ID, func(j *store.Job) bool { return j.State == store.StateTransferring })
	time.Sleep(200 * time.Millisecond)
	if live := h.eng.Live()[j.ID]; live.BytesDone == 0 || live.Size != 8<<20 {
		t.Fatalf("live %+v", live)
	}
	if err := h.db.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	h.eng.Cancel(j.ID)
	deadline := time.Now().Add(5 * time.Second)
	for len(h.eng.Live()) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	got, _ := h.db.Job(context.Background(), j.ID)
	if got.State != store.StateCanceled {
		t.Fatalf("job %+v", got)
	}
	if _, ok := h.md.get(TempName(j)); ok {
		t.Fatal("temporary file kept after cancel")
	}
}

// A paused job stops, keeps its partial file and waits; resumed, it goes on
// from where it was.
func TestPauseResume(t *testing.T) {
	h := newHarness(t, 24<<20)
	h.fs.slow = 20 * time.Millisecond
	stop := h.run()
	defer stop()
	ctx := context.Background()
	j := h.add()
	h.wait(j.ID, func(j *store.Job) bool { return j.State == store.StateTransferring })
	// two blocks written first: the bytes kept are whole blocks
	// (dest.BlockSize), and a resume reads the last one again
	for deadline := time.Now().Add(10 * time.Second); h.eng.Live()[j.ID].BytesDone < 10<<20 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	if !h.eng.Pause(j.ID) {
		t.Fatal("running job not paused")
	}
	got := h.wait(j.ID, func(j *store.Job) bool { return j.State == store.StatePaused })
	if got.BytesDone == 0 || got.BytesDone >= 24<<20 {
		t.Fatalf("paused at %d bytes", got.BytesDone)
	}
	if _, ok := h.md.get(TempName(j)); !ok {
		t.Fatal("temporary file removed by the pause")
	}
	// it is not taken again while paused
	h.eng.Wake()
	time.Sleep(300 * time.Millisecond)
	if got, _ := h.db.Job(ctx, j.ID); got.State != store.StatePaused || len(h.eng.Live()) != 0 {
		t.Fatalf("job %+v, %d running", got, len(h.eng.Live()))
	}
	if h.eng.Pause(j.ID) {
		t.Fatal("pause of a job not running")
	}
	h.fs.slow = 0
	if err := h.db.Resume(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	h.eng.Wake()
	got = h.wait(j.ID, final)
	if got.State != store.StateDone {
		t.Fatalf("job %+v", got)
	}
	if len(h.fs.ranges) < 2 || h.fs.ranges[len(h.fs.ranges)-1] == "" {
		t.Fatalf("not resumed: ranges %q", h.fs.ranges)
	}
	if b, _ := h.md.get("f.bin"); !bytes.Equal(b, h.fs.data) {
		t.Fatal("content differs after pause and resume")
	}
}

// Two jobs of the same file to the same destination: the second is refused
// while the first is on its way, and may go once it is done.
func TestSameNameInProgress(t *testing.T) {
	h := newHarness(t, 12<<20)
	h.fs.slow = 20 * time.Millisecond
	h.setMaxJobs(3)
	stop := h.run()
	defer stop()
	first := h.add()
	h.wait(first.ID, func(j *store.Job) bool { return j.State == store.StateTransferring })
	second := h.add()
	got := h.wait(second.ID, final)
	if got.State != store.StateFailed || got.ErrorKind != "in_progress" {
		t.Fatalf("second job %+v", got)
	}
	// paused, the first still holds the name
	if !h.eng.Pause(first.ID) {
		t.Fatal("first job not running")
	}
	h.wait(first.ID, func(j *store.Job) bool { return j.State == store.StatePaused })
	third := h.add()
	if got := h.wait(third.ID, final); got.ErrorKind != "in_progress" {
		t.Fatalf("third job %+v", got)
	}
	h.fs.slow = 0
	h.db.Resume(context.Background(), first.ID)
	h.eng.Wake()
	if got := h.wait(first.ID, final); got.State != store.StateDone {
		t.Fatalf("first job %+v", got)
	}
}

// A cancel stops the writing too: the blocks already received are not
// written, and no file is made.
func TestCancelWhileWriting(t *testing.T) {
	h := newHarness(t, 12<<20)
	h.md.writeDelay.Store(int64(400 * time.Millisecond))
	stop := h.run()
	defer stop()
	j := h.add()
	h.wait(j.ID, func(j *store.Job) bool { return j.State == store.StateTransferring })
	time.Sleep(100 * time.Millisecond)
	if err := h.db.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	h.eng.Cancel(j.ID)
	for deadline := time.Now().Add(5 * time.Second); len(h.eng.Live()) > 0 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	if got, _ := h.db.Job(context.Background(), j.ID); got.State != store.StateCanceled {
		t.Fatalf("job %+v", got)
	}
	h.md.mu.Lock()
	n := len(h.md.files)
	h.md.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d files after cancel", n)
	}
}

// A job retried while its canceled run is still stopping (a write in
// progress) must not lose its file to the old run, nor disappear from the
// running jobs.
func TestRetryWhileStopping(t *testing.T) {
	h := newHarness(t, 12<<20)
	h.md.writeDelay.Store(int64(400 * time.Millisecond))
	stop := h.run()
	defer stop()
	j := h.add()
	h.wait(j.ID, func(j *store.Job) bool { return j.State == store.StateTransferring })
	time.Sleep(100 * time.Millisecond)
	ctx := context.Background()
	if err := h.db.Cancel(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	h.eng.Cancel(j.ID)
	if err := h.db.Retry(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	h.eng.Wake()
	h.wait(j.ID, func(j *store.Job) bool { return j.State == store.StateTransferring })
	time.Sleep(600 * time.Millisecond)
	if _, ok := h.eng.Live()[j.ID]; !ok {
		t.Fatal("retried job missing from the running jobs")
	}
	got := h.wait(j.ID, final)
	if got.State != store.StateDone {
		t.Fatalf("job %+v", got)
	}
	// let every run end (the canceled one too) before looking at the files
	for deadline := time.Now().Add(5 * time.Second); len(h.eng.Live()) > 0 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if b, _ := h.md.get("f.bin"); !bytes.Equal(b, h.fs.data) {
		t.Fatal("f.bin differs")
	}
	h.md.mu.Lock()
	n := len(h.md.files)
	h.md.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d files, want f.bin only", n)
	}
}

func TestUnrestrictErrors(t *testing.T) {
	h := newHarness(t, 1000)
	stop := h.run()
	defer stop()

	h.perr = &plugin.Error{Plugin: "fake", Kind: plugin.ErrNotFound, Msg: "gone"}
	j := h.wait(h.add().ID, final)
	if j.State != store.StateFailed || j.ErrorKind != "not_found" || j.Attempts != 1 {
		t.Fatalf("not_found: %+v", j)
	}

	h.perr = &plugin.Error{Plugin: "fake", Kind: plugin.ErrTemporary, Msg: "slow down"}
	j = h.wait(h.add().ID, func(j *store.Job) bool { return j.Attempts == 1 && j.State == store.StateQueued })
	if j.ErrorKind != "temporary" || j.RetryAt == nil {
		t.Fatalf("temporary: %+v", j)
	}

	h.perr = &plugin.Error{Plugin: "fake", Kind: plugin.ErrAuth, Msg: "bad token"}
	j = h.wait(h.add().ID, final)
	if j.State != store.StateFailed || j.ErrorKind != "auth" {
		t.Fatalf("auth: %+v", j)
	}
}

func TestSafeName(t *testing.T) {
	cases := map[[2]string]string{
		{"film.mkv", ""}:                            "film.mkv",
		{"../../etc/passwd", ""}:                    "passwd",
		{`a\b\c.txt`, ""}:                           "c.txt",
		{".hidden", ""}:                             "hidden",
		{"a\x00b\nc", ""}:                           "ab_c",
		{"", "https://h/dir/nom%20fichier.zip?x=1"}: "nom_fichier.zip",
		{"..", "https://h/x.bin"}:                   "x.bin",
		{"L'\u00e9t\u00e9 \u00e0 No\u00ebl (2024) [VF].mkv", ""}: "Lete_a_Noel_2024_VF.mkv",
		{"  Spaces   and\ttabs .zip ", ""}:                       "Spaces_and_tabs.zip",
		{"C\u0153ur & \u00c2me #1!.mp3", ""}:                     "Coeur_Ame_1.mp3",
		{"Stra\u00dfe.Gro\u00df.iso", ""}:                        "Strasse.Gross.iso",
		{"-_.file-.txt", ""}:                                     "file.txt",
		{"Serie.S01E02.1080p.WEB-DL.mkv", ""}:                    "Serie.S01E02.1080p.WEB-DL.mkv",
	}
	for in, want := range cases {
		if got := SafeName(in[0], in[1]); got != want {
			t.Errorf("SafeName(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
	if got := SafeName(strings.Repeat("\u00e9", 300)+".mkv", ""); len(got) != 200 || !strings.HasSuffix(got, ".mkv") {
		t.Errorf("long name: %d bytes %q", len(got), got)
	}
	// nothing usable: the link, then a dated name that keeps the extension
	if got := SafeName("\u65e5\u672c.mkv", "https://h/"); !strings.HasPrefix(got, "download-") || !strings.HasSuffix(got, ".mkv") {
		t.Errorf("fallback %q", got)
	}
	if got := SafeName("", "https://h/"); !strings.HasPrefix(got, "download-") {
		t.Errorf("fallback %q", got)
	}
}

func TestParseContentRange(t *testing.T) {
	if s, n, ok := parseContentRange("bytes 100-199/1000"); !ok || s != 100 || n != 1000 {
		t.Fatal(s, n, ok)
	}
	if s, n, ok := parseContentRange("bytes 5-9/*"); !ok || s != 5 || n != -1 {
		t.Fatal(s, n, ok)
	}
	for _, bad := range []string{"", "bytes */1000", "items 1-2/3", "bytes a-b/c"} {
		if _, _, ok := parseContentRange(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRateLimit(t *testing.T) {
	h := newHarness(t, 3<<20)
	h.eng.RateLimit = 6 << 20 // 3 MiB at 6 MiB/s: about 0.5 s
	stop := h.run()
	defer stop()
	t0 := time.Now()
	j := h.wait(h.add().ID, final)
	d := time.Since(t0)
	if j.State != store.StateDone || d < 400*time.Millisecond || d > 3*time.Second {
		t.Fatalf("job %s in %v", j.State, d)
	}
}

// offlineDest is a destination whose client is not connected.
type offlineDest struct{ *memDest }

func (offlineDest) Ready() error { return dest.ErrOffline }

func TestOfflineDestinationWaits(t *testing.T) {
	h := newHarness(t, 1<<20)
	unrestricted := 0
	inner := h.eng.unrestrict
	h.eng.unrestrict = func(ctx context.Context, userID int64, url string, only []int64, take func(*store.Account) bool) (*store.Account, *plugin.Link, []*plugin.Error, error) {
		unrestricted++
		return inner(ctx, userID, url, only, take)
	}
	h.eng.NewDestination = func(*store.Destination) (dest.Destination, error) { return offlineDest{h.md}, nil }
	stop := h.run()
	j := h.wait(h.add().ID, func(j *store.Job) bool { return j.State == store.StateQueued && j.ErrorKind == "offline" })
	if j.Attempts != 0 || j.RetryAt == nil || time.Until(*j.RetryAt) < time.Minute || unrestricted != 0 {
		t.Fatalf("job %+v, %d unrestrict", j, unrestricted)
	}
	stop()

	// the client connects: the job is woken and runs
	h.eng.NewDestination = func(*store.Destination) (dest.Destination, error) { return h.md, nil }
	ids, err := h.db.WakePostponed(context.Background(), "offline")
	if err != nil || len(ids) != 1 || ids[0] != j.ID {
		t.Fatalf("woken %v %v", ids, err)
	}
	stop = h.run()
	defer stop()
	h.eng.Wake()
	if j = h.wait(j.ID, final); j.State != store.StateDone || j.Attempts != 1 {
		t.Fatalf("job %+v", j)
	}
}

// addUser creates a user, lends him the account and points the harness jobs
// at him.
func (h *harness) addUser(u *store.User) {
	h.t.Helper()
	u.Enabled = true
	if u.Accounts == nil {
		accts, _ := h.db.Accounts(context.Background(), 1, false)
		u.Accounts = []int64{accts[0].ID}
	}
	if u.DestinationID == 0 {
		d, _ := h.db.DestinationFor(context.Background(), h.user.ID)
		u.DestinationID = d.ID
	}
	if err := h.db.AddUser(context.Background(), u, ""); err != nil {
		h.t.Fatal(err)
	}
	h.user = u
}

func TestUserQuota(t *testing.T) {
	h := newHarness(t, 1<<20)
	h.addUser(&store.User{Name: "bob", QuotaDay: 1<<20 + 1000})
	ctx := context.Background()
	stop := h.run()
	defer stop()

	// the first file fits and is counted
	if j := h.wait(h.add().ID, final); j.State != store.StateDone {
		t.Fatalf("first job %+v", j)
	}
	day, month, _ := h.db.Usage(ctx, h.user.ID, time.Now())
	if day != 1<<20 || month != 1<<20 {
		t.Fatalf("usage %d %d", day, month)
	}

	// the second does not fit: it waits for tomorrow, without an attempt
	j := h.wait(h.add().ID, func(j *store.Job) bool { return j.ErrorKind == "user_quota" })
	tomorrow := time.Now().AddDate(0, 0, 1)
	if j.State != store.StateQueued || j.Attempts != 0 || j.RetryAt == nil ||
		j.RetryAt.Day() != tomorrow.Day() || j.RetryAt.Hour() != 0 {
		t.Fatalf("job %+v", j)
	}

	// a file larger than the quota itself fails
	h.addUser(&store.User{Name: "alice", QuotaMonth: 1000})
	if j = h.wait(h.add().ID, final); j.State != store.StateFailed || j.ErrorKind != "user_quota" {
		t.Fatalf("job %+v", j)
	}
}

func TestUserDisabledAndAccounts(t *testing.T) {
	h := newHarness(t, 1<<20)
	var used []int64
	h.eng.unrestrict = func(ctx context.Context, userID int64, url string, only []int64, take func(*store.Account) bool) (*store.Account, *plugin.Link, []*plugin.Error, error) {
		accts, _ := h.db.UsableAccounts(ctx, userID)
		if len(accts) == 0 {
			return nil, nil, nil, nil
		}
		used = append(used, accts[0].ID)
		return accts[0], &plugin.Link{URL: h.srv.URL + "/f", Name: "f.bin", Size: 1 << 20}, nil, nil
	}
	h.addUser(&store.User{Name: "bob", Accounts: []int64{}})
	ctx := context.Background()
	h.user.Enabled = false
	h.db.UpdateUser(ctx, h.user, "")
	stop := h.run()
	defer stop()

	j := h.wait(h.add().ID, func(j *store.Job) bool { return j.ErrorKind == "user_disabled" })
	if j.State != store.StateQueued || j.Attempts != 0 {
		t.Fatalf("disabled: %+v", j)
	}

	// enabled but no account lent
	h.user.Enabled = true
	h.db.UpdateUser(ctx, h.user, "")
	h.db.WakePostponed(ctx, "user_disabled")
	h.eng.Wake()
	if j = h.wait(j.ID, final); j.State != store.StateFailed || j.ErrorKind != "no_account" {
		t.Fatalf("no account: %+v", j)
	}

	// with the account lent
	accts, _ := h.db.Accounts(ctx, 1, false)
	h.user.Accounts = []int64{accts[0].ID}
	h.db.UpdateUser(ctx, h.user, "")
	if j = h.wait(h.add().ID, final); j.State != store.StateDone || len(used) != 1 {
		t.Fatalf("lent account: %+v %v", j, used)
	}
}

func TestUserRateShared(t *testing.T) {
	h := newHarness(t, 2<<20)
	h.unique = true
	h.addUser(&store.User{Name: "bob", RateLimit: 8 << 20})
	stop := h.run()
	defer stop()
	// two files of 2 MiB at 8 MiB/s for both: about 0.5 s, not 0.25
	t0 := time.Now()
	a, b := h.add(), h.add()
	h.wait(a.ID, final)
	h.wait(b.ID, final)
	if d := time.Since(t0); d < 420*time.Millisecond || d > 3*time.Second {
		t.Fatalf("two transfers in %v", d)
	}
}

// TestLinkHeaders checks that the headers given with the link replace the
// default ones on the download (World-Debrid: the JDownloader User-Agent).
func TestLinkHeaders(t *testing.T) {
	h := newHarness(t, 1<<20)
	stop := h.run()
	defer stop()
	j := h.wait(h.add().ID, final)
	h.md.mu.Lock()
	delete(h.md.files, "f.bin")
	h.md.mu.Unlock()
	h.headers = map[string]string{"User-Agent": "JDownloader:53530"}
	n, err := h.db.Redownload(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.eng.Wake()
	if j = h.wait(n.ID, final); j.State != store.StateDone {
		t.Fatalf("job %+v", j)
	}
	h.fs.mu.Lock()
	defer h.fs.mu.Unlock()
	if a := h.fs.agents; len(a) != 2 || a[0] != plugin.UserAgent() || a[1] != "JDownloader:53530" {
		t.Fatalf("user agents %q", a)
	}
}

// The user chooses what happens to a file already at the destination.
func TestOnExists(t *testing.T) {
	h := newHarness(t, 1<<20)
	stop := h.run()
	defer stop()
	j := h.wait(h.add().ID, final)
	again := func(mode string) *store.Job {
		t.Helper()
		if err := h.db.SetOnExists(context.Background(), h.user.ID, mode); err != nil {
			t.Fatal(err)
		}
		n, err := h.db.Redownload(context.Background(), j.ID)
		if err != nil {
			t.Fatal(err)
		}
		h.eng.Wake()
		return h.wait(n.ID, final)
	}
	h.md.mu.Lock()
	h.md.files["f.bin"] = []byte("old")
	h.md.mu.Unlock()
	if j = again(store.OnExistsOverwrite); j.State != store.StateDone || j.DestPath != "/d/f.bin" || len(h.md.files) != 1 {
		t.Fatalf("overwrite: %+v, %d files", j, len(h.md.files))
	}
	if got, _ := h.md.get("f.bin"); !bytes.Equal(got, h.fs.data) {
		t.Fatal("file not replaced")
	}
	if j = again(store.OnExistsRename); j.State != store.StateDone || j.DestPath != "/d/f_1.bin" || len(h.md.files) != 2 {
		t.Fatalf("rename: %+v, %d files", j, len(h.md.files))
	}
	if j = again(store.OnExistsRefuse); j.State != store.StateFailed || j.ErrorKind != "exists" {
		t.Fatalf("refuse: %+v", j)
	}
	if err := h.db.SetOnExists(context.Background(), h.user.ID, "merge"); err == nil {
		t.Fatal("unknown mode accepted")
	}
}

// The renaming gives the name of the file, cleaned; a resumed transfer keeps
// the name given at its start.
func TestRename(t *testing.T) {
	h := newHarness(t, 1<<20)
	var asked []string
	h.eng.Rename = func(ctx context.Context, jobID int64, name string) string {
		asked = append(asked, name)
		return "New Name (2026).bin"
	}
	stop := h.run()
	j := h.wait(h.add().ID, final)
	stop()
	if j.State != store.StateDone || j.Name != "New_Name_2026.bin" || len(asked) != 1 || asked[0] != "f.bin" {
		t.Fatalf("job %+v, asked %v", j, asked)
	}
	if _, ok := h.md.get("New_Name_2026.bin"); !ok {
		t.Fatal("file not renamed")
	}
}

func TestOriginalName(t *testing.T) {
	for in, want := range map[string]string{
		" dir/Film (2026) é.mkv ": "Film (2026) é.mkv",
		"a\\b\\c.mkv":             "c.mkv",
		"":                        "safe",
		"/":                       "safe",
	} {
		if got := originalName(in, "safe"); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// A finished job whose file is still at the destination is not downloaded
// again while its user refuses to replace files.
func TestAlreadyThere(t *testing.T) {
	h := newHarness(t, 1<<20)
	stop := h.run()
	defer stop()
	j := h.wait(h.add().ID, final)
	if j.State != store.StateDone {
		t.Fatalf("job %+v", j)
	}
	ctx := context.Background()
	if !h.eng.AlreadyThere(ctx, j) {
		t.Fatal("file there, refuse: not seen")
	}
	if err := h.db.SetOnExists(ctx, h.user.ID, store.OnExistsOverwrite); err != nil {
		t.Fatal(err)
	}
	if h.eng.AlreadyThere(ctx, j) {
		t.Fatal("overwrite: the file is replaced, not refused")
	}
	if err := h.db.SetOnExists(ctx, h.user.ID, store.OnExistsRefuse); err != nil {
		t.Fatal(err)
	}
	other := *j
	other.Size++
	if h.eng.AlreadyThere(ctx, &other) {
		t.Fatal("another size is another file")
	}
	h.md.mu.Lock()
	delete(h.md.files, "f.bin")
	h.md.mu.Unlock()
	if h.eng.AlreadyThere(ctx, j) {
		t.Fatal("file gone: still seen")
	}
}
