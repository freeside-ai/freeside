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
- **Cordoned execution and verification throughput** (#4569, #4573):
  Measures verification wall time across room queues (#4569) and task
  checkout and re-clone time (#4573), alongside Cordoned launch, seed,
  execution, and export latency. No existing tool measures Cordoned launch,
  seed, execution, or export latency today. Ward, project-image, and
  `macverify` paths are retiring under #4634, so new optimization work
  targets Cordoned execution and verification rather than retired runners.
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
  transaction lock. No existing tool measures store transaction wait and
  hold time today (planned under #4673).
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
- **CI and test suite wall time** (#1877): Measures local test runtime and
  pull request workflow duration across daemon, app, and convergence jobs.
  - **Integrity guard:** Unchanged test coverage, shard completeness
    ([`daemon/README.md`, CI Shards And Coverage Evidence](../daemon/README.md#ci-shards-and-coverage-evidence)),
    race, lint, and vet checks, and screenshot regression determinism. Never
    skip, weaken, or exclude a failing or slow check to lower wall time.

## Where Each Measure Comes From

Component-specific CLI flags live in `daemon/README.md` and `app/README.md`
rather than here; follow the linked sections for exact command invocations.

| Layer or Setting | Existing Tools and Benchmarks | Component Reference |
| --- | --- | --- |
| Microbenchmark | `daemon/internal/signet/sync_scale_bench_test.go` (`BenchmarkBootstrapAtScale`, `BenchmarkGetRunAtScale`) for daemon sync bootstrap and single-run reads at 200 and 800 runs; standard Go `testing.B` (run daemon packages through `scripts/check.sh daemon test`, not bare `go test`) and Swift test builds. | [`daemon/README.md` (Local Test Runs on a Shared Machine)](../daemon/README.md#local-test-runs-on-a-shared-machine), [`app/README.md` (Build and test)](../app/README.md#build-and-test) |
| Hermetic scenario | Daemon hermetic scenario harness; `scripts/daemon-test-report.py` measures local daemon `go test` package and test wall time, counts hardened and other git calls, and detects competing test processes under the shared slot limit. | [`daemon/README.md` (Run A Scenario)](../daemon/README.md#run-a-scenario), [`daemon/README.md` (Measuring Local Test Time)](../daemon/README.md#measuring-local-test-time) |
| Dev or attended `deputy` run | `domain.WorkHoursOf` (`daemon/internal/domain/work_hours.go`) and `domain.RunClocksOf` (`daemon/internal/domain/run_clocks.go`) compute active and elapsed clocks and hold intervals from [§8](plan.md#8-observability-and-optimization-telemetry) records (closed #3231); both are derived at read time and served by the daemon API (work hours over `GET /work-hours`, run clocks in the sync and task-timeline reads). `freesided cause-counts` (`daemon/cmd/freesided/cause_counts.go`) prints how often each typed cause occurred over a period and the previous period, and how often each hold reason held runs and for how long (a direct source for hold share, closed #3231). Use `freesided inspect` to read a task's record. | [`daemon/README.md` (Run Observation Contract)](../daemon/README.md#run-observation-contract), [`daemon/README.md` (Running a Dev Daemon)](../daemon/README.md#running-a-dev-daemon), [`daemon/README.md` (Run An Unreleased Build With The Deputy)](../daemon/README.md#run-an-unreleased-build-with-the-deputy), [`daemon/README.md` (Read A Task's Record)](../daemon/README.md#read-a-tasks-record), [`daemon/README.md` (Count How Often Each Cause Occurred)](../daemon/README.md#count-how-often-each-cause-occurred) |
| Live production | Read-only live reads via `freesided inspect`, plus `freesided cause-counts` (`daemon/cmd/freesided/cause_counts.go`), which reads through the control socket when a daemon is running and prints how often each typed cause occurred over a period and the previous period and how often and how long each hold reason held runs (hold share, closed #3231); use `freesided snapshot` over the local control socket only for a fact no read covers. `scripts/token-report.py` reports tokens per ready PR against a hand-run baseline from `freesided inspect`, inference-budget ledgers, saved allowance readings, and local transcripts. | [`daemon/README.md` (Inspect A Live Database)](../daemon/README.md#inspect-a-live-database), [`daemon/README.md` (Control Socket and Pairing Codes)](../daemon/README.md#control-socket-and-pairing-codes), [`daemon/README.md` (Read A Task's Record)](../daemon/README.md#read-a-tasks-record), [`daemon/README.md` (Count How Often Each Cause Occurred)](../daemon/README.md#count-how-often-each-cause-occurred) |
| CI | `scripts/ci-run-durations.sh` prints workflow job and step seconds, successful-job medians, and raw API cohorts; `scripts/convergence-phases.py` reports setup, harness, loading, build, clone, and test phase medians for app convergence jobs. Build-cache support (not a timing report): `scripts/swift-build-times.py` records and restores tracked source file modification times by content hash so a restored SwiftPM `app/.build` cache avoids recompiling unchanged modules. | [`daemon/README.md` (CI Shards And Coverage Evidence)](../daemon/README.md#ci-shards-and-coverage-evidence), [`app/README.md` (Build and test)](../app/README.md#build-and-test) |

### Planned Tooling

The sibling units below extend this map under tracker #4679. None of them
have shipped yet; #4678 reconciles this page once they land.

- **#4673 (Planned):** Control-socket runtime profiling (`pprof`,
  `runtime/metrics`, Go execution flight recorder) and SQLite store
  transaction wait and hold time measurement.
- **#4674 (Planned):** Per-run phase, verification, and hold timing breakdown
  derived from existing inspect records.
- **#4675 (Planned):** Noise-gated `benchstat` benchmark comparison runner.
- **#4676 (Planned):** Additional daemon hot-path benchmarks and hermetic
  performance scenarios.
- **#4677 (Planned):** Swift app `OSSignposter` intervals, `XCTMetric`
  performance tests, and `xctrace` trace capture.
- **#4678 (Planned):** Performance audit skill and reconciliation of this
  document against the shipped sibling units.

## Noise Discipline

Treat single-shot timings on a workstation or shared CI runner as hints, not
proof. Follow four practices before claiming a speedup or regression:

- **Interleaved A/B runs:** Alternate base and candidate iterations (A, B, A,
  B, and so on) rather than running all base iterations followed by all
  candidate iterations. Interleaving spreads thermal drift, background
  daemons, and OS scheduling changes across both sides.
- **A/A noise calibration:** Run base against base first to establish the
  host's noise floor on the target benchmark or suite. Do not claim a win
  smaller than the A/A spread.
- **Environment fingerprinting:** Record the machine model, OS version, CPU
  core count, Go and Swift toolchain versions, git binary and version (for
  test suites), exact base and candidate commit SHAs, and active overrides
  such as `DAEMON_TEST_MAX_RUNS` or `GOMAXPROCS`.
- **Host-load checks and slot isolation:** Check 1-, 5-, and 15-minute load
  averages before and after the run, and verify no competing builds or test
  processes overlapped it. For daemon tests, `scripts/daemon-test-report.py`
  records host load and shares the `DAEMON_TEST_MAX_RUNS` slot lock,
  `.noindex` `TMPDIR` and `HOME` isolation, and `GOMAXPROCS` sizing with
  `scripts/check.sh daemon test`
  ([`daemon/README.md`, Local Test Runs on a Shared Machine](../daemon/README.md#local-test-runs-on-a-shared-machine)),
  and marks a run `shared` if another `go test` or `.test` process was seen.
  A `shared` run cannot serve as a baseline.

## Measurement Traps

Five Freeside-specific behaviors mislead naive profiling or timing if ignored:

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
- **Single-connection pool and immediate transactions:** Both `openWritableDB`
  and `openReadOnlyDB` in `daemon/internal/store/store.go` call
  `SetMaxOpenConns(1)`, and `openWritableDB` adds `_txlock=immediate` (see
  the Single-connection pool and Immediate transactions notes in
  `daemon/internal/store/doc.go`). Every transaction on a writable handle,
  including `Store.Read`, acquires SQLite's write lock at `BEGIN` and queues
  behind the single pooled connection. Slow reads stall writers and slow
  writers stall reads, so separate lock wait time from transaction hold time
  instead of attributing queuing delay to SQL execution.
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
- **Shared macOS hosts and runners:** Local macOS machines and shared CI
  runners see high CPU, memory, thermal, and Spotlight (`mds_stores`)
  contention. Follow the slot-limit and `.noindex` rules in
  [`daemon/README.md` (Local Test Runs on a Shared Machine)](../daemon/README.md#local-test-runs-on-a-shared-machine),
  verify `unshared` runs in `scripts/daemon-test-report.py`, and use
  interleaved A/B runs before trusting a timing delta.

## Not Built, and Why

Freeside builds performance observation on standard Go and Apple tools, the
existing [§8](plan.md#8-observability-and-optimization-telemetry) workflow
records, and thin bounded-JSON wrappers instead of an OpenTelemetry collector
sidecar stack or a sibling `perf.db` store. This avoids new dependencies,
Tier A churn, split database state, and trace propagation across untrusted
Cordon workspaces. See the full rationale and revisit triggers in
[`devlog/2026-12-11-1406-performance-observability-approach.md`](../devlog/2026-12-11-1406-performance-observability-approach.md).
