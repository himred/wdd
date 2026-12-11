package store

import (
	"context"
	"database/sql"
	"errors"
)

// Setting returns the value of a setting, "" when it was never set.
func (s *Store) Setting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetSetting writes a setting.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`,
		key, value)
	return err
}

// SecretSetting returns a setting kept encrypted (an API key), "" when it
// was never set.
func (s *Store) SecretSetting(ctx context.Context, key string) (string, error) {
	v, err := s.Setting(ctx, key)
	if err != nil || v == "" {
		return "", err
	}
	plain, err := s.sealer.Open(v, "setting|"+key)
	return string(plain), err
}

// SetSecretSetting writes a setting encrypted; "" removes it.
func (s *Store) SetSecretSetting(ctx context.Context, key, value string) error {
	if value == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, key)
		return err
	}
	sealed, err := s.sealer.Seal([]byte(value), "setting|"+key)
	if err != nil {
		return err
	}
	return s.SetSetting(ctx, key, sealed)
}
