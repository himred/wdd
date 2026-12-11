-- Pairing codes no longer expire: a code waits for its client until it is
-- used or the admin deletes it, which the interface shows as a pending client.
CREATE TABLE pairings_new (
    id         INTEGER PRIMARY KEY,
    code_hash  TEXT NOT NULL UNIQUE,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    max_jobs   INTEGER NOT NULL DEFAULT 0,
    rate_limit INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL
);
INSERT INTO pairings_new (code_hash, user_id, name, max_jobs, rate_limit, created_at)
    SELECT code_hash, user_id, name, max_jobs, rate_limit, expires_at - 900
    FROM pairings WHERE expires_at > CAST(strftime('%s', 'now') AS INTEGER);
DROP TABLE pairings;
ALTER TABLE pairings_new RENAME TO pairings;
