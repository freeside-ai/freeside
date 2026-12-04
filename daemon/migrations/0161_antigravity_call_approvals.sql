-- Antigravity call approvals (issue #3946).
--
-- antigravity_call_approvals holds the owner's standing approval on an
-- Antigravity enrollment: one row per sign-in generation it was given at,
-- with the time it was given and, once a re-sign-in or the operator's
-- withdraw command ends it, the time it ended. An enrollment generation
-- with no row has no approval, and each Antigravity call no person starts
-- refuses on it.
--
-- antigravity_call_approval_kinds holds the kinds of call one approval
-- names, one row each. domain.AntigravityCallKind is validated in Go on
-- write and on every read, so the column carries no CHECK list
-- (devlog/2026-11-07-1113-enum-columns-go-validation.md), and a later phase
-- adds kinds with no rebuild.
--
-- Plain creates, with no rebuild. Both tables are daemon-internal: never
-- synchronized.
CREATE TABLE antigravity_call_approvals (
    enrollment_id      TEXT    NOT NULL CHECK (enrollment_id <> ''),
    generation_ordinal INTEGER NOT NULL CHECK (generation_ordinal >= 1),
    approved_at        TEXT    NOT NULL CHECK (approved_at <> ''),
    withdrawn_at       TEXT             CHECK (withdrawn_at <> ''),
    PRIMARY KEY (enrollment_id, generation_ordinal),
    FOREIGN KEY (enrollment_id, generation_ordinal)
        REFERENCES client_enrollment_generations (enrollment_id, ordinal)
) STRICT;

CREATE TABLE antigravity_call_approval_kinds (
    enrollment_id      TEXT    NOT NULL,
    generation_ordinal INTEGER NOT NULL,
    kind               TEXT    NOT NULL CHECK (kind <> ''),
    PRIMARY KEY (enrollment_id, generation_ordinal, kind),
    FOREIGN KEY (enrollment_id, generation_ordinal)
        REFERENCES antigravity_call_approvals (enrollment_id, generation_ordinal)
) STRICT;
