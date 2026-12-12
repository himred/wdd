package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

type User struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`

	Enabled       bool    `json:"enabled"`
	HasPassword   bool    `json:"has_password"`
	DestinationID int64   `json:"destination_id"` // 0: none, nothing can be downloaded
	Accounts      []int64 `json:"accounts"`       // debrid accounts lent (users only)
	QuotaDay      int64   `json:"quota_day"`      // bytes, 0: unlimited
	QuotaMonth    int64   `json:"quota_month"`    // bytes, 0: unlimited
	RateLimit     int64   `json:"rate_limit"`     // bytes per second, 0: none
	MaxJobs       int     `json:"max_jobs"`       // jobs running at once, at least 1
	OnExists      string  `json:"on_exists"`      // file already at the destination: refuse, overwrite, rename
	ShowAccounts  bool    `json:"show_accounts"`  // sees the state of his debrid accounts
	// Prefs: display preferences, given to the user himself only
	Prefs map[string]string `json:"-"`

	password string
}

// EnsureAdmin creates the first user (admin) when there is none and returns
// the first admin.
func (s *Store) EnsureAdmin(ctx context.Context, name string) (*User, error) {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO users (name, role, created_at)
		 SELECT ?, 'admin', ? WHERE NOT EXISTS (SELECT 1 FROM users)`, name, now())
	if err != nil {
		return nil, err
	}
	var id int64
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM users WHERE role = 'admin' ORDER BY id LIMIT 1`).Scan(&id); err != nil {
		return nil, err
	}
	return s.User(ctx, id)
}

// Account is a debrid account of a user. Credentials are decrypted only in
// memory and never sent by the API.
type Account struct {
	ID       int64  `json:"id"`
	UserID   int64  `json:"user_id"`
	Plugin   string `json:"plugin"`
	Label    string `json:"label"`
	Priority int    `json:"priority"`
	Enabled  bool   `json:"enabled"`
	// Cleanup removes what the service keeps (history, torrents) after
	// each download done with the account.
	Cleanup bool `json:"cleanup"`
	// MaxJobs bounds the downloads at once with the account, all users
	// together, so the service does not ban it (0: no limit).
	MaxJobs     int               `json:"max_jobs"`
	Credentials map[string]string `json:"-"`
	CreatedAt   time.Time         `json:"created_at"`
}

func credAAD(userID int64, plugin string) string {
	return fmt.Sprintf("account:%d:%s", userID, plugin)
}

// AddAccount stores a debrid account, credentials encrypted.
func (s *Store) AddAccount(ctx context.Context, a *Account) error {
	plain, err := json.Marshal(a.Credentials)
	if err != nil {
		return err
	}
	sealed, err := s.sealer.Seal(plain, credAAD(a.UserID, a.Plugin))
	if err != nil {
		return err
	}
	ts := now()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO accounts (user_id, plugin, label, priority, enabled, cleanup, max_jobs, credentials, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.UserID, a.Plugin, a.Label, a.Priority, a.Enabled, a.Cleanup, max(a.MaxJobs, 0), sealed, ts)
	if err != nil {
		return err
	}
	a.ID, _ = res.LastInsertId()
	a.CreatedAt = time.Unix(ts, 0)
	return nil
}

// Accounts returns the accounts of a user by priority, credentials decrypted.
// onlyEnabled skips disabled accounts.
func (s *Store) Accounts(ctx context.Context, userID int64, onlyEnabled bool) ([]*Account, error) {
	q := `SELECT id, user_id, plugin, label, priority, enabled, credentials, created_at, cleanup, max_jobs
	      FROM accounts WHERE user_id = ?`
	if onlyEnabled {
		q += ` AND enabled = 1`
	}
	q += ` ORDER BY priority, id`
	return s.queryAccounts(ctx, q, userID)
}

func (s *Store) queryAccounts(ctx context.Context, q string, args ...any) ([]*Account, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Account
	for rows.Next() {
		a := &Account{}
		var sealed string
		var created int64
		if err := rows.Scan(&a.ID, &a.UserID, &a.Plugin, &a.Label, &a.Priority, &a.Enabled, &sealed, &created, &a.Cleanup, &a.MaxJobs); err != nil {
			return nil, err
		}
		a.CreatedAt = time.Unix(created, 0)
		plain, err := s.sealer.Open(sealed, credAAD(a.UserID, a.Plugin))
		if err != nil {
			return nil, fmt.Errorf("account %d: %w", a.ID, err)
		}
		if err := json.Unmarshal(plain, &a.Credentials); err != nil {
			return nil, fmt.Errorf("account %d: %w", a.ID, err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Account returns one account, credentials decrypted.
func (s *Store) Account(ctx context.Context, userID, id int64) (*Account, error) {
	accts, err := s.Accounts(ctx, userID, false)
	if err != nil {
		return nil, err
	}
	for _, a := range accts {
		if a.ID == id {
			return a, nil
		}
	}
	return nil, ErrNotFound
}

// UpdateAccount saves the label, state and credentials of an account.
func (s *Store) UpdateAccount(ctx context.Context, a *Account) error {
	plain, err := json.Marshal(a.Credentials)
	if err != nil {
		return err
	}
	sealed, err := s.sealer.Seal(plain, credAAD(a.UserID, a.Plugin))
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE accounts SET label = ?, enabled = ?, cleanup = ?, max_jobs = ?, credentials = ? WHERE id = ? AND user_id = ?`,
		a.Label, a.Enabled, a.Cleanup, max(a.MaxJobs, 0), sealed, a.ID, a.UserID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteAccount removes an account. The jobs keep their history.
