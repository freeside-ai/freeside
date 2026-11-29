-- Task slot verifications (issue #3628).
--
-- task_slot_verifications holds the operator's setting that the host
-- executor's slots verify a task's cordoned candidates. A task with no row
-- has none, and its cordoned candidates check themselves unless the project
-- sets slot_verification.
--
-- A plain create, with no rebuild. The table is daemon-internal: never
-- synchronized.
CREATE TABLE task_slot_verifications (
    task_id TEXT NOT NULL PRIMARY KEY REFERENCES tasks (id),
    set_by  TEXT NOT NULL CHECK (set_by <> ''),
    set_at  TEXT NOT NULL CHECK (set_at <> '')
) STRICT;
