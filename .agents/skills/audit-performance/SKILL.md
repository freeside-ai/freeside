---
name: audit-performance
description: >-
  Run a disciplined, read-only performance audit across Freeside's workflow,
  daemon, SQLite store, Swift app, and CI layers using shipped observation
  tools, load checks, and noise gates. Use when the user asks to "audit
  performance", "perf audit", "where is Freeside slow", "profile the daemon",
  "profile the app", or "find bottlenecks". Not for iterative code
  optimization (use prepare-hill-climb or hill-climb when available),
  single-PR code review, or adding new instrumentation.
---

# Audit Performance

Run a read-only performance audit across Freeside and hand back a ranked
findings table tied to [`docs/performance.md`](../../../docs/performance.md).
This skill never modifies production code, never weakens an integrity guard,
and never files issues unless the user asks.

Read [`docs/performance.md`](../../../docs/performance.md) first for core
measures, integrity guards, and measurement traps. Observation is strictly
read-only and non-authoritative: `freeside.db` remains workflow authority,
and nothing measured here admits, routes, or authorizes work. Full CLI flag
tables live in [`daemon/README.md`](../../../daemon/README.md) and
[`app/README.md`](../../../app/README.md); live-production safety rules stay
inline below.

## Binary and Database Targeting

- **Installed `prod` database:**
  `~/Library/Application Support/Freeside/daemon/freeside.db`.
- **Installed `dev` database:**
  `~/Library/Application Support/Freeside Dev/daemon/freeside.db`.
- **Ephemeral database:** `<root>/daemon/freeside.db`, from
  `bash scripts/dev-instance.sh --daemon-only` (normal locking, seeded
  fixture, removed on exit unless `--root` is passed).
- **Exclusive lock:** Running `sqlite3` directly against a live `prod` or
  `dev` database fails with `database is locked` under
  `locking_mode(EXCLUSIVE)`.
- **Stopped database:** With no daemon running, `freesided inspect` (pass
  `-approved-recipe` for unapproved or retained digests; see
  `daemon/README.md`) and `freesided cause-counts` open the file directly,
  while `freesided perf` refuses.
- **Older running daemon:** If a running daemon returns HTTP 404 on
  `/run-breakdown` or `/perf` routes (`/perf/runtime`, `/perf/profile`,
  `/perf/trace`), report that the daemon predates those routes. Never restart
  or upgrade `prod`.

## Step 1: Macro First

Start at the dominant layer before drilling into microbenchmarks. Run cheap
read-only reads first, and reach for heavier tools only when the question
targets them.

**Cheap read-only reads:**

- **Per-run phase, verification, and hold breakdown (`freeside-run-breakdown-v1`):**
  `freesided inspect run-breakdown -db <db> [-run <run-id> | [-task <task-id>] [-limit <n>]]`
- **Recurring causes and hold share:**
  `freesided cause-counts -db <db> [-period <dur>] [-end <rfc3339>] [-project <id>]`
- **Tokens per ready PR:**
  `python3 -I scripts/token-report.py --db <db>` (note double-dash `--db`;
  pass `--freesided <bin>` when `freesided` is not on `PATH`).
- **CI job and step durations:**
  `bash scripts/ci-run-durations.sh <workflow-name> [--branch main | --all-branches] [--created RANGE] [--limit N]`

**Targeted heavier macro tools (only when the question targets them):**

- **App convergence phases:**
  `python3 -I scripts/convergence-phases.py [--jobs N] [--scan M] [--created RANGE]`
  (scans 200 PR runs by default via `gh`).
- **Local daemon test wall time and git-call counts:**
  `python3 -I scripts/daemon-test-report.py [packages...]` (runs `go test`
  under `DAEMON_TEST_MAX_RUNS` and defaults to `./...`; pass named packages).

Omit `scripts/swift-build-times.py` from audits: it is CI build-cache mtime
support (`record` / `apply`), not a read-only timing report.

## Step 2: Environment and Load Discipline

Check measurement conditions before trusting timings:

- Record 1-, 5-, and 15-minute host load averages, competing `go test` /
  `.test` / build processes (`unshared` vs `shared`), cache state, and the
  host/toolchain fingerprint (machine, OS, CPU count, Go/Swift/git versions,
  commit SHA, `DAEMON_TEST_MAX_RUNS`, `GOMAXPROCS`).
- Run `scripts/perf-bench.sh calibrate` first on the target host to establish
  the A/A noise floor before trusting benchmark deltas.
- **Inconclusive audits:** If host load is high (`load_1m.max > ncpu` or
  `shared` test runs) or the A/A spread exceeds the observed effect, report
  the audit as **inconclusive** rather than ranking noise.

**Live-`prod` safety and measurement rules:**

