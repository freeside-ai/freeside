ALTER TABLE review_admissions ADD COLUMN runner_class TEXT NOT NULL
    DEFAULT 'fresh_vm_read_only_volume_handoff' CHECK (runner_class <> '');
ALTER TABLE review_admissions ADD COLUMN execution_host_id TEXT NOT NULL
    DEFAULT 'daemon' CHECK (execution_host_id <> '');
