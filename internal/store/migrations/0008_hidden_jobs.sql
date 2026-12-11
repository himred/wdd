-- Schema 8: a finished job taken off the list stays in the database, hidden.

ALTER TABLE jobs ADD COLUMN hidden INTEGER NOT NULL DEFAULT 0;
