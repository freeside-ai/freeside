# Hand Over Cordoned Reviews and Interrupt Daemon-Side Waits on Drain

Work unit: #5029 (tracker #5032). Implements the review-handover and
interruptible-work half of owner decision
`devlog/2026-12-24-0108-handover-updates-and-janitor-reuse.md` on top of #5028
(`devlog/2026-12-24-1705-versioned-writer-handover.md`), while preserving the
60-second total daemon shutdown budget
(`devlog/2026-12-24-0015-launchd-exit-timeout.md`).

## Decisions

1. **Chose unified launch-time configuration recording and discard across all
   three review vendors over vendor-specific checks or collecting-build
   attribution.**
   Claude (`cordon.ReviewRequest`) and Antigravity
   (`cordon.AntigravityReviewRequest`) now pass `Configuration` into the
   existing format-5 supervisor request alongside Codex, and
   `cordonedReviewSource.outcome` stamps `res.Configuration` instead of
   `s.cfg.configurationDigest`. One shared check discards any exited review
   whose recorded configuration differs from the collecting build's approved
   digest (including an empty digest from an older build) as a transient
   failure so it retries cleanly. Antigravity's vendor `confirm` still runs
   first so a signed-out home records its lapse before any configuration
   mismatch discard; Antigravity qualifies for handover across all three
   vendors because `confirm` rebuilds the `CLIHeldHomeHold` from the store
   across restarts and that hold is not a `credential_lease`.
   - *Rejected:* Judging review configuration compatibility at readiness time
     (the running build cannot know the replacement build's approved review
     configuration digest) or keeping Codex-only discard logic.

2. **Chose skipping `finish` on `cordon.ErrDetached` and skipping `release`
   when `UpdateDrainInForce` is observed after the outcome write over
   immediately releasing finished reviews during a drain.**
   When the daemon detaches from its cordon supervisors at shutdown while
   SQLite is still open, `cordonedReviewSource.run` returns without settling or
   writing an outcome on `cordon.ErrDetached` (both from launch and from
   post-launch `RecoverReview`), so the replacement build recovers the live
   run instead of canceling it. When a review finishes while an update drain is
   in force, `finish` persists the outcome first (`ready = false`) and then
   reads `UpdateDrainInForce`; seeing a drain skips `release`, keeping the run
   directory on disk and the outcome unready until the drain lifts or is
   canceled. Ordering the drain read after the outcome write closes the
   rollback window: if the pre-swap checkpoint ran before `PutCodexReviewOutcome`,
   the drain already existed before the write so `finish` is guaranteed to skip
   `ReleaseFinished` and a rolled-back database recovers the finished run from
   disk with one launch in total; if the checkpoint ran after
   `PutCodexReviewOutcome`, the restored database already carries the outcome
   and `Inspect` marks it ready without replaying.
   - *Rejected:* Reading `UpdateDrainInForce` before writing the outcome
     (reopens a race where a drain starts after the read, the checkpoint misses
     the outcome, and `ReleaseFinished` deletes the run directory) or writing a
     failed outcome on detach.

