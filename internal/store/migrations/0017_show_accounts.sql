-- whether a user sees the state of his debrid accounts (the pills of the top bar)
ALTER TABLE users ADD COLUMN show_accounts INTEGER NOT NULL DEFAULT 0;
