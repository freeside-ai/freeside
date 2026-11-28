# Delegating `prod` Lifecycle Commands to a Proof Session (Plan Revision 139)

Chose to let the owner delegate a closed list of `prod` lifecycle commands
to a proof session for one run over keeping every `prod` command with the
owner, an agent-owned production host, or a scoped client credential,
because today `prod` runs no real work, so the old rule cost the owner's
time without protecting running work.

Decider: the owner, 2026-11-28, on #3754.

## Evidence

On the 2026-11-26 #3208 attempt, 12 of the owner's 25 turns were commands
the agent dictated (installer runs, database backups, `launchctl bootout`,
`daemon stop`, a container-service stop), and the run then sat idle for
over three hours waiting for one restart. Delegates read these figures from
the session transcripts; nobody rechecked them.

## Decision

- **The owner grants it, in their own words, for one run.** The grant is a
  fixed phrase in the owner's own message in the run's session, at the
  go-ahead. An issue, a label, a tracker line, or an earlier run's grant
  never counts. Without a grant the session behaves as before. The
  delegation ends when Close Out is recorded or the session ends,
  whichever comes first.
- **A closed list**, every item acting on the `prod` tier on the daemon's
  host:
  1. The `prod` installer (`app/scripts/install-mac-app.sh prod --prod`,
     with or without `--daemon-path`) from a build of a default-branch
     commit.
  2. The installed app's `daemon stop`, `daemon start`, and `daemon
     status`.
  3. Killing the `prod` daemon process, which launchd then restarts.
  4. `freesided execution pause`, `execution resume`, and `execution
     status` on `prod`'s database.
  5. A backup of `prod`'s database.
  6. A restart of the Apple `container` service.
- **Never delegated.** Approving changed trusted content (the onboarding
  approval), merging real-work pull requests, and exit dispositions stay the
  owner's. Because the list is closed, so does everything it doesn't name,
  including `freesided onboard` and every other direct-store command against
  `prod`'s database, `launchctl` used directly on `ai.freeside.daemon`, the
  `FreesideMacProd` scheme, editing or deleting files under `prod`'s state
  root, the `dev` tier, and anything on a physical device.
- **Backup first.** Before its first command that changes `prod` (anything
  on the list except the status reads and the backup itself), the session
  backs up `prod`'s database. The backup holds credentials, so the session
  never deletes it, never reads it into the transcript, and names its path
  only to the owner. "First" means once per run; the owner can ask for one
  before every command instead.
- **Hand back.** At Close Out the session resumes a `prod` it paused,
  leaves the daemon running, and reports any pause or stop it leaves in
  force.
- **Recorded on the tracker.** The run's tracker comment carries a
  Delegation line with the owner's words and the date, then each `prod`
  lifecycle command the session ran and its result.
- **Enforced by the owner's harness, not the daemon.** The owner's session
  permission rules match the exact command lines the exit-run skill lists.
  The repository stores no grant, and nothing in the daemon checks one.
- **It changes revision 125's rule** that only the operator runs
  `execution pause` and `execution resume`: in a delegated run the session
  runs them.

The owner answered two questions the issue first left open, the same day:

- **Pause and resume are inside the list.** They are gentler than the stop
  and the kill already delegated, and they are the exit-run skill's
  handover and hand-back rows, so leaving them out would keep most of the
  dictation.
- **The grant is the owner's phrase in the session,** recorded on the
  tracker comment, not a repository or daemon record.

## Rejected

- **An agent-owned production host.** A second agent-controlled App on a
  repository whose `main` needs no approving review could merge.
- **A scoped client credential.** A daemon credential can't authorize
  launchd or operating-system actions, which most of the list is.
- **Keeping every `prod` command with the owner.** One council member
  argued for it. The owner chose to delegate while `prod` carries no real
  work.

Revisit when Stage 1 of tracker #3201 lands and `prod` carries real work.
