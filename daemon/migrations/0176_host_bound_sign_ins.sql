ALTER TABLE client_enrollment_generations
    ADD COLUMN execution_host_id TEXT CHECK (execution_host_id IS NULL OR execution_host_id <> '');

CREATE TABLE cli_held_home_leases (
    enrollment_id      TEXT    NOT NULL REFERENCES client_enrollments (id),
    execution_host_id  TEXT    NOT NULL CHECK (execution_host_id <> ''),
    holder             TEXT    NOT NULL CHECK (holder <> ''),
    fence              INTEGER NOT NULL CHECK (fence >= 1),
    generation_ordinal INTEGER NOT NULL CHECK (generation_ordinal >= 0),
    auth_store_volume  TEXT    NOT NULL CHECK (auth_store_volume <> ''),
    acquired_at        TEXT    NOT NULL CHECK (acquired_at <> ''),
    expires_at         TEXT    NOT NULL CHECK (expires_at <> ''),
    released_at        TEXT             CHECK (released_at <> ''),
    PRIMARY KEY (enrollment_id, execution_host_id)
) STRICT;

CREATE TABLE cli_held_home_holds (
    enrollment_id      TEXT    NOT NULL,
    execution_host_id  TEXT    NOT NULL CHECK (execution_host_id <> ''),
    holder             TEXT    NOT NULL CHECK (holder <> ''),
    generation_ordinal INTEGER NOT NULL,
    acquired_at        TEXT    NOT NULL CHECK (acquired_at <> ''),
    expires_at         TEXT             CHECK (expires_at <> ''),
    released_at        TEXT             CHECK (released_at <> ''),
    PRIMARY KEY (enrollment_id, execution_host_id, holder),
    FOREIGN KEY (enrollment_id, generation_ordinal)
        REFERENCES client_enrollment_generations (enrollment_id, ordinal)
) STRICT;

CREATE TABLE cli_held_sign_in_lapses (
    enrollment_id      TEXT    NOT NULL,
    generation_ordinal INTEGER NOT NULL,
    observed_at        TEXT    NOT NULL CHECK (observed_at <> ''),
    PRIMARY KEY (enrollment_id, generation_ordinal),
    FOREIGN KEY (enrollment_id, generation_ordinal)
        REFERENCES client_enrollment_generations (enrollment_id, ordinal)
) STRICT;
