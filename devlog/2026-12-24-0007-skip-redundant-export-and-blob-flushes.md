# Skip Redundant Disk Flushes in Cordoned Exports and Existing Blob-Store Puts

#5006 removes two sources of redundant `F_FULLFSYNC` flushes on the critical
path of cordoned launches (contributing to #4819) without weakening crash
durability or digest verification. Tier A by path (`daemon/internal/cordon/`,
`daemon/internal/exec/stage/pipeline.go`, and
`daemon/internal/daemoncompose/claude_driver.go`).

## Revising the `SkipBlobSync` Rule for Caller-Owned Durability Barriers

Revises the revisit condition in
`devlog/2026-12-09-2306-validator-skips-blob-syncs.md`, which limited
`export.Options.SkipBlobSync` and `atomicfile.Writer.CommitWithoutSync` to
throwaway output deleted before anything relies on it surviving a crash.

Chose to allow `cordon.Backend.Export` to set `opts.SkipBlobSync = true` (along
with `opts.RefuseLinkedFiles = true`) while keeping `SyncTree(l.export)`
strictly before `writeRecord(l.exportRecord, ...)` over leaving per-blob syncs
enabled or changing `export.DefaultOptions()`.

Setting `SkipBlobSync: true` in `cordon.Backend.Export` is crash-safe because
`SyncTree(l.export)` already syncs every file and directory inside `l.export`
bottom-up plus `filepath.Dir(l.export)` before `writeRecord` atomically commits
`l.exportRecord`. On recovery, `cordon.Backend.Recover` deletes any `l.export`
directory that lacks `l.exportRecord` (`daemon/internal/cordon/recover.go`) and
re-exports from the worktree. No reader trusts `l.export` before `l.exportRecord`
exists, so per-blob syncs inside `export.Export` flushed every file and
directory twice.

`export.DefaultOptions()` and zero-value `export.Options{}` remain durable so
all other callers keep per-blob syncs by default (`daemon/internal/export/` is
unchanged). `daemon/internal/atomicfile/doc.go` now documents caller-owned
durability barriers alongside throwaway output for `CommitWithoutSync`.

## Presence-Aware `BlobStore` With an In-Process `durable` Memo and `PutBatch`

Chose a separate `durable sync.Map` alongside `present sync.Map` plus
`BlobStore.PutBatch` over skipping `syncDirectory` whenever `os.Stat(path)`
succeeds or deferring `os.Rename` until batch end.

`os.Stat(path)` alone cannot prove directory durability: a concurrent writer
may have renamed a blob into `b.dir` before its own `syncDirectory` finished,
or a pre-existing blob written before startup may not have been directory-synced
in this process. Checking `os.Stat(path)` before `atomicfile.Create` eliminates
redundant temp-file creation and writes for already-present blobs while still
streaming and verifying all input bytes via `verifyReaderDigest` (refusing
mismatches with `ErrDigestMismatch`). Tracking `durable` separately from
`present` guarantees `syncDirectory` is skipped only for digests already
confirmed durable after a successful `syncDirectory` in this process; any newly
written blob or newly observed pre-existing blob triggers one shared
`syncDirectory` at batch end before `newlyDurable` digests are recorded in
`durable` and `present`.

Newly created blobs inside `PutBatch` still run per-file `Sync()`, `Close()`,
and atomic `os.Rename` via `tmp.CommitWithSync(path, skipBatchDirSync)` before
the batch's trailing `syncDirectory`. If the batch callback fails mid-batch
after committing one or more new blobs, `putBatch` still calls `syncDirectory`
before returning the error (joining any sync error) and records nothing in
`durable` or `present`, so no published `sha256-<hex>` file is left unsynced
for `Has` or `Describe` callers. Deferring `os.Rename` until batch end was
rejected because it would add a staging API to `atomicfile` and risk leaving
many orphaned `tmp-*` files on a crash during a large initial export.

Both `present` and `durable` rely on the existing non-deletion invariant in
`daemon/internal/signet/doc.go`: no daemon code deletes or prunes blobs from
`BlobStore`.

## Deduplicated Streaming in `stage.Driver.persistRepositoryBlobs`

Chose `stage.Artifacts.PutBlobBatch` (implemented on `daemoncompose.artifactStore`
with context checks before the batch, before each item, and after `PutBatch`)
and `streamDigestedFile` over keeping per-file `PutBlob` calls.

`persistRepositoryBlobs` validates `entry.Digest != nil` and canonical digest
format for every regular non-omitted manifest entry, deduplicates identical
digests within the manifest, and streams each unique `blobs/sha256/<hex>` file
through `io.TeeReader` into `put`, draining any unread bytes into the SHA-256
hasher before comparing digests. This preserves `errReleasedContentMissing`
wrapping on missing files, ensures an `Artifacts` implementation that skips
reading or already holds the digest cannot mask a corrupted export blob, and
keeps `persistReleasedMaterial` strictly before `recordExecutionReplay`.

## Refute-First Pass

- Disproved by a check: `cordon.Backend.Export` can write `l.exportRecord`
  without flushing `l.export`, or other `export.Export` callers lost per-blob
  syncs. `TestExportSkipsPerBlobSyncsAndUsesSyncTreeAsItsDurabilityBoundary`
  proves `SkipBlobSync: true` and `RefuseLinkedFiles: true` are passed,
  `syncExportTree(l.export)` runs strictly before `l.exportRecord` exists, a
  `syncExportTree` failure writes no `l.exportRecord`, and a scan refusal skips
  `syncExportTree`. `TestBlobWriterSyncsUnlessTheExportSkipsIt` and
  `TestExportSkipBlobSyncWritesIdenticalOutput` pass unchanged in
  `daemon/internal/export/`.
- Disproved by a check: skipping temp-file creation for already-present blobs
  or skipping `Put` on duplicate manifest entries lets a corrupted export blob
  pass. `TestBlobStorePutAndPutBatchSkipTempFilesAndRedundantDirSyncs`,
  `TestArtifactStorePutBlobBatchPersistsSkipsExistingAndRejectsMismatch`, and
  `TestPersistRepositoryBlobsDeduplicatesAndVerifiesDigest` (including when the
  `Artifacts` stub skips reading `r`) all refuse mismatched bytes.
- Disproved by a check: a failed `PutBlobBatch` (such as a failed trailing
  directory flush) can mark digests durable or advance `recordExecutionReplay`.
  `TestBlobStoreFailedSyncDirDoesNotRecordDurable` and
  `TestFinishDoesNotRecordExecutionReplayWhenPutBlobBatchFails` confirm unsynced
  digests stay out of `durable` and `present`, and `finish()` fails with
  `in.Export.Replay == nil` and no execution export recorded.
- Confirmed by fresh-context review and fixed: if a `PutBatch` callback failed
  mid-batch after committing an earlier new blob with `skipBatchDirSync`,
  returning early skipped `syncDirectory` and left that published
  `sha256-<hex>` file unsynced on disk for `Has` or `Describe` callers. Fixed
  in `daemon/internal/signet/attachments.go` by flushing `b.dir` on callback
  error whenever `publishedAny` is true (joining any sync error without
  populating `durable` or `present`), verified by
  `TestBlobStorePutBatchSyncsPublishedBlobsWhenBatchFailsMidway`.
- Disproved by a check: concurrent `Put`, `PutBatch`, and `Has` race on
  `present`, `durable`, or temp files. Verified under `-race` in
  `TestBlobStoreHasRemembersPresentDigestsAndRechecksAbsentOnes`.

Revisit when a blob-pruning or deletion path is added to `signet.BlobStore`
(which must evict removed digests from both `present` and `durable` or drop
both memos), or when `cordon.SyncTree` itself becomes the measured bottleneck
on macOS and platform-specific `fsync(2)` plus trailing `F_FULLFSYNC` ordering
is evaluated.
