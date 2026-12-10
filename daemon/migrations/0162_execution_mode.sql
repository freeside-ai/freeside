-- drop: table task_writer_classes
UPDATE project_settings_revisions
SET section = 'execution_mode',
    body = json_set(body, '$.section', 'execution_mode')
WHERE section = 'writer_class';

UPDATE project_settings_revisions
SET body = json_set(body, '$.value', 'ward')
WHERE section = 'execution_mode'
  AND json_extract(body, '$.value') = 'fresh_vm_read_only_volume_handoff';

UPDATE project_settings_revisions
SET body = json_set(body, '$.value', 'cordoned')
WHERE section = 'execution_mode'
  AND json_extract(body, '$.value') = 'cordoned_host_process';

CREATE TABLE task_execution_modes (
    task_id TEXT NOT NULL PRIMARY KEY REFERENCES tasks (id),
    mode    TEXT NOT NULL CHECK (mode <> ''),
    set_by  TEXT NOT NULL CHECK (set_by <> ''),
    set_at  TEXT NOT NULL CHECK (set_at <> '')
) STRICT;

INSERT INTO task_execution_modes (task_id, mode, set_by, set_at)
SELECT task_id,
       CASE class WHEN 'fresh_vm_read_only_volume_handoff' THEN 'ward' ELSE class END,
       set_by, set_at
FROM task_writer_classes;

DROP TABLE task_writer_classes;
