-- drop: table publish_installation_mint_holds
CREATE TABLE publish_installation_mint_strikes (
    installation_id INTEGER NOT NULL CHECK (installation_id > 0),
    registration_id INTEGER NOT NULL CHECK (registration_id > 0),
    requested_at    TEXT NOT NULL CHECK (requested_at <> ''),
    held_until      TEXT NOT NULL CHECK (held_until <> ''),
    PRIMARY KEY (installation_id, requested_at)
) STRICT;

INSERT INTO publish_installation_mint_strikes (installation_id, registration_id, requested_at, held_until)
SELECT installation_id, registration_id, requested_at, held_until
FROM publish_installation_mint_holds;

DROP TABLE publish_installation_mint_holds;
