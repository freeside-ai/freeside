# Keep a New Daemon That Is Still Checking

Issue #4724. A new build lifts the update drain and only then runs its start
checks, and it answers no control call until they finish. The Mac installer
read that silence at its limit as a failed update, stopped a healthy daemon,
and started the checks over. This change decides when the installer deletes
the update checkpoint, the only copy an undo can restore.

## Decisions

- **Chose the daemon's log line over asking the daemon or its database.**
  `prod` and `dev` open the database with `locking_mode=EXCLUSIVE`, so no
  other process can read the drain log while the daemon runs, and the control
  route isn't there until the checks finish (#4723 may change that). The
  daemon writes the line only after the lift commits. The installer reads
  only what the log gained since the checkpoint, so an earlier update's lift
  never counts.
- **Chose the holders of `freeside.db.daemon.lock` over a process name as
  the sign of life.** The lock names the tier's daemon whatever its path or
  arguments.
- **Chose about a minute on one process after the lift, with one replacement
  allowed.** The lift alone doesn't show a working build: one that crashes
  after it would pass.
  The 2026-12-14 update replaced its process once, for a cause nobody
  established, and then ran well, so a rule of no replacements would have
  failed it. A build that crashes more than a minute apart can still pass;
  the message says the daemon hasn't served yet, and nothing is lost, because
  a lifted drain already rules out an undo.
- **Chose to read every doubt as "not lifted".** A missing, truncated, or
  unreadable log, or a checkpoint with no recorded log size, takes the old
  path, where `undo-update` reads the stopped database and decides. A wrong
  "not lifted" costs a restart; a wrong "lifted" deletes the checkpoint.
- **Chose exit 0 when the daemon is still checking.** The update is installed
  and can't be undone, so a failure would ask the operator to fix something
  that isn't broken. A re-run that finds this state exits nonzero instead,
  because it didn't do the install it was asked for.
- **Rejected only raising the limit.** One start on 2026-12-10 took over 18
  minutes, and a longer limit delays the undo of every build that never
  starts.

Revisit when the daemon answers during its checks (#4723). The installer's
execution test would then read "checking" as "doesn't execute" and fail a
healthy update.

## Refute-First Findings

One fresh-context reviewer looked for a state where the checkpoint is
deleted though the drain never lifted, and found none.

- **Confirmed and fixed:** time a process ran before the lift counted as
  steady, so a build that migrated slowly, lifted the drain at the limit, and
  then crashed every few seconds passed. Only time after the lift counts now.
- **Confirmed and fixed:** after a lift, the failure message still said that
  the daemon didn't lift the drain.
- **Confirmed and kept:** a daemon replaced twice after the lift fails the
  install even if it has run steadily since. Nothing separates that from a
  crash loop with a slow last round, and the undo refuses either way.
- **Confirmed and kept:** a process that lifts the drain and dies between two
  polls isn't counted as replaced. The next crash is.
- **Confirmed and fixed** (pre-push review): an install started while the
  checks still ran said to stop the daemon, because it couldn't drain. It now
  says to leave the daemon running and re-run later.
- **Declined:** a `PATH` without `/usr/sbin` hides `lsof`, so a checking
  daemon reads as failed, as before this change. macOS ships `lsof` there and
  its default `PATH` includes it.
- **Disproved:** a stale or forged lift line, a truncated or missing log, an
  old daemon that logs the line, and an interrupted undo followed by a re-run
  all read as "not lifted" or happen only after a real lift.
