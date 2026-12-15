package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
)

// Job states. done, failed and canceled are final: those jobs are the history.
const (
	StateQueued         = "queued"
	StatePaused         = "paused" // stopped by its user, waits for Resume
	StateUnrestricting  = "unrestricting"
	StateTransferring   = "transferring"
	StatePostprocessing = "postprocessing"
	StateDone           = "done"
	StateFailed         = "failed"
	StateCanceled       = "canceled"
)

// Final tells whether a job state is final.
func Final(state string) bool {
	return state == StateDone || state == StateFailed || state == StateCanceled
}

type Job struct {
	ID            int64      `json:"id"`
	UserID        int64      `json:"user_id"`
	URL           string     `json:"url"`
	State         string     `json:"state"`
	Plugin        string     `json:"plugin,omitempty"`
	AccountID     int64      `json:"account_id,omitempty"`
	DestinationID int64      `json:"destination_id,omitempty"`
	Name          string     `json:"name,omitempty"`
	Size          int64      `json:"size,omitempty"`
	DirectURL     string     `json:"-"`
	DestPath      string     `json:"dest_path,omitempty"`
	BytesDone     int64      `json:"bytes_done"`
	Attempts      int        `json:"attempts"`
	ErrorKind     string     `json:"error_kind,omitempty"`
	ErrorMsg      string     `json:"error_msg,omitempty"`
	RetryAt       *time.Time `json:"retry_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
	Hidden        bool       `json:"hidden,omitempty"` // taken off the list, kept in the database
	// RemoteID is the id of the torrent at the debrid service (magnet link).
	RemoteID string `json:"-"`
	// Pinned: a file of a torrent, unrestricted by AccountID only.
	Pinned bool `json:"pinned,omitempty"`
	// AvgSpeed is the average rate of the transfer of a done job, bytes per
	// second (0: not measured).
	AvgSpeed int64 `json:"avg_speed,omitempty"`
	// OnlyAccounts: the job waits for these debrid accounts, at their limit
	// of downloads at once, and asks no other one meanwhile.
	OnlyAccounts []int64 `json:"only_accounts,omitempty"`
	// Unpack: the extraction of the archive of a done job by a wdd-client:
	// "waiting", "running", "done" or "failed" (UnpackError says why).
	Unpack      string `json:"unpack,omitempty"`
	UnpackError string `json:"unpack_error,omitempty"`
}

const jobCols = `id, user_id, url, state, plugin, account_id, destination_id, name, size, direct_url,
	dest_path, bytes_done, attempts, error_kind, error_msg, created_at, updated_at, started_at, finished_at, retry_at, hidden,
	remote_id, pinned, avg_speed, only_accounts, unpack, unpack_error`

func scanJob(row interface{ Scan(...any) error }) (*Job, error) {
	j := &Job{}
	var plugin, name, direct, dest, ekind, emsg, remote sql.NullString
	var acct, destID, size, started, finished, retry sql.NullInt64
	var created, updated int64
	var only string
	err := row.Scan(&j.ID, &j.UserID, &j.URL, &j.State, &plugin, &acct, &destID, &name, &size, &direct,
		&dest, &j.BytesDone, &j.Attempts, &ekind, &emsg, &created, &updated, &started, &finished, &retry, &j.Hidden,
		&remote, &j.Pinned, &j.AvgSpeed, &only, &j.Unpack, &j.UnpackError)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	j.Plugin, j.Name, j.DirectURL, j.DestPath = plugin.String, name.String, direct.String, dest.String
	j.ErrorKind, j.ErrorMsg, j.RemoteID = ekind.String, emsg.String, remote.String
	j.AccountID, j.DestinationID, j.Size = acct.Int64, destID.Int64, size.Int64
	j.CreatedAt, j.UpdatedAt = time.Unix(created, 0), time.Unix(updated, 0)
	j.StartedAt, j.FinishedAt, j.RetryAt = ptrTime(started), ptrTime(finished), ptrTime(retry)
	for _, f := range strings.Split(only, ",") {
		if id, err := strconv.ParseInt(f, 10, 64); err == nil {
			j.OnlyAccounts = append(j.OnlyAccounts, id)
		}
	}
	return j, nil
}

// UnpackStates are the states of an extraction a client tells.
var UnpackStates = []string{"", "waiting", "running", "done", "failed"}

// SetUnpack records the extraction of an archive by the client of a
// destination on the jobs that wrote its files (paths under the
// destination, the last job of each path). It returns the jobs changed.
func (s *Store) SetUnpack(ctx context.Context, destID int64, files []string, state, msg string) ([]int64, error) {
	if len(files) == 0 {
		return nil, nil
	}
	// the path of a job is the one given to the destination, then the one
	// it answers once done ("/name" for a client)
	var paths []any
	for _, f := range files {
		f = strings.TrimPrefix(f, "/")
		paths = append(paths, f, "/"+f)
	}
	ph := strings.TrimSuffix(strings.Repeat("?, ", len(paths)), ", ")
	args := append([]any{state, msg, now(), destID}, paths...)
	rows, err := s.db.QueryContext(ctx,
		`UPDATE jobs SET unpack = ?, unpack_error = ?, updated_at = ?
		 WHERE id IN (SELECT MAX(id) FROM jobs WHERE destination_id = ? AND dest_path IN (`+ph+`)
		              GROUP BY ltrim(dest_path, '/'))
		 RETURNING id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SetOnlyAccounts sets the accounts a job waits for (nil: any account).
func (s *Store) SetOnlyAccounts(ctx context.Context, id int64, accounts []int64) error {
	f := make([]string, len(accounts))
	for i, a := range accounts {
		f[i] = strconv.FormatInt(a, 10)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET only_accounts = ? WHERE id = ?`, strings.Join(f, ","), id)
	return err
}

func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// CreateJob queues a link. destinationID 0 = the user's default at transfer time.
func (s *Store) CreateJob(ctx context.Context, userID int64, url string, destinationID int64) (*Job, error) {
	ts := now()
	return scanJob(s.db.QueryRowContext(ctx,
		`INSERT INTO jobs (user_id, url, destination_id, created_at, updated_at) VALUES (?, ?, ?, ?, ?)
		 RETURNING `+jobCols, userID, url, nullID(destinationID), ts, ts))
}

// Job returns one job.
func (s *Store) Job(ctx context.Context, id int64) (*Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE id = ?`, id))
}

