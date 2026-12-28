CREATE TABLE landing_steps (
    id TEXT PRIMARY KEY,
    body TEXT NOT NULL,
    attempt TEXT NOT NULL UNIQUE REFERENCES automation_attempts(id)
) STRICT;

CREATE TABLE landing_merges (
    id TEXT PRIMARY KEY,
    body TEXT NOT NULL
) STRICT;

CREATE UNIQUE INDEX landing_merge_pull ON landing_merges (
    json_extract(body,'$.pull.repository_id'), json_extract(body,'$.pull.pr_number')
);

CREATE TABLE work_unit_landing_proofs (
    id TEXT PRIMARY KEY,
    body TEXT NOT NULL,
    unit_id TEXT NOT NULL REFERENCES work_unit_declarations(unit_id),
    occurrence TEXT NOT NULL REFERENCES automation_occurrences(id),
    merge_id TEXT REFERENCES landing_merges(id),
    merge_attempt TEXT UNIQUE REFERENCES automation_attempts(id),
    UNIQUE(unit_id, occurrence, merge_id)
) STRICT;
