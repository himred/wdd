package store

import "context"

// AccountStates returns the last reading of each account, as saved (JSON).
func (s *Store) AccountStates(ctx context.Context) (map[int64]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT account_id, reading FROM account_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var v string
		if err := rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}

// SetAccountState saves the last reading of an account; an account that no
// longer exists is an error.
func (s *Store) SetAccountState(ctx context.Context, accountID int64, reading string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO account_state (account_id, reading) VALUES (?, ?)
		 ON CONFLICT (account_id) DO UPDATE SET reading = excluded.reading`, accountID, reading)
	return err
}