// Jobs lists the jobs of a user (0: of every user): every unfinished job,
// oldest first, then the history most recently finished ones, newest first.
// The hidden finished jobs count in history and are returned, marked: the
// list shows fewer jobs, older ones do not come back.
func (s *Store) Jobs(ctx context.Context, userID int64, history int) ([]*Job, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT * FROM (SELECT `+jobCols+` FROM jobs
		  WHERE (? = 0 OR user_id = ?) AND hidden = 0 AND state NOT IN ('done', 'failed', 'canceled')
		  ORDER BY id)
		 UNION ALL
		 SELECT * FROM (SELECT `+jobCols+` FROM jobs
		  WHERE (? = 0 OR user_id = ?) AND state IN ('done', 'failed', 'canceled')
		  ORDER BY `+finishedAt+` DESC, id DESC LIMIT ?)`,
		userID, userID, userID, userID, history)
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

// activeStates are the states of a running job, in SQL.
const activeStates = `('` + StateUnrestricting + `', '` + StateTransferring + `', '` + StatePostprocessing + `')`

// ClaimNext moves a queued job whose retry time has come to unrestricting and
// returns it, or ErrNotFound when there is none. Its user must run fewer jobs
// than his max_jobs, its destination fewer than its own (all users
// together); the users running the fewest jobs go first, then the oldest job.
func (s *Store) ClaimNext(ctx context.Context) (*Job, error) {
	ts := now()
	return scanJob(s.db.QueryRowContext(ctx,
		`UPDATE jobs SET state = 'unrestricting', attempts = attempts + 1,
		        started_at = COALESCE(started_at, ?), updated_at = ?, retry_at = NULL
		 WHERE id = (SELECT j.id FROM jobs j JOIN users u ON u.id = j.user_id
		               LEFT JOIN destinations d ON d.id = COALESCE(j.destination_id, u.destination_id)
		             WHERE j.state = 'queued' AND (j.retry_at IS NULL OR j.retry_at <= ?)
		               AND u.max_jobs > (SELECT count(*) FROM jobs r WHERE r.user_id = j.user_id
		                                 AND r.state IN `+activeStates+`)
		               AND (d.max_jobs IS NULL OR d.max_jobs <= 0 OR d.max_jobs >
		                    (SELECT count(*) FROM jobs r JOIN users ru ON ru.id = r.user_id
		                     WHERE COALESCE(r.destination_id, ru.destination_id) = d.id
		                       AND r.state IN `+activeStates+`))
		             ORDER BY (SELECT count(*) FROM jobs r WHERE r.user_id = j.user_id
		                       AND r.state IN `+activeStates+`), j.id
		             LIMIT 1)
		 RETURNING `+jobCols, ts, ts, ts))
}

// SetTransferring records the unrestricted link and the target, state transferring.
func (s *Store) SetTransferring(ctx context.Context, j *Job) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET state = 'transferring', plugin = ?, account_id = ?, destination_id = ?, name = ?,
		        size = ?, direct_url = ?, dest_path = ?, updated_at = ?
		 WHERE id = ? AND state NOT IN ('done', 'failed', 'canceled')`,
		j.Plugin, nullID(j.AccountID), nullID(j.DestinationID), j.Name, j.Size, j.DirectURL, j.DestPath, now(), j.ID)
	return err
}

