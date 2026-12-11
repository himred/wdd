-- Pairing codes of the wdd-clients: shown once in the interface, stored as a
-- hash, single use, short lived.
CREATE TABLE pairings (
    code_hash  TEXT PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    is_default INTEGER NOT NULL DEFAULT 0,
    expires_at INTEGER NOT NULL
);
