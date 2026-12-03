-- A generation may record no store manifest digest (issue #3943). A sign-in
-- the Antigravity CLI holds (auth method cli_held) is never read by the
-- daemon, so its generations have no digest to record, while every other
-- method's still must; EnrollmentGeneration's binding check holds that rule
-- per method. SQLite can't drop NOT NULL from a column, so
-- client_enrollment_generations is rebuilt with store_manifest_digest
-- nullable and still never empty. Every other column, CHECK, the parent
-- reference to client_enrollments, and the primary key are as 0120 created
-- them; the table has no index or trigger.
--
-- generation_integrity_marks references this table, so the rows are copied
-- to a hold table and re-inserted after the DROP, as 0139 does: the DROP
-- leaves deferred foreign-key violations that only the parent insert
-- resolves. Every row is kept unchanged, its digest included.
PRAGMA defer_foreign_keys = ON;

CREATE TABLE client_enrollment_generations_hold (
    enrollment_id         TEXT    NOT NULL,
    ordinal               INTEGER NOT NULL,
    auth_store_volume     TEXT    NOT NULL,
    store_manifest_digest TEXT    NOT NULL,
    lease_fence           INTEGER NOT NULL,
    account_binding       TEXT    NOT NULL,
    token_expiry          TEXT,
    recorded_at           TEXT    NOT NULL,
    body                  TEXT    NOT NULL
) STRICT;

INSERT INTO client_enrollment_generations_hold
    (enrollment_id, ordinal, auth_store_volume, store_manifest_digest, lease_fence,
     account_binding, token_expiry, recorded_at, body)
SELECT enrollment_id, ordinal, auth_store_volume, store_manifest_digest, lease_fence,
       account_binding, token_expiry, recorded_at, body
FROM client_enrollment_generations;

DROP TABLE client_enrollment_generations;

CREATE TABLE client_enrollment_generations (
    enrollment_id         TEXT    NOT NULL REFERENCES client_enrollments (id),
    ordinal               INTEGER NOT NULL CHECK (ordinal >= 1),
    auth_store_volume     TEXT    NOT NULL CHECK (auth_store_volume <> ''),
    store_manifest_digest TEXT    CHECK (store_manifest_digest IS NULL OR store_manifest_digest <> ''),
    lease_fence           INTEGER NOT NULL CHECK (lease_fence >= 1),
    account_binding       TEXT    NOT NULL CHECK (account_binding <> ''),
    token_expiry          TEXT,
    recorded_at           TEXT    NOT NULL CHECK (recorded_at <> ''),
    body                  TEXT    NOT NULL,
    PRIMARY KEY (enrollment_id, ordinal)
) STRICT;

INSERT INTO client_enrollment_generations
    (enrollment_id, ordinal, auth_store_volume, store_manifest_digest, lease_fence,
     account_binding, token_expiry, recorded_at, body)
SELECT enrollment_id, ordinal, auth_store_volume, store_manifest_digest, lease_fence,
       account_binding, token_expiry, recorded_at, body
FROM client_enrollment_generations_hold;

DROP TABLE client_enrollment_generations_hold;