// SetProgress records the bytes written (called from time to time, not per write).
func (s *Store) SetProgress(ctx context.Context, id, bytes int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET bytes_done = ?, updated_at = ?
		 WHERE id = ? AND state NOT IN ('done', 'failed', 'canceled')`, bytes, now(), id)
	return err
}

// ErrFinal is returned when a job is already in a final state (canceled
// meanwhile, for instance).
var ErrFinal = errors.New("job already finished")

func changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrFinal
	}
	return nil
}

// Done marks a job as done, with the final path of the file and the average
// rate of its transfer (bytes per second, 0: not measured). A size not
// announced before the transfer becomes the bytes written.
func (s *Store) Done(ctx context.Context, id, bytes int64, destPath string, avgSpeed int64) error {
	ts := now()
	return changed(s.db.ExecContext(ctx,
		`UPDATE jobs SET state = 'done', bytes_done = ?, dest_path = ?, error_kind = NULL, error_msg = NULL,
		        size = CASE WHEN size IS NULL OR size <= 0 THEN ? ELSE size END, avg_speed = ?,
		        updated_at = ?, finished_at = ?
		 WHERE id = ? AND state NOT IN ('done', 'failed', 'canceled')`, bytes, destPath, bytes, max(avgSpeed, 0), ts, ts, id))
}

// Fail marks a job as failed.
func (s *Store) Fail(ctx context.Context, id, bytes int64, errKind, errMsg string) error {
	ts := now()
	return changed(s.db.ExecContext(ctx,
		`UPDATE jobs SET state = 'failed', bytes_done = ?, error_kind = NULLIF(?, ''), error_msg = NULLIF(?, ''),
		        updated_at = ?, finished_at = ?
		 WHERE id = ? AND state NOT IN ('done', 'failed', 'canceled')`, bytes, errKind, errMsg, ts, ts, id))
}

// Requeue puts a job back in the queue after a temporary error; it is not
// claimed again before retryAt.
func (s *Store) Requeue(ctx context.Context, id, bytes int64, errKind, errMsg string, retryAt time.Time) error {
	return changed(s.db.ExecContext(ctx,
		`UPDATE jobs SET state = 'queued', bytes_done = ?, error_kind = NULLIF(?, ''), error_msg = NULLIF(?, ''),
		        retry_at = ?, updated_at = ?
		 WHERE id = ? AND state NOT IN ('done', 'failed', 'canceled')`,
		bytes, errKind, errMsg, retryAt.Unix(), now(), id))
}

// Cancel cancels a job that is not finished. It returns ErrNotFound when the
// job does not exist or is already final.
// Postpone puts a job back in the queue until retryAt without counting the
// attempt: the job could not start (its destination is offline).
func (s *Store) Postpone(ctx context.Context, id int64, errKind, errMsg string, retryAt time.Time) error {
	return changed(s.db.ExecContext(ctx,
		`UPDATE jobs SET state = 'queued', attempts = max(attempts - 1, 0), error_kind = ?, error_msg = ?,
		        retry_at = ?, updated_at = ?
		 WHERE id = ? AND state NOT IN ('done', 'failed', 'canceled')`,
		errKind, errMsg, retryAt.Unix(), now(), id))
}

// WakePostponed makes the queued jobs postponed for errKind claimable now.
// It returns their ids.
func (s *Store) WakePostponed(ctx context.Context, errKind string) ([]int64, error) {
	return s.WakePostponedOf(ctx, errKind, 0)
}

// WakePostponedOf is WakePostponed for the jobs of one user (0: all users).
func (s *Store) WakePostponedOf(ctx context.Context, errKind string, userID int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`UPDATE jobs SET retry_at = NULL, updated_at = ?
		 WHERE state = 'queued' AND error_kind = ? AND retry_at IS NOT NULL AND (? = 0 OR user_id = ?) RETURNING id`,
		now(), errKind, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) Cancel(ctx context.Context, id int64) error {
	ts := now()
	res, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET state = 'canceled', updated_at = ?, finished_at = ?
		 WHERE id = ? AND state NOT IN ('done', 'failed', 'canceled')`, ts, ts, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ActiveURL tells whether a user has a job of this link not finished, other
// than job except.
func (s *Store) ActiveURL(ctx context.Context, userID int64, url string, except int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM jobs WHERE user_id = ? AND url = ? AND id <> ?
		   AND state NOT IN ('done', 'failed', 'canceled')`, userID, url, except).Scan(&n)
	return n > 0, err
}

// NameInProgress tells whether another job writes a file of this name to the
// destination: being transferred or processed, or paused on the way. Names
// are compared without case, as some destinations do.
func (s *Store) NameInProgress(ctx context.Context, destID int64, name string, except int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM jobs j JOIN users u ON u.id = j.user_id
		 WHERE j.id <> ? AND COALESCE(j.destination_id, u.destination_id) = ? AND lower(j.name) = lower(?)
		   AND j.state IN ('transferring', 'postprocessing', 'paused')`, except, destID, name).Scan(&n)
	return n > 0, err
}

