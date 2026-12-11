# Read a Run's Admission Records by Its `run_id` Index

Unit #4555. Tier A by path (`daemon/internal/store/execution.go`).

## Decision

Chose the run-scoped read (`WHERE run_id = ? ORDER BY rowid`, through the
existing `execution_admissions_run` index) over the full-table scan for
`ListRunExecutionAdmissionRecords`. `Bootstrap`, `ListRuns`, and
`BillableCostSoFar` call it once per run, so the scan cost every run times
every admission row, each about 3 KB of JSON to decode. The function now
delegates to `listRunExecutionAdmissions(ctx, runID, false)`, the helper
`checkHandoffTipAudit` already uses, with the same row decode and
column-versus-body check.

## What Changed When a Row Is Bad

The full scan came in with Populate Attention Card Facts (3b1c57483) to
cover producer completeness: any bad admission row anywhere failed every
run's read. The owner's contract on #4555 accepts narrowing that:

- A corrupt row now fails only the read of the run its `run_id` column
  names.
- A row whose `run_id` column disagrees with its body still fails with
  `errRowInconsistent`, but only when the column's run is read. The run its
  body names no longer sees it, and reads no rows for it.

This is acceptable because the daemon's own database is trusted (AGENTS.md,
Threat Model), and no production write can make column and body disagree
(below). So the disagreement case needs a hand edit, which the threat model
places out of scope. The `execution admission` subtest of
`TestCostCompletenessEnumerationsRejectCopiedRunIDTamper` now reads the
column's run, where the refusal still happens, and pins that the body's run
reads no rows. The sibling `review failure` subtest and `ListReviewFailures`
keep their full scan; this unit doesn't change them.

## Refute-First Record

A fresh-context reviewer tried to break each claim, and an old-versus-new
comparison ran over generated databases.

- **Column and body agree on every row the daemon writes: confirmed.** The
  only production writes are the admission insert, which takes `run_id` from
  the encoded admission, and `SupersedeUnstartedExecutionAdmission`'s update.
  The update never writes `run_id` and refuses a fresh admission whose run
  differs from the stale one. The contract's "nothing updates a row" was
  slightly wrong, since that update exists, but its conclusion holds. No
  migration after the baseline rewrites these rows, and restore copies whole
  rows.
- **Same rows in the same order: confirmed by a check.** A scratch test,
  not committed, kept the old scan-and-filter body and compared it with the
  new read over 20 seeded databases, each with up to 7 runs and up to 45
  valid admissions. Every run and an unknown run returned equal slices. Both
  queries order by `rowid`, so `runBase`'s `admissions[0]` is the same row.
- **No Tier A caller relied on another run's bad row: confirmed.**
  `admission.go` (`readTaskMode`, `writerClass`, `runBase`) and
  `candidate_writers.go` (`candidateRoute`) each use only the rows of the
  run they pass in. `readTaskMode`'s task branch already selected by the
  column through `ListTaskExecutionAdmissionRecords`. The other callers
  (`usage_observation.go`, `daemoncompose/agent_retirement.go`, `router.go`,
  `specifier_triage.go`, `signet/admission_facts.go`,
  `cmd/freesided/task_record.go`) also read one run's rows. The only check
  that gets looser is agent retirement, where a row moved by hand no longer
  blocks retirement for every run; that is the same hand-edit case.
- **The tests aren't vacuous: confirmed by a check.** Both the new
  `TestRunAdmissionRecordsReadOnlyTheirRunsRows` and the changed subtest fail
  against the old scan and pass against the new read.

## Revisit When

A production path starts writing `execution_admissions.run_id` other than
the insert, or the threat model stops trusting the daemon's database.
