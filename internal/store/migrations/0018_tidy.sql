-- cleanup rules of a user for his destination (JSON list of
-- {days, action, folder})
ALTER TABLE users ADD COLUMN tidy TEXT NOT NULL DEFAULT '[]';
