-- a job waiting for a debrid account at its limit asks only those accounts
-- (ids, comma separated) until one of them answers
ALTER TABLE jobs ADD COLUMN only_accounts TEXT NOT NULL DEFAULT '';
