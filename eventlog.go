package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/himred/wdd/internal/store"
)

// The log of the daemon: every line of the standard logger goes to stderr,
// as before, and to the table log, tied to the destination, the user and the
// job it names, read back from its text (classifyLine).

// Kinds of the lines.
const (
	logDest    = "dest"    // clients and destinations: connections, pairing, limits, speed tests
	logFile    = "file"    // files: deleted, archived, cleaned, size alerts
	logJob     = "job"     // downloads
	logAuth    = "auth"    // logins, passwords, tokens
	logUser    = "user"    // users: made, changed, deleted, their settings
	logAccount = "account" // debrid accounts, plugins, torrents
	logServer  = "server"  // the daemon itself
)

// logPrefix is the date the standard logger puts before each line.
var logPrefix = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} `)

type logRule struct {
	re   *regexp.Regexp
	kind string
	// fill completes the line from the matches (may be nil)
	fill func(m []string, l *store.LogLine)
}

func atoi64(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }

// warnIf: a warning when the line matches r.
func warnIf(r *regexp.Regexp, l *store.LogLine) {
	if r.MatchString(l.Message) {
		l.Level = store.LogWarn
	}
}

var (
	someRefused = regexp.MustCompile(`, [1-9]\d* refused$`)
	someErrors  = regexp.MustCompile(`, [1-9]\d* error\(s\)$`)
	jobError    = regexp.MustCompile(`^(pause|postpone|requeue|fail): |not recorded: `)
	jobWarn     = regexp.MustCompile(`^AI rename failed|^no resume support|^attempt \d+ failed |^interrupted at |^size announced |^temporary file .* kept on `)
	// settings saved, renamings done, old traces purged: not errors
	serverInfo = regexp.MustCompile(`^(rename|retention): (settings saved|cleanup run|\d+ )`)
)

// logRules: the first that matches gives the kind; a line matched by none is
// a line of the server. The texts are those of the log.Printf of wdd: a
// change there needs one here (eventlog_test.go holds them).
var logRules = []logRule{
	{regexp.MustCompile(`^agent "(.*)" connected from \S+$`), logDest, func(m []string, l *store.LogLine) { l.DestName = m[1] }},
	{regexp.MustCompile(`^agent "(.*)" disconnected: `), logDest, func(m []string, l *store.LogLine) { l.DestName, l.Level = m[1], store.LogWarn }},
	{regexp.MustCompile(`^agent "(.*)" paired`), logDest, func(m []string, l *store.LogLine) { l.DestName = m[1] }},
	{regexp.MustCompile(`^pairing \d+ deleted$`), logDest, nil},
	{regexp.MustCompile(`^pairing \d+ made by .* for "(.*)"$`), logDest, func(m []string, l *store.LogLine) { l.DestName = m[1] }},
	{regexp.MustCompile(`^destination "(.*)" (added|deleted) by `), logDest, func(m []string, l *store.LogLine) { l.DestName = m[1] }},
	{regexp.MustCompile(`^destination "(.*)": max_jobs `), logDest, func(m []string, l *store.LogLine) { l.DestName = m[1] }},
	{regexp.MustCompile(`^speed test of "(.*?)"( \(file\))?: (.*)$`), logDest, func(m []string, l *store.LogLine) {
		l.DestName = m[1]
		if !strings.Contains(m[3], " bytes in ") {
			l.Level = store.LogWarn
		}
	}},

	{regexp.MustCompile(`^(.+?) deleted (/.*) on "(.*)"$`), logFile, func(m []string, l *store.LogLine) { l.UserName, l.DestName = m[1], m[3] }},
	{regexp.MustCompile(`^(.+?) (moved|queued) (/.*) (to|for) (/.*) on "(.*)"$`), logFile, func(m []string, l *store.LogLine) { l.UserName, l.DestName = m[1], m[6] }},
	{regexp.MustCompile(`^archive on "(.*)" by user (\d+): refused `), logFile, func(m []string, l *store.LogLine) {
		l.DestName, l.UserID, l.Level = m[1], atoi64(m[2]), store.LogWarn
	}},
	{regexp.MustCompile(`^archive on "(.*)" by user (\d+): `), logFile, func(m []string, l *store.LogLine) {
		l.DestName, l.UserID = m[1], atoi64(m[2])
		warnIf(someRefused, l)
	}},
	{regexp.MustCompile(`^cleanup of "(.*)" for user (\d+): `), logFile, func(m []string, l *store.LogLine) {
		l.DestName, l.UserID = m[1], atoi64(m[2])
		warnIf(someErrors, l)
	}},
	{regexp.MustCompile(`^cleanup of "(.*)": `), logFile, func(m []string, l *store.LogLine) { l.DestName, l.Level = m[1], store.LogWarn }},
	{regexp.MustCompile(`^cleanup for user (\d+): `), logFile, func(m []string, l *store.LogLine) {
		l.UserID, l.UserDest, l.Level = atoi64(m[1]), true, store.LogError
	}},
	{regexp.MustCompile(`^(cleanup rules|cleanup|alert rules) of user (\d+) (saved|run) by `), logFile, func(m []string, l *store.LogLine) {
		l.UserID, l.UserDest = atoi64(m[2]), true
	}},
	{regexp.MustCompile(`^alert of user (\d+) on "(.*)": `), logFile, func(m []string, l *store.LogLine) {
		l.UserID, l.DestName, l.Level = atoi64(m[1]), m[2], store.LogWarn
	}},
	{regexp.MustCompile(`^alerts of user (\d+): `), logFile, func(m []string, l *store.LogLine) {
		l.UserID, l.UserDest, l.Level = atoi64(m[1]), true, store.LogError
	}},

	{regexp.MustCompile(`^job (\d+): (.*)$`), logJob, func(m []string, l *store.LogLine) {
		l.JobID = atoi64(m[1])
		switch t := m[2]; {
		case strings.HasPrefix(t, "failed ("):
			l.Level = store.LogError
		case jobError.MatchString(t):
			l.Level = store.LogError
		case jobWarn.MatchString(t):
			l.Level = store.LogWarn
		}
	}},

	{regexp.MustCompile(`^login refused for "(.*)" from `), logAuth, func(m []string, l *store.LogLine) { l.UserName, l.Level = m[1], store.LogWarn }},
	{regexp.MustCompile(`^login (.+) from \S+$`), logAuth, func(m []string, l *store.LogLine) { l.UserName = m[1] }},
	{regexp.MustCompile(`^password change refused for (.+) from \S+: `), logAuth, func(m []string, l *store.LogLine) { l.UserName, l.Level = m[1], store.LogWarn }},
	{regexp.MustCompile(`^password of (.+) changed from \S+$`), logAuth, func(m []string, l *store.LogLine) { l.UserName = m[1] }},
	{regexp.MustCompile(`^token (made|deleted) by (.+) from \S+$`), logAuth, func(m []string, l *store.LogLine) { l.UserName = m[2] }},
	{regexp.MustCompile(`^bad token from `), logAuth, func(m []string, l *store.LogLine) { l.Level = store.LogWarn }},
	{regexp.MustCompile(`^switch .+ -> (.+) from \S+$`), logAuth, func(m []string, l *store.LogLine) { l.UserName = m[1] }},
	{regexp.MustCompile(`^logout: `), logAuth, func(m []string, l *store.LogLine) { l.Level = store.LogError }},
	{regexp.MustCompile(`^logout (.+) from \S+$`), logAuth, func(m []string, l *store.LogLine) { l.UserName = m[1] }},

	{regexp.MustCompile(`^user "(.*)" (added|changed|deleted) by `), logUser, func(m []string, l *store.LogLine) { l.UserName = m[1] }},
	{regexp.MustCompile(`^(settings|favorites) of (.+) (changed|saved): `), logUser, func(m []string, l *store.LogLine) { l.UserName = m[2] }},

	{regexp.MustCompile(`^plugin \S+: load failed: `), logAccount, func(m []string, l *store.LogLine) { l.Level = store.LogError }},
	{regexp.MustCompile(`^cleanup \S+: (.*)$`), logAccount, func(m []string, l *store.LogLine) {
		if !strings.Contains(m[1], " removed (") {
			l.Level = store.LogError
		}
	}},
	{regexp.MustCompile(`^account .*?: read failed `), logAccount, func(m []string, l *store.LogLine) { l.Level = store.LogWarn }},
	{regexp.MustCompile(`^(accounts: (read failed: |state not |state file \S+: )|plugins: )`), logAccount, func(m []string, l *store.LogLine) { l.Level = store.LogError }},
	// settings saved are news, anything else an error
	{regexp.MustCompile(`^(torrents|user agent): (.*)$`), logAccount, func(m []string, l *store.LogLine) {
		if !strings.HasPrefix(m[2], "settings saved") && !strings.HasPrefix(m[2], `"`) {
			l.Level = store.LogError
		}
	}},
	{regexp.MustCompile(`^torrent \S+ at \S+ not removed: `), logAccount, func(m []string, l *store.LogLine) { l.Level = store.LogWarn }},
	{regexp.MustCompile(`^(plugins?|accounts?|torrents)[ :]`), logAccount, nil},

	{regexp.MustCompile(`^(api|engine: [^:]+|session|notify \d+|json|usage \d+|sessions of \d+|wake [^:]+|events|history: accounts|extension|shutdown|accounts\.json|rename|retention): `),
		logServer, func(m []string, l *store.LogLine) {
			if !serverInfo.MatchString(l.Message) {
				l.Level = store.LogError
			}
		}},
}

