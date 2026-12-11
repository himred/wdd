-- Schema 6: a user has one destination, the admin too; there is no default
-- destination any more. Users that followed the default get it as their own.

UPDATE users SET destination_id = COALESCE(
    (SELECT id FROM destinations WHERE is_default = 1 ORDER BY id LIMIT 1),
    (SELECT min(id) FROM destinations))
 WHERE destination_id IS NULL OR destination_id = 0;

ALTER TABLE destinations DROP COLUMN is_default;
ALTER TABLE pairings DROP COLUMN is_default;
