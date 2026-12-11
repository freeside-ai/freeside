# Performance Observability Approach

Chose Go and Apple standard tools, the existing `docs/plan.md` §8 workflow
records (`domain.WorkHoursOf`, `domain.RunClocksOf`, `freesided inspect`),
and thin bounded-JSON wrappers over an OpenTelemetry SDK plus collector,
Jaeger, or Grafana sidecars, and over a sibling `perf.db` SQLite store with a
custom span SDK (council-backed owner decision for tracker #4679 and #4672).

## Why Standard Tools and Existing §8 Records

Freeside's real bottlenecks sit in local daemon sync and SQLite locking,
Cordoned launch and verification throughput, Swift app rendering and sync,
workflow hold and token efficiency, and CI wall time. Standard Go and Apple
tools (`pprof`, `runtime/metrics`, Go execution flight recorder, `benchstat`,
`OSSignposter`, `XCTMetric`, and `xctrace`) paired with the workflow records
already stored in `freeside.db` cover every one of those layers directly:

- **No new Go or SwiftPM dependencies:** The daemon stays a single static
  pure-Go binary without OpenTelemetry SDK and exporter dependency trees, and
  the Swift app avoids adding telemetry packages to SwiftPM builds.
- **No Tier A path changes:** Observation stays strictly read-only and outside
  Tier A authority, policy, and isolation boundaries. Performance data never
  admits, routes, or authorizes work.
- **One source of truth in `freeside.db`:** Workflow timestamps, milestones,
  holds, invocations, and token usage already live in `freeside.db` under §8.
  Reading those records through `freesided inspect` and thin bounded-JSON
  wrappers avoids schema drift, a second database lifecycle, and split state.
- **No trace propagation into untrusted Cordon workspaces:** Untrusted agent
  workspaces never receive trace context headers, collector endpoints, or
  telemetry sinks that could widen the host-isolation surface.

## Rejected Alternatives

- **OpenTelemetry SDK with collector, Jaeger, or Grafana sidecars:** Rejected
  because it adds heavy Go and Swift dependencies, requires supervising and
  configuring local sidecar daemons on developer macOS machines, creates
  operational maintenance overhead, and pulls toward propagating trace
  context across hostile workspace boundaries.
- **Sibling `perf.db` SQLite store with a custom span SDK:** Rejected because
  a second SQLite database adds migrations, backups, locking, and retention
  management alongside `freeside.db`, duplicates workflow facts already
  recorded under §8, and saddles the project with maintaining a bespoke span
  SDK.

## Explicitly Left Out for Now

- **`MetricKit`:** Built for fleet-wide App Store diagnostic aggregation
  rather than local operator debugging and reproducible before/after checks.
- **iOS `xctrace` automation:** Manual device and simulator profiling covers
  current needs without maintaining a brittle automated device-trace harness.
- **Automatic slow-transaction dumps:** Unprompted background dumps add I/O
  noise and disk retention work on the single-connection store; on-demand
  control-socket capture is sufficient during investigation.
- **Committed `default.pgo` profile:** Checking in a profile-guided
  optimization artifact couples builds to one workload snapshot and adds
  churn before concrete bottlenecks are measured and fixed.

## Revisit When

Revisit this decision when a named optimization target blocks on persisted
cross-process traces (for example, correlating Swift app sync and rendering
intervals with daemon HTTP and SQLite spans across sessions). If that trigger
fires, prefer Perfetto queried with `trace_processor_shell` SQL, or
OTLP-JSONL queried with DuckDB, scoped strictly across the app-to-daemon HTTP
hop only and never propagated into untrusted Cordon workspaces.
