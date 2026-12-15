# Retain Swift Builds by Runner Pool

Issue #4760 chose separate retention by runner pool over raising the
combined limit in the [original pruning decision](2026-12-09-2226-actions-cache-prune.md).
Both pools need compatible builds at the same time. Even with a higher
limit, a burst of saves from one pool can evict the other pool's only
compatible build.

Keep two `main` builds by default per OS, architecture, and pool. Images
starting with `self-hosted-` form one pool and all others form the hosted
pool. Keep ordering by creation time and then higher ID. Grouping across
image, Xcode, and toolchain versions within a pool still retires old versions
promptly. Restore requires a match on all three. Revisit the split if the
mini starts supplying a hosted-style `ImageOS` instead of its fallback.

Keeping up to four Swift builds per OS and architecture can increase
repository-wide cache eviction. Issue #4760 chose a four-hour schedule
over warming on every push to `main`. Even a hit occupies a hosted macOS
slot for checkout and lookup. A second push can cancel an app CI run
before it saves the build. A separate concurrency group avoids those
cancellations at the cost of a delay after merges.

The issue requires a default-branch schedule and rules out both
`workflow_dispatch` and PR triggers for the same reason the pruner
excludes untrusted refs. Dispatch runs the selected ref's workflow,
and a PR can supply unreviewed build code. The writer needs no deletion
authority. The privileged pruner still runs only on pushes to `main`.

## Refute-First Findings

Each claim below tried to show the pruner deleting what it shouldn't.

- **Cross-pool eviction: disproved.** With the pool split reverted, the
  interleaved dry run in `scripts/test-prune-actions-caches.sh` fails in both
  save orders.
- **Malformed-key deletion: disproved.** A key without a 40-hex tail, with
  uppercase hex, with an empty OS, or under another prefix classifies as
  unmatched, and the dry run keeps an unmatched `main` key.
- **Wrong-ref deletion: disproved.** `build_plan`'s ref handling is
  unchanged, and the dry run keeps the other-ref, open-PR, and newer `main`
  entries while proposing only the closed-PR and over-limit ones.
- **Delete during a dry run: disproved.** The dry run makes only its two
  list calls.
- **A second `actions: write` grant: disproved.** Granting it to
  `swift-build-cache.yml` fails the workflow permission guard.
- **Accepted: pool by key text.** A hosted image whose `ImageOS` began with
  `self-hosted-` would join the mini's pool. Hosted values such as `macos27`
  don't, and the revisit condition above covers a runner change.
- **Accepted: repository-wide eviction.** GitHub's 10 GB eviction can still
  remove a compatible entry. PRs then rebuild from a prefix match or cold.
