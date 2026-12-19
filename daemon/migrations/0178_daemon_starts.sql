CREATE TABLE daemon_starts (
    id                  INTEGER PRIMARY KEY,
    process_started_at  TEXT NOT NULL UNIQUE,
    build               TEXT NOT NULL CHECK (build <> ''),
    clean_stopped_at    TEXT
) STRICT;
