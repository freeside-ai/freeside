CREATE TABLE cordon_adoptions (
    id                   INTEGER PRIMARY KEY,
    vendor               TEXT    NOT NULL CHECK (vendor <> ''),
    proposed_path        TEXT    NOT NULL CHECK (proposed_path <> ''),
    proposed_sha256      TEXT    NOT NULL,
    policy_revision      INTEGER NOT NULL REFERENCES instance_settings_revisions (revision),
    daemon_build         TEXT    NOT NULL CHECK (daemon_build <> ''),
    source_revision      INTEGER NOT NULL REFERENCES instance_settings_revisions (revision),
    prior_path           TEXT    NOT NULL CHECK (prior_path <> ''),
    prior_sha256         TEXT    NOT NULL CHECK (prior_sha256 <> ''),
    state                TEXT    NOT NULL CHECK (state <> ''),
    reason               TEXT    NOT NULL,
    detail               TEXT    NOT NULL,
    prior_version        TEXT             CHECK (prior_version <> ''),
    proposed_version     TEXT             CHECK (proposed_version <> ''),
    configuration_digest TEXT             CHECK (configuration_digest <> ''),
    proved_at            TEXT             CHECK (proved_at <> ''),
    activated_revision   INTEGER          REFERENCES instance_settings_revisions (revision),
    restored_revision    INTEGER          REFERENCES instance_settings_revisions (revision),
    tries                INTEGER NOT NULL CHECK (tries >= 1),
    proof_failures       INTEGER NOT NULL CHECK (proof_failures >= 0),
    retry_at             TEXT             CHECK (retry_at <> ''),
    created_at           TEXT    NOT NULL CHECK (created_at <> ''),
    updated_at           TEXT    NOT NULL CHECK (updated_at <> ''),
    UNIQUE (vendor, proposed_path, proposed_sha256, policy_revision, daemon_build)
) STRICT;

CREATE UNIQUE INDEX cordon_adoptions_one_active ON cordon_adoptions ((1))
    WHERE state IN ('proving', 'draining', 'committed', 'restoring');
