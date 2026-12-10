-- Adapter conformance per runner class and launch (issue #4417).
--
-- runner_class is the class a proof ran under, and launch_stage is the
-- stage of the launch a cordoned proof ran. The defaults make every row
-- written before this migration read as a warded proof that names no
-- launch, so no stored row covers a cordoned launch it never proved.
-- domain.AdapterConformance validates both values on write and on every
-- read, so neither column carries a CHECK list
-- (devlog/2026-11-07-1113-enum-columns-go-validation.md).
--
-- The current declaration is the newest row for one adapter digest, runner
-- class, and launch stage, which the new index serves.
--
-- Plain adds, with no rebuild. The table is daemon-internal: never
-- synchronized.
ALTER TABLE adapter_conformance_records
    ADD COLUMN runner_class TEXT NOT NULL DEFAULT 'fresh_vm_read_only_volume_handoff';

ALTER TABLE adapter_conformance_records
    ADD COLUMN launch_stage TEXT NOT NULL DEFAULT '';

CREATE INDEX adapter_conformance_by_proof
    ON adapter_conformance_records (adapter_digest, runner_class, launch_stage, id);
