PRAGMA defer_foreign_keys = ON;

CREATE TABLE task_lifecycle_facts_hold (
    task_id TEXT NOT NULL,
    ordinal INTEGER NOT NULL,
    kind TEXT NOT NULL,
    run_id TEXT NOT NULL,
    campaign_id TEXT,
    binding_unit_id TEXT,
    source_id TEXT NOT NULL,
    recorded_at TEXT NOT NULL
) STRICT;

INSERT INTO task_lifecycle_facts_hold
    (task_id, ordinal, kind, run_id, campaign_id, binding_unit_id, source_id, recorded_at)
SELECT task_id, ordinal, kind, run_id, campaign_id, binding_unit_id, source_id, recorded_at
FROM task_lifecycle_facts;

DROP TABLE task_lifecycle_facts;

CREATE TABLE task_lifecycle_facts (
    task_id TEXT NOT NULL REFERENCES tasks(id),
    ordinal INTEGER NOT NULL CHECK (ordinal >= 1),
    kind TEXT NOT NULL CHECK (kind <> ''),
    run_id TEXT NOT NULL,
    campaign_id TEXT,
    binding_unit_id TEXT,
    source_id TEXT NOT NULL,
    recorded_at TEXT NOT NULL,
    PRIMARY KEY (task_id, ordinal),
    UNIQUE (task_id, source_id)
) STRICT;

INSERT INTO task_lifecycle_facts
    (task_id, ordinal, kind, run_id, campaign_id, binding_unit_id, source_id, recorded_at)
SELECT task_id, ordinal, kind, run_id, campaign_id, binding_unit_id, source_id, recorded_at
FROM task_lifecycle_facts_hold;

DROP TABLE task_lifecycle_facts_hold;
