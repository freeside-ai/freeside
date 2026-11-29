-- The policy approval of a follow-up filing (issue #3198, plan §5.17).
--
-- When gates.follow_up_filing resolves off in a run's resolved policy and the
-- project's trust profile accepts the repository's audited issues workflow set,
-- a new follow_up_filing proposal gets no effect_proposal card. After the
-- follow-up filer rechecks the issues set at the default-branch tip and finds
-- it accepted, it records this row in place of a human decision and files the
-- issue. It is a separate table because each effect kind's policy approval has
-- its own binding and gate (as 0141_issue_comment_policy_approvals.sql is for
-- issue comments).
--
-- One row per instance, written once (the store refuses a second binding).
-- proposal_digest is the instance's content digest and policy_digest the
-- digest of the run's resolved policy the gate was read from; the store
-- re-derives both from the instance and the run on every read and refuses a
-- row that disagrees, so the columns only record what was approved. The
-- table only guarantees shape. This is a plain create with no rebuild, and
-- nothing references the table. Daemon-internal: never synchronized.
CREATE TABLE follow_up_filing_policy_approvals (
    instance_id     TEXT NOT NULL PRIMARY KEY REFERENCES effect_proposal_instances (instance_id),
    proposal_digest TEXT NOT NULL CHECK (proposal_digest <> ''),
    policy_digest   TEXT NOT NULL CHECK (policy_digest <> ''),
    approved_at     TEXT NOT NULL CHECK (approved_at <> '')
) STRICT;
