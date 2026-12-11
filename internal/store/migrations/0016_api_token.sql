-- token of a user for adding downloads from elsewhere: its hash only, and
-- when it was made (0: none)
ALTER TABLE users ADD COLUMN api_token TEXT;
ALTER TABLE users ADD COLUMN api_token_at INTEGER NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX users_api_token ON users (api_token) WHERE api_token IS NOT NULL;
