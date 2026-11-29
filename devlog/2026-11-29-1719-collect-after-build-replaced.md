# A Replaced Build's Proof Reads a Started Run's End (#3855)

Chose a separate authority check for reading a started cordoned run's end over
keeping the start check for both, because the start check asks that the host's
configuration equal the admitted one, the binary's hash is part of it, and so
replacing a build left every unattended run the old build launched
unrecoverable until someone rolled the build back.

Source: issue #3855's contract and implementation plan.

## Decision

- **Collect is its own check.** `AuthenticateCollect` applies to a cordoned run
  its host shows as started. It drops one comparison, that the host's
  configuration now equals the admitted one, and asks in its place that the
  host's current configuration have a current passed proof of the class, on
  that host, covering the admission's capabilities. Everything else the start
  check asks still holds, including that the admitted configuration's own
  proof stands. A recorded failure of it refuses, and so does more than one
  pass killed before it recorded an end.
- **Launching keeps the start check.** The store's collect gate and
  `AuthenticateCollect` don't authorize a launch. A handed-over launch that
  never started reaches the launcher only through the relaunch, which now
  makes the start check itself. A seeding intent makes it as before.
- **Only a cordoned run in the running phase collects.** Ward, attended, and
  uncordoned runs keep exactly the check they had. Simulator runs are #3807.
- **A proof refusal holds.** Each is one current policy can lift, so the run
  keeps its place, and a later check collects it once a proof passes. An
  admission that disagrees with its start still quarantines, as before.
- **A record the new build can't read is an accepted loss.** See below.

## Rejected

- **Leaving the binary's hash out of the configuration digest** (#3433): it
  would let a proof of one build authorize another's launches.
- **Superseding the admission** of a started run with one for the new
  configuration: it would record that the run launched under a configuration
  it didn't.
- **Ending the run lost without asking its host:** its processes may still be
  running and its export may be ready.
- **Dropping the comparison with no check at the relaunch:** a handed-over
  launch that never started would then launch under a configuration nobody
  admitted.

## What the New Build's Proof Shows

The conformance suite proves the run-end proof only for runs its own build
launches. A run an older build launched is ended by its sandbox tag and by the
versioned records it left, so the new proof says the host's present binary
finds and ends tagged processes, and the record versions say whether it may
read the old run's files.

The plan expected an unreadable record version to hold the run. Reading the
code showed two answers, both older than this unit:

- **`request.json`:** the export of a run that ended cleanly refuses an unknown
  version, which commits the run as failed, and its directory is removed
  later. Until now an unattended run never got that far after a replacement,
  and rolling the build back recovered it. `internal/cordon/record.go` already
  states that no reader of an older version is kept and that an update which
  changes it drains first, so the rule stands and the README says what it
  costs.
- **The end, claim, cancel, and export records:** an unknown version is a
  retryable error, so a started run stays running. An export already handed
  over whose record is unknown is quarantined at startup, as before.

## Refute-First Record

A fresh-context reviewer read the uncommitted change, prompted to refute it.
It ran no tests. It found no path that launches or sends a token on the
collect check alone, and no forged or stale field that selects it: the class,
host, and mode come from the admission, and the spec is compared whole.

- **Wrong wording, fixed:** the README said the admitted proof must be passed;
  one pass killed before it recorded an end is tolerated.
- **Missing assertion, fixed:** nothing asserted that a never-started run's
  Cancel reaches no launch.
- **Accepted:** the `request.json` loss above; a named host's configuration is
  up to 30 seconds old, so a run may be read on the previous configuration's
  proof, which launches nothing.
- **Deferred, both older than this unit:** #3893 (a started attempt whose
  outbox entry is still pending gets a notice that says the daemon can't
  recover it) and #3894 (a refusal that repeats restarts its hold, so the
  15-minute notice may never appear).
- **Declined:** tests of the attended class and of each current-proof failure
  at the authority. The store's tests own those refusals.
- **Deferred, older than this unit (#3898):** a proof pass or probe that runs
  after a binary is replaced and before its program restarts fails, and is
  recorded against the old configuration. So is a pass a shutdown cancels.
  Either refuses the runs that configuration started. This unit doesn't loosen
  it, because the contract refuses a failed admitted proof, and the run holds.
  The pre-push review found the path; the refute pass had left it unchecked.

The pre-push review, by a second fresh-context reviewer, found no launch on the
collect check alone either. It led to tests that an unreachable authority at
the relaunch is retried and that a Stop frees a never-started run, and to the
corrections above about canceled passes and record versions.

## Revises

- `2026-11-19-2325-readmit-unstarted-attempts.md`: a started attempt no longer
  needs its admitted configuration back.
- `2026-11-16-0920-ward-proof-per-configuration.md`: tolerates a retirement
  marker at recovery partly because the authority still checks that the daemon
  yields the admitted configuration. For a started cordoned run, the current
  configuration's own passed proof takes that check's place.
- `2026-11-29-1209-other-build-host-state.md`: settles the failure its
  refute-first record left to this issue.
- `2026-11-28-1445-simulator-tag-and-hold.md`: names the same failure for a
  Simulator run. It still stands (#3807).

Revisit when a build changes how a run's processes are found without changing
a record version, since the records would then read and the proof of their end
would be wrong, or when #3807 decides the uncordoned class.