// classifyLine reads what a line of the log is about.
func classifyLine(msg string) store.LogLine {
	l := store.LogLine{Kind: logServer, Message: msg, Level: store.LogInfo}
	for _, r := range logRules {
		m := r.re.FindStringSubmatch(msg)
		if m == nil {
			continue
		}
		l.Kind = r.kind
		if r.fill != nil {
			r.fill(m, &l)
		}
		break
	}
	return l
}

/* -- Live lines ------------------------------------------------------------ */

// logSink receives the lines of the standard logger and records them in the
// background: a slow database never holds the daemon. Lines written before
// the database is open wait in the queue.
type logSink struct {
	mu      sync.Mutex
	closed  bool
	ch      chan store.LogLine
	done    chan struct{}
	dropped int
}

func newLogSink() *logSink {
	return &logSink{ch: make(chan store.LogLine, 4096), done: make(chan struct{})}
}

// Write takes one line of the logger, its date included.
func (s *logSink) Write(p []byte) (int, error) {
	msg := strings.TrimRight(string(p), "\n")
	msg = logPrefix.ReplaceAllString(msg, "")
	l := classifyLine(msg)
	l.At = time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return len(p), nil
	}
	select {
	case s.ch <- l:
	default:
		s.dropped++
	}
	return len(p), nil
}

