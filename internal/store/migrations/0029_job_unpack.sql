-- Schema 29: what a wdd-client does with the archive a job wrote: waiting,
-- running, done or failed (with why), empty when nothing.
ALTER TABLE jobs ADD COLUMN unpack TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN unpack_error TEXT NOT NULL DEFAULT '';
