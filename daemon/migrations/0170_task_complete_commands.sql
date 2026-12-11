CREATE TABLE task_complete_commands (
    command_id              TEXT    NOT NULL PRIMARY KEY CHECK (command_id <> ''),
    device_id               TEXT    NOT NULL CHECK (device_id <> ''),
    task_id                 TEXT    NOT NULL REFERENCES tasks (id),
    start_ordinal           INTEGER NOT NULL CHECK (start_ordinal >= 1),
    expected_sync_epoch     TEXT    NOT NULL CHECK (expected_sync_epoch <> ''),
    expected_entity_version INTEGER NOT NULL CHECK (expected_entity_version >= 1),
    request_id              TEXT    REFERENCES task_cancellations (request_id),
    as_of_revision          INTEGER NOT NULL CHECK (as_of_revision >= 1),
    accepted_at             TEXT    NOT NULL CHECK (accepted_at <> ''),
    FOREIGN KEY (task_id, start_ordinal) REFERENCES task_lifecycle_facts (task_id, ordinal)
) STRICT;

CREATE INDEX task_complete_commands_task_start ON task_complete_commands (task_id, start_ordinal);
