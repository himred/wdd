-- downloads at once with a debrid account, all users together (0: no limit)
ALTER TABLE accounts ADD COLUMN max_jobs INTEGER NOT NULL DEFAULT 0;
