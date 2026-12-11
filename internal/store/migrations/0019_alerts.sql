-- size alerts of a user on his destination (JSON list of {folder, limit})
ALTER TABLE users ADD COLUMN alerts TEXT NOT NULL DEFAULT '[]';
