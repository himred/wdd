-- Schema 10: what to do with a file already at the destination: refuse the
-- download, overwrite the file, or save the new one under a free name.
ALTER TABLE users ADD COLUMN on_exists TEXT NOT NULL DEFAULT 'refuse'
    CHECK (on_exists IN ('refuse', 'overwrite', 'rename'));
