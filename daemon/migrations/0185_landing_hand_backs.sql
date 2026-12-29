CREATE TABLE external_hand_back_labels (
    publication TEXT PRIMARY KEY REFERENCES outbox(idempotency_key),
    label TEXT NOT NULL CHECK (label <> ''),
    event_id TEXT NOT NULL CHECK (event_id <> '')
) STRICT;

CREATE TABLE landing_hand_backs (
    id TEXT PRIMARY KEY,
    body TEXT NOT NULL,
    occurrence TEXT NOT NULL UNIQUE REFERENCES automation_occurrences(id)
) STRICT;

CREATE TABLE landing_confirmations (
    id TEXT PRIMARY KEY,
    body TEXT NOT NULL,
    decision TEXT NOT NULL UNIQUE REFERENCES landing_hand_backs(id)
) STRICT;

CREATE TABLE landing_consumptions (
    confirmation TEXT PRIMARY KEY REFERENCES landing_confirmations(id),
    publication TEXT NOT NULL UNIQUE
) STRICT;

CREATE TABLE landing_repair_returns (
    decision TEXT PRIMARY KEY REFERENCES landing_hand_backs(id),
    head TEXT NOT NULL,
    generation INTEGER NOT NULL
) STRICT;

CREATE TABLE landing_repair_slots (
    repository INTEGER NOT NULL,
    pr INTEGER NOT NULL,
    occurrence TEXT UNIQUE REFERENCES automation_occurrences(id),
    push TEXT UNIQUE REFERENCES automation_attempts(id),
    removal TEXT UNIQUE,
    parked INTEGER NOT NULL DEFAULT 0 CHECK (parked IN (0,1)),
    release_head TEXT,
    generation INTEGER,
    pending_head TEXT,
    pending_generation INTEGER,
    PRIMARY KEY(repository,pr)
) STRICT;
