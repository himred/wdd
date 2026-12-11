package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// Log levels.
const (
	LogInfo  = "info"
	LogWarn  = "warn"
	LogError = "error"
)

// LogLine is a line of the daemon to record. What it names is given by id
// when known, else by name, looked up when it is recorded: a destination by
// its name, a user by his name; a job gives its user and destination when
// they are not given otherwise (a job not started yet has no destination:
// the one of its user, where it will go). Names or ids that match nothing are left
// empty.
type LogLine struct {
	At       time.Time
	Level    string // info (default), warn, error
	Kind     string
	Message  string
	UserID   int64
	UserName string
	DestID   int64
	DestName string
	JobID    int64
	// UserDest: a line about the files of a user, given no destination,
	// goes to the destination of that user.
	UserDest bool
}

const addLog = `INSERT INTO log (at, level, kind, user_id, destination_id, job_id, message)
 SELECT ?, ?, ?,
  COALESCE((SELECT id FROM users WHERE id = ?), (SELECT id FROM users WHERE name = ?), (SELECT user_id FROM jobs WHERE id = ?)),
  COALESCE((SELECT id FROM destinations WHERE id = ?), (SELECT id FROM destinations WHERE name = ? ORDER BY id DESC LIMIT 1),
           (SELECT destination_id FROM jobs WHERE id = ?),
           (SELECT u.destination_id FROM jobs j JOIN users u ON u.id = j.user_id WHERE j.id = ?),
           (SELECT NULLIF(destination_id, 0) FROM users WHERE ? AND (id = ? OR name = ?) LIMIT 1)),
  (SELECT id FROM jobs WHERE id = ?), ?`

// AddLogs records lines, in one transaction.
func (s *Store) AddLogs(ctx context.Context, lines []LogLine) error {
	if len(lines) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := tx.PrepareContext(ctx, addLog)
	if err != nil {
		return err
	}
	defer st.Close()
	for _, l := range lines {
		lvl := l.Level
		if lvl != LogWarn && lvl != LogError {
			lvl = LogInfo
		}
		at := l.At
		if at.IsZero() {
			at = time.Now()
		}
		if _, err := st.ExecContext(ctx, at.Unix(), lvl, l.Kind,
			l.UserID, l.UserName, l.JobID,
			l.DestID, l.DestName, l.JobID, l.JobID,
			l.UserDest, l.UserID, l.UserName,
			l.JobID, l.Message); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PurgeLog drops the lines older than a time.
func (s *Store) PurgeLog(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM log WHERE at < ?`, before.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// OldLog counts the lines PurgeLog would remove.
func (s *Store) OldLog(ctx context.Context, before time.Time) (n int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM log WHERE at < ?`, before.Unix()).Scan(&n)
	return n, err
}

// LogFilter selects recorded lines. Zero values mean "no constraint".
type LogFilter struct {
	DestID int64
	UserID int64
	// Viewer: only the lines of this user or of nobody (a user sees the
	// connections of his destination, not what another user did on it)
	Viewer int64
	Kind   string
	Level  string // warn: warnings and errors; error: errors only
	Query  string // words, each found in the text
	From   time.Time
	To     time.Time
	Limit  int
	Offset int
}

// LogEntry is a recorded line with the names of what it is tied to.
type LogEntry struct {
	ID       int64     `json:"id"`
	At       time.Time `json:"at"`
	Level    string    `json:"level"`
	Kind     string    `json:"kind"`
	UserID   *int64    `json:"user_id"`
	UserName string    `json:"user,omitempty"`
	DestID   *int64    `json:"destination_id"`
	DestName string    `json:"destination,omitempty"`
	JobID    *int64    `json:"job_id"`
	JobName  string    `json:"job_name,omitempty"`
	Message  string    `json:"message"`
}

// LogPage is one page of lines, newest first, with the count of every match.
type LogPage struct {
	Entries []*LogEntry `json:"entries"`
	Total   int         `json:"total"`
}

func (f *LogFilter) where() (string, []any) {
	w := []string{`1`}
	args := []any{}
	if f.DestID != 0 {
		w = append(w, `l.destination_id = ?`)
		args = append(args, f.DestID)
	}
	if f.UserID != 0 {
		w = append(w, `l.user_id = ?`)
		args = append(args, f.UserID)
	}
	if f.Viewer != 0 {
		w = append(w, `(l.user_id IS NULL OR l.user_id = ?)`)
		args = append(args, f.Viewer)
	}
	if f.Kind != "" {
		w = append(w, `l.kind = ?`)
		args = append(args, f.Kind)
	}
	switch f.Level {
	case LogWarn:
		w = append(w, `l.level IN ('warn', 'error')`)
	case LogError:
		w = append(w, `l.level = 'error'`)
	}
	for _, word := range strings.Fields(f.Query) {
		w = append(w, `instr(lower(l.message), ?) > 0`)
		args = append(args, strings.ToLower(word))
	}
	if !f.From.IsZero() {
		w = append(w, `l.at >= ?`)
		args = append(args, f.From.Unix())
	}
	if !f.To.IsZero() {
		w = append(w, `l.at < ?`)
		args = append(args, f.To.Unix())
	}
	return strings.Join(w, ` AND `), args
}

// Log searches the recorded lines, newest first.
func (s *Store) Log(ctx context.Context, f LogFilter) (*LogPage, error) {
	where, args := f.where()
	page := &LogPage{Entries: []*LogEntry{}}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM log l WHERE `+where, args...).Scan(&page.Total); err != nil {
		return nil, err
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT l.id, l.at, l.level, l.kind, l.user_id, COALESCE(u.name, ''), l.destination_id, COALESCE(d.name, ''),
		        l.job_id, COALESCE(NULLIF(j.name, ''), ''), l.message
		 FROM log l
		 LEFT JOIN users u ON u.id = l.user_id
		 LEFT JOIN destinations d ON d.id = l.destination_id
		 LEFT JOIN jobs j ON j.id = l.job_id
		 WHERE `+where+` ORDER BY l.at DESC, l.id DESC LIMIT ? OFFSET ?`,
		append(args, f.Limit, max(f.Offset, 0))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		e := &LogEntry{}
		var at int64
		var uid, did, jid sql.NullInt64
		if err := rows.Scan(&e.ID, &at, &e.Level, &e.Kind, &uid, &e.UserName, &did, &e.DestName, &jid, &e.JobName, &e.Message); err != nil {
			return nil, err
		}
		e.At = time.Unix(at, 0)
		e.UserID, e.DestID, e.JobID = ptrID(uid), ptrID(did), ptrID(jid)
		page.Entries = append(page.Entries, e)
	}
	return page, rows.Err()
}

func ptrID(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}
