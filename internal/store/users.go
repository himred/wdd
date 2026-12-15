package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

// ErrNameTaken is returned when a user name is already used.
var ErrNameTaken = errors.New("name taken")

const userCols = `id, name, role, created_at, password, enabled, destination_id, quota_day, quota_month, rate_limit, max_jobs, on_exists, show_accounts, prefs`

// What to do with a file already at the destination.
const (
	OnExistsRefuse    = "refuse"    // the job fails
	OnExistsOverwrite = "overwrite" // the new file replaces it
	OnExistsRename    = "rename"    // the new file gets a free name: "name_1.ext"
)

// ValidOnExists tells whether mode is one of the OnExists values.
func ValidOnExists(mode string) bool {
	return mode == OnExistsRefuse || mode == OnExistsOverwrite || mode == OnExistsRename
}

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	u := &User{}
	var created int64
	var dest sql.NullInt64
	var prefs string
	err := row.Scan(&u.ID, &u.Name, &u.Role, &created, &u.password, &u.Enabled, &dest,
		&u.QuotaDay, &u.QuotaMonth, &u.RateLimit, &u.MaxJobs, &u.OnExists, &u.ShowAccounts, &prefs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	u.CreatedAt = time.Unix(created, 0)
	u.DestinationID = dest.Int64
	u.HasPassword = u.password != ""
	// unreadable: the defaults
	if json.Unmarshal([]byte(prefs), &u.Prefs) != nil || u.Prefs == nil {
		u.Prefs = map[string]string{}
	}
	return u, nil
}

// IsAdmin tells whether the user manages wdd.
func (u *User) IsAdmin() bool { return u.Role == "admin" }

// PasswordHash returns the stored hash ("" when the user has no password).
func (u *User) PasswordHash() string { return u.password }

// User returns one user with the accounts lent to him.
func (s *Store) User(ctx context.Context, id int64) (*User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	return u, s.loadUserAccounts(ctx, map[int64]*User{u.ID: u})
}

// UserByName returns a user by name (case ignored).
func (s *Store) UserByName(ctx context.Context, name string) (*User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE name = ? COLLATE NOCASE`, name))
	if err != nil {
		return nil, err
	}
	return u, s.loadUserAccounts(ctx, map[int64]*User{u.ID: u})
}

// Users lists the users, the admins first.
func (s *Store) Users(ctx context.Context) ([]*User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY role = 'admin' DESC, name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	byID := map[int64]*User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
		byID[u.ID] = u
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, s.loadUserAccounts(ctx, byID)
}

func (s *Store) loadUserAccounts(ctx context.Context, users map[int64]*User) error {
	for _, u := range users {
		u.Accounts = []int64{}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT user_id, account_id FROM user_accounts ORDER BY account_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var uid, aid int64
		if err := rows.Scan(&uid, &aid); err != nil {
			return err
		}
		if u := users[uid]; u != nil {
			u.Accounts = append(u.Accounts, aid)
		}
	}
	return rows.Err()
}

// found turns "no row changed" into ErrNotFound.
func found(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func nameTaken(err error) error {
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed: users.name") {
		return ErrNameTaken
	}
	return err
}

// nameFree tells whether no other user has this name (case ignored).
func nameFree(ctx context.Context, tx *sql.Tx, name string, id int64) error {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE name = ? COLLATE NOCASE AND id <> ?`, name, id).Scan(&n)
	if err == nil && n > 0 {
		return ErrNameTaken
	}
	return err
}

func setUserAccounts(ctx context.Context, tx *sql.Tx, u *User) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM user_accounts WHERE user_id = ?`, u.ID); err != nil {
		return err
	}
	for _, id := range u.Accounts {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO user_accounts (user_id, account_id) VALUES (?, ?)`, u.ID, id); err != nil {
			return err
		}
	}
	return nil
}

