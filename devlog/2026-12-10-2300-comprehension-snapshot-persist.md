# Route Comprehension Telemetry Persistence Through Coalesced Snapshots

This note supersedes `devlog/2026-12-10-0015-coalesced-cache-snapshots.md` for `comprehensionObserver` only (unit #4567): its `comprehensionObserver` entry under "Synchronous, checked durable writes (`persist()`)" no longer holds. That earlier note stays unedited, and every other decision in it stands: single-file `cache.json` layout, monotonic ordering between background snapshots and durable writes, and synchronous fail-closed persistence for every durable mutation ledger (`devlog/2026-07-19-0925-ledger-persist-precondition.md`).

## Decision

Chose `persistSnapshot()` over synchronous `persist()` for `SyncCoordinator`'s `comprehensionObserver` because opening a decision card was stalling `@MainActor` on full `cache.json` encodes and writes for Tier C telemetry that carries no fail-closed persistence precondition.

- **Main-thread stall removed:** Opening a decision card enqueues a comprehension event (`InboxStore.enqueueComprehensionEvent`) and draining settled events fires `comprehensionObserver` again (`InboxStore.drainComprehensionEvents`). Under `persist()`, each call blocked `@MainActor` inside `CoalescingCacheStore.save(_:)` (`queue.sync`) to encode and atomically write the entire multi-MB `cache.json`. Routing `comprehensionObserver` to `persistSnapshot()` moves both writes onto the off-main coalescing writer queue.
- **No durability precondition lost:** Comprehension events are Tier C telemetry (AGENTS.md, Assurance Tiers). `comprehensionObserver` already discarded `persist()`'s `Bool` result, so no caller rolled back or refused an action on a write failure. Durable mutation ledgers (`pendingCommands`, `pendingTaskSubmissions`, `pendingTaskStops`, and routing, workflow, usage, move, and line-change commands) remain on synchronous `persist()` with unchanged fail-closed rollback.
- **Accepted loss and replay semantics:** A queued snapshot dropped on crash or quit loses at most events enqueued since the last completed background write, or causes the next launch to re-send events the daemon already settled. The daemon ignores re-sent events (`ON CONFLICT (device_id, event_id) DO NOTHING` in `daemon/internal/store/comprehension.go`). After a lost snapshot, the restored `comprehensionSequence` can fall behind and a later event can repeat a `sequence` already sent; because `sequence` is not part of the daemon's uniqueness key (`comprehension_events` primary key `(device_id, event_id)` in `daemon/migrations/0120_baseline.sql`), the daemon accepts the record.

## Rejected Options

- **Splitting durable mutation ledgers out of `cache.json`:** Still deferred under `devlog/2026-12-10-0015-coalesced-cache-snapshots.md`'s revisit condition (durable writes noticeably blocking `@MainActor`) to keep single-file atomic integrity without two write paths.
- **Flushing queued snapshots on background or quit:** Unnecessary for best-effort Tier C telemetry and outside the narrow observer change.

## Revisit When

- Comprehension events gain an authority role or a fail-closed consumer.
- `sequence` becomes a uniqueness key in `comprehension_events` or a downstream consumer requires gap-free, non-repeating sequences across crashes.
