-- Schema 13: cleanup, remove everything the debrid service keeps (history
-- of the links, torrents) after each download done with the account.
ALTER TABLE accounts ADD COLUMN cleanup INTEGER NOT NULL DEFAULT 0;
