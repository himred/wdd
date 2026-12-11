-- average rate of the last transfer of a done job, bytes per second
ALTER TABLE jobs ADD COLUMN avg_speed INTEGER NOT NULL DEFAULT 0;