3. **Chose negotiating `freeside.review.journal` independently of writer
   formats on `/update-drain/status/v3` over coupling review handover to the
   writer format list.**
   `reviewstore` exports `freeside.review.journal` (write 1, read 1 to 1)
   covering the persisted `exec.ReviewRequest` and
   `reviewjournal.CodexReviewSourceOutcome` shapes, pinned with golden tests
   without changing the JSON on disk. `binaryHandoverCapabilities` marks it
   review-only so `keepCordonedFor` judges writers on writer formats alone and
   `keepReviewsFor` requires both daemon-host writer compatibility and
   `run_to_daemon` compatibility for `freeside.review.journal`. A #5028-shaped
   target that omits the journal format therefore keeps cordoned writers
   exactly as #5028 did while counting every review as a blocker.
   - *Rejected:* Adding `freeside.review.journal` to `keepCordonedFor`
     (would break writer handover against #5028 targets) or adding a `/v4`
     route.

4. **Chose leaving interrupted verification checks, host checks, and check
   cleanups for `Settle` and `releaseEndedCordonedChecks` over waiting for
   check exit during drain or shutdown.**
   `engine.RunningWork` adds `BeginInterruptible`,
   `BeginInterruptibleUnlessDraining`, `Interrupt`, `ClearInterrupt`,
   `Interrupted`, `InterruptEpoch`, and `InterruptSignal`. On drain request or
   force, `Interrupt` cancels every interruptible context with
   `ErrWorkInterrupted` and drops its blocker entry immediately so `ready: true`
   arrives within 5 seconds even when a stand-in check or probe takes longer
   than 5 seconds to end after cancellation. `cordonedCheckRoom.runCheck` and
   `runHostCheckCommand` request cancellation via `ctx` and return immediately
   on `ErrWorkInterrupted` without awaiting `port.Check`; `releaseRoomChecks`,
   `releaseHostCheck`, and `releaseCordonedChecks` skip waiting when
   interrupted, leaving the open check admission and `check-*` directory for
   `Settle` (on re-run) or `releaseEndedCordonedChecks` (on a later pass).
   Check cleanup itself registers as interruptible and stops immediately on
   interrupt, so neither drain readiness nor daemon shutdown (`w.runs.Wait()`
   and `Backend.Detach()`) waits for slow checks or kept reviews, keeping
   teardown within launchd's 60-second limit.
   - *Rejected:* Awaiting `port.Check` or `RecoverCheck` during drain or
     shutdown (holds the swap for up to two minutes or risks launchd SIGKILL)
     or adopting partial verification check results across builds.

5. **Chose in-memory `KeepReviews` cleared on every drain transition and an
   interrupt epoch in `startRuns` over persistent drain-target state or
   blocking all publication steps while `Interrupted()` is set.**
   `/update-drain/status/v3` records `running.SetKeepReviews(keepReviews)` only
   when a drain is in force, and `updateDrainInDaemon` clears it on drain
   request, force, and cancel. `beginPublicationPass` skips drained passes when
   a drain is in force, `KeepReviews()` is true, and every held review is a
   kept cordoned daemon-host review; with no v3 poll, `KeepReviews()` stays
   false so v1, v2, and plain-readiness clients still drain by waiting.
   `startRuns` compares `InterruptEpoch()` against the epoch captured when the
   pass started so an in-flight publication run finishes its current GitHub
   call (never canceling one in flight) and stops before the next step, while a
   subsequent v1/v2 drain pass can still advance and collect an unkept review,
   stopping before handoff, authoring, closure, or `publishCandidate` once the
   review is collected.
   - *Rejected:* Persisting target capabilities in SQLite (stale state across
     abandoned clients) or skipping all `startRuns` items whenever
     `Interrupted()` is true (would hang v1/v2 drains waiting on an unkept
     review).

## Refute-First Verification Notes

- **Antigravity confirm across restart:** Verified by test
  (`TestCordonedReviewConfigurationGateAppliesToAllVendors` and
  `TestCordonedReviewDetachWritesNoOutcomeAndSurvivesRestart`) that
  Antigravity's `confirm` rebuilds `CLIHeldHomeHold` from the store after
  restart and collects once without falling back to blocking.
- **Detach while SQLite is open:** Reproduced the failure before fixing
  (`TestCordonedReviewDetachWritesNoOutcomeAndSurvivesRestart` failed with an
  unready failure outcome written for all three vendors), then confirmed the
  fix writes no outcome on `cordon.ErrDetached` from both launch and
  post-launch `RecoverReview`.
- **v1/v2 drain deadlock on `startRuns`:** Traced before implementation that
  checking `w.running.Interrupted()` unconditionally in `startRuns` would stop
  a v1/v2 drain pass from collecting an unkept review; resolved by gating
  `startRuns` on `InterruptEpoch()` while stopping `reconcileTask` before
  handoff, authoring, closure, and `publishCandidate` when interrupted.
- **Slow `RecoverCheck` during `releaseEndedCordonedChecks`:** Traced that a
  slow `RecoverCheck` inside `w.runs.Go` would stall both `ready: true` and
  `w.runs.Wait()` at shutdown; resolved by registering check cleanup as
  interruptible and returning immediately from `recoverCheckForCleanup` on
  `ErrWorkInterrupted` / `InterruptSignal`.
- **Doctor CLI `CredentialIntegrityProbe` interruption:** Traced that passing
  the wrapped probe directly into `operations.Doctor.Run` in
  `cmd/freesided/doctor.go` would turn `ErrWorkInterrupted` into a doctor
  error rather than a skipped probe; resolved by calling `RunOnce` in both
  `daemoncompose/start.go` and `cmd/freesided/doctor.go`, returning a nil
  replay on interruption.
- **Interrupted verification/cleanup errors vs. publication loop supervision:**
  Pre-push review caught that a drain interrupt during `EndCordonedCheck`,
  `recordVerificationStarted`, or `releaseProductionQuarantine` returned a raw
  `context.Canceled` error that was not classified as retryable, which would
  exit `runReconcileLoop` as a durable stop; resolved by classifying
  `ErrWorkInterrupted` as retryable in `productionPublicationRetryableFailure`,
  wrapping interrupted verification errors with `ErrWorkInterrupted`, and
  returning `nil` from `releaseCordonedChecks` when interrupted. Also closed
  the `cordonAdoptionWorker.confirm` registration window by rechecking
  `cordonAdoptionBlocked` after `BeginInterruptible` (since `RequireNewWorkOpen`
  reports `ErrCordonAdoptionInForce` while a committed adoption is confirming),
  interrupted running work inside `drainForce` once the forced drain commits
  even if `cancelRoots` errors, and
  retried interrupted model discovery after `drain -cancel`.
- **Canceled reviews during drain and cross-build digest mismatch on stored
  outcomes:** Round-2 pre-push review reproduced two bugs: (1) a review stopped
  by `CancelReview` during a drain persisted an `AbortRequired` outcome whose
  `finish` skipped `release`, stranding its slot and home hold once the task
  was fenced; resolved by skipping `release` in `finish` only when
  `!existing.AbortRequired`. (2) A review that finished under the old build
  during a drain stored an unready outcome stamped with the old digest; if the
  replacement build had a different approved digest, `Inspect`/`Poll` returned
  the old digest and `pollReviewRound` escalated it as a contradiction instead
  of retrying transiently; resolved by checking
  `outcome.Result.ConfigurationDigest != s.cfg.configurationDigest` in both
  `Inspect` and `Poll`. Also serialized drain transitions with
  `RunningWork.WithDrainLock`, set `KeepReviews` before reading readiness on v3
  polls, captured `startEpoch` before `beginPublicationPass`, added
  post-review-gate `Interrupted()` checks in `completeReentryTask`, and wrapped
  interrupted host-check admission errors as `ErrWorkInterrupted`.
- **Re-entry unkept-review collection under drain:** Round-3 pre-push review
  caught that early `Interrupted()` checks in `reconcileReentryTask` ran before
  `reconcileReviewGate`, which would prevent a v1/v2 or incompatible-v3 drain
  pass from collecting an unkept review held by a readiness re-entry task;
  resolved by removing those pre-gate checks while keeping the post-gate checks
  in `completeReentryTask`, and by capturing `startEpoch` before
  `beginPublicationPass` so an interrupt arriving before `startPass` cannot
  launch new runs.
- **Post-timeout check interrupts, finalized-branch stops, and cancel-vs-finish
  release:** Round-4 pre-push review found three in-scope edge cases and one
  out-of-scope pre-existing path: (1) `cordonedCheckRoom.runCheck` waited on
  `<-done` after a command's own `DeadlineExceeded` timeout without watching
  `RunningWork.InterruptSignal()`, resolved by selecting on `interruptSig`
  alongside `ctx.Done()` and `done`; (2) the `IntentFinalized`/`Ready` branch
  in `reconcileTask` skipped `Interrupted()` checks before
  `loadPublicationOutcome` and `completePublishedTask`, resolved by adding
  checks after `assertReviewedCandidate`; (3) if `CancelReview` called `stop`
  between `finish` skipping release under a drain and `run`'s deferred
  `unclaim`, `stopRunning` returned `true` and neither side released the review,
  resolved by tracking `stopped` in `s.running` and releasing in `run`'s defer
  when `keptUnderDrain && stopped`. Making in-flight publication model calls
  (`AuthorPublication`, `ProposeSourceIssueClosure`, `ClassifyFinding`,
  `AdjudicateFindings`, `AuditDrift`) interruptible without recording fallback
  checkpoints sits outside #5029's declared paths (which scope publication
  interruption to between-step exits in `production_publication.go`) and is
  surfaced at handoff for owner follow-up.

## Revisit When

- Remote execution hosts ever run cordoned reviews (would require extending
  `keepReviews` from a boolean to host-scoped handover matching writers).
- Any stored field in `exec.ReviewRequest` or
  `reviewjournal.CodexReviewSourceOutcome` changes incompatibly (requires
  bumping `reviewstore.JournalFormatWrite` and updating the golden fixtures).
- A check process or probe requires bounded cancellation confirmation before
  swap rather than `Settle` / `releaseEndedCordonedChecks` cleanup after
  restart.
