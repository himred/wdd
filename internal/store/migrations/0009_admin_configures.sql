-- Schema 9: the admin configures, he does not download. His jobs go, and he
-- has no destination of his own.
DELETE FROM jobs WHERE user_id IN (SELECT id FROM users WHERE role = 'admin');
UPDATE users SET destination_id = NULL WHERE role = 'admin';
