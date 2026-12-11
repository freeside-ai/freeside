# Per-Entity Content Digest on Run and Task Snapshots

Chose an optional `content_digest` field (typed as `Digest`, `sha256:` plus
lowercase hex) computed on read over a stored per-entity revision column or a
redefined `as_of_revision` (#4564).

## Why a Computed Digest, Not a Stored Revision

`Bootstrap`, `ListRuns`, `GetRun`, and `currentTaskSnapshot` stamp
`as_of_revision` with `server_state.revision`, which advances on every store
write. Redefining `as_of_revision` would break the contract rename rule and
three Swift consumers that depend on it as the server revision
(`SyncCoordinator.swift`, `TaskStopModel.swift`).

A stored per-entity revision column was rejected because only about 22 of the
daemon's 182 tables carry `as_of_revision`, while run and task timelines read
across many of the others (milestones, invocations, usage observations, review
rounds, admissions, verifications, hold spans, and outcomes). Keeping a stored
column in sync across every writer would be fragile and require a migration.
Computing a SHA-256 digest of the wire JSON on read guarantees coverage of every
field served by the entity's routes without storing duplicate state. The digest
is opaque and compared only for equality; it is not ordered and not a revision.

## Coverage and Exclusions

Each digest hashes the entity's wire structs (`Run` plus `RunTimeline` for
`RunSnapshot`; `Task` plus `TaskTimeline` for `TaskSnapshot`) after applying
`renderHold`, rather than a hand-picked field list, so future wire additions
are covered automatically.

- **Run `content_digest`:** covers everything `GET /runs/{run_id}` and
  `GET /runs/{run_id}/timeline` serve (the `Run` projection and `RunTimeline`,
  including milestones, hold, invocations, review rounds and dispositions,
  admissions, verifications, outcomes, hold history, completion, and billable
  cost so far).
- **Task `content_digest`:** covers everything `TaskSnapshot` and
  `GET /tasks/{task_id}/timeline` serve (the `Task` projection and
  `TaskTimeline`). It does not fold in its runs' digests: a run-only change
  such as a new billable cost reading moves the run's digest and leaves the
  task's digest unchanged.
- **Excluded from every digest:** values that move without a recorded write:
  `as_of_revision`, `as_of`, `clocks` (computed at `as_of`), and
  `current_verification_step` (in-memory verification progress). Content served
  only by other routes, such as transcripts and retained reviewer output, is
  also outside the digest.
- **Optional and additive:** `content_digest` is omitted from `required` so
  `x-compatibility-level` stays at 4. Older daemons omit it, and clients treat
  an absent digest as unknown (refetch).
- **Damaged timelines omit the digest:** when an entity's snapshot projects
  cleanly but its timeline fails with `ErrRunObservationIntegrity`, the
  snapshot is still served without `content_digest` rather than dropping the
  entity from the listing. Non-integrity errors still fail the request.

## Shared Read Path and Measured Bootstrap Cost

`Bootstrap`, `ListRuns`, `GetRun`, `GetRunTimeline`, `ReadTaskTimeline`, and
`currentTaskSnapshot` share one run loader (`loadRun`) so each run's
observation is authenticated once and its facts are read once per request.
`Bootstrap` passes its loaded runs and each run's attention items, bucketed
once by #4643's `bucketAttentionItemsByRun`, into task timeline projection
instead of re-listing them per task.

To avoid O(R^2) per-run full-table scans on listing reads, `Bootstrap` and
`ListRuns` preload the batchable tables once per transaction and group rows by
run before calling `loadRun`. Single-entity reads stay scoped, as #4643 made
them: `GetRun`, `GetRunTimeline`, `ReadTaskTimeline`, and `currentTaskSnapshot`
read only their own runs and those runs' attention items, and call `loadRun`
with the per-run readers instead of the whole-table preload:

- **Review tables:** whole-table readers (`ListAllReviewRequests`,
  `ListAllReviewRecords`, `ListAllReviewFailures`, and
  `ListAllFindingDispositions` in `daemon/internal/store/review_requests.go`
  and `daemon/internal/store/review.go`) share the existing row-decoding and
  validation logic; the existing per-run readers delegate to them and filter by
  run without changing behavior. `runReviewFactsFromInputs` consumes the
  preloaded rows for each run.
- **Execution admissions:** `ListTaskExecutionAdmissionRecords` is called once
  per distinct task and grouped by `admission.RunID` (any run with an empty
  `TaskID` keeps the per-run call), and `runAdmissionFactsWithExecutions`
  consumes the grouped rows. Single-entity routes keep using the per-run
  readers.

Timed on two 300-run, 10-task SQLite fixtures (30 runs per task, each with an
execution admission, export, dispatched outbox entry, three milestones, and an
invocation observation; 60 hold spans; 10 task lines; 5 iterations after 1
warmup):

- **Fixture 1 (150 review requests, no review records, failures, or
  dispositions):**
  - Baseline (`4668d2595`): `Bootstrap` min 79.7ms, median 80.4ms, max 80.4ms
    (mean 80.1ms); `ListRuns` median 66.0ms.
  - With `content_digest`: `Bootstrap` min 103.5ms, median 104.5ms, max 105.7ms
    (mean 104.6ms, ~1.30x); `ListRuns` median 93.6ms (~1.42x).
- **Fixture 2 (300 review requests: 150 with a review record, finding,
  adjudication, and finding disposition; 150 with a review failure):**
  - Baseline (`4668d2595`): `Bootstrap` min 141.7ms, median 143.6ms, max
    144.8ms (mean 143.5ms); `ListRuns` median 68.8ms.
  - With `content_digest`: `Bootstrap` min 170.6ms, median 171.9ms, max 174.2ms
    (mean 172.4ms, ~1.20x); `ListRuns` median 157.9ms (~2.30x).

After rebasing onto #4643, the in-repo `AtScale` benchmarks (`go test -run '^$'
-bench AtScale -benchmem -count=5 ./internal/signet/`, medians, Apple M6)
against `61617b935`:

- **`Bootstrap`:** 200 runs 43.7ms to 56.1ms (~1.28x); 800 runs 169.4ms to
  224.2ms (~1.32x).
- **`GetRun`:** 200 runs 5.8ms to 5.8ms; 800 runs 21.5ms to 21.7ms, so the
  scoped single-run read keeps #4643's gain.
- **`ListRuns`** (a scratch benchmark on the same fixture, not committed): 200
  runs 35.5ms to 44.5ms (~1.25x); 800 runs 140.9ms to 187.7ms (~1.33x). This
  fixture has no review records, so it doesn't replace Fixture 2's ~2.30x,
  which wasn't re-run.

## Revisit When

Revisit the `Bootstrap` and `ListRuns` read paths if real stores with many
runs show latency growth from the remaining per-run reads (such as
`EffectiveFindingDispositions` inside `ReadRunOutcomes` when many runs carry
review records), at which point batching those reads, an in-memory cache, or a
narrower digest can be weighed. Follow-up Swift client adoption is tracked in
#4574.
