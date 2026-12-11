# Bound Outbox Specification Marker Lookups With a Binary Key Range

Unit #4561 (Tier A path: `daemon/internal/store/production_attempt.go`).

## Decision

Chose a binary key-range bound
(`idempotency_key >= ? AND idempotency_key < ?`) with `+kind = ?` in one
shared query over `WHERE kind = ? AND idempotency_key LIKE ?` for
`FirstSpecificationMarkerKey` and `authenticateInitialApprovedSpec`.

SQLite `LIKE` folds ASCII case by default and treats `_` as a
single-character wildcard. Because of those rules, SQLite cannot answer
`LIKE` from the binary unique index `sqlite_autoindex_outbox_1` on
`outbox(idempotency_key)` and falls back to a full table scan.

Rejected adding a new SQLite index (unneeded when
`sqlite_autoindex_outbox_1` already covers `idempotency_key`) and rejected
changing connection pragmas such as `case_sensitive_like` (global,
deprecated in SQLite, and still leaves `_` as a wildcard).

## Exact Prefix Equivalence

`outbox.idempotency_key` is declared `TEXT NOT NULL UNIQUE` with no
`COLLATE` clause (`daemon/migrations/0120_baseline.sql`), so SQLite uses
`BINARY` (bytewise) comparison.

`domain.SpecificationInvocationIDPrefix(runID)` returns
`"inv-specify-" + string(runID) + "-"`, whose final byte is ASCII `'-'`
(`0x2D`). Raising that final byte by one yields `'.'` (`0x2E`). Under
bytewise ordering, `idempotency_key >= lower AND idempotency_key < upper`
matches a key if and only if it begins with the exact byte prefix `lower`,
regardless of suffix length or digit count.

## Unchanged Reader Semantics

Tightening the SQL match from `LIKE` to an exact byte-prefix range does not
change what either reader accepts or rejects:

- `FirstSpecificationMarkerKey` already trims the exact prefix with
  `strings.TrimPrefix` and skips any key that does not start with it.
- `authenticateInitialApprovedSpec` already skips any key not equal to
  `domain.SpecificationInvocationID(attempt.SpecificationRunID, request.Iteration)`.

Both readers now avoid reading rows that Go previously discarded after the
scan.

## Why `+kind = ?` Instead of `kind = ?`

Issue #4560 adds an `outbox(kind, status, id)` index. With an index leading
with `kind` present, SQLite chooses `SEARCH outbox USING INDEX ... (kind=?)`
for `WHERE kind = ? AND idempotency_key >= ? AND idempotency_key < ?` and
reads every outbox row of that kind instead of seeking the key range.

Writing `+kind = ?` keeps the equality filter while disqualifying `kind`
from index selection, so SQLite searches `sqlite_autoindex_outbox_1` on
`(idempotency_key>? AND idempotency_key<?)` with or without the #4560 index.
`TestSpecificationMarkerKeysQueryUsesUniqueIndex` checks
`EXPLAIN QUERY PLAN` on the shared query constant both before and after
creating a `(kind, status, id)` index on `outbox`.

## Row Order and Writer Audit

The full scan visited rows in insert order; the unique index visits them in
bytewise key order. `authenticateInitialApprovedSpec` succeeds if any
matching key authenticates, so row order cannot change its result.
`FirstSpecificationMarkerKey` keeps the first key it sees for the lowest
parsed iteration, so row order could matter only if two keys for the same
run parsed to the same integer (such as `-1` and `-01`).

Audited every production `EnqueueOutbox` writer for
`SpecificationInvocationRequestedKind`
(`specification_invocation_requested`) in `daemon/`:

- `daemon/internal/engine/specification.go` (four sites:
  `submitSpecificationRunTx`, `submitIssueSubjectSpecificationRun`, research
  follow-up, and specification revision) all construct the key via
  `specificationInvocationID`, which calls
  `domain.SpecificationInvocationID`.
- `daemon/internal/engine/operator_feedback.go` (operator answer, plus the
  revision-run seed caller into `submitSpecificationRunTx`) constructs the
  key via `nextSpecificationAnswerRequest` and `specificationFirstRequest`,
  both calling `domain.SpecificationInvocationID`.
- `daemon/internal/engine/specification_retry.go` (retry) constructs the key
  via `nextSpecificationRetryRequest`, which calls
  `domain.SpecificationInvocationID`.
- `daemon/internal/seedfixture/runs.go` (`specificationCampaign`) constructs
  `"inv-specify-" + string(specificationRunID) + "-1"` directly, which is
  byte-identical to
  `domain.SpecificationInvocationID(specificationRunID, 1)`.

Because `domain.SpecificationInvocationID` formats iterations with `%d` and
the fixture writer uses literal `"-1"`, no writer produces leading-zero or
duplicate-iteration keys.

## Refute-First Pass

Each claim the change rests on was tested against a check that could
disprove it. None was confirmed as a defect.

- **Claim: the range drops a key the old query fed to a reader.**
  Disproved by a scratch comparison, not kept as a test. It enqueued 40
  stores of about 300 generated keys each: canonical keys, upper-cased
  and truncated prefixes, and suffixes drawn from digits, `-`, `.`, `_`,
  `%`, `+`, ASCII letters, `/`, `0xFF`, and `é`, some under another kind.
  For seven run IDs, including ones holding `_` and `%`, the range
  returned exactly the old `LIKE` rows that carry the exact byte prefix,
  and exactly a brute-force prefix filter over the inserted keys.
  `FirstSpecificationMarkerKey` returned the same key as the old query in
  all 280 comparisons.
- **Claim: row order changes the chosen key.** Allowed by decision. It
  can differ only between two keys that parse to the same iteration, and
  the writer audit above found no writer that makes one.
- **Claim: the plan test would pass without `+kind`.** Disproved. With
  `kind = ?`, the test fails on
  `SEARCH outbox USING INDEX test_outbox_kind (kind=?)`.

## Revisit When

- `domain.SpecificationInvocationIDPrefix` changes so its final byte is no
  longer below `0xFF`, which would break the single-byte increment for the
  exclusive upper bound.
- `outbox` gains a composite index on `(kind, idempotency_key)`, which would
  make removing the unary `+` on `kind` strictly better.
