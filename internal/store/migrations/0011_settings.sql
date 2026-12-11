-- Schema 11: settings of the service, one value per key (the AI renaming).
CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
) WITHOUT ROWID;
