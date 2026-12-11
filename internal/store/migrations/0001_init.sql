-- Schema 1: users, debrid accounts, destinations, jobs.
-- Times are Unix seconds. A job in a final state (done, failed, canceled) is
-- the download history.

CREATE TABLE users (
    id         INTEGER PRIMARY KEY,
    name       TEXT NOT NULL UNIQUE,
    role       TEXT NOT NULL DEFAULT 'user' CHECK (role IN ('admin', 'user')),
    created_at INTEGER NOT NULL
);

-- credentials: JSON sealed with the instance key (see secret.go)
CREATE TABLE accounts (
    id          INTEGER PRIMARY KEY,
    user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    plugin      TEXT NOT NULL,
    label       TEXT NOT NULL DEFAULT '',
    priority    INTEGER NOT NULL DEFAULT 0,
    enabled     INTEGER NOT NULL DEFAULT 1,
    credentials TEXT NOT NULL,
    created_at  INTEGER NOT NULL
);
CREATE INDEX accounts_user ON accounts(user_id, priority);

-- config: JSON, depends on kind (sftp: host, port, user, key, dir)
CREATE TABLE destinations (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    kind       TEXT NOT NULL,
    config     TEXT NOT NULL,
    is_default INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    UNIQUE (user_id, name)
);

CREATE TABLE jobs (
    id             INTEGER PRIMARY KEY,
    user_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    url            TEXT NOT NULL,
    state          TEXT NOT NULL DEFAULT 'queued' CHECK (state IN
                   ('queued', 'unrestricting', 'transferring', 'postprocessing', 'done', 'failed', 'canceled')),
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
    finished_at    INTEGER
);
CREATE INDEX jobs_state ON jobs(state, id);
CREATE INDEX jobs_user ON jobs(user_id, id);
