-- Schema 7: each user has his number of jobs running at once, the admin too.

ALTER TABLE users ADD COLUMN max_jobs INTEGER NOT NULL DEFAULT 1;
