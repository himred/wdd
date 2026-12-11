-- A job can be paused by its user: state paused, out of the queue until he
-- resumes it, its partial file kept. The check of the states is rebuilt
-- with the table.
CREATE TABLE jobs_new (
    id             INTEGER PRIMARY KEY,
    user_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    url            TEXT NOT NULL,
    state          TEXT NOT NULL DEFAULT 'queued' CHECK (state IN
                   ('queued', 'paused', 'unrestricting', 'transferring', 'postprocessing', 'done', 'failed', 'canceled')),
    plugin         TEXT,
    account_id     INTEGER REFERENCES accounts(id) ON DELETE SET NULL,
    destination_id INTEGER REFERENCES destinations(id) ON DELETE SET NULL,
    name           TEXT,
    size           INTEGER,
    direct_url     TEXT,
    dest_path      TEXT,
    bytes_done     INTEGER NOT NULL DEFAULT 0,
    attempts       INTEGER NOT NULL DEFAULT 0,
    error_kind     TEXT,
    error_msg      TEXT,
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL,
    started_at     INTEGER,
    finished_at    INTEGER,
    retry_at       INTEGER,
    hidden         INTEGER NOT NULL DEFAULT 0,
    remote_id      TEXT,
    pinned         INTEGER NOT NULL DEFAULT 0,
    avg_speed      INTEGER NOT NULL DEFAULT 0,
    only_accounts  TEXT NOT NULL DEFAULT ''
);
INSERT INTO jobs_new (id, user_id, url, state, plugin, account_id, destination_id, name, size, direct_url,
                      dest_path, bytes_done, attempts, error_kind, error_msg, created_at, updated_at,
                      started_at, finished_at, retry_at, hidden, remote_id, pinned, avg_speed, only_accounts)
    SELECT id, user_id, url, state, plugin, account_id, destination_id, name, size, direct_url,
           dest_path, bytes_done, attempts, error_kind, error_msg, created_at, updated_at,
           started_at, finished_at, retry_at, hidden, remote_id, pinned, avg_speed, only_accounts
    FROM jobs;
DROP TABLE jobs;
ALTER TABLE jobs_new RENAME TO jobs;
CREATE INDEX jobs_state ON jobs(state, id);
CREATE INDEX jobs_user ON jobs(user_id, id);
