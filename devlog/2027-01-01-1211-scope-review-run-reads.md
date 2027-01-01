# Read a Run's Review Rows by Their `run_id` Column

Unit #5138. No Tier A entry lists the source paths. The unit is Tier A
because it removes refusal tests on rows that publication gates read.

## Decision

Chose run-scoped queries (`WHERE run_id = ?`) over the whole-table load and
Go filter for `ListReviewRecords`, `ListReviewFailures`,
`ListFindingDispositions`, `ListReviewRequests`, and
`ListFindingDispositionSupersessions`. Bootstrap calls them once per run, so
the whole-table load made an app refresh cost runs times rows. This is the
change #4555 and #1817 made to neighboring reads
(`2026-12-10-2140-scope-admission-records-read.md`,
`2026-12-10-1809-scoped-disposition-reads.md`).

Supersessions has no index that starts with `run_id`. Its query still scans
the table, but it now decodes and validates only the run's own rows. The
benchmark seeds no supersessions, so that scan's cost is unmeasured. Adding
an index is a contract change, so it waits for a measurement that needs it.

## What a Bad Row Fails Now

- A bad row fails its reader only for the run its `run_id` column names.
  Before, it failed that reader for every run.
- Every check on a selected row is unchanged, and no reader gained a
  column-versus-body comparison.
- **Supersessions keep a limit.** Validating a run's own supersession goes
  through `GetFindingDisposition` and `DriftAuditRouteGate`, which still load
  both disposition tables whole. So a run that has supersessions still fails
  when any run has an unreadable disposition row, or a supersession body that
  doesn't decode. A supersession that decodes but fails validation now stays
  with its own run. The contract left those loads out. Follow-up: #5143.

## Refute-First Record

An independent reviewer (`gpt-6.3-astra`) tried to break each claim and
found nothing blocking. Its one finding was the supersession limit above.

- **Column and body name the same run on every row the daemon writes:
  confirmed.** Each table has one production insert, which takes `run_id`
  from the value it encodes as the body. No production code updates these
  tables, no migration after the baseline rewrites their rows, and restore
  copies whole rows.
- **Same rows in the same order: confirmed by a check.** An uncommitted
  scratch test kept the old scan-and-filter bodies and compared them with the
  new reads over 20 randomly seeded stores of up to 7 runs. It compared 423
  records, 181 failures, 516 requests, 249 dispositions, and 88
  supersessions, plus an unknown run and an empty run ID. Every pair matched.
  `UNIQUE (run_id, round)` makes `ORDER BY round` total for the first three.
- **No caller relied on another run's bad row: confirmed.** Every caller in
  `publish`, `engine`, `signet`, `store`, `observe`, and `cmd` passes the run
  it acts on and decides only from that run's rows. Another run's bad row
  was a reason to refuse, never evidence.
- **The new tests aren't vacuous: confirmed by a check.** All five fail
  against the whole-table reads and pass against the scoped ones.

## Tests Removed

Each moved a row's `run_id` column with raw SQL and expected the run its body
names to refuse. Only an edit from outside the daemon can do that, so the
trusted-database ratchet (AGENTS.md, Assurance Tiers) is the reason.

- `TestListReviewRecordsRejectsRunKeyOmissionTamper`
- `TestListFindingDispositionsRejectsRunIDOmissionTamper`
- The `run` case of `TestReviewRequestPersistenceAndTamper`
- The `review failure` subtest of
  `TestCostCompletenessEnumerationsRejectCopiedRunIDTamper`

Every other tamper test and column comparison on these rows stays.

## Revisit When

A production path starts writing one of these `run_id` columns other than
through its insert, a caller needs a decision that spans runs, or the threat
model stops trusting the daemon's database.
