-- Schema 28: a wdd-client destination can extract the archives it receives
-- (zip, rar, 7z), off unless the admin turns it on.
ALTER TABLE destinations ADD COLUMN unpack INTEGER NOT NULL DEFAULT 0;
