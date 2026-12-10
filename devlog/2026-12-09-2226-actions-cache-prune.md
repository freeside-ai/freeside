# Isolate Actions Cache Pruning to Push on Main

GitHub Actions cache usage on `freeside-ai/freeside` crossed the 10 GB
repository eviction limit because every `main` merge writes SHA-keyed build
and lint caches without deleting superseded SHAs. Adding a pruner introduces
the repository's first `actions: write` workflow. Issue #4451.

## Chose a Push-to-Main-Only Workflow Over PR or Dispatched Triggers

Chose a dedicated `.github/workflows/actions-cache-prune.yml` triggered only
on `push` to `branches: [main]`, with top-level `permissions: { contents: read }`,
job-level `if: github.ref == 'refs/heads/main'` and
`permissions: { contents: read, actions: write }`, and
`persist-credentials: false` on `actions/checkout@v4`, over adding
`actions: write` to an existing CI workflow or enabling `workflow_dispatch`
or `schedule`.

- **No PR workflow gains `actions: write`:** every `pull_request` and
  `workflow_call` workflow stays read-only on caches, enforced by the
  workflow permission guard in `scripts/test-prune-actions-caches.sh`.
- **No `workflow_dispatch`:** matching `.github/workflows/daemon-vuln.yml`'s
  untrusted-ref boundary, `workflow_dispatch` runs the selected ref's
  workflow definition, so an untrusted branch editing the workflow file could
  drop the job guard while retaining `actions: write`.
- **No `schedule`:** cache growth is driven by pushes to `main`, so running
  on `push` to `main` matches the write cadence without idle scheduled runs
  or a second trigger surface.

Revisit when a workflow outside `push` to `main` legitimately needs cache
deletion authority, or if a periodic sweep is needed during long periods
with no merges to `main`.

## Chose Coarse Version Grouping and Created-At Ordering Over Per-Version or Last-Accessed Retention

Chose to group caches by logical artifact (`daemon-build-v2:<os>:<arch>:<kind>`,
`daemon-lint-v1:<os>:<arch>`, `swift-build-v3:<os>:<arch>`,
`convergence-harness-v1:<os>:<arch>`, `go-mod:<os>`, `swiftpm-mirror-v1`,
`swiftpm:<os>:<job>`), spanning Go, Xcode, toolchain, and runner-image
versions, and to keep the newest `N` entries (`--keep 2`, `--keep-deps 2`)
by `created_at` descending with higher numeric `id` tie-breaking.

- **Retired versions clear promptly:** grouping across version bumps (and
  grouping pre-`-trimpath` and `--trimpath` `daemon-lint-v1` entries together)
  trades a one-off cold build during a version bump or mixed-image rollout
  for immediate cleanup of retired versions instead of carrying them for
  7 days.
- **Stale PRs cannot pin dead `main` entries:** ordering by `created_at`
  instead of `last_accessed_at` prevents stale open PRs restoring old `main`
  caches from evicting `main`'s newest cache. A git revert restoring an older
  tree-keyed cache (`swift-build-v3`, `convergence-harness-v1`) after two
  newer trees landed accepts a one-off rebuild.

Revisit when mixed runner-image rollouts or toolchain transitions cause
repeated cold builds in practice.

## Chose Transient-Only Fail-Open Over Unconditional Fail-Open or Fail-Closed

Chose `--fail-open` in the workflow to emit a `::warning::` annotation and
exit `0` only on transient API errors (HTTP 5xx, HTTP 429, rate-limit HTTP
403, and network or timeout errors), while keeping schema/JSON errors, HTTP
401, non-rate-limit HTTP 403, and invalid CLI arguments failing loudly
(exit `1`, or exit `2` for CLI arguments).

- **Transient GitHub outages stay non-blocking:** a temporary 5xx or rate
  limit does not paint `main` pushes red.
- **Permission loss and API drift stay visible:** if `actions: write` is
  removed, a token breaks, or GitHub changes the `/actions/caches` response
  shape, the workflow fails red instead of silently skipping pruning until
  the repository hits 10 GB again.

Revisit when GitHub changes the error text or status code format `gh api`
emits for rate limits or auth failures.

## Refute-First Record

Each claim below was tried against the change before committing.

- **An error body mentioning an HTTP 5xx masks a trailing `(HTTP 403)` auth
  failure under `--fail-open`.** Confirmed in the first draft: a combined
  regex matched `HTTP 500` in the message body ahead of the real `(HTTP 403)`
  status suffix. Fixed by matching parenthesized `(HTTP NNN)` statuses first
  (taking the last occurrence) before falling back to bare `HTTP NNN`, and
  pinned by `test_auth_list_errors_never_fail_open` in
  `scripts/test-prune-actions-caches.sh`.
- **Duplicate cache IDs across pages or mixed-timezone timestamps break the
  newest-`N` retention invariant.** Disproved: `decode_and_validate_pages`
  normalizes every `created_at` to UTC and deduplicates by `id` (failing
  closed on conflicting `key`, `ref`, or `created_at`) before `build_plan`
  sorts by `(created_at, id)` descending and enforces `len(kept) >= min(len,
  limit)`. Pinned by `test_multipage_dedup_and_conflict_detection` and
  `test_tie_break_keeps_higher_id_when_same_created_at`.
- **A non-`main` cache entry or unmatched key reaches `DELETE`.** Disproved:
  `build_plan` filters `entry.ref == target_ref` client-side (independent of
  the API query parameter), uses `re.fullmatch` on every rule (rejecting
  partial matches and trailing newlines), and never places unmatched entries
  into `to_delete`. Pinned by `test_rejects_trailing_newline_and_partial_matches`
  and `test_retention_ordering_tie_break_ref_filter_and_unmatched`.
- **Another workflow gains `actions: write` or `actions-cache-prune.yml`
  widens triggers, permissions, or checkout credentials unnoticed.**
  Disproved: `scripts/test-prune-actions-caches.sh` scans every
  `.github/workflows/*.y*ml` file for `actions: write` / `write-all`
  (including comments and quoted forms), top-level `permissions:`, strict
  `on: push: branches: [main]`, `concurrency: cancel-in-progress: false`,
  job-level `if` and `permissions`, `persist-credentials: false`, and both
  cache-key prefix coverage (imported directly from
  `scripts/prune-actions-caches.py`) and rendered key-template matching
  against `classify_key`, with negative self-tests mutating each control in
  a temporary directory.