// AddUser creates a user (role user) with a password hash.
func (s *Store) AddUser(ctx context.Context, u *User, hash string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := nameFree(ctx, tx, u.Name, 0); err != nil {
		return err
	}
	u.Role = "user"
	u.CreatedAt = time.Unix(now(), 0)
	u.MaxJobs = max(u.MaxJobs, 1)
	res, err := tx.ExecContext(ctx,
		`INSERT INTO users (name, role, created_at, password, enabled, destination_id, quota_day, quota_month, rate_limit, max_jobs, show_accounts)
		 VALUES (?, 'user', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.Name, u.CreatedAt.Unix(), hash, u.Enabled, nullID(u.DestinationID), u.QuotaDay, u.QuotaMonth, u.RateLimit, u.MaxJobs, u.ShowAccounts)
	if err != nil {
		return nameTaken(err)
	}
	if u.ID, err = res.LastInsertId(); err != nil {
		return err
	}
	if err := setUserAccounts(ctx, tx, u); err != nil {
		return err
	}
	u.HasPassword = hash != ""
	return tx.Commit()
}

// UpdateUser saves a user; hash "" keeps the password.
func (s *Store) UpdateUser(ctx context.Context, u *User, hash string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := nameFree(ctx, tx, u.Name, u.ID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE users SET name = ?, enabled = ?, destination_id = ?, quota_day = ?, quota_month = ?, rate_limit = ?,
		 max_jobs = ?, show_accounts = ?, password = CASE WHEN ? = '' THEN password ELSE ? END
		 WHERE id = ?`,
		u.Name, u.Enabled, nullID(u.DestinationID), u.QuotaDay, u.QuotaMonth, u.RateLimit, max(u.MaxJobs, 1), u.ShowAccounts, hash, hash, u.ID)
	if err := found(res, nameTaken(err)); err != nil {
		return err
	}
	if err := setUserAccounts(ctx, tx, u); err != nil {
		return err
	}
	return tx.Commit()
}

// Favorites returns the favorites of a user, as he wrote them.
func (s *Store) Favorites(ctx context.Context, userID int64) (string, error) {
	var text string
	err := s.db.QueryRowContext(ctx, `SELECT favorites FROM users WHERE id = ?`, userID).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return text, err
}

// SetFavorites saves the favorites of a user.
func (s *Store) SetFavorites(ctx context.Context, userID int64, text string) error {
	return found(s.db.ExecContext(ctx, `UPDATE users SET favorites = ? WHERE id = ?`, text, userID))
}

// SetOnExists saves what a user wants done with a file already at his
// destination.
func (s *Store) SetOnExists(ctx context.Context, userID int64, mode string) error {
	if !ValidOnExists(mode) {
		return errors.New("on_exists: refuse, overwrite or rename")
	}
	return found(s.db.ExecContext(ctx, `UPDATE users SET on_exists = ? WHERE id = ?`, mode, userID))
}

// The display preferences a user can save, a short word each. The theme is
// a choice of the browser, not of the account.
var (
	prefNames = map[string]bool{"speed": true, "bar": true, "history": true, "tracking": true, "lang": true}
	prefValue = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
)

// ValidPrefs tells whether all the names and values can be saved.
func ValidPrefs(p map[string]string) bool {
	for k, v := range p {
		if !prefNames[k] || !prefValue.MatchString(v) {
			return false
		}
	}
	return true
}

// SetPrefs saves display preferences of a user, the others kept, and
// returns them all.
func (s *Store) SetPrefs(ctx context.Context, userID int64, p map[string]string) (map[string]string, error) {
	if !ValidPrefs(p) {
		return nil, errors.New("prefs: unknown name or bad value")
	}
	b, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	var text string
	err = s.db.QueryRowContext(ctx, `UPDATE users SET prefs = json_patch(prefs, ?) WHERE id = ? RETURNING prefs`, string(b), userID).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	return out, json.Unmarshal([]byte(text), &out)
}

// SetPassword replaces the password hash of a user and ends his sessions.
func (s *Store) SetPassword(ctx context.Context, userID int64, hash string) error {
	if err := found(s.db.ExecContext(ctx, `UPDATE users SET password = ? WHERE id = ?`, hash, userID)); err != nil {
		return err
	}
	return s.DeleteUserSessions(ctx, userID, "")
}

// ChangePassword replaces the password hash of a user and ends his other
// sessions: keep (a token hash) is the one he changes it from.
func (s *Store) ChangePassword(ctx context.Context, userID int64, hash, keep string) error {
	if err := found(s.db.ExecContext(ctx, `UPDATE users SET password = ? WHERE id = ?`, hash, userID)); err != nil {
		return err
	}
	return s.DeleteUserSessions(ctx, userID, keep)
}

