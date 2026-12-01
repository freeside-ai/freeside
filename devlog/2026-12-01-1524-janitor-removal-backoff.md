# Back Off A Stuck Removal And Rotate A Full Journal

Work unit: #289. Tier A by path (`daemon/internal/publish/`) and a
destructive path, so the note and the refute-first pass are mandatory.
Prior notes: `devlog/2026-07-25-1126-janitor-registration-isolation.md`
(#281, which filed this) and
`devlog/2026-07-25-2101-janitor-removal-starvation.md` (#290, which made a
failed removal yield to its siblings).

## Problem

Since #281 a removal GitHub never accepts is retried on every pass, and
each attempt commits a pre-effect audit entry first. At the scheduler's
30-second interval one stuck installation fills the 8 MiB journal in about
12 days. The cap failed closed, but the end state was a wedge: no
destructive request could be audited again until an operator trimmed the
file by hand, so a hostile installation that appeared later could not be
suspended or deleted.

## Decisions

- **Chose an in-memory backoff per failed removal over a durable one.** A
  failed suspend or delete waits 1 minute, doubling per consecutive failure
  to a 1-hour cap, keyed by registration and installation. A restart
  forgets it and costs one more attempt and one audit entry, which is
  bounded by restarts rather than by passes. A durable backoff would add a
  store whose stale or tampered state could suppress a removal the
  operator expects; the in-memory form can only delay one.
- **A deferred removal is invisible to the forge and the journal, but not
  to the operator.** It sends nothing, records nothing, and spends none of
  the pass's removal budget, so siblings that are due still get the bound.
  It still adds an error naming the installation, its failure count, the
  last refusal it wraps, and its next attempt, so the registration stays
  out of coverage and its `JanitorRegistrationFault` explains why the gate
  is shut. Keeping the refusal came from the pre-push review: without it,
  GitHub's actual answer showed for one pass in each backoff window.
- **A backoff ends with the removal it delays.** A successful delete, or a
  completed enumeration that no longer asks to remove the installation,
  drops the entry, so a later failure starts at the base delay. A canceled
  pass records no failure: shutdown is not the removal's fault.
- **Chose rotation into one archive generation over a doctor finding or
  trimming without an archive.** When an entry would push the journal past
  its cap, the oldest audit entries move into
  `installation-janitor-journal.archive.json` until the live journal is at
  most half the cap; each rotation replaces the archive. Both files carry
  the whole quarantine set in the unchanged version 1 format. A doctor
  finding alone would still leave the daemon unable to act until an
  operator did; trimming with no archive would discard audit evidence the
  daemon had no reason to destroy. Keeping one generation bounds disk use;
  with the backoff in place, losing entries older than about 4 MiB of
  history takes years of ordinary removals.
- **The cap error survives only for an entry that cannot fit alone.** If
  the live journal is still over the cap with every older entry archived,
  nothing is written and the error is returned, as before. A live journal
  between half the cap and the cap after archiving everything older is
  accepted: the target is a margin, not a limit.
- **Rejected a `JanitorRecorder` retention method.** Rotation is the
  store's own policy for its own file; putting it on the port would have
  made this a contract unit without giving any caller a decision to make.

## Refute-First Findings

Each was tried against the change before commit.

- **A deferred removal opens coverage.** Disproved by trace and test: the
  deferral appends to the registration's removal errors, so
  `reconcileRegistration` returns an error and `runCycle` records a fault,
  which `withdrawUnreconciled` keeps out of coverage.
  `TestInstallationJanitorBacksOffAFailingRemoval` asserts the fault and
  that `ActiveFor(501)` stays false across 120 passes.
- **A deferred quarantine restores trust.** Disproved by trace: a backoff
  exists only after a failed suspend or delete, which follows a committed
  quarantine record, and the quarantine set lives in the journal, not in
  the backoff.
- **Rotation drops a quarantine set member, or leaves a journal the
  loader rejects.** Disproved by test and trace: both halves copy the whole
  set and are produced by `encode`, which runs the loader's own
  `validate`. `TestRecordRotatesAFullJournal` moves the oldest entry, the
  quarantine of 701, into the archive and checks a reopened store still
  withholds 701.
- **A crash between the two rotation writes loses state.** Disproved by
  trace: the archive is written first through the same atomic rename. A
  crash after it leaves the previous live journal whole, with the moved
  entries also in the archive; the next record rotates again and replaces
  the archive.
- **`removalRetries` is touched outside `cycleMu`.** Disproved by trace:
  only `reconcileRegistration` and `deferRemoval` touch it, reached only
  from `runCycle`, whose three callers (`Run`, `RunScheduledPass`,
  `RunCycle`) hold `cycleMu`.
- **The archive breaks a tool that lists the state directory.** Confirmed,
  out of scope: `scripts/move-app-authority-to-prod.sh` refuses any state
  file it does not recognize. It fails closed and only matters if a
  pre-move state directory has rotated. Follow-up: #3931.

## Revisit When

The scheduler interval drops far below 30 seconds, a removal failure class
appears that a 1-hour retry delays harmfully, or someone needs audit
history older than one archive generation.
