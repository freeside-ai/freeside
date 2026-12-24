CREATE TABLE execution_launch_prompts (
    invocation_id TEXT NOT NULL PRIMARY KEY
                       REFERENCES execution_admissions (invocation_id),
    prompt_digest TEXT NOT NULL CHECK (prompt_digest <> ''),
    bound_at      TEXT NOT NULL CHECK (bound_at <> '')
) STRICT;
