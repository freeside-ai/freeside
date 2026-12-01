# A Spec That No Longer Matches Ends the Run From Its Record

Work unit: #385. Source: the "Revisit when" of
`2026-07-28-1845-claude-driver.md`, found again by the review pass on #378.

**Decision:** when the spec a restart rebuilds no longer matches the journal
record's spec digest, ward finishes the run from the record alone and ends it
lost (or canceled), over refusing it, as before, and over loosening the
digest. The stage driver rebuilds the spec through the current build, so a
build that changed the launcher's argv, environment, or mounts while a run's
journal was open can never match it. The refusal was retryable, so recovery
ran again on every pass and nothing ended the run: its workspace volume and
runtime objects stayed, and its auth-store window ended only at expiry. The
update drain keeps most updates from crossing an open journal, but a crash or
an undrained restart still reaches this state. The digest is the tamper check
that keeps a record from resuming under another spec, so it stays exact.

## What the Record-Only Path Trusts

- **The record, not the spec.** Past Recover's run-ID and record checks, the
  path reads nothing from the spec. It skips every spec-based re-gate (the
  record's lease naming the spec's identity and holder, the prompt and input
  proofs, the launch state, the observed base, the identity-volume binding):
  each compares the record with a spec it no longer trusts.
- **Deletes steer exactly as the existing loss does.** Teardown reaps by the
  record's ownership token and the run's deterministic names. Since the spec
  can't say which roles ran, every role's claim is marked; a claim for an
  object the run never made only costs an inspection, because teardown reaps
  on ownership evidence alone.
- **The window still releases only after the full-token audit.** The lease or
  read hold is re-gated by exact equality with the live store row, as before,
  and released only once the audit finds nothing carrying the token. One
  check is gone: on the spec path the record's lease must name the spec's
  identity and holder. The record-only path relies on the record alone, which
  the atomic open wrote with the store row, plus the exact-window match.
  Chose this because the threat model trusts the daemon's database, and a
  damaged row would need another window's exact holder, fence, and bounds to
  release it.

## What It Gives Up

- **No adoption or delivery.** Adopting a workspace and reading failure
  evidence need the spec, and the digest is what bound the run's work to the
  admission the stage rebuilt the spec from. With that binding broken,
  nothing the run made is delivered. A writer-complete open record ends
  lost with no exporter started. The engine reruns a root implementation
  after a restart loss (#3105); other invocations get the ordinary
  execution-failure card.
- **A closed completed record loses its export.** Recovery reports a loss for
  a closed completed or failed record without a runtime call, and never reads,
  moves, or removes the recorded export directory. Re-verifying that export
  would not read the spec, so this is a choice, not a limit: the issue
  contract keeps a mismatch from delivering anything. Nothing reclaims that
  directory: the export sweep keeps a directory a closed record names. Before
  this change the same run was stuck with the directory kept, so this adds no
  leak. The window is narrow: the record closed completed and the daemon
  stopped before the stage moved past `phaseRunning`.
- **Old-encoding records now end lost rather than refused.**
  `2026-11-17-2053-drop-old-ward-shapes.md` (#3326) had a record whose digest
  matched only a pre-size encoding refused at recovery. It still never resumes
  as the current shape, which was the point of that decision; it now ends as a
  logged loss instead of retrying forever.

## A Live Cancel Commits Its Result

`Driver.Cancel` on a live post-journal run returned once the session unwound,
with ward's journal closed canceled but the stage intent still `phaseRunning`,
because the result commit won't end that phase without ward's teardown proof.
`Collect` then reported the result not ready, which broke the
`StageDriver.Cancel` promise to commit a canceled result. Chose to read ward's
closed canceled journal as that proof inside `Cancel`, the way restart
recovery already does, over a force-terminal commit that skips it.
`CancelAndConfirm` keeps its order: its fresh absence proof still comes before
any terminal commit, so it skips this inline commit. `Driver.Close` is not a
cancellation instruction and still leaves the phase for the next process. A
cordoned run also skips it: its recovery doesn't go through ward and may wait
on its host's run-end proof, and the cordoned class is outside #385.

## Refute-First Findings

- **The extracted teardown sequence and window re-gate changed behavior.**
  Disproved: a line diff of the old inline code against the helpers differs
  only in return shape and in passing the run ID, and the read-hold seam is
  looked up from the record's claim, which the spec path has already required
  to equal the spec's.
- **The inline reconcile in `Cancel` could resume canceled work.** Disproved by
  trace: only `phaseSeeding`, or `phaseRunning` with no journal, resumes. A
  live cancel that found no journal commits canceled before the reconcile, and
  a journal exists only after `phaseRunning` was persisted, so the reconcile
  reaches ward recovery, never a resume.
- **A difference in the rebuilt spec that isn't a build change now destroys
  work.** Allowed by this decision. The spec also carries current state: the
  Claude provider mounts the identity's current auth-store volume, so a
  rebind or re-enrollment while a journal is open also changes the digest,
  and an adoptable run then ends lost. Before, the same run was stuck and
  never adopted either. A rebuild that fails outright, or a spec the new
  build refuses to validate, still retries forever; the issue leaves that
  class out of scope.

Revisit when a build must change a spec's launcher while keeping runs
adoptable across the update; that needs a versioned spec digest, not a looser
one.
