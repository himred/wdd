package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Pairing is a pending wdd-client pairing: a code given and not used yet.
type Pairing struct {
	ID     int64  `json:"id"`
	UserID int64  `json:"-"`
	Name   string `json:"name"`
	// limits of the destination made by the pairing
	MaxJobs   int       `json:"max_jobs"`
	RateLimit int64     `json:"rate_limit"`
	CreatedAt time.Time `json:"created_at"`
}

// AddPairing records a pairing code (its hash), valid until it is used or
// deleted.
func (s *Store) AddPairing(ctx context.Context, codeHash string, p *Pairing) error {
	t := now()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO pairings (code_hash, user_id, name, max_jobs, rate_limit, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		codeHash, p.UserID, p.Name, p.MaxJobs, p.RateLimit, t)
	if err != nil {
		return err
	}
	p.ID, err = res.LastInsertId()
	p.CreatedAt = time.Unix(t, 0)
	return err
}

// TakePairing consumes a pairing code.
func (s *Store) TakePairing(ctx context.Context, codeHash string) (*Pairing, error) {
	p := &Pairing{}
	var created int64
	err := s.db.QueryRowContext(ctx,
		`DELETE FROM pairings WHERE code_hash = ? RETURNING id, user_id, name, max_jobs, rate_limit, created_at`,
		codeHash).Scan(&p.ID, &p.UserID, &p.Name, &p.MaxJobs, &p.RateLimit, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	p.CreatedAt = time.Unix(created, 0)
	return p, err
}

// Pairings lists the pending pairings, oldest first.
func (s *Store) Pairings(ctx context.Context) ([]*Pairing, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, user_id, name, max_jobs, rate_limit, created_at FROM pairings ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Pairing{}
	for rows.Next() {
		p := &Pairing{}
		var created int64
		if err := rows.Scan(&p.ID, &p.UserID, &p.Name, &p.MaxJobs, &p.RateLimit, &created); err != nil {
			return nil, err
		}
		p.CreatedAt = time.Unix(created, 0)
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeletePairing drops a pending pairing: its code no longer pairs anything.
func (s *Store) DeletePairing(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM pairings WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// PairingNameFree reports whether no pending pairing has that name.
func (s *Store) PairingNameFree(ctx context.Context, userID int64, name string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pairings WHERE user_id = ? AND name = ?`, userID, name).Scan(&n)
	return n == 0, err
}

// DestinationsByKind lists the destinations of a kind, all users together.
func (s *Store) DestinationsByKind(ctx context.Context, kind string) ([]*Destination, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+destCols+` FROM destinations WHERE kind = ? ORDER BY id`, kind)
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

// DestinationNameFree reports whether a user has no destination of that name.
func (s *Store) DestinationNameFree(ctx context.Context, userID int64, name string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM destinations WHERE user_id = ? AND name = ?`, userID, name).Scan(&n)
	return n == 0, err
}

// SetDestinationLimits changes the limits of a destination of a user.
func (s *Store) SetDestinationLimits(ctx context.Context, userID, id int64, maxJobs int, rate int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE destinations SET max_jobs = ?, rate_limit = ? WHERE user_id = ? AND id = ?`,
		max(maxJobs, 0), max(rate, 0), userID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetDestinationUnpack turns on or off the extraction of the archives by
// the client of a destination of a user.
func (s *Store) SetDestinationUnpack(ctx context.Context, userID, id int64, on bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE destinations SET unpack = ? WHERE user_id = ? AND id = ?`, on, userID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteDestination removes a destination of a user. Its jobs keep their
// history; the users it served are left without a destination.
func (s *Store) DeleteDestination(ctx context.Context, userID, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM destinations WHERE user_id = ? AND id = ?`, userID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// EnsureDirect adds the destination of kind "direct" (the browser of the
// user) to the destinations of the admin, if missing.
func (s *Store) EnsureDirect(ctx context.Context, adminID int64, name string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO destinations (user_id, name, kind, config, created_at)
		 SELECT ?, ?, 'direct', '{}', ? WHERE NOT EXISTS (SELECT 1 FROM destinations WHERE kind = 'direct')`,
		adminID, name, now())
	return err
}
