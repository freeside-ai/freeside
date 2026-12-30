# Performance Measurement and Optimization

This document is the central map for measuring and optimizing Freeside
performance across every layer and setting: the core measures and their
non-regression integrity guards, where each measure comes from today, noise
discipline, and Freeside-specific measurement traps. Performance observation
is strictly read-only and never grants authority: `freeside.db` remains the
single workflow record ([§8](plan.md#8-observability-and-optimization-telemetry)),
and nothing measured or reported here admits, routes, or authorizes work
(tracker #4679). This guide sets no numeric plan-level thresholds or SLAs.

## Measures and Integrity Guards

Every performance measure below is paired with the integrity guard that stops
an optimization from improving the number by weakening correctness, isolation,
or evidence.

- **Workflow run wall clock, active-vs-elapsed share, hold share, and tokens
  per ready PR** (closed #3231, open #2093, [§8](plan.md#8-observability-and-optimization-telemetry)):
  Measures end-to-end task throughput, how much elapsed time is spent in
  active agent or verification work versus waiting on holds or operator
  decisions, and total token spend per ready pull request.
  - **Integrity guard:** Unchanged review rounds and finding-disposition
    rigor, unchanged verification verdicts and check-proof gates, unchanged
    closure gates, and no skipped specification or handoff steps (#2093).
- **Cordoned execution and verification throughput** (#4569, #4573, #4817):
  Measures verification wall time across room queues (#4569) and task
  checkout and re-clone time (#4573), alongside Cordoned launch, seed,
  execution, release, and persistence latency. For a local cordoned host,
  [replay #4794](../daemon/README.md#benchmarking-cordoned-verification).
  Pair the recorded start and verdict by invocation. Compare the same patch
  on each revision's approved base recipe. Include admission, total elapsed
  time, overlap, and slot waits. Separate warm, cold, uncached-test,
  one-place, failure, and full-recipe runs. The Ward,
  project-image, and `macverify` paths are gone (#4634), so optimization work
  targets Cordoned execution and verification.
  - **Integrity guard:** Serial-equivalent failure and transcript semantics
    for verification (#4569: a failure at ordinal k lets earlier steps
    finish, cancels later ones, and records steps up to k exactly as a
    serial run would); an unchanged checkout tree and base commit for a task
    (#4573); and unchanged host-launcher boundary checks
    (`daemon/internal/cordonhost/doc.go`), including the build handshake,
    bounded seed and input-file tree validation, and export archive
    validation, credential scanning, and receipt binding.
- **Daemon sync bootstrap and SQLite store transaction wait and hold time**
  (#4577): Measures full-store sync projection latency (`Bootstrap` and
  single-run reads) and how long callers wait for or hold the store's
  transaction lock. Measured by `freesided perf runtime` (`tx_stats`) on a
  live daemon and `BenchmarkStoreContention` in
  `daemon/internal/store/read_write_bench_test.go`.
  - **Integrity guard:** Keep `locking_mode(EXCLUSIVE)` on supervised
    writable databases, `_txlock=immediate` on writable transactions,
    `synchronous(FULL)`, `foreign_keys(1)`, and read-boundary re-gating and
    integrity checks intact.
- **Swift app sync, cache, and UI hitch responsiveness** (#4577): Measures
  client sync ingestion, local cache refresh, and main-thread frame or hitch
  latency across operator views.
  - **Integrity guard:** Unchanged snapshot correctness, revision and
    content-digest consistency, no dropped attention items or silent stale
    renders, and unchanged decision-first card ordering and accessibility.
- **CI and test suite wall time** (#1877, #4817): Measures local test runtime and
  pull request workflow duration across daemon, app, and convergence jobs.
  [Profile integration replay preparation](../daemon/README.md#profiling-integration-replay-preparation)
  to count Git calls separately from timing the tests. Compare whole
  verification runs with `--fresh-change` to exclude Go result reuse for the
  engine and integration partitions.
  - **Integrity guard:** Unchanged test coverage, shard completeness
    ([`daemon/README.md`, CI Shards And Coverage Evidence](../daemon/README.md#ci-shards-and-coverage-evidence)),
    race, lint, and vet checks, and screenshot regression determinism. Each
    integration case needs private writable fixtures and must run its own
    verification and publication steps. Never skip, weaken, or exclude a
    failing or slow check to lower wall time.

## Where Each Measure Comes From

Component-specific CLI flag tables live in `daemon/README.md` and
`app/README.md` rather than here; follow the linked sections for exact
command invocations. A flag appears below only when the flag itself is a trap
or opt-in gate.

| Layer or Setting | Existing Tools and Benchmarks | Component Reference |
| --- | --- | --- |
| Microbenchmark | Daemon benchmarks: `daemon/internal/signet/sync_scale_bench_test.go` (`BenchmarkBootstrapAtScale`, `BenchmarkGetRunAtScale`), `daemon/internal/store/read_write_bench_test.go` (`BenchmarkStoreRead`, `BenchmarkStoreWrite`, `BenchmarkStoreContention`, which needs a fixed count such as `-benchtime 200x` to contend), `daemon/internal/engine/reconcile_bench_test.go` (`BenchmarkReconcileSteadyState`, `BenchmarkReconcileActiveWork`), `daemon/internal/importer/import_bench_test.go` (`BenchmarkImportWorkspace`, `BenchmarkMatchesAllowlist`, `BenchmarkContainsSecret`), and `daemon/internal/importer/ignored_test.go` (`BenchmarkIgnoreRulesDeepPaths`). Run daemon benchmarks through `scripts/check.sh daemon test` (never bare `go test`) or `scripts/perf-bench.sh` (`calibrate`, `capture`, `interleave`, `compare` with `perf-bench/v1` JSON, and `merge-profiles`). Swift app: `app/Tests/FreesidePerformanceTests/` (`XCTMetric` suite on macOS, opt-in via `FREESIDE_APP_PERF_TESTS=1`), `OSSignposter` intervals under `ai.freeside.app` (`app/Sources/FreesideModel/Signposts.swift`), and `app/scripts/perf-xctrace.sh` (`freeside-perf-xctrace/v1` JSON for signposts and animation hitches). | [`daemon/README.md` (Benchmarks)](../daemon/README.md#benchmarks), [`daemon/README.md` (Benchmarking With perf-bench)](../daemon/README.md#benchmarking-with-perf-bench), [`daemon/README.md` (Local Test Runs on a Shared Machine)](../daemon/README.md#local-test-runs-on-a-shared-machine), [`app/README.md` (Measuring Performance)](../app/README.md#measuring-performance), [`app/README.md` (Build and test)](../app/README.md#build-and-test) |
| Hermetic scenario | Daemon hermetic scenario harness and integration benchmarks in `daemon/internal/integration/workflow_bench_test.go` (`BenchmarkFakeWorkflowLifecycle`, `BenchmarkSeededSteadyState`) and `daemon/internal/integration/checkpoint_bench_test.go` (`BenchmarkCheckpointBackupHealth`), compared with `scripts/perf-bench.sh` (`perf-bench/v1`); `scripts/daemon-test-report.py` measures local daemon `go test` package and test wall time, counts hardened and other git calls, and detects competing test processes under the shared slot limit; `scripts/cordoned-verify-bench.py` times isolated local cordoned verification, records host load and check evidence, and excludes invalid or shared trials. | [`daemon/README.md` (Benchmarks)](../daemon/README.md#benchmarks), [`daemon/README.md` (Benchmarking With perf-bench)](../daemon/README.md#benchmarking-with-perf-bench), [`daemon/README.md` (Benchmarking Cordoned Verification)](../daemon/README.md#benchmarking-cordoned-verification), [`daemon/README.md` (Run A Scenario)](../daemon/README.md#run-a-scenario), [`daemon/README.md` (Measuring Local Test Time)](../daemon/README.md#measuring-local-test-time) |
| Dev or attended `deputy` run | `domain.WorkHoursOf` (`daemon/internal/domain/work_hours.go`) and `domain.RunClocksOf` (`daemon/internal/domain/run_clocks.go`) compute active and elapsed clocks and hold intervals from [§8](plan.md#8-observability-and-optimization-telemetry) records (closed #3231); both are derived at read time and served by the daemon API (work hours over `GET /work-hours`, run clocks in the sync and task-timeline reads). `freesided inspect run-breakdown` (`daemon/cmd/freesided/inspect_run_breakdown.go`, `freeside-run-breakdown-v1`) reports per-run phase, verification, and hold breakdowns (pass `-approved-recipe` for unapproved or retained digests when reading a stopped database directly). `freesided cause-counts` (`daemon/cmd/freesided/cause_counts.go`) prints how often each typed cause occurred over a period and the previous period, and how often each hold reason held runs and for how long (a direct source for hold share, closed #3231). `freesided perf` (`daemon/cmd/freesided/perf.go`) reads live `runtime` metrics and `tx_stats` (`freeside-perf-runtime-v1`), `profile` captures (`freeside-perf-capture-output-v1`), and `trace` flight-recorder dumps (`-flight-recorder` defaults to on in `dev` and `ephemeral`). Use `freesided inspect` to read a task's record. | [`daemon/README.md` (Run Observation Contract)](../daemon/README.md#run-observation-contract), [`daemon/README.md` (Running a Dev Daemon)](../daemon/README.md#running-a-dev-daemon), [`daemon/README.md` (Run An Unreleased Build With The Deputy)](../daemon/README.md#run-an-unreleased-build-with-the-deputy), [`daemon/README.md` (Read A Task's Record)](../daemon/README.md#read-a-tasks-record), [`daemon/README.md` (Profile A Running Daemon)](../daemon/README.md#profile-a-running-daemon), [`daemon/README.md` (Break Down Where Runs Spend Time)](../daemon/README.md#break-down-where-runs-spend-time), [`daemon/README.md` (Count How Often Each Cause Occurred)](../daemon/README.md#count-how-often-each-cause-occurred) |
| Live production | Read-only live reads over the peer-UID-verified local control socket: `freesided inspect` (including `freesided inspect run-breakdown`, `freeside-run-breakdown-v1`; pass `-approved-recipe` only for stopped direct reads), `freesided cause-counts` (`daemon/cmd/freesided/cause_counts.go`), and `freesided perf` (`runtime` returning `freeside-perf-runtime-v1`, `profile` returning `freeside-perf-capture-output-v1`, and `trace` when started with `-flight-recorder=true`, which defaults to off in `prod`). Use `freesided snapshot` over the local control socket only for a fact no read covers. `scripts/token-report.py` reports tokens per ready PR against a hand-run baseline from `freesided inspect`, inference-budget ledgers, saved allowance readings, and local transcripts. | [`daemon/README.md` (Inspect A Live Database)](../daemon/README.md#inspect-a-live-database), [`daemon/README.md` (Profile A Running Daemon)](../daemon/README.md#profile-a-running-daemon), [`daemon/README.md` (Break Down Where Runs Spend Time)](../daemon/README.md#break-down-where-runs-spend-time), [`daemon/README.md` (Control Socket and Pairing Codes)](../daemon/README.md#control-socket-and-pairing-codes), [`daemon/README.md` (Read A Task's Record)](../daemon/README.md#read-a-tasks-record), [`daemon/README.md` (Count How Often Each Cause Occurred)](../daemon/README.md#count-how-often-each-cause-occurred) |
| CI | `scripts/ci-run-durations.sh` prints workflow job and step seconds and successful-job medians, and its `--cohort` mode reports each class of pull request and `main` run: wall time, critical-path execution and queue wait, longest job, runner-acquisition losses, and `fleet-mini` runner-seconds; `scripts/convergence-phases.py` reports phase medians for app convergence jobs, or with `--daemon-only` for daemon-only ones, for one runner pool with `--pool`. Build-cache support (not a timing report): `scripts/swift-build-times.py` records and restores tracked source file modification times by content hash so a restored SwiftPM `app/.build` cache avoids recompiling unchanged modules. | [`daemon/README.md` (CI Shards And Coverage Evidence)](../daemon/README.md#ci-shards-and-coverage-evidence), [`app/README.md` (Build and test)](../app/README.md#build-and-test) |

## Running a Performance Audit

Use the `audit-performance` repository skill
([`.claude/skills/audit-performance/SKILL.md`](../.claude/skills/audit-performance/SKILL.md),
mirrored as a plain copy in
[`.agents/skills/audit-performance/SKILL.md`](../.agents/skills/audit-performance/SKILL.md))
to run a structured, read-only performance audit across these layers. Invoke
it as `/audit-performance` in Claude Code or `$audit-performance` in Codex.
The skill starts from macro workflow and CI reads, checks load and noise
discipline, dispatches to the right layer tool, and returns a ranked findings
table tied to the measures and integrity guards above without editing
production code.

## Noise Discipline

Treat single-shot timings on a workstation or shared CI runner as hints, not
proof. Follow four practices before claiming a speedup or regression:

- **Interleaved A/B runs:** Alternate base and candidate iterations (A, B, A,
  B, and so on) rather than running all base iterations followed by all
  candidate iterations. For Go benchmarks, `scripts/perf-bench.sh interleave`
  alternates base and head round by round and `scripts/perf-bench.sh compare`
  runs `benchstat` on the paired outputs. Interleaving spreads thermal drift,
  background daemons, and OS scheduling changes across both sides.
- **A/A noise calibration:** Run base against base first with
  `scripts/perf-bench.sh calibrate` to establish the host's noise floor on
  the target benchmark or suite. Do not claim a win smaller than the A/A
  spread.
- **Environment fingerprinting:** Record the machine model, OS version, CPU
  core count, Go and Swift toolchain versions, git binary and version (for
  test suites), exact base and candidate commit SHAs, and active overrides
  such as `DAEMON_TEST_MAX_RUNS` or `GOMAXPROCS`. For Go benchmarks,
  `scripts/perf-bench.sh` writes `git_sha`, `os`, `arch`, `cpu`,
  `go_version`, `gomaxprocs`, `ncpu`, `cache_state`, and run settings into a
  `fingerprint.json` sidecar, and `scripts/perf-bench.sh compare` refuses
  mismatches in those fields by default.
- **Host-load checks and slot isolation:** Check 1-, 5-, and 15-minute load
  averages before and after the run, and verify no competing builds or test
  processes overlapped it. `scripts/perf-bench.sh` samples 1-minute load
  during timed passes and refuses comparisons when peak load exceeds `ncpu`.
  For daemon tests, `scripts/daemon-test-report.py` records host load and
  shares the `DAEMON_TEST_MAX_RUNS` slot lock, `.noindex` `TMPDIR` and `HOME`
  isolation, and `GOMAXPROCS` sizing with `scripts/check.sh daemon test`
  ([`daemon/README.md`, Local Test Runs on a Shared Machine](../daemon/README.md#local-test-runs-on-a-shared-machine)),
  and marks a run `shared` if another `go test` or `.test` process was seen.
  A `shared` run cannot serve as a baseline.

## Daemon Steady State

Use two clean checkouts containing the same benchmark. Reserve the host
across warm-up, calibration, and each comparison. Record competing builds
and load throughout. Discard and repeat contaminated pairs.

```sh
out=$(mktemp -d)
export FREESIDE_STEADY=connected
bench=('^BenchmarkDaemonSteadyState$' --benchtime 1x ./internal/integration)
bash scripts/perf-bench.sh calibrate --checkout "$base" --out "$out/aa" \
  --rounds 2 --bench "${bench[@]}"
bash scripts/perf-bench.sh interleave --base "$base" --head "$head" \
  --out "$out/ab" --rounds 3 --bench "${bench[@]}"
bash scripts/perf-bench.sh compare "$out/ab/base" "$out/ab/head"
```

Repeat the comparison in separate output directories with
`FREESIDE_STEADY=idle` and `FREESIDE_STEADY=active` for controls. The idle
control has no client or new input. Each fixture has two abandoned
workflows with 2,243 and 257 superseded quarantine notices, 249 past
deliveries, two approval commands, and six open workflows. Warm up
reconciliation, publication, cancellation, delivery, and bootstrap before
starting the loops with 100 ms busy and 1 s idle intervals, revision and
completion wakes, and a 5 s delivery fallback. Publication uses attended
mode, which checks pending requests, reevaluations, and continuations
without launching verification. The closed episodes have no outstanding
cards. This measures replay cost after cleanup. Separate regression tests
cover late arrivals and the first retirement after restart.

A separate process bootstraps at the start, then requests the revision
every second. A changed epoch, revision, unattended state, lineup, or
project list triggers a new bootstrap and task timeline. Count late ticks
missed by a full period. A submitted notification becomes due about a
quarter of the way through. Submit an approval halfway through, or five
approvals at the first five sevenths of the active window, independently
of completion. Count completion when the client sees the feedback card.
Report peak outstanding approvals, maximum time to visibility, and time
from the final offer to its visibility. Fail on a missing completion,
retry, or final revision, or an idle revision change.

The measured process hosts the daemon and loopback notifier. Include
in-flight work through shutdown. Divide process user plus system CPU
seconds and the sum of per-kind transaction hold seconds by actual elapsed
seconds. Include rolled-back transactions once. Compare the two medians
on the same connected windows. Report wait totals, client bootstrap time
including decoding, allocation rate, and GC counts alongside them.

## Measuring Tokens per Ready PR

Raw tokens count every token of every provider turn: uncached input, cache
creation, cache reads, and output, from submission through the first ready
pull request, including every attempt, retry, and repeat review. Judgment
calls are counted separately as output tokens.

- **Turns times context is the cost.** Each turn replays the whole context.
  On the #4818 baseline, a turn replayed 66,000 to 87,000 tokens, most of it
  the project's and operator's instructions, which Freeside does not own.
  Profile a stage by its turns and its first-turn context before changing
  anything: a stage's total is close to its turn count times its context.
- **Score pairs, not runs.** `python3 -I scripts/token-report.py --paired
  PAIRS.json` scores a list of cases, each with a `baseline` and a
  `candidate` sample of one task: its `freesided inspect task` record, its
  transcripts, its review records, its inference-budget ledger, a cutoff
  time, and its `conditions`. It refuses a pair whose conditions differ, a
  role whose provider, model, or effort differs between the sides, a reused
  submission, incomplete usage, and a ready task without a passing
  verification and a review of the published head. It reports each task's
  stages (turns, first-turn input, the four token metrics, total), first-pass
  success, and the reduction of the candidate median against the baseline
  median over pairs where both sides reached ready. A side that failed is
  listed and leaves its pair out of the reduction, so read the matched count
  and each failure beside the number; the report enforces no minimum.
- **Freeze before optimizing.** Fix the cases, the split into tuning and
  held-out validation, the scoring script, and the stop rules first, then
  reproduce the baseline. Keep validation cases unread while tuning. Match
  the base commit, input, models, effort, cache state, and review policy,
  and keep project and operator instructions byte-for-byte equal across a
  pair.
- **Price the proof before the first paid run.** Count the pairs the
  target needs, times one baseline and one candidate run, plus any task the
  target caps on its own and a margin for a pair that a failed side drops.
  Price a run from recorded tasks of that size, and set that budget aside.
  Spend on noise repeats and tuning only what is left; when the budget
  can't cover the proof, say so before spending. Once the first baseline
  run is profiled, write the change while the other repeats run, and keep
  its builds and checks off the benchmark host during a measured stage. On
  #4818 the baseline repeats came first, and the held-out validation went
  unfunded.
- **Report everything.** Report every submission, including failed and
  refused ones, and each change's incremental gain. Three baseline runs of
  one #4818 tuning case spread from 2.43M to 2.93M tokens, so one candidate
  run inside that spread proves nothing.

## Measuring Landing and Cleanup Attention

For #5099, compare **deliberate human interventions per PR presented**
on Freeside. Count actions, never sessions or minutes. Use the same
sampling, counting, and safety rules on both sides. Only the owner judges
the result (#5098). A populated sample, a lower count, or a passing
fixture alone cannot establish success. The report in the
[cutover rehearsal](production-walkthrough.md#rehearse-on-fixtures) comes
from a fixture and is never a live result.

### Freeze the Sample Before Activation

1. Freeze UTC boundaries and follow-up in #5096 before either switch.
   Include the start and exclude the end. Take seven days ending at first
   activation and seven starting when both responsibilities are active.
   Extend the baseline earlier and the trial later by whole days until
   each has ten or more presented PRs and at least one merge among them.
   Report any intervening rollout separately.
2. Observe until the window end, or predeclare the same additional
   follow-up duration for both windows. Exclude the cutoff itself.
   Preserve the original baseline and flag later activity under a
   different regime. If records are incomplete, collect prospectively
   and delay first activation until the baseline is usable. Never switch
   a writer to recreate history.
3. Reconcile presentations, approvals, hand-backs, merges, and cleanup
   entries by base repository and PR number. Look back before the start.
   Check every host for cleanup on PRs closed before snapshot coverage.
   The earliest qualifying event assigns the PR once. An open PR alone
   doesn't qualify. Include all origins and routes, even unsuccessful
   work, bypasses, external merges, and owner takeovers. Carryovers
   appear for reconciliation only. Later activity stays with the
   original cohort. The Later column marks activity from the window
   start for carryovers and from the end for new PRs.

### Replay One Window

Keep snapshots and tallies private and outside git. Use an existing
`forge.json` with roles and timelines covering the window through the
cutoff, read no earlier than the cutoff. Run once per window, including
the baseline alone before activation. Replay needs neither network nor
git and leaves both files and the merge cache untouched.

```sh
python3 -I scripts/landing-measures.py --offline --snapshot "$snapshot" \
  --attention "$tally"
```

Use one tally per repository and phase (`baseline`, `rollout`, or `trial`).
This incomplete example shows a batch start and an exceptional decision.
Use UTC seconds and record facts as of the cutoff.

```json
{
  "repo": "freeside-ai/freeside",
  "phase": "baseline",
  "start": "2026-09-01T00:00:00Z",
  "end": "2026-09-08T00:00:00Z",
  "cutoff": "2026-09-08T00:00:00Z",
  "coverage": false,
  "actions_complete": true,
  "events": [
    {"pr": 12, "kind": "presented", "at": "2026-09-01T10:00:00Z"},
    {"pr": 13, "kind": "cleanup", "at": "2026-09-01T10:00:00Z"}
  ],
  "actions": [
    {"id": 1, "kind": "start", "prs": [12, 13], "at": "2026-09-01T10:00:00Z"},
    {"id": 2, "kind": "decide", "prs": [12], "at": "2026-09-01T11:00:00Z", "estimate": true}
  ],
  "prs": {
    "12": {"origin": "other", "route": "held", "eligible": "yes",
           "landing": "mixed", "cleanup": "none", "failed": "yes",
           "outcome": "not-due", "hosts": 0, "incidents": []}
  }
}
```

- **Events** supplement the snapshot. Use `presented`, `approved`,
  `withdrawn`, `hand-back`, `merged`, or `cleanup`. Match exact event times
  to deduplicate. Distinct merge times flag a possible duplicate. The
  report uses the first qualifying approval for latency even after
  withdrawal and renewal. It flags merges without an active approval.
  Current write, maintain, or admin roles are proxies for historical
  permissions. A missing timeline or earlier unknown-role approval
  leaves latency unknown until independently reconciled. Neither a label nor this report
  grants authority, proves automation, or establishes human action.
- **Actions** count one deliberate human act to initiate, retry, repair,
  or finish either responsibility. Use `start`, `retry`, `repair`, `dictate`
  (specify a fix), `decide` (exceptional decision), or `finish`. Routine
  `review` and `approve` are separate. Give each act a stable positive
  integer ID and all affected PRs. Repeat the same record for duplicate
  evidence. Conflicting IDs require reconciliation. Rows show linked
  actions, with `~` for manual estimates. Charge each act once to the
  latest affected cohort, even on unsuccessful work. This keeps a batch
  launched for new PRs and carryovers from disappearing after the earlier
  cutoff. Reconcile actions outside cohort totals separately, including
  late work solely on carryovers. Never add carryovers to the denominator.
- **Coverage** means all entries and outcomes through cutoff have been
  reconciled. Set `coverage` and `actions_complete` independently. Only
  an explicit complete actions list establishes zero. For a missing
  timeline or unknown role, supply missing events and set that PR's
  `history_verified` to true only after independent reconciliation.
  Use that flag alone as the PR's record to confirm that routine review
  or approval never led to landing or cleanup. Missing entries
  for interventions still leave totals unknown. Resolve conflicts before
  comparing. Omit unknown facts (`?`) and record observed zeros explicitly.

Use structured facts per PR. Never paste chats or provider output.

| Field | Owner Observation |
| --- | --- |
| `origin`, `route` | Authored by `freeside` or `other`. Record the principal route as `normal`, `held`, `unsupported`, `bypass`, `direct`, `external`, or `takeover`. |
| `eligible`, `failed` | `yes` or `no` for supported work under the same predeclared rules on both sides, and for any failed landing or cleanup attempt, even if recovered. |
| `landing`, `cleanup` | Independently observed `auto`, `manual`, `mixed`, or `none` (no attempt). Automation share counts any automatic participation, including mixed. |
| `outcome`, `hosts` | Cleanup `done`, `pending`, `unsafe`, `unaccounted`, or `not-due`, and number of hosts still owed cleanup. |
| `tokens` | Observable provider tokens for both responsibilities, including retries. Omit if attribution is incomplete. |
| `incidents` | List verified exceptions from `unapproved`, `duplicate`, `skipped-review`, `skipped-checks`, `lost-work`, `unaccounted-cleanup`, and `unsafe-cleanup`. Use `[]` only after checking all seven against approvals, merge records, reviews, required checks, and host evidence. |

### Redacted Comparison

Copy aggregate counts and gaps only. Eligible rates count distinct
charged actions touching an eligible PR and hand-back events on eligible
PRs. Per-merge cost divides **all** cohort effort and hand-backs by
distinct merged PRs, including effort on PRs that never merged. Failure
and hand-back shares count affected PRs once. Report observed counts
even with unknown totals or zero denominators. Investigate missing
evidence, unsafe cleanup, and safety incidents before crediting a reduction.
Include outstanding obligations even when no new event occurred. Copy
safety and cleanup counts separately for carryovers and for missing or
later entries, along with the evidence flags. A clean owner checklist alongside a possible
duplicate merge, missing active approval, or unsafe or unaccounted cleanup
shows as `reconcile` until the owner checks the discrepancy.

| Measure | Baseline | Rollout (Separate) | Trial |
| --- | --- | --- | --- |
| UTC bounds, cutoff, sample size, and coverage gaps | ? | ? | ? |
| Interventions / presented PRs, estimates, routine reviews and approvals | ? | ? | ? |
| Automated / presented, origin, route, and responsibility mix | ? | ? | ? |
| Failed and handed-back PRs / presented | ? | ? | ? |
| Interventions and hand-backs / eligible PRs, then / merges | ? | ? | ? |
| First approval to merge, median hours and observed / merged | ? | ? | ? |
| Carryovers, crossovers, exclusions, unresolved PRs, and provider use | ? | ? | ? |
| Safety exceptions, missing proof, cleanup outcomes, and hosts owed | ? | ? | ? |

## Measurement Traps

Eleven Freeside-specific behaviors mislead naive profiling or timing if ignored:

- **A loaded host adds agent turns.** A writer runs the project's checks on
  the benchmark host. A competing test run there makes a timing-sensitive
  test flake, and the writer spends turns rerunning it, each one a full
  context replay. Keep the host quiet while a measured writer stage runs.
- **The lineup pins each stage prompt.** `policy/lineup` in the operator's
  agent tree names each prompt by digest, and admission refuses a launch
  whose prompt differs. A candidate with a changed prompt needs a lineup
  that differs from the baseline's in those digests alone. Record that
  difference beside the pair's conditions and name it in the report; it is
  the change under test, and nothing else about the lineup may differ.
- **The Claude CLI moves a long shell command to the background.** A
  foreground command that outlives its limit keeps running in the
  background, and the agent polls it a turn at a time
  ([`daemon/README.md`, Cordoned Launches](../daemon/README.md#cordoned-launches)). A transcript
  with wake-up or sleep-and-tail turns around one check is this trap, not
  work.

- **Exclusive SQLite lock on live databases:** Supervised `prod` and `dev`
  daemons open writable `freeside.db` with `Options.ExclusiveLocking`, which
  sets `locking_mode(EXCLUSIVE)` in `openWritableDB`
  (`daemon/internal/store/store.go`). Running `sqlite3` or any second process
  directly against the live file fails with `database is locked`, and a
  second handle inside the same daemon fails busy as well. Prefer
  `freesided inspect` for live reads, and reach for `freesided snapshot`
  over the local control socket only for a fact no read covers
  ([`daemon/README.md`, Inspect A Live Database](../daemon/README.md#inspect-a-live-database)).
  A snapshot pauses other daemon database work while writing and holds every
  row, including device credentials and pairing codes, so delete the copy
  when done.
- **Single-connection pool, immediate transactions, and cumulative
  `tx_stats`:** Both `openWritableDB` and `openReadOnlyDB` in
  `daemon/internal/store/store.go` call `SetMaxOpenConns(1)`, and
  `openWritableDB` adds `_txlock=immediate` (see the Single-connection pool
  and Immediate transactions notes in `daemon/internal/store/doc.go`). Every
  transaction on a writable handle, including `Store.Read`, acquires SQLite's
  write lock at `BEGIN` and queues behind the single pooled connection. Slow
  reads stall writers and slow writers stall reads, so separate lock wait
  time from transaction hold time with `freesided perf runtime` (`tx_stats`)
  instead of attributing queuing delay to SQL execution. Because `tx_stats`
  accumulates over the daemon's entire lifetime with no uptime field, take
  two readings around the workload and subtract `count` and `total_ns`;
  quantiles and maximums cannot be subtracted, and quantiles are power-of-two
  bucket upper bounds.
- **Live `prod` windowed profiling load and cumulative `mutex`/`block`
  counts:** Windowed `freesided perf profile` captures (`cpu`, `mutex`,
  `block`) share one busy gate and add load to a live `prod` daemon. `mutex`
  and `block` set the Go runtime sampling rate to `1`, recording every
  contention or blocking event during the window, and the runtime keeps those
  profile counts cumulative from the first window that enabled them. Start
  with `freesided perf runtime`, then a short `cpu` window if needed; run
  `mutex` or `block` on `prod` only when the user agrees, preferring a `dev`
  daemon
  ([`daemon/README.md`, Profile A Running Daemon](../daemon/README.md#profile-a-running-daemon)).
- **Pure-Go SQLite visibility in `pprof`:** `daemon/go.mod` uses
  `modernc.org/sqlite`, which is pure Go with no cgo boundary. Standard Go
  `pprof` CPU and allocation profiles already see inside SQLite's virtual
  machine and B-tree code; native cgo profiling is not required to attribute
  time inside SQLite queries.
- **Remote Cordon execution over `ssh`:** Remote Cordoned launches and checks
  tunnel to the execution host's launcher socket over an `ssh` forward built
  by `Forward` and `ForwardArgs` in `daemon/internal/cordonhost/forward.go`.
  Child process `rusage`, CPU time, or RSS measured on the daemon host
  reflects the local `ssh` client and stream framing, not the agent or
  verification workload running on the remote execution host.
- **Uninstrumented reviewer wall-clock time:** Review invocations do not
  currently emit `invocation_started` milestones, so reviewer wall-clock time
  is not counted under `agent_working` in `domain.WorkHoursOf` or
  `freesided inspect run-breakdown` and produces no `reviewer` work split
  ([`daemon/README.md`, Break Down Where Runs Spend Time](../daemon/README.md#break-down-where-runs-spend-time)).
- **Non-admin macOS accounts and `os_signpost`:** On a non-admin macOS
  account without log-store read access (where `log show` is refused),
  `XCTOSSignpostMetric` emits nothing and `xctrace record` with `os_signpost`
  fails with a fatal logging system error
  ([`app/README.md`, Measuring Performance](../app/README.md#measuring-performance)).
- **Shared macOS hosts and runners:** Local macOS machines and shared CI
  runners see high CPU, memory, thermal, and Spotlight (`mds_stores`)
  contention. Follow the slot-limit and `.noindex` rules in
  [`daemon/README.md` (Local Test Runs on a Shared Machine)](../daemon/README.md#local-test-runs-on-a-shared-machine),
  verify `unshared` runs in `scripts/daemon-test-report.py`, and use
  `scripts/perf-bench.sh` (`calibrate`, `interleave`, `compare`) before
  trusting a timing delta.

## Not Built, and Why

Freeside builds performance observation on standard Go and Apple tools, the
existing [§8](plan.md#8-observability-and-optimization-telemetry) workflow
records, and thin bounded-JSON wrappers instead of an OpenTelemetry collector
sidecar stack or a sibling `perf.db` store. This avoids new dependencies,
Tier A churn, split database state, and trace propagation across untrusted
Cordon workspaces. See the full rationale and revisit triggers in
[`devlog/2026-12-11-1406-performance-observability-approach.md`](../devlog/2026-12-11-1406-performance-observability-approach.md).
