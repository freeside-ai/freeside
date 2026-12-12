CREATE TABLE cordoned_check_admissions_rebuilt (
    invocation_id                TEXT NOT NULL PRIMARY KEY CHECK (invocation_id <> ''),
    run_id                       TEXT REFERENCES runs (id) CHECK (run_id IS NULL OR run_id <> ''),
    isolation_class              TEXT NOT NULL CHECK (isolation_class <> ''),
    execution_host_id            TEXT NOT NULL CHECK (execution_host_id <> ''),
    backend_configuration_digest TEXT NOT NULL CHECK (backend_configuration_digest <> ''),
    operating_mode               TEXT NOT NULL CHECK (operating_mode <> ''),
    commands                     INTEGER NOT NULL CHECK (commands > 0),
    places                       INTEGER NOT NULL DEFAULT 1 CHECK (places IN (1, 2)),
    admitted_at                  TEXT NOT NULL CHECK (admitted_at <> ''),
    ended_at                     TEXT CHECK (ended_at IS NULL OR ended_at <> '')
) STRICT;

INSERT INTO cordoned_check_admissions_rebuilt
    (invocation_id, run_id, isolation_class, execution_host_id, backend_configuration_digest,
     operating_mode, commands, places, admitted_at, ended_at)
SELECT invocation_id, run_id, isolation_class, execution_host_id, backend_configuration_digest,
       operating_mode, commands, places, admitted_at, ended_at
FROM cordoned_check_admissions
ORDER BY rowid;

DROP TABLE cordoned_check_admissions;
ALTER TABLE cordoned_check_admissions_rebuilt RENAME TO cordoned_check_admissions;
CREATE INDEX cordoned_check_admissions_open ON cordoned_check_admissions (ended_at);
