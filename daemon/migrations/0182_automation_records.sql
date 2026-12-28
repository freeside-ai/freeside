CREATE TABLE automation_controls (
    id TEXT PRIMARY KEY,
    body TEXT NOT NULL,
    project TEXT NOT NULL,
    repository INTEGER NOT NULL,
    generation INTEGER NOT NULL,
    role TEXT NOT NULL,
    revision INTEGER NOT NULL,
    UNIQUE(project, role, revision)
) STRICT;

CREATE INDEX automation_holder ON automation_controls(repository, role, generation, revision);

CREATE TABLE automation_grants (
    id TEXT PRIMARY KEY,
    body TEXT NOT NULL
) STRICT;

CREATE TABLE automation_snapshots (
    id TEXT PRIMARY KEY,
    body TEXT NOT NULL,
    project TEXT NOT NULL,
    repository INTEGER NOT NULL,
    role TEXT NOT NULL,
    revision INTEGER NOT NULL,
    UNIQUE(project, role, revision)
) STRICT;

CREATE TABLE automation_revocations (
    subject TEXT PRIMARY KEY,
    evidence TEXT NOT NULL,
    revoked_at TEXT NOT NULL
) STRICT;

CREATE TABLE automation_events (
    id TEXT PRIMARY KEY,
    body TEXT NOT NULL,
    project TEXT NOT NULL,
    repository INTEGER NOT NULL,
    role TEXT NOT NULL,
    event_id TEXT NOT NULL,
    pr INTEGER NOT NULL,
    position INTEGER NOT NULL,
    merge_commit TEXT,
    UNIQUE(project, repository, role, event_id)
) STRICT;

CREATE TABLE automation_progress (
    id TEXT PRIMARY KEY,
    body TEXT NOT NULL,
    project TEXT NOT NULL,
    repository INTEGER NOT NULL,
    role TEXT NOT NULL,
    revision INTEGER NOT NULL,
    UNIQUE(project, repository, role, revision)
) STRICT;

CREATE TABLE automation_occurrences (
    id TEXT PRIMARY KEY,
    episode TEXT NOT NULL UNIQUE,
    event TEXT NOT NULL UNIQUE REFERENCES automation_events(id),
    snapshot TEXT NOT NULL REFERENCES automation_snapshots(id),
    landing TEXT,
    cleanup TEXT,
    CHECK ((landing IS NULL) <> (cleanup IS NULL))
) STRICT;

CREATE TABLE automation_transitions (
    id TEXT PRIMARY KEY,
    body TEXT NOT NULL,
    occurrence TEXT NOT NULL REFERENCES automation_occurrences(id),
    sequence INTEGER NOT NULL,
    UNIQUE(occurrence, sequence)
) STRICT;

CREATE TABLE automation_advice (
    id TEXT PRIMARY KEY,
    call_id TEXT NOT NULL UNIQUE,
    body TEXT NOT NULL,
    occurrence TEXT NOT NULL REFERENCES automation_occurrences(id)
) STRICT;

CREATE TABLE automation_holds (
    id TEXT PRIMARY KEY,
    body TEXT NOT NULL,
    project TEXT NOT NULL,
    repository INTEGER NOT NULL,
    role TEXT NOT NULL
) STRICT;

CREATE TABLE automation_dismissals (
    notice TEXT PRIMARY KEY REFERENCES automation_holds(id)
) STRICT;

CREATE TABLE automation_effects (
    id TEXT PRIMARY KEY,
    obligation TEXT NOT NULL,
    body TEXT NOT NULL,
    UNIQUE(obligation, id)
) STRICT;

CREATE TABLE automation_obligations (
    id TEXT PRIMARY KEY,
    payload TEXT NOT NULL,
    occurrence TEXT NOT NULL REFERENCES automation_occurrences(id),
    action TEXT NOT NULL,
    host TEXT,
    checkout TEXT,
    FOREIGN KEY(id, payload) REFERENCES automation_effects(obligation, id)
) STRICT;

CREATE UNIQUE INDEX automation_shared_target ON automation_obligations(id) WHERE host IS NULL;
CREATE UNIQUE INDEX automation_host_target ON automation_obligations(occurrence, action, host, checkout) WHERE host IS NOT NULL;

CREATE TABLE automation_attempts (
    id TEXT PRIMARY KEY,
    body TEXT NOT NULL,
    obligation TEXT NOT NULL REFERENCES automation_obligations(id),
    payload TEXT NOT NULL,
    grant_id TEXT NOT NULL REFERENCES automation_grants(id),
    number INTEGER NOT NULL,
    cost INTEGER NOT NULL,
    epoch INTEGER NOT NULL,
    fence INTEGER NOT NULL,
    UNIQUE(obligation, number),
    FOREIGN KEY(obligation, payload) REFERENCES automation_effects(obligation, id)
) STRICT;

CREATE INDEX automation_capacity ON automation_attempts(grant_id);
CREATE TABLE automation_receipts (
    id TEXT PRIMARY KEY,
    body TEXT NOT NULL,
    attempt TEXT NOT NULL REFERENCES automation_attempts(id),
    UNIQUE(attempt)
) STRICT;
