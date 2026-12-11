-- Schema 12: torrents, downloaded by a debrid service.
-- remote_id: id of the torrent at the debrid service (job of a magnet link).
-- pinned: the link comes from a torrent of account_id, and only that account
-- can unrestrict it.
ALTER TABLE jobs ADD COLUMN remote_id TEXT;
ALTER TABLE jobs ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0;