func (s *Store) DeleteAccount(ctx context.Context, userID, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM accounts WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// GiveAccountToAll gives an account to every user but the admins, and
// returns how many did not have it yet.
func (s *Store) GiveAccountToAll(ctx context.Context, accountID int64) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO user_accounts (user_id, account_id) SELECT id, ? FROM users WHERE role <> 'admin'`, accountID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// OrderAccounts sets the priorities of a user's accounts: ids in the order
// they are tried. Accounts left out go after, in their current order.
func (s *Store) OrderAccounts(ctx context.Context, userID int64, ids []int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id FROM accounts WHERE user_id = ? ORDER BY priority, id`, userID)
	if err != nil {
		return err
	}
	var all []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		all = append(all, id)
	}
	rows.Close()
	order := make([]int64, 0, len(all))
	placed := map[int64]bool{}
	mine := map[int64]bool{}
	for _, id := range all {
		mine[id] = true
	}
	for _, id := range ids {
		if mine[id] && !placed[id] {
			order, placed[id] = append(order, id), true
		}
	}
	for _, id := range all {
		if !placed[id] {
			order = append(order, id)
		}
	}
	for i, id := range order {
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET priority = ? WHERE id = ?`, i, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// NextPriority is the priority of an account added after the others.
func (s *Store) NextPriority(ctx context.Context, userID int64) (int, error) {
	var p int
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(priority) + 1, 0) FROM accounts WHERE user_id = ?`, userID).Scan(&p)
	return p, err
}

// Destination is where a user's files are written.
type Destination struct {
	ID     int64           `json:"id"`
	UserID int64           `json:"user_id"`
	Name   string          `json:"name"`
	Kind   string          `json:"kind"`
	Config json.RawMessage `json:"config"`
	// MaxJobs and RateLimit bound the jobs of all its users together: jobs
	// at once, bytes per second (0: none).
	MaxJobs   int   `json:"max_jobs"`
	RateLimit int64 `json:"rate_limit"`
	// Unpack: the wdd-client or the local disk extracts the archives
	// received
	Unpack bool `json:"unpack"`
}

// AddDestination stores a destination. It becomes the destination of its
// owner if he has none.
func (s *Store) AddDestination(ctx context.Context, d *Destination) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cfg, err := s.sealConfig(d.Config)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO destinations (user_id, name, kind, config, max_jobs, rate_limit, unpack, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		d.UserID, d.Name, d.Kind, cfg, max(d.MaxJobs, 0), max(d.RateLimit, 0), d.Unpack, now())
	if err != nil {
		return err
	}
	d.ID, _ = res.LastInsertId()
	return tx.Commit()
}

// destSecrets are the fields of a destination config sealed in the database.
var destSecrets = []string{"password", "private_key"}

const destAAD = "destination"

// sealConfig seals the secrets of a destination config.
func (s *Store) sealConfig(cfg json.RawMessage) (string, error) {
	m := map[string]any{}
	if len(cfg) == 0 || json.Unmarshal(cfg, &m) != nil {
		return string(cfg), nil
	}
	sealed := false
	for _, k := range destSecrets {
		v, ok := m[k].(string)
		if !ok || v == "" {
			continue
		}
		enc, err := s.sealer.Seal([]byte(v), destAAD)
		if err != nil {
			return "", err
		}
		m[k], sealed = enc, true
	}
	if !sealed {
		return string(cfg), nil
	}
	b, err := json.Marshal(m)
	return string(b), err
}

// openConfig opens the sealed secrets of a destination config.
func (s *Store) openConfig(cfg string) (json.RawMessage, error) {
	if !strings.Contains(cfg, sealPrefix) {
		return json.RawMessage(cfg), nil
	}
	m := map[string]any{}
	if json.Unmarshal([]byte(cfg), &m) != nil {
		return json.RawMessage(cfg), nil
	}
	for _, k := range destSecrets {
		v, ok := m[k].(string)
		if !ok || !strings.HasPrefix(v, sealPrefix) {
			continue
		}
		plain, err := s.sealer.Open(v, destAAD)
		if err != nil {
			return nil, fmt.Errorf("destination %s: %w", k, err)
		}
		m[k] = string(plain)
	}
	b, err := json.Marshal(m)
	return b, err
}

func (s *Store) scanDest(row interface{ Scan(...any) error }) (*Destination, error) {
	d := &Destination{}
	var cfg string
	err := row.Scan(&d.ID, &d.UserID, &d.Name, &d.Kind, &cfg, &d.MaxJobs, &d.RateLimit, &d.Unpack)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if d.Config, err = s.openConfig(cfg); err != nil {
		return nil, err
	}
	return d, nil
}

const destCols = `id, user_id, name, kind, config, max_jobs, rate_limit, unpack`

// Destination returns one destination.
func (s *Store) Destination(ctx context.Context, id int64) (*Destination, error) {
	return s.scanDest(s.db.QueryRowContext(ctx, `SELECT `+destCols+` FROM destinations WHERE id = ?`, id))
}

// Destinations lists the destinations of a user.
func (s *Store) Destinations(ctx context.Context, userID int64) ([]*Destination, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+destCols+` FROM destinations WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Destination
	for rows.Next() {
		d, err := s.scanDest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
