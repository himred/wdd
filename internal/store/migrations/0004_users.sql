-- Schema 4: users with a password, a destination, debrid accounts, quotas and
-- a rate limit. Debrid accounts and destinations belong to the admin and are
-- lent to the users.

ALTER TABLE users ADD COLUMN password TEXT NOT NULL DEFAULT '';  -- bcrypt hash, '' = no login
ALTER TABLE users ADD COLUMN enabled INTEGER NOT NULL DEFAULT 1;
ALTER TABLE users ADD COLUMN destination_id INTEGER REFERENCES destinations(id) ON DELETE SET NULL; -- NULL = default destination
ALTER TABLE users ADD COLUMN quota_day INTEGER NOT NULL DEFAULT 0;    -- bytes, 0 = unlimited
ALTER TABLE users ADD COLUMN quota_month INTEGER NOT NULL DEFAULT 0;  -- bytes, 0 = unlimited
ALTER TABLE users ADD COLUMN rate_limit INTEGER NOT NULL DEFAULT 0;   -- bytes per second, 0 = none

-- debrid accounts a user may use (the admin uses all of his)
CREATE TABLE user_accounts (
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, account_id)
) WITHOUT ROWID;

-- bytes downloaded per user and local day (YYYY-MM-DD), for the quotas; kept
-- when jobs are removed from the list
CREATE TABLE usage (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    day     TEXT NOT NULL,
    bytes   INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (user_id, day)
) WITHOUT ROWID;
