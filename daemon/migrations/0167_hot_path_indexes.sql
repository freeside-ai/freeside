CREATE INDEX outbox_by_kind_status ON outbox (kind, status);
CREATE INDEX commands_by_item ON commands (item_id);
CREATE INDEX commands_by_action ON commands (action);
CREATE INDEX effect_proposal_instances_by_subject ON effect_proposal_instances (subject_handle, effect_kind);
CREATE INDEX review_admissions_by_run ON review_admissions (run_id);
CREATE INDEX findings_by_run ON findings (run_id);
CREATE INDEX runs_by_project ON runs (project_id);
CREATE INDEX attention_items_by_task ON attention_items (subject_task_id);
