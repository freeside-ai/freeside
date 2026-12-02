-- The control plane and its enrolled hosts (issue #265).
--
-- control_plane holds this installation's one logical control plane (plan
-- §5.9): its stable control_plane_id and its operating mode. This migration
-- seeds it standalone with a generated id. It holds no epoch and no remote
-- head: in portable mode authority comes only from a head the daemon has just
-- observed (domain.ControlPlane.Seat), so no stored bit can go stale.
--
-- enrolled_hosts holds each host enrolled to hold the control plane's seat:
-- a stable id, its public key, and when it was enrolled. It is separate from
-- execution_hosts, whose hosts never hold the seat and carry no such key
-- (plan revision 137). Which enrolled host this machine is stays out of the
-- database, because a takeover restores the whole database onto another
-- machine.
--
-- domain.ControlPlane.Validate and domain.EnrolledHost.Validate guard both
-- tables on write and decode, so the mode column carries no CHECK list
-- (devlog/2026-11-07-1113-enum-columns-go-validation.md).
--
-- A plain create and one seeded row, with no rebuild. Both tables are
-- daemon-internal: never synchronized.
CREATE TABLE control_plane (
    id               INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    control_plane_id TEXT    NOT NULL CHECK (control_plane_id <> ''),
    mode             TEXT    NOT NULL CHECK (mode <> '')
) STRICT;

CREATE TABLE enrolled_hosts (
    id          TEXT NOT NULL PRIMARY KEY CHECK (id <> ''),
    public_key  TEXT NOT NULL UNIQUE CHECK (public_key <> ''),
    enrolled_at TEXT NOT NULL CHECK (enrolled_at <> '')
) STRICT;

INSERT INTO control_plane (id, control_plane_id, mode) VALUES (1, lower(hex(randomblob(16))), 'standalone');