// Pause records a job stopped by its user while it ran, with the bytes
// written: it waits, its partial file kept, until Resume.
func (s *Store) Pause(ctx context.Context, id, bytes int64) error {
	return changed(s.db.ExecContext(ctx,
		`UPDATE jobs SET state = 'paused', bytes_done = ?, retry_at = NULL, error_kind = NULL, error_msg = NULL,
		        only_accounts = '', updated_at = ?
		 WHERE id = ? AND state NOT IN ('done', 'failed', 'canceled')`, bytes, now(), id))
}

// PauseQueued pauses a job of the queue, not running. ErrFinal when it is not
// in the queue (running, or finished).
func (s *Store) PauseQueued(ctx context.Context, id int64) error {
	return changed(s.db.ExecContext(ctx,
		`UPDATE jobs SET state = 'paused', retry_at = NULL, error_kind = NULL, error_msg = NULL,
		        only_accounts = '', updated_at = ?
		 WHERE id = ? AND state = 'queued'`, now(), id))
}

// Resume puts a paused job back in the queue, at once. ErrFinal when it is
// not paused.
func (s *Store) Resume(ctx context.Context, id int64) error {
	return changed(s.db.ExecContext(ctx,
		`UPDATE jobs SET state = 'queued', retry_at = NULL, updated_at = ?
		 WHERE id = ? AND state = 'paused'`, now(), id))
}

