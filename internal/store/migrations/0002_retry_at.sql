-- A requeued job waits until retry_at (Unix seconds) before being claimed again.
ALTER TABLE jobs ADD COLUMN retry_at INTEGER;
