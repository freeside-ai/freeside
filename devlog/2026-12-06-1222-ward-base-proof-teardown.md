# Ward Base Proof Teardown Retry

## Bottom Line

Keep `runState.baseArchiveDir` populated when `runtimeOps.readBaseProof` fails to remove its temporary directory, and remove `st.baseArchiveDir` in `CodexReviewLifecycle.prepareReviewWorkspace`'s defer on both success and error returns. This fixes the leak uncovered by the second-half ward comment audit (#4066, `devlog/2026-12-05-1711-ward-comment-audit-second-half.md`) without changing `readBaseProof`'s return contract or normal-path cleanup before writer creation.

## Decision

Chose conditional clearing of `st.baseArchiveDir` in `daemon/internal/ward/seed.go` plus an unconditional deferred removal in `daemon/internal/ward/codex_review_workspace.go` over two alternatives:

- **Failing `readBaseProof` when `os.RemoveAll(dir)` returns an error.** Rejected because the issue contract (#4167) keeps `readBaseProof`'s error behavior unchanged and relies on outer teardown to retry cleanup if the initial best-effort removal fails transiently.
- **Updating every sibling `*ArchiveDir` field in the same unit.** Rejected because `instructionArchiveDir` (`instruction.go`), `stateArchiveDir` (`state.go`), `writerArchiveDir` (`writer_outcome.go`), and `credArchiveDir` (`handoff.go`) are out of scope for #4167. In particular, `readStateProof` and `readCredProof` run more than once per handoff, so leaving a single string field set on failure would be overwritten by a later call unless tracked as a slice or distinct cleanup list.

`daemon/internal/ward/recover.go` (`Backend.finishRecovery`) already removes `st.baseArchiveDir` when non-empty and never calls `readBaseProof`, so it stays unchanged.

## Refute-First Verification and Fresh-Context Review

This unit edits Tier A paths (`daemon/internal/ward/seed.go` and `daemon/internal/ward/codex_review_workspace.go`, covered by `internal/ward/` in `AGENTS.md`) and touches a destructive cleanup path (`os.RemoveAll`). Before committing, the change was checked against the following failure hypotheses:

- **Untrusted or escaped path reaching `os.RemoveAll(st.baseArchiveDir)`:** Disproved by trace. The only non-empty write to `st.baseArchiveDir` in the package is `daemon/internal/ward/seed.go:800`, assigned directly from `os.MkdirTemp("", "freeside-handoff-"+runID+"-base-")` on line 796. Every production entrypoint validates `runID` against `runIDPattern` (`^[a-z0-9][a-z0-9-]{0,31}$`) before reaching `observeSeededBase`.
- **Leaked earlier directory from repeated `readBaseProof` calls on one `runState`:** Disproved for all current callers by trace. Both production callers (`Backend.Handoff` at `handoff.go:400` and `CodexReviewLifecycle.prepareReviewWorkspace` at `codex_review_workspace.go:122`) allocate a fresh `runState` and call `observeSeededBase` at most once.
- **Skipped cleanup on either return branch of `prepareReviewWorkspace`:** Disproved by trace. The `if st.baseArchiveDir != ""` removal runs in `prepareReviewWorkspace`'s defer outside `if cleanup`, so both success (`cleanup = false`) and error (`cleanup = true`) paths remove a retained directory.
- **Delayed cleanup on the normal path:** Disproved by check. `TestHandoffRemovesTheBaseProofArchiveBeforeTheWriterIsCreated` continues to pass unchanged, proving `readBaseProof` still removes the directory and clears `st.baseArchiveDir` before writer creation when `os.RemoveAll` succeeds.
- **Regression test fidelity:** Verified by pre-fix failure. Both `TestHandoffTeardownRemovesBaseProofDirWhenReadBaseProofRemovalFails` and `TestPrepareCodexReviewWorkspaceTeardownRemovesBaseProofDirWhenReadBaseProofRemovalFails` failed before the production edits (leaving the `freeside-handoff-*-base-*` directory on disk after return) and pass after.
- **Fresh-context review:** A read-only review against the saved diff returned `no findings`, confirming path containment, single-call ownership, unconditional deferred cleanup in both callers, and test cleanup of `0o500` permissions before `t.TempDir()` teardown.

## Revisit When

Revisit this design if any future caller invokes `observeSeededBase` or `readBaseProof` more than once on the same `runState`, or when a follow-up unit addresses the sibling `*ArchiveDir` fields that can run multiple times per handoff.
