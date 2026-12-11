-- display preferences of a user (speed unit, theme, bars, history), a JSON
-- object: they follow the account, not the browser
ALTER TABLE users ADD COLUMN prefs TEXT NOT NULL DEFAULT '{}';
