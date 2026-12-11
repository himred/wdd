-- favorites of a user: one per line, GROUP:NAME:URL
ALTER TABLE users ADD COLUMN favorites TEXT NOT NULL DEFAULT '';
