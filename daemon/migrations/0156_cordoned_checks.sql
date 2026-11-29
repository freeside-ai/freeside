-- Cordoned self-checks (issue #3627).
--
-- cordoned_check_admissions holds a verification's admission to run its
-- recipe commands as check launches: one row per verification invocation.
-- A row whose ended_at is NULL holds one place in its host's cordoned
-- count, beside the cordoned writers running there. ended_at is set only
-- once every check the verification ran has a proven end. commands is
-- the number of commands in the verification's recipe: each check is named
-- by its command's ordinal, so a release finds every check the
-- verification can have started.
--
-- verification_commands holds where each command of a verification ran:
-- the room its recipe named, and the class and host of a placed room,
-- both NULL for a command that didn't run or whose room records none. The
-- store derives the rows from the verifier's report when the report is
-- stored.
--
-- Enum columns carry no CHECK list; domain validation guards them on write
-- and decode (devlog/2026-11-07-1113-enum-columns-go-validation.md). Plain
-- creates with no JSON body (devlog/2026-11-25-2231-store-once-new-tables.md).
-- Both tables are daemon-internal: never synchronized.
CREATE TABLE cordoned_check_admissions (
    invocation_id                TEXT NOT NULL PRIMARY KEY CHECK (invocation_id <> ''),
    run_id                       TEXT NOT NULL REFERENCES runs (id),
    isolation_class              TEXT NOT NULL CHECK (isolation_class <> ''),
    execution_host_id            TEXT NOT NULL CHECK (execution_host_id <> ''),
    backend_configuration_digest TEXT NOT NULL CHECK (backend_configuration_digest <> ''),
    operating_mode               TEXT NOT NULL CHECK (operating_mode <> ''),
    commands                     INTEGER NOT NULL CHECK (commands > 0),
    admitted_at                  TEXT NOT NULL CHECK (admitted_at <> ''),
    ended_at                     TEXT CHECK (ended_at IS NULL OR ended_at <> '')
) STRICT;

CREATE INDEX cordoned_check_admissions_open ON cordoned_check_admissions (ended_at);

CREATE TABLE verification_commands (
    invocation_id     TEXT NOT NULL CHECK (invocation_id <> ''),
    ordinal           INTEGER NOT NULL CHECK (ordinal >= 0),
    run_id            TEXT NOT NULL REFERENCES runs (id),
    room              TEXT NOT NULL CHECK (room <> ''),
    isolation_class   TEXT CHECK (isolation_class IS NULL OR isolation_class <> ''),
    execution_host_id TEXT CHECK (execution_host_id IS NULL OR execution_host_id <> ''),
    PRIMARY KEY (invocation_id, ordinal),
    CHECK ((isolation_class IS NULL) = (execution_host_id IS NULL))
) STRICT;

CREATE INDEX verification_commands_by_run ON verification_commands (run_id);
