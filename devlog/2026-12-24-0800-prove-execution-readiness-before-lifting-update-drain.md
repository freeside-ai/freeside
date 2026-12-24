# Prove Execution Readiness Before Lifting an Update Drain

Issue #5017. Tier A, because update rollback, the drain commit boundary,
stopped-daemon database access, and durable mint-hold preservation all change.
Narrows one rule from #4723 (`devlog/2026-12-14-0924-serve-during-start-checks.md`)
for checkpointed updates while keeping ordinary restarts serving during start
checks.

## Decision

Chose to hold the update drain and keep HTTP, the control socket, readiness,
background loops, kept-run reconciliation, cordoned review collection, and
standing adapter-proof binding writes closed on a v2 checkpointed update until
host checks, driver composition, and cordoned conformance pass, rather than
lifting the drain when serving starts.

Why: after #4723 moved the drain lift ahead of start-up checks, a broken update
whose host checks, driver composition, or cordoned conformance failed had
already lifted the drain and fallen back to driverless serving. Because
`undo-update` refuses once the drain lifts, an executing deployment was left
stranded without execution until an operator installed another build by hand.
Holding the drain only when a valid v2 checkpoint is active keeps ordinary
restarts responsive during start checks while letting a failed update roll back
cleanly.

## Provisional Boundary and Execution Requirement

- **Single commit boundary.** Under a valid v2 checkpoint (`CHECKPOINT_VERSION=2`,
  `CHECKPOINT_SHA256`, `NEW_DAEMON_DIGEST`, `NEW_DAEMON_BUILD`,
  `REQUIRE_EXECUTION`, `DATABASE_PATH`), `startDaemon` delays lifting the update
  drain, publishing the control socket and HTTP listeners, writing standing
  adapter-proof bindings, releasing cordoned review collection, running
  `driver.Reconcile` / `convergeStageIntentItems` / `settleOperatorMessages`,
  and starting background loops until all startup checks and composition
  succeed. Then it verifies the exact expected drain row and lifts it once.
- **No driverless fallback when execution is required.** When
  `REQUIRE_EXECUTION=true`, `startDaemon` refuses non-executing, paused, gated,
  crash-loop, skipped-conformance, deferred-proof, or inadmissible-writer-role
  starts with `ProvisionalUpdateError`. Both `runWithDriverlessRetry` in `main`
  and the crash-loop fallback in `Start` treat `BlocksDriverlessFallback(err)`
  as fatal instead of retrying without a driver.
- **Signed build identity.** `FreesideDaemonDigest` and `NEW_DAEMON_DIGEST`
  hash the unsigned daemon binary for unchanged-daemon comparison across
  re-signs, whereas Go's `ExecutableBuild()` hashes the signed running binary.
  The v2 checkpoint therefore records both `NEW_DAEMON_DIGEST` and
  `NEW_DAEMON_BUILD` (the signed bundled `freesided` hash) so
  `PrepareProvisionalUpdate` matches `ExecutableBuild()` accurately.

## Pre-Migration Sealing, Mint Holds, and Pending Recovery

- **Final pre-migration seal.** Chose to seal one pre-migration copy
  (`final.db` and `final.env`) in `PrepareProvisionalUpdate` under the exclusive
  daemon lock before `readStoredSwitches` or `topicstore.Open`, rather than
  always restoring the installer's earlier `freeside.db` snapshot. This
  preserves late writes made between the snapshot and the old daemon's exit,
  and the seal is write-once so a candidate retry never overwrites it with
  post-migration state. If no candidate ever sealed `final.db`, `undo-update`
  proves the live database untouched (matching schema, valid drain lineage, and
  no `daemon_starts` row for `NEW_DAEMON_BUILD`) and preserves it in place under
  a fresh `sync_epoch`; if the live database was mutated without a seal, undo
  fails closed.
- **Preserving unresolved mint holds.** Chose to carry forward unresolved
  `publish_installation_mint_holds` rows from the failed candidate database into
  the staged old-schema restore (keeping the longer `held_until` per
  installation, refusing if the candidate added columns the restored schema
  cannot represent, and never copying tokens or migrating the restored schema),
  rather than discarding candidate holds or migrating the restored database. A
  failed candidate's janitor pass can record a real GitHub grant-read hold that
  the restored old daemon must still honor.
- **Refusing stopped-daemon access during pending recovery.** Chose to fail
  closed in stopped-daemon database commands (`openStoreOrControl` direct path,
  `requireNoDaemon`, and `onboard`) whenever `UpdateRecoveryPending` is true
  (pending `.update-failed` / `.update-restore` side files, or a swapped
  checkpoint still holding `freeside.db`, `final.env`, or `final.db`). Only
  `undo-update` takes the lock through `requireNoDaemonForUndo`, and after
  `undo-update` deletes the database files from the checkpoint directory,
  `swapped` alone no longer blocks the restored old daemon from starting and
  accepting `drain -cancel`.

