# A Pass That Tested Nothing Records No Failure (#3898)

Chose to record nothing, and to check the binary before a pass writes its
marker, over leaving a marker for every pass that ended untested, because the
store refuses two superseding markers in a row and each pass on a replaced
binary would add one.

Source: issue #3898's contract and implementation plan. This settles the item
`2026-11-29-1719-collect-after-build-replaced.md` deferred to #3898.

## Decision

- **Two causes count as untested.** The binary on disk isn't the one the
  program started as, or a canceled context or `Detach` cut the pass or probe
  short. Nothing starts on either. Every other error records as before.
- **A check that failed still counts.** A `ConformanceFailure` records whatever
  the context did, and a precondition is checked outside any launch, so it
  records too. A canceled probe's finished lines are read: a check it had
  reported failed is a failure, and so is a process it left that outlived the
  launch. A probe that exited before the cancellation is judged on its whole
  report.
- **A second pass isn't begun by the shutdown that cut the first.** A job's
  pass waits for the scheduled one, so a single shutdown could leave two
  markers. `Full` refuses a detached backend before its marker, and
  `passLocked` a canceled context. `Full` itself doesn't check the context
  there, because a precondition that fails under a canceled one must record.
- **An unproven run end still counts.** This is stricter than the plan's
  predicate. The supervisor tries the run-end proof whatever the context did,
  so `ErrRunEndUnproven` says something about the host. A canceled pre-job
  probe with one now withdraws, which it didn't before.
- **A killed command isn't an answer.** `launchctl print` and `simctl list`
  read an exit status as "not loaded" and "can't run". A command that fails
  once its context has ended now returns the context's error, not that status.
- **A missing binary counts as replaced.** An install may remove the file
  before it writes the new one.

## Rejected

- **A marker for each untested pass:** two in a row refuse the runs the
  configuration admitted, which is the failure this unit fixes.
- **Restoring the earlier proof:** it would write a pass nobody ran.
- **Treating any failure under a canceled context as untested:** a denial that
  was really broken would leave the declaration standing.
- **Treating any failure on a replaced binary as untested:** the same, for an
  install that happens beside a real failure.

## Accepted

- **A control error at the instant of a shutdown isn't recorded.** It can't be
  told from the cancellation's own. The marker stays newest, and the next pass
  tests again.
- **Two passes cut short in a row still hold the run.** Changing the store's
  tolerance of one marker was a non-goal.
- **A stale binary keeps its declaration** until its program restarts. Its
  attempts are admitted and hold at the pre-job probe.
- **A new program replaced before its first pass** leaves the older build's
  passed record newest, so its host's proof condition isn't set. Admission
  still refuses by digest.
- **A launcher's binary removed while the probe runs** fails the probe's own
  write check, which can't tell a removed file from one a run could create.
  It records a failure.

## Refute-First Record

A fresh-context reviewer read the uncommitted change, prompted to refute it,
and ran throwaway tests against it and against the base.

- **Confirmed, fixed:** a canceled launch hid a failure its probe had already
  reported, and one canceled during the run-end proof lost a whole report. The
  declaration stood in both. The base recorded both.
- **Confirmed, fixed:** a removed binary failed the launcher's file control or
  the desktop stand-in's start before anything recognized it as replaced.
- **Confirmed, fixed:** when the cancellation itself couldn't be requested, the
  supervisor's status was dropped, so an unproven run end read as untested and
  the launch's directory was removed. Every launch kind shares that code and
  now reports the end as blocked.
- **Confirmed, fixed:** tests that paired a canceled context with no report,
  and comments that said every failure leaves the class undeclared.
- **Disproved:** a launch or declaration on an untested pass; a second marker
  from a refused pass; a broken generation guard; a deletion of a detached
  launch's directory; an older peer receiving the new wire code.

The pre-push review, by a second fresh-context reviewer, ran tests too:

- **Confirmed, fixed:** a failure the probe reported was still dropped when the
  supervisor's end couldn't be read; one shutdown could write two markers; a
  binary replaced between the last check and the supervisor's start recorded a
  failure; and a canceled probe's failure to detach was read as nothing.
- **Declined:** a pass refused for a replaced binary marks its class as not
  passed while the launcher keeps its declaration. It matters only if the old
  build comes back without a restart and a later probe's failure is lost with
  its connection. Jobs are then refused until the next scheduled pass.

Its second round, by a third, found nothing blocking:

- **Confirmed, fixed:** a pass canceled after its launch didn't look for the
  stand-in app's trace, which a canceled context doesn't keep from being read;
  and a failure recorded beside a replaced binary was logged as a pass that
  didn't run.
- **Declined:** an unreadable transcript of a canceled probe says no check
  failed. The daemon wrote that file, the process is shutting down, and the
  next pass tests again.
- **Declined:** a pre-job probe checks preconditions before the binary, so a
  failing one records even then, which the contract asks for. Whether macOS
  withdraws an approval from a program whose file was replaced wasn't tested.
- **Declined:** a supervisor the system signals before the daemon's own context
  ends still records a failure. The contract names only the context and
  `Detach`.

Revisit when the store tolerates more than one marker, or when the binary's
hash leaves the configuration digest (#3433).
