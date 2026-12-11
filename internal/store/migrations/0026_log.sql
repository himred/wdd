-- Schema 26: the log of the daemon kept in the database. Each line it writes
-- (connections of the clients, files deleted, jobs, logins...) is a row,
-- tied when it can be to a destination, a user and a job. Times are Unix
-- seconds; rows of the same second keep their order by id.
-- No foreign keys: a row outlives what it names (the text keeps the names),
-- and a rebuild of jobs or users must not touch it.

CREATE TABLE log (
    id             INTEGER PRIMARY KEY,
    at             INTEGER NOT NULL,
    level          TEXT NOT NULL DEFAULT 'info' CHECK (level IN ('info', 'warn', 'error')),
    kind           TEXT NOT NULL,
    user_id        INTEGER,
    destination_id INTEGER,
    job_id         INTEGER,
    message        TEXT NOT NULL
);
CREATE INDEX log_at ON log(at, id);
CREATE INDEX log_dest ON log(destination_id, at, id);
CREATE INDEX log_user ON log(user_id, at, id);
