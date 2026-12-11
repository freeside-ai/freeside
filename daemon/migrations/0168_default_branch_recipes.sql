CREATE TABLE default_branch_recipes (
    repository_id INTEGER NOT NULL CHECK (repository_id > 0),
    branch        TEXT    NOT NULL CHECK (branch <> ''),
    recipe_digest TEXT    NOT NULL CHECK (recipe_digest <> ''),
    commit_sha    TEXT    NOT NULL CHECK (commit_sha <> ''),
    observed_at   TEXT    NOT NULL CHECK (observed_at <> ''),
    PRIMARY KEY (repository_id, branch, recipe_digest)
) STRICT;
