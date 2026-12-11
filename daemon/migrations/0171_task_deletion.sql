CREATE TABLE intake_occurrences_rebuilt (
    repository_id        INTEGER NOT NULL CHECK (repository_id > 0),
    issue_number         INTEGER NOT NULL CHECK (issue_number > 0),
    label                TEXT NOT NULL CHECK (label <> ''),
    ordinal              INTEGER NOT NULL CHECK (ordinal >= 1),
    repo                 TEXT NOT NULL CHECK (repo <> ''),
    state                TEXT NOT NULL CHECK (state IN ('present', 'absent', 'closed', 'released')),
    admission_key        TEXT REFERENCES effect_proposal_instances (admission_key),
    proposal_instance_id TEXT REFERENCES effect_proposal_instances (instance_id),
    work_unit_id         TEXT REFERENCES work_unit_declarations (unit_id),
    policy_artifact_id   TEXT,
    refusal_reason       TEXT CHECK (
        refusal_reason IS NULL
        OR refusal_reason IN ('wip_cap_exhausted', 'mode_not_authorized',
                              'subject_input_missing', 'subject_input_stale')
    ),
    supersession_reason  TEXT CHECK (
        supersession_reason IS NULL
        OR supersession_reason IN ('label_removed', 'issue_closed', 'task_deleted')
    ),
    body                 TEXT NOT NULL CHECK (body <> ''),
    PRIMARY KEY (repository_id, issue_number, label, ordinal),
    CHECK (
        (admission_key IS NULL AND proposal_instance_id IS NULL
            AND work_unit_id IS NULL AND policy_artifact_id IS NULL)
        OR (admission_key IS NOT NULL AND proposal_instance_id IS NOT NULL
            AND work_unit_id IS NOT NULL AND policy_artifact_id IS NOT NULL)
    ),
    CHECK (refusal_reason IS NULL OR admission_key IS NOT NULL),
    CHECK (supersession_reason IS NULL OR admission_key IS NOT NULL)
) STRICT;

INSERT INTO intake_occurrences_rebuilt
    (repository_id, issue_number, label, ordinal, repo, state, admission_key, proposal_instance_id,
     work_unit_id, policy_artifact_id, refusal_reason, supersession_reason, body)
SELECT repository_id, issue_number, label, ordinal, repo, state, admission_key, proposal_instance_id,
       work_unit_id, policy_artifact_id, refusal_reason, supersession_reason, body
FROM intake_occurrences;

DROP TABLE intake_occurrences;
ALTER TABLE intake_occurrences_rebuilt RENAME TO intake_occurrences;

CREATE TABLE task_delete_commands (
    command_id              TEXT    NOT NULL PRIMARY KEY CHECK (command_id <> ''),
    device_id               TEXT    NOT NULL CHECK (device_id <> ''),
    task_id                 TEXT    NOT NULL REFERENCES tasks (id),
    project_id              TEXT    NOT NULL CHECK (project_id <> ''),
    expected_sync_epoch     TEXT    NOT NULL CHECK (expected_sync_epoch <> ''),
    expected_entity_version INTEGER NOT NULL CHECK (expected_entity_version >= 1),
    request_id              TEXT    REFERENCES task_cancellations (request_id),
    as_of_revision          INTEGER NOT NULL CHECK (as_of_revision >= 1)
) STRICT;

CREATE TABLE task_deletions (
    task_id        TEXT    NOT NULL PRIMARY KEY REFERENCES tasks (id),
    command_id     TEXT    NOT NULL UNIQUE REFERENCES task_delete_commands (command_id),
    deleted_at     TEXT    NOT NULL CHECK (deleted_at <> ''),
    as_of_revision INTEGER NOT NULL CHECK (as_of_revision >= 1)
) STRICT;