- **Cumulative `tx_stats`:** `tx_stats` in `freesided perf runtime`
  accumulates over the daemon's entire lifetime with no uptime field. Take
  two readings around the workload and subtract `count` and `total_ns`;
  quantiles and maximums cannot be subtracted, and quantiles are
  power-of-two bucket upper bounds.
- **Windowed profiling load:** Windowed `freesided perf profile` captures
  (`cpu`, `mutex`, `block`) share one busy gate and add load on `prod`.
  Start with `freesided perf runtime`, then a short `cpu` window if needed.
  Run `mutex` or `block` (which set runtime sampling rate to `1`, recording
  every event and retaining cumulative counts in memory from the first
  window) on `prod` only when the user agrees, preferring a `dev` daemon.
- **Flight recorder default:** `-flight-recorder` defaults to off in `prod`
  (opt in with `-flight-recorder=true`) and on in `dev` and `ephemeral`.
- **Snapshot last resort:** Use `freesided snapshot` only for a fact no read
  covers. It pauses daemon DB work while writing and copies every row,
  including device credentials and pairing codes; delete the copy immediately
  after reading.

## Step 3: Targeted Layer Drill-Down

Drill only into the layer Step 1 implicates. Write all captured profiles,
traces, and benchmark outputs outside the checkout under `mktemp -d`.

### Live Go Daemon and SQLite Store

- **Runtime metrics, pool stats, and `tx_stats` (`freeside-perf-runtime-v1`):**
  `freesided perf runtime -db <db>`
- **Instant profiles** (omit `-seconds`; nonzero `-seconds` is rejected):
  `freesided perf profile -db <db> -kind <heap|allocs|goroutine> [-out <path>]`
- **Windowed profiles** (`-seconds` required, `1` to `60`):
  `freesided perf profile -db <db> -kind <cpu|mutex|block> -seconds <1-60> [-out <path>]`
- **Flight recorder dump:** `freesided perf trace -db <db> [-out <path>]`
- Saved files are mode `0600`, capped at 12 MiB, and never overwrite existing
  files (`freeside-perf-capture-output-v1` metadata prints to stdout).
  Analyze with `go tool pprof -top -lines <path>` and `go tool trace <path>`.

### Daemon Microbenchmarks and Hermetic Scenarios

- Default to single-revision `scripts/perf-bench.sh calibrate` and
  `scripts/perf-bench.sh capture`. Use `scripts/perf-bench.sh interleave`
  followed by `scripts/perf-bench.sh compare` (`perf-bench/v1`) when
  answering a two-revision regression question.
- Run package benchmarks through
  `bash scripts/check.sh daemon test -- -run '^$' -bench <regex> -benchtime <d> -benchmem <pkg>...`
  (never bare `go test`) across `./internal/signet/`, `./internal/store/`,
  `./internal/engine/`, `./internal/importer/`, and `./internal/integration/`.
  `BenchmarkStoreContention` needs a fixed count such as `-benchtime 200x`
  to contend.

### Swift App (macOS)

- **Headless model suite (from `app/`):**
  `FREESIDE_APP_PERF_TESTS=1 swift test --filter FreesidePerformanceTests`
- **Signposts and animation hitches (from repo root):**
  `bash app/scripts/perf-xctrace.sh --app <FreesideMac.app> --scenario <list|task-page|run-timeline> --out <new-dir> [--duration S] [--top N]`
  (`freeside-perf-xctrace/v1` JSON over `ai.freeside.app`). On a non-admin
  macOS account without log-store read access, `xctrace record` with
  `os_signpost` fails with a fatal logging system error.

### Current Instrumentation Gaps

- **Cordoned latency:** No tool currently measures Cordoned launch, seed,
  execution, or export latency. Remote Cordon runs tunnel over `ssh`, so
  daemon-host `rusage` measures `ssh`, not the remote workload.
- **Reviewer wall-clock time:** Review invocations do not currently emit
  `invocation_started` milestones, so reviewer time does not appear under
  `agent_working` in `WorkHoursOf` or `freesided inspect run-breakdown`.

## Step 4: Ranked Findings and Handoff

End with one ranked findings table, separating confirmed measurements from
inferences (or explicitly reporting an inconclusive audit when load or noise
prevents ranking):

| Rank | Layer | Bottleneck and Evidence | Measure (`docs/performance.md`) | Integrity Guard | Proposed Next Step |
| --- | --- | --- | --- | --- | --- |

- Propose concrete follow-up issues for actionable bottlenecks, without
  filing them unless the user asks.
- When a confirmed bottleneck warrants iterative optimization, optionally
  offer a follow-up optimization pass (such as `prepare-hill-climb` and
  `hill-climb` where installed in the user's harness).
- Stop without editing production code.