// ResetInterrupted puts back in the queue the jobs that were running when the
// daemon stopped. Their bytes_done is kept for the resume.
func (s *Store) ResetInterrupted(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET state = 'queued', updated_at = ?
		 WHERE state IN ('unrestricting', 'transferring', 'postprocessing')`, now())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Retry puts a failed or canceled job back in the queue, as a new job would
// be (attempts reset): it resumes its temporary file if it is still there.
// A done job is downloaded again by a new job: see Redownload.
func (s *Store) Retry(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET attempts = 0, retry_at = NULL, error_kind = NULL, error_msg = NULL,
		        finished_at = NULL, updated_at = ?, avg_speed = 0,
		        state = 'queued', hidden = 0, only_accounts = ''
		 WHERE id = ? AND state IN ('failed', 'canceled')`, now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Redownload queues a new job for the link of a done job, which stays as it
// is in the history: each download of a file has its own job. The new one
// goes to the current destination of the user; a file of a torrent keeps
// its torrent at the debrid service.
func (s *Store) Redownload(ctx context.Context, id int64) (*Job, error) {
	ts := now()
	return scanJob(s.db.QueryRowContext(ctx,
		`INSERT INTO jobs (user_id, url, plugin, account_id, pinned, remote_id, name, size, created_at, updated_at)
		 SELECT user_id, url,
		        CASE WHEN pinned THEN plugin END, CASE WHEN pinned THEN account_id END, pinned,
		        CASE WHEN pinned THEN remote_id END, name, size, ?, ?
		   FROM jobs WHERE id = ? AND state = 'done'
		 RETURNING `+jobCols, ts, ts, id))
}

// Hide takes a finished job off the list; it stays in the database.
func (s *Store) Hide(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET hidden = 1, updated_at = ?
		 WHERE id = ? AND state IN ('done', 'failed', 'canceled') AND hidden = 0`, now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// HiddenJobs lists the finished jobs taken off the list, the last hidden
// first.
func (s *Store) HiddenJobs(ctx context.Context, userID int64, limit int) ([]*Job, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+jobCols+` FROM jobs
		 WHERE (? = 0 OR user_id = ?) AND hidden = 1 AND state IN ('done', 'failed', 'canceled')
		 ORDER BY updated_at DESC, id DESC LIMIT ?`, userID, userID, limit)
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

// TrackJobs lists the jobs whose name may hold a number such as S02E05
// (an "s" then an "e"), those taken off the list too, failed and canceled
// ones aside, the done ones finished since the given time only: the
// candidates of the groups.
func (s *Store) TrackJobs(ctx context.Context, userID int64, since time.Time) ([]*Job, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+jobCols+` FROM jobs
		 WHERE (? = 0 OR user_id = ?) AND state NOT IN ('failed', 'canceled') AND name LIKE '%s%e%'
		   AND (state != 'done' OR `+finishedAt+` >= ?)
		 ORDER BY id`, userID, userID, since.Unix())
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

// Unhide puts a job taken off the list back on it.
func (s *Store) Unhide(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET hidden = 0, updated_at = ? WHERE id = ? AND hidden = 1`, now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Unfinished lists the jobs not done, failed or canceled.
func (s *Store) Unfinished(ctx context.Context) ([]*Job, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+jobCols+` FROM jobs WHERE state NOT IN (?, ?, ?) ORDER BY id`,
		StateDone, StateFailed, StateCanceled)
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

// SetRemote records the torrent of a job at a debrid service (remote "": none).
func (s *Store) SetRemote(ctx context.Context, id int64, plugin string, accountID int64, remote string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET plugin = NULLIF(?, ''), account_id = ?, remote_id = NULLIF(?, ''), updated_at = ?
		 WHERE id = ? AND state NOT IN ('done', 'failed', 'canceled')`,
		plugin, nullID(accountID), remote, now(), id)
	return err
}

// SetURL replaces the link of a job not started yet (a .torrent file
// behind a web link becomes its magnet link).
func (s *Store) SetURL(ctx context.Context, id int64, url string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET url = ?, updated_at = ?
		 WHERE id = ? AND state NOT IN ('done', 'failed', 'canceled')`, url, now(), id)
	return err
}

// SetMeta records the name and size of a job before its transfer (a
// torrent).
func (s *Store) SetMeta(ctx context.Context, id int64, name string, size int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET name = NULLIF(?, ''), size = NULLIF(?, 0), updated_at = ?
		 WHERE id = ? AND state NOT IN ('done', 'failed', 'canceled')`, name, size, now(), id)
	return err
}

// Child is a file of a torrent to queue.
type Child struct {
	URL  string
	Name string
	Size int64
}

// SplitTorrent replaces the job of a torrent by one job per file, pinned to
// the account of the torrent and keeping its remote id: the torrent job is
// deleted. ErrFinal when the
// job finished meanwhile (canceled).
func (s *Store) SplitTorrent(ctx context.Context, j *Job, files []Child) ([]*Job, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// the files first: deleted first, the id of the torrent would be reused
	ts := now()
	out := make([]*Job, 0, len(files))
	for _, f := range files {
		c, err := scanJob(tx.QueryRowContext(ctx,
			`INSERT INTO jobs (user_id, url, destination_id, plugin, account_id, pinned, remote_id, name, size,
			                   created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, 1, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, 0), ?, ?) RETURNING `+jobCols,
			j.UserID, f.URL, nullID(j.DestinationID), j.Plugin, nullID(j.AccountID), j.RemoteID, f.Name, f.Size, ts, ts))
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := changed(tx.ExecContext(ctx,
		`DELETE FROM jobs WHERE id = ? AND state NOT IN ('done', 'failed', 'canceled')`, j.ID)); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

// TorrentPending counts the files of a torrent still to download: neither
// done nor canceled.
func (s *Store) TorrentPending(ctx context.Context, accountID int64, remote string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM jobs WHERE pinned = 1 AND account_id = ? AND remote_id = ?
		   AND state NOT IN ('done', 'canceled')`, accountID, remote).Scan(&n)
	return n, err
}

// TorrentsInUse returns the torrents of an account still needed: those of
// the jobs neither done nor canceled (a failed file may be retried).
func (s *Store) TorrentsInUse(ctx context.Context, accountID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT remote_id FROM jobs WHERE account_id = ? AND remote_id IS NOT NULL
		   AND state NOT IN ('done', 'canceled')`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
