# Run Breakdown Contract

Issue #4674, a `kind:contract` unit, Tier B: it exports the work-hours
decomposition from `daemon/internal/domain/` and carries its first consumer,
`freesided inspect run-breakdown`. The owner's plan set the shape; the
decisions marked "agent" were made while implementing it.

## Decision

Chose to export the existing decomposition as `domain.RunTimeSegmentsOf` and
build the breakdown on it, over a second clock inside the projection package.

- **One clock keeps the two views equal.** `WorkHoursOf` and
  `runbreakdown.Compute` both sum the segments `RunTimeSegmentsOf` returns,
  so a run's class and hold-reason totals agree by construction, and a test
  holds them to that in whole seconds.
- **The export keeps what the unexported function dropped.** Each working
  segment names its invocation and says whether it is a verification, and
  adjacent segments merge only when class, hold reason, invocation, and
  verification flag all match. `WorkHoursOf` sums durations per class before
  it rounds, so the finer segments change none of its figures.
- **Overlapping work has one owner.** Where two working intervals overlap,
  the one that started latest owns the instant, and on equal starts the later
  milestone wins. Holds already resolve overlap the same way.
- **`RunTimeSegment` has no JSON tags.** The consumer owns the output shape,
  so the domain type can change without a versioned output changing.

## Reader Decisions

- **A task whose run list disagrees with its runs is an error (agent).** In
  `-task` mode, a listed run that is missing or belongs to another task
  returns the task-run-membership integrity error, as `ReadTaskTimeline`
  does. `skipped_run_count` counts only runs the read integrity check left
  out, the meaning it has on `GET /work-hours`.
- **A window of one run still gets a summary (agent).** The plan asked for
  summaries "for more than one run". Both multi-run modes report `summary`
  whenever they return a run, so a caller reads one shape per mode; `summary`
  is `null` only for `-run` and for a window that matches nothing.
- **Summaries are computed over each run's whole seconds.** Percentiles are
  nearest-rank, and a run with no time in a bucket counts as zero there, so
  a hold reason one run in twenty hit shows a p50 of zero instead of that
  one run's figure. A summary total is the sum of the per-run figures shown
  (agent), so a reader who adds the rows gets the total; it can fall short
  of the exact total by up to a second per run, where `WorkHoursOf` sums a
  day's durations before it rounds.
- **A stopped database with unapproved recipe evidence fails the read
  (agent).** The breakdown reads attention items through the store's
  evidence gate, as `GET /work-hours` does, so a direct read needs
  `-approved-recipe` for the digests the daemon ran with. It exits with the
  recipe named and the stderr note the other verbs print, over skipping the
  run, which would give `skipped_run_count` a second meaning, or reading
  items past the gate.

## Finding

Review invocations record no `invocation_started` milestone: the only
writer of one is the engine's dispatched invocation start
(`internal/engine/invocation.go`), and the review gate appends no run
milestone. Reviewer wall-clock time is therefore not
`agent_working` in `WorkHoursOf` or in the breakdown, and no `reviewer`
split appears for real runs. The breakdown reports what the milestones
record and `daemon/README.md` says so. Counting reviewer time is a change to
what the engine records, not to this reader.

## Rejected Options

- **A `Verification` field on `RunActiveInterval`.** It is part of the API's
  run-clocks shape, so the work kind travels in an unexported span instead.
- **A Signet HTTP endpoint.** The breakdown is an operator and agent read;
  it goes through the control socket and the stopped-database path like the
  other `inspect` verbs, and the OpenAPI schema stays unchanged.
- **Cost per invocation.** Billable cost is recorded per run, so the report
  gives it per run and splits nothing it can't measure.

Revisit when review invocations record their start, or when a caller needs
percentiles that leave out runs with no time in a bucket.
