-- Schema 27: the last reading of each debrid account (plan, expiry, quotas,
-- error), kept so that a restart does not read every account again. The
-- reading is JSON, written by the daemon; it goes with its account.
CREATE TABLE account_state (
    account_id INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    reading    TEXT NOT NULL
);
