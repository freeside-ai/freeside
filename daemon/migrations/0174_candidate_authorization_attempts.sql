CREATE TABLE candidate_authorizations_rebuilt (
    id                     TEXT NOT NULL PRIMARY KEY CHECK (id <> ''),
    repo                   TEXT NOT NULL CHECK (repo <> ''),
    base_sha               TEXT NOT NULL CHECK (base_sha <> ''),
    head_sha               TEXT NOT NULL CHECK (head_sha <> ''),
    trust_profile_digest   TEXT NOT NULL CHECK (trust_profile_digest <> ''),
    invocation_id          TEXT NOT NULL CHECK (invocation_id <> ''),
    authorizes_publication INTEGER NOT NULL CHECK (authorizes_publication IN (0, 1)),
    created_at             TEXT NOT NULL CHECK (created_at <> ''),
    body                   TEXT NOT NULL,
    UNIQUE (repo, head_sha, trust_profile_digest, invocation_id),
    FOREIGN KEY (repo, trust_profile_digest) REFERENCES trust_profiles(repo, profile_digest)
) STRICT;

INSERT INTO candidate_authorizations_rebuilt
    (rowid, id, repo, base_sha, head_sha, trust_profile_digest,
     invocation_id, authorizes_publication, created_at, body)
SELECT rowid, id, repo, base_sha, head_sha, trust_profile_digest,
       json_extract(body, '$.invocation_id'), json_extract(body, '$.authorizes_publication'),
       created_at, body
FROM candidate_authorizations
ORDER BY rowid;

DROP TABLE candidate_authorizations;
ALTER TABLE candidate_authorizations_rebuilt RENAME TO candidate_authorizations;
CREATE UNIQUE INDEX candidate_authorizations_one_pass
    ON candidate_authorizations (repo, head_sha, trust_profile_digest)
    WHERE authorizes_publication = 1;
