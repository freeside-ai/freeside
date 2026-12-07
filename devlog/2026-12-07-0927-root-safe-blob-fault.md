# Fault the Checkpoint Blob With a Directory, Not a Mode

## Bottom Line

`TestTransientCheckpointBlobFaultStaysRetryable` now faults the checkpoint
blob by replacing it with a directory for one reconcile, then restoring its
bytes, instead of setting the blob's mode to 0 (#4317). Chose the directory
fault over a skip under root, and over a removed blob, so the test checks
the same gate as root in the project-image room as it does on CI and a
developer's machine. The faulted reconcile now also asserts the fault took
effect: no error, no ready item, and a `HoldPublicationEnvironment` hold.

## Why

- **The room runs recipes as root, and root reads a mode-0 file.** The mode
  fault never happened there, so the faulted reconcile reached ready and the
  test failed later, in `reconcileToReady`. That failure blocked every
  project-image proof at `main` (#3475's exit run).
- **A skip under root was rejected.** The test checks a Tier A gate: an
  unreadable checkpoint blob is a retryable fault, not a contradiction. The
  room is the one place this suite runs as root, so a skip would disable
  that check exactly there.
- **A removed blob was rejected.** `signet.BlobStore.OpenContext` maps a
  missing blob to `signet.ErrBlobNotFound`, which takes a different,
  non-retryable path. A directory opens without error, and the read in
  `verifyArtifactBlob` then fails with `read ...: is a directory`, for root
  and ordinary users alike.
- **The old test couldn't see a missing fault.** It only rejected
  `domain.ErrParentKeyMismatch`, so a reconcile that never met the fault
  passed that step.

## Finding: Which Branch Catches the Fault

The contract expected removing the `*os.PathError` branch from
`productionPublicationRetryableFailure` to fail the test. It doesn't. The
read error is a `*os.PathError` wrapping a `syscall.Errno`, and
`syscall.Errno` has `Timeout` and `Temporary` methods, so it satisfies
`net.Error` and the `net.Error` branch also catches it. The old `EACCES`
fault had the same overlap. The test does fail when both branches are
removed, and when the checkpoint artifact check stops calling
`retryableOrTerminal` and always joins `domain.ErrParentKeyMismatch`; those
mutations stand in for "treated as a contradiction". Production code is
unchanged (a non-goal of #4317).

## Refutation

- **The fault might not hold as root.** Disproved: a read of a directory
  fails with `EISDIR` whatever the uid, and with the fault removed (what root
  saw under the mode fault) the test now fails at the faulted reconcile, not
  later.
- **The hold might come from another step.** Disproved: the retried error is
  the checkpoint artifact read in `loadCheckpoint`
  (`verify durable production checkpoint artifact: read ...: is a
  directory`).
- **The test might not see a contradiction.** Disproved by the two
  mutations above; the `*os.PathError`-only mutation is the finding above.

## Other Root Skips

Other read-blocking mode-0 faults still skip under root
(`internal/ward/export_verify_test.go`,
`internal/export/evidence_emit_unix_test.go`,
`internal/engine/review_workspace_staging_test.go`). None of them checks
this gate, and #4317 left converting them out of scope.

Revisit when the room stops running recipes as root, or when the retryable
split stops treating errno-backed path errors alike.
