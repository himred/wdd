package store

import (
	"context"
	"strings"
	"time"
)

// HistoryFilter selects finished jobs (done, failed, canceled), hidden or not.
// Zero values mean "no constraint".
type HistoryFilter struct {
	UserID int64     // 0 = every user
	Query  string    // words, each found in the link or the file name
	State  string    // done, failed or canceled
	Plugin string    // debrid plugin id; "none" = never unrestricted
	Hidden int       // 0 any, 1 visible only, 2 hidden only
	From   time.Time // finished (started with ByStart) at or after
	To     time.Time // finished (started with ByStart) before
	// ByStart: the dates are those the jobs started, as the history shows
	ByStart bool
	Sort    string // date (default), size, name
	Desc    bool
	Limit   int
	Offset  int
}

// HistoryPage is one page of a history search, with the totals of every match.
type HistoryPage struct {
	Jobs  []*Job `json:"jobs"`
	Total int    `json:"total"`
	Bytes int64  `json:"bytes"` // volume of the done jobs among the matches
}

// finishedAt is the time a final job ended; canceled jobs that never started
// may have no finished_at.
const finishedAt = `COALESCE(finished_at, updated_at)`

// startedAt is the time a final job started its transfer; a job that never
// transferred has its creation.
const startedAt = `COALESCE(started_at, created_at)`

func (f *HistoryFilter) where() (string, []any) {
	w := []string{`state IN ('done', 'failed', 'canceled')`}
	args := []any{}
	if f.UserID != 0 {
		w = append(w, `user_id = ?`)
		args = append(args, f.UserID)
	}
	for _, word := range strings.Fields(f.Query) {
		w = append(w, `(instr(lower(url), ?) > 0 OR instr(lower(COALESCE(name, '')), ?) > 0)`)
		word = strings.ToLower(word)
		args = append(args, word, word)
	}
	switch f.State {
	case StateDone, StateFailed, StateCanceled:
		w = append(w, `state = ?`)
		args = append(args, f.State)
	}
	switch f.Plugin {
	case "":
	case "none":
		w = append(w, `COALESCE(plugin, '') = ''`)
	default:
		w = append(w, `plugin = ?`)
		args = append(args, f.Plugin)
	}
	switch f.Hidden {
	case 1:
		w = append(w, `hidden = 0`)
	case 2:
		w = append(w, `hidden = 1`)
	}
	at := finishedAt
	if f.ByStart {
		at = startedAt
	}
	if !f.From.IsZero() {
		w = append(w, at+` >= ?`)
		args = append(args, f.From.Unix())
	}
	if !f.To.IsZero() {
		w = append(w, at+` < ?`)
		args = append(args, f.To.Unix())
	}
	return strings.Join(w, ` AND `), args
}

// PurgeHistory drops the finished jobs that ended before a time.
func (s *Store) PurgeHistory(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM jobs WHERE state IN ('done', 'failed', 'canceled') AND `+finishedAt+` < ?`, before.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// OldHistory counts the finished jobs PurgeHistory would remove.
func (s *Store) OldHistory(ctx context.Context, before time.Time) (n int64, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM jobs WHERE state IN ('done', 'failed', 'canceled') AND `+finishedAt+` < ?`, before.Unix()).Scan(&n)
	return n, err
}

// History searches the finished jobs.
func (s *Store) History(ctx context.Context, f HistoryFilter) (*HistoryPage, error) {
	where, args := f.where()
	page := &HistoryPage{Jobs: []*Job{}}
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*), COALESCE(sum(CASE WHEN state = 'done' THEN COALESCE(NULLIF(size, 0), bytes_done) END), 0)
		 FROM jobs WHERE `+where, args...).Scan(&page.Total, &page.Bytes)
	if err != nil {
		return nil, err
	}
	order := finishedAt
	if f.ByStart {
		order = startedAt
	}
	switch f.Sort {
	case "size":
		order = `COALESCE(NULLIF(size, 0), bytes_done)`
	case "name":
		order = `lower(COALESCE(NULLIF(name, ''), url))`
	}
	dir := ` ASC`
	if f.Desc {
		dir = ` DESC`
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+jobCols+` FROM jobs WHERE `+where+` ORDER BY `+order+dir+`, id`+dir+` LIMIT ? OFFSET ?`,
		append(args, f.Limit, max(f.Offset, 0))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		page.Jobs = append(page.Jobs, j)
	}
	return page, rows.Err()
}

// Finished returns every finished job of a user (0 = all) that ended at or
// after from, hidden ones included, oldest first.
func (s *Store) Finished(ctx context.Context, userID int64, from time.Time) ([]*Job, error) {
	f := HistoryFilter{UserID: userID, From: from}
	where, args := f.where()
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE `+where+` ORDER BY `+finishedAt+`, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// FirstFinished is the time the oldest finished job of a user (0 = all)
// ended, zero when there is none.
func (s *Store) FirstFinished(ctx context.Context, userID int64) (time.Time, error) {
	f := HistoryFilter{UserID: userID}
	where, args := f.where()
	var ts *int64
	if err := s.db.QueryRowContext(ctx, `SELECT min(`+finishedAt+`) FROM jobs WHERE `+where, args...).Scan(&ts); err != nil {
		return time.Time{}, err
	}
	if ts == nil {
		return time.Time{}, nil
	}
	return time.Unix(*ts, 0), nil
}
