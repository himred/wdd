-- limits of a destination, all its users together (0: none): jobs at once
-- and bytes per second; a pairing carries those of the destination it makes
ALTER TABLE destinations ADD COLUMN max_jobs INTEGER NOT NULL DEFAULT 0;
ALTER TABLE destinations ADD COLUMN rate_limit INTEGER NOT NULL DEFAULT 0;
ALTER TABLE pairings ADD COLUMN max_jobs INTEGER NOT NULL DEFAULT 0;
ALTER TABLE pairings ADD COLUMN rate_limit INTEGER NOT NULL DEFAULT 0;