// DeleteUser removes a user with his jobs and usage (not an admin).
func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	return found(s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ? AND role <> 'admin'`, id))
}

// UserJobs lists all the jobs of a user, hidden ones included.
func (s *Store) UserJobs(ctx context.Context, userID int64) ([]*Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// UsableAccounts returns the enabled accounts a user may use, by priority:
// all those of an admin, the lent ones for a user.
func (s *Store) UsableAccounts(ctx context.Context, userID int64) ([]*Account, error) {
	return s.queryAccounts(ctx,
		`SELECT a.id, a.user_id, a.plugin, a.label, a.priority, a.enabled, a.credentials, a.created_at, a.cleanup, a.max_jobs
		 FROM accounts a JOIN users u ON u.id = ?
		 WHERE a.enabled = 1 AND (
		   (u.role = 'admin' AND a.user_id = u.id) OR
		   (u.role <> 'admin' AND a.id IN (SELECT account_id FROM user_accounts WHERE user_id = u.id)))
		 ORDER BY a.priority, a.id`, userID)
}

// DestinationFor returns where the files of a user go, ErrNotFound if he
// has no destination.
func (s *Store) DestinationFor(ctx context.Context, userID int64) (*Destination, error) {
	return s.scanDest(s.db.QueryRowContext(ctx,
		`SELECT `+prefixed("d.", destCols)+` FROM users u JOIN destinations d ON d.id = u.destination_id WHERE u.id = ?`, userID))
}

func prefixed(p, cols string) string {
	parts := strings.Split(cols, ",")
	for i, c := range parts {
		parts[i] = p + strings.TrimSpace(c)
	}
	return strings.Join(parts, ", ")
}

// Usage periods are local days and months.
func dayKey(t time.Time) string { return t.Format("2006-01-02") }

// AddUsage counts downloaded bytes for the quotas.
func (s *Store) AddUsage(ctx context.Context, userID, bytes int64, t time.Time) error {
	if bytes <= 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO usage (user_id, day, bytes) VALUES (?, ?, ?)
		 ON CONFLICT (user_id, day) DO UPDATE SET bytes = bytes + excluded.bytes`, userID, dayKey(t), bytes)
	return err
}

// Usage returns the bytes downloaded by a user on the day and in the month of t.
func (s *Store) Usage(ctx context.Context, userID int64, t time.Time) (day, month int64, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT coalesce(sum(CASE WHEN day = ? THEN bytes END), 0), coalesce(sum(bytes), 0)
		 FROM usage WHERE user_id = ? AND day LIKE ?`, dayKey(t), userID, t.Format("2006-01")+"-%").Scan(&day, &month)
	return day, month, err
}

// APIToken returns when the token of a user was made, zero when he has none.
func (s *Store) APIToken(ctx context.Context, userID int64) (time.Time, error) {
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT api_token_at FROM users WHERE id = ? AND api_token IS NOT NULL`, userID).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(at, 0), nil
}

// SetAPIToken gives a user the token of this hash, in place of his previous
// one. It returns when it was made.
func (s *Store) SetAPIToken(ctx context.Context, userID int64, hash string) (time.Time, error) {
	t := now()
	err := found(s.db.ExecContext(ctx, `UPDATE users SET api_token = ?, api_token_at = ? WHERE id = ?`, hash, t, userID))
	return time.Unix(t, 0), err
}

// DeleteAPIToken removes the token of a user.
func (s *Store) DeleteAPIToken(ctx context.Context, userID int64) error {
	return found(s.db.ExecContext(ctx, `UPDATE users SET api_token = NULL, api_token_at = 0 WHERE id = ?`, userID))
}

// UserByAPIToken returns the enabled user of a token hash.
func (s *Store) UserByAPIToken(ctx context.Context, hash string) (*User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE api_token = ? AND enabled = 1`, hash))
	if err != nil {
		return nil, err
	}
	return u, s.loadUserAccounts(ctx, map[int64]*User{u.ID: u})
}

// TidyRules gives the cleanup rules of a user, as stored (JSON).
func (s *Store) TidyRules(ctx context.Context, userID int64) (json.RawMessage, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT tidy FROM users WHERE id = ?`, userID).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return json.RawMessage(v), err
}

// SetTidyRules stores the cleanup rules of a user (JSON).
func (s *Store) SetTidyRules(ctx context.Context, userID int64, rules json.RawMessage) error {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET tidy = ? WHERE id = ?`, string(rules), userID)
	return found(res, err)
}

// AlertRules gives the size alerts of a user, as stored (JSON).
func (s *Store) AlertRules(ctx context.Context, userID int64) (json.RawMessage, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT alerts FROM users WHERE id = ?`, userID).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return json.RawMessage(v), err
}

// SetAlertRules stores the size alerts of a user (JSON).
func (s *Store) SetAlertRules(ctx context.Context, userID int64, alerts json.RawMessage) error {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET alerts = ? WHERE id = ?`, string(alerts), userID)
	return found(res, err)
}
