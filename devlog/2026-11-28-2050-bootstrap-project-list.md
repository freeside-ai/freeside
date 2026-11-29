# Bootstrap Configured Project List

Issue #1332 adds `projects` (an array of `ConfiguredProject`) to
`BootstrapSnapshot` (`/sync/bootstrap`) and `ServerRevision`
(`/sync/revision`), so a paired client learns the projects the client-task
policy file configures before any of them has a task. Because this changes the
daemon/client contract and lifts a plan §5.11 boundary (plan revision 143),
this note records the three contract decisions and the rejected alternatives.

## Decisions

### List Only Client-Submission Policy Projects

Chose the projects the client-task policy file configures (the
manual-submission config read at start) over listing every onboarded project
in the store's `projects` table, because an onboarded project absent from that
file is refused by `submit_task` with HTTP 404.
Listing an onboarded project that lacks a client-task policy entry would let
the New Task composer offer a project guaranteed to fail on submit. Using the
same served-project set that already feeds `workflow_policy.projects` and
`set_workflow_policy` keeps the daemon's sync surfaces consistent from one
source of truth.

### Keep Both Wire Fields Optional Without Raising Compatibility Level

Chose to add `projects` as an optional field on both `BootstrapSnapshot` and
`ServerRevision` (omitted from `required`, leaving `x-compatibility-level` at
2 and `x-compatibility-floor` at 0) over making it required with a breaking
level bump, because additive response fields allow a newer app to keep syncing
with an older daemon without forcing simultaneous upgrades (`api/README.md`,
Response Tolerance and Compatibility Level). A daemon built from this contract
always sends both arrays (encoding `[]`, never `null`, when no project is
configured), so the client treats an absent field as an older daemon and falls
back to synced entities, while treating a present empty array `[]` as zero
configured projects.

### Carry the List on the Heartbeat Instead of a Revision Bump or Digest

Chose to include `projects` directly on `ServerRevision` (as a bootstrap
trigger only, never adopted from the heartbeat) over bumping the store's sync
revision on every daemon start or adding a separate project-list digest field.
A daemon restart with an updated client-task policy file does not write to
`server_state` and moves no sync revision; bumping the revision on every start
would force every paired client to re-bootstrap on unrelated restarts. A digest
would introduce a second representation for a small list already held in daemon
memory, whereas comparing the sorted `ConfiguredProject` array directly catches
added projects, removed projects, and newly bound repository display names at
once.

## Revisit When

- Issue #3219 replaces the start-time client-task policy file with mutable
  stored configuration; if those mutations become store transactions that
  advance the sync revision, the heartbeat trigger becomes redundant for live
  edits (though still harmless).
- The served-project list grows large enough that carrying it on every
  heartbeat has measurable bandwidth cost; then a digest in `ServerRevision`
  can replace the inline list.
