CREATE TABLE project_cordoned_modes (
    project_id TEXT NOT NULL PRIMARY KEY CHECK (project_id <> ''),
    moved_at   TEXT CHECK (moved_at IS NULL OR moved_at <> ''),
    waiting_on TEXT NOT NULL,
    CHECK ((moved_at IS NULL) = (waiting_on <> ''))
) STRICT;