## Installer and Legacy Compatibility

- Chose to keep `watch_update_v2` polling until the drain lifts and
  `execution status` reports ready (`checking == false` and, when
  `REQUIRE_EXECUTION=true`, `executes == true`), without the v1 `still_checking`
  grace window or log-only lift inference. On timeout or interrupted resume,
  the installer defers to locked `undo-update` (which either restores or exits
  3 if the drain actually lifted).
- Kept `watch_update_legacy` for v1 checkpoints written by older installers
  (missing v2 keys), while failing closed on corrupt or incomplete v2 metadata.

## Tier A Refute-First Findings

An independent read-only audit probed the destructive rollback paths,
stopped-daemon guards, provisional start boundary, and shell installer paths
before commit:

- **Confirmed and fixed (corrupt/empty `update.env` misclassified as legacy v1,
  and empty `DATABASE_PATH` allowed in v2):** `parseUpdateEnv` and
  `load_checkpoint_metadata` now validate `KEY=VALUE` structure, reject
  duplicate keys, require valid 64-hex `CHECKPOINT_SHA256` and
  `NEW_DAEMON_DIGEST` even in legacy v1 checkpoints, and require a non-empty
  matching/absolute `DATABASE_PATH` in v2 checkpoints.
- **Confirmed and fixed (stale staged side files on crash/retry):**
  `UndoUpdate` and `stageUpdateRestore` now remove `<db>.update-restore`
  together with its `-wal`, `-shm`, and `-journal` side files before staging,
  on staging error, and on cleanup, preventing a stale hot journal from
  replaying onto a freshly staged copy.
- **Confirmed and fixed (`confirm_target_serves` accepted unreadable
  `execution status`):** `freeside-update.sh` (which updates `prod` releases
  only) now checks `daemon_execution_state` and fails as `unconfirmed` if
  `execution status` is unreadable, instead of treating exit 1 as not checking.
  In `mac-update-transaction.sh`, `watch_update_v2` with
  `REQUIRE_EXECUTION=false` keeps the existing `dev`/pre-route compatibility
  decision (`devlog/2026-12-14-0924-serve-during-start-checks.md`) because it
  runs only after `new_daemon_reopened` already confirmed the drain lifted.
- **Confirmed and fixed (`cordonAdoptionSettling` masked an inadmissible writer
  role under `REQUIRE_EXECUTION=true`):** `ComposeClaudeWorkflow` now enforces
  the provisional `RequireExecution` writer-role refusal before clearing local
  `roleFailure` for a settling automatic CLI update.
- **Confirmed and fixed (non-blocking hardening):** added
  `refusePendingUpdateRecovery` to `prepareDeputyStore`, checked
  `failedCols ⊆ requiredMintHoldColumns` in `checkMintHoldSchemaRepresentable`,
  guarded `Poll`/`Verify`/`VerifyRequestAuthority`/`VerifyReviewRequestSupersession`
  on `cordonedReviewSource` with `refuseWhileHeldBeforeLift`, and moved the
  `REQUIRE_EXECUTION && !cfg.RunConformance` refusal outside
  `if len(hostGates) > 0` in `composeClaudeDriver`.

## Pre-Push Review Findings

- **Confirmed and fixed (historical `daemon_starts` row deadlocked reinstall or
  revert to a previously run build):** `hasNewDaemonStartForBuild` now compares
  the live database's `daemon_starts` count for `NEW_DAEMON_BUILD` against the
  checkpoint database's count instead of checking `count > 0`, so historical
  starts already in the checkpoint never block sealing or unsealed undo while
  any new post-checkpoint start still fails closed.
- **Confirmed and fixed (failed cordoned review conformance did not block
  lifting the drain under `REQUIRE_EXECUTION=true`):** `composeClaudeDriver`
  now checks `checkProvisionalCordonedReview` (`engine.CheckReviewRole` plus
  `engine.CheckCordonedReviewCoverage`) before lifting the drain when
  `REQUIRE_EXECUTION=true` and cordoned review is composed.
- **Declined (non-blocking: deferring `MaintainLocalBackups` past lift):**
  `newDoctorPass` runs before the lift and checks backup health against the
  live schema, so deferring `MaintainLocalBackups` would fail doctor backup
  checks across a migration; on rollback, `UndoUpdate` already deletes
  `latest.backup` so the restored old daemon regenerates it cleanly.

## Revisit When

- An update needs to serve read-only status over the control socket during
  provisional checks without risking any client write or weakening the single
  drain-lift commit boundary.
- A future migration changes `publish_installation_mint_holds` in a way that
  needs explicit downgrade projection instead of failing closed.
