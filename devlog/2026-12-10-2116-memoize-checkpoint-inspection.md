# Memoize Encrypted Checkpoint Inspection

Unit #4562.

## Bottom Line

`encryptedCheckpointHealthSource.BackupHealth` now memoizes the result of
decrypting, deserializing, and walking the encrypted checkpoint database
(`backupDatabaseSnapshot` and `domain.BackupCheckpoint`) on the source
instance. Every live check (`os.Lstat`, `O_NOFOLLOW` open, mode check,
file read and SHA-256 hash, `liveClosureGap`, `artifacts.Verify`,
`SyncEpoch`, checkpoint age, and restore-test age against live `now`) still
runs on every call. The memo never holds plaintext checkpoint bytes and
never caches errors or missing-file results.

## Decisions

- **Content Digest Plus `fstat` Identity Over a Producer Generation Counter.**
  Chose to key the memo on `fstat` file identity (device, inode, size, and
  modification time on the opened descriptor), the SHA-256 digest of the
  exact bytes read and decrypted, the encryption key ID, and
  `current.SchemaVersion`, over a producer-side generation counter. A
  generation counter misses external rewrites, truncations, or in-place
  corruptions that preserve the modification time, and only the content
  digest guarantees that a hit matches the exact bytes that would otherwise
  be decrypted. Reading the file once into memory and passing that same byte
  slice to both hashing and decryption removes any reopen window between the
  key and the inspected body.
- **Per-Source Memo Over a Shared Memo on `LocalBackupFiles`.**
  Chose to store the memo on `encryptedCheckpointHealthSource` over sharing
  it on `LocalBackupFiles`. Each source clones its own immutable
  `approvedRecipes` and `payloadExtractors` sets at construction (for
  example, the daemon's long-lived source versus a scoped source created by
  `freesided doctor`), and both sets change what `inspectBackupDB` accepts
  or collects. Scoping the memo to the source isolates policy sets by
  construction without hashing function maps, and ensures a different source
  starts with an empty memo.
- **No Error or Not-Found Caching, and Drop on Any Miss.**
  Chose to clear the memo on any `Lstat` miss, read failure, or key mismatch
  and to populate it only after a successful inspection (`found == true` and
  `err == nil`). Failing closed on transient file or policy defects never
  reuses a stale entry or caches a transient error. Holding `memoMu` across
  the inspection serializes concurrent misses on one source so parallel
  callers do not duplicate decrypt and deserialize work; `s.files.mu.RLock()`
  is always taken before `s.memoMu`, keeping lock ordering acyclic.

## Refute-First Findings

Recorded per `docs/agent-workflow.md` (§refute-first) because
`daemon/internal/store/encrypted_checkpoint.go` is a Tier A backup path.

- **Memoized results differ from unmemoized ones for some file history.**
  Disproved by a differential check: a scratch test drove one long-lived
  source through 720 random steps over six seeds (reseal, restore an older
  checkpoint in place or by rename with its old mtime, flip a byte keeping
  the mtime, truncate, delete, loosen the mode, swap in a symlink, change
  `SchemaVersion` or `SyncEpoch`, toggle `liveClosureGap` and artifact
  verification, advance the clock). After every step it compared the
  memoized source's result with a freshly built source's, which takes the
  pre-memo path. All 720 matched, with 437 memo hits.
- **Stale hit after file rewrite, touch, truncation, corruption preserving
  mtime, deletion, or schema-version change.** Disproved by check:
  `TestEncryptedCheckpointMemoReusesAndInvalidates` verifies each transition
  re-inspects (or returns unhealthy without inspecting on deletion) and fails
  closed, including an in-place byte flip that restores the original
  modification time so only `contentDigest` changes.
- **Errors or missing files reused, or old entry surviving a miss.**
  Disproved by check: `inspectMemoized` clears `s.memo` on any `Lstat` miss,
  read error, or key mismatch before inspecting, and only writes on a
  successful `found == true` result. `TestEncryptedCheckpointMemoReusesAndInvalidates`
  confirms repeated calls on a truncated file re-inspect every time and a
  schema-version miss drops the prior entry.
- **Live integrity or freshness checks skipped on a memo hit.** Disproved by
  check: `TestEncryptedCheckpointMemoKeepsLiveChecksActiveOnHit` flips
  `liveClosureGap`, artifact `Verify`, `SyncEpoch`, checkpoint age, and
  restore-test age while keeping the inspection count at 1 and confirms each
  marks the matching health component unhealthy.
- **Cross-source reuse across different keys, `approvedRecipes`, or
  `payloadExtractors`.** Disproved by check:
  `TestEncryptedCheckpointMemoIsolatesSources` runs narrow and matching
  scoped sources, a source without payload extractors, and a wrong-key source
  over the same checkpoint file and verifies each runs its own inspection
  and produces its own policy or authentication outcome.
- **Cancelled context returning a cached healthy result on a memo hit.**
  Confirmed during audit and fixed: the unmemoized path failed `db.Conn(ctx)`
  on a cancelled context, so `inspectMemoized` now checks `ctx.Err()` before
  returning a hit without discarding the valid memo entry;
  `TestEncryptedCheckpointMemoKeepsLiveChecksActiveOnHit` verifies
  `context.Canceled` is returned with the inspection count unchanged.
- **Plaintext retention in memory.** Disproved by inspection:
  `checkpointInspection` holds only `checkpointInspectionKey`,
  `backupDatabaseSnapshot`, and `domain.BackupCheckpoint`. Decoded metadata
  strings and SQLite scan results allocate independently of `body`,
  `payload`, and `plaintext`.
- **A hit answers a context deadline differently.** Allowed by decision,
  from the fresh-context review: a deadline that would expire during an
  uncached inspection succeeds on a hit, because the hit does no slow work,
  and an already cancelled context returns the bare `ctx.Err()` instead of
  a wrapped database error. A cancelled context still fails, and the
  difference depends on timing, not on the checkpoint.
- **Stateful `BackupPayloadDigestExtractor` closures.** Allowed by decision:
  every extractor in `engine.BackupPayloadExtractors()` is a stateless
  function of `QueueEntry`. If a future caller supplies a stateful extractor
  whose output changes for an unchanged checkpoint, the memo key must
  account for that state.

Revisit when checkpoints grow large enough that reading and SHA-256 hashing
the checkpoint file on every `BackupHealth` call becomes a measurable cost.