// start records the queued lines in db, by batches. Errors go to stderr
// only: through the logger they would come back here.
func (s *logSink) start(db *store.Store) {
	go func() {
		defer close(s.done)
		for l := range s.ch {
			batch := []store.LogLine{l}
		more:
			for len(batch) < 200 {
				select {
				case l, ok := <-s.ch:
					if !ok {
						break more
					}
					batch = append(batch, l)
				default:
					break more
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if err := db.AddLogs(ctx, batch); err != nil {
				fmt.Fprintf(os.Stderr, "log: %d line(s) not recorded: %v\n", len(batch), err)
			}
			cancel()
			s.mu.Lock()
			if s.dropped > 0 {
				fmt.Fprintf(os.Stderr, "log: %d line(s) dropped, queue full\n", s.dropped)
				s.dropped = 0
			}
			s.mu.Unlock()
		}
	}()
}

// close records what is queued and stops; later lines go to stderr only.
func (s *logSink) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	close(s.ch)
	s.mu.Unlock()
	select {
	case <-s.done:
	case <-time.After(10 * time.Second):
	}
}

/* -- API ------------------------------------------------------------------- */

// logFilter reads the filters of a search in the log.
func logFilter(r *http.Request, defLimit int) store.LogFilter {
	q := r.URL.Query()
	f := store.LogFilter{Kind: q.Get("kind"), Level: q.Get("level"), Query: q.Get("q")}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	if f.Limit <= 0 {
		f.Limit = defLimit
	}
	f.Offset, _ = strconv.Atoi(q.Get("offset"))
	f.DestID, _ = strconv.ParseInt(q.Get("dest"), 10, 64)
	f.UserID, _ = strconv.ParseInt(q.Get("user"), 10, 64)
	return f
}

// handleLog searches the whole log (admin).
func (a *app) handleLog(w http.ResponseWriter, r *http.Request) {
	page, err := a.db.Log(r.Context(), logFilter(r, 100))
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// handleDestinationLog gives the lines of a destination: to a user, those
// of his destination that concern him or nobody (the connections of the
// client), not what another user did there.
func (a *app) handleDestinationLog(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{"bad id"})
		return
	}
	u := me(r)
	f := logFilter(r, 20)
	f.UserID = 0
	f.DestID = id
	var d *store.Destination
	if u.IsAdmin() {
		d, err = a.db.Destination(r.Context(), id)
	} else {
		f.Viewer = u.ID
		d, err = a.db.DestinationFor(r.Context(), u.ID)
		if err == nil && d.ID != id {
			err = store.ErrNotFound
		}
	}
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, apiError{"no such destination"})
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	page, err := a.db.Log(r.Context(), f)
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}
