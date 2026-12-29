CREATE TABLE automation_judgments (
    call_id TEXT PRIMARY KEY,
    occurrence TEXT NOT NULL REFERENCES automation_occurrences(id),
    purpose TEXT NOT NULL,
    facts TEXT NOT NULL,
    number INTEGER NOT NULL CHECK(number BETWEEN 1 AND 3),
    reserved_at INTEGER NOT NULL,
    ledger TEXT UNIQUE,
    late_usage INTEGER CHECK(late_usage IS NULL OR (late_usage >= 0 AND ledger IS NOT NULL)),
    review_authority TEXT,
    reviewer TEXT,
    completed INTEGER NOT NULL DEFAULT 0 CHECK(completed IN (0,1)),
    measured INTEGER NOT NULL DEFAULT 0 CHECK(measured IN (0,1)),
    UNIQUE(occurrence, purpose, facts, number),
    CHECK ((reviewer IS NULL) = (review_authority IS NULL)),
    CHECK (reviewer IS NULL OR ledger IS NULL)
) STRICT;

CREATE UNIQUE INDEX automation_one_call ON automation_judgments(occurrence) WHERE completed=0;
CREATE INDEX automation_active_review ON automation_judgments(call_id) WHERE reviewer IS NOT NULL AND completed=0;
