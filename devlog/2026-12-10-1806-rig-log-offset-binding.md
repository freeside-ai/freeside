# Rig Authority Records Sign Their Own Byte Offset

Issue #3096. Tier A: `internal/daemonlock/rig.go` decides which runtime names
rig cleanup and stale recovery may act on.

Chose binding each authority record to the byte offset where its line
starts, inside the signed payload, over a checkpoint record with in-place
compaction, because it bounds every amendment and read without ever
rewriting the flock'd lock file. The planner chose the approach in the
issue; this note records the rule as built and the evidence behind it.

## The Problem

Since #833 a deputy hold releases names, so the manifest stays small, but
`.freeside-rig.lock` gains about four signed records per task and every
amendment and read verified the whole log. A record with 20 bound names is
about 2.3 KB; an empty one about 1.1 KB. On the same benchmark (one bind and
one unbind of 20 names per operation, macOS development machine), the
whole-log reader cost 85 ms per operation at 100 prior records and 397 ms at
2,100. That grows without bound over a long hold.

## Decision

- **Each record signs its offset.** `offset` sits in both the stored record
  and the signed payload, omitted when zero, so the acquisition record and
  every record written before this change keep their exact bytes and
  signatures.
- **A reader checks three records.** The acquisition record (sequence 0,
  offset 0) sets the identity; the last record and the one before it must
  each sit at the offset they were signed for, keep that identity, have
  consecutive sequences, and differ by only adding or only dropping names.
  The reader reads at most one record line from the start and three record
  lines plus one byte from the end. With the new reader the same benchmark
  costs about 54 ms at 100 records and 57 ms at 2,100 (about 1.1x).
- **Why earlier records need no re-check.** A record stops being authority
  once a later one is appended, and the holder appends only after a read
  that verified the pair it extends. The replay that the whole-log sequence
  check caught (an older signed record, or a consecutive pair of them,
  copied to the end) now fails the offset check, because the copy sits at a
  different offset than the one it was signed for. A test fails if that
  check is removed.
- **Line limit.** A record line may not exceed the payload limit plus its
  header (66,647 bytes). A final or second-to-last line past it, or an
  incomplete tail that long, is refused rather than read past the window.
  An honest torn write is shorter than one record line.
- **Legacy logs are read whole.** If the last record, or the one before it
  at sequence 1 or later, has no offset, the log was written (at least in
  part) by an older build, and the reader runs the previous whole-log
  verification unchanged. The first new record appended to such a log
  carries its offset; once the last two both do, the bounded read takes
  over.
- **Older builds fail closed.** An older binary's strict decoder refuses a
  record with `offset`, so it cannot read or recover a rig a newer build
  has amended. The deputy recovers its own root at start, so a stale rig is
  recovered by the build that wrote it.

## Rejected

- **Checkpoint and compact in place.** Rewriting the log would need the
  flock'd file to be truncated and rewritten under the lease's open
  descriptor (a rename would swap out the locked inode), which opens a
  crash window and gives readers that don't take the amendment gate short
  reads.
- **Bounding the file's size.** Out of scope: the file still grows one
  record per amendment until the next acquisition truncates it, but each
  read no longer depends on its length.

## Limits Kept

- Truncating the file at a record boundary still rolls the authority back
  to an older record. The whole-log reader accepted any prefix too; this
  change neither fixes nor worsens it.
- Overwriting the log's final newline with another byte rolls the authority
  back the same way without changing the file's size: the last record then
  reads as a torn write, which every reader ignores so that an interrupted
  append stays recoverable. The whole-log reader behaved the same; found by
  the fresh-context review and kept, since it gives a writer of the file
  nothing that truncation doesn't.
- A byte change inside a record before the last two is no longer detected.
  Those records grant nothing.

## Refute-First Record

- **Confirmed and fixed:** none in production code. The first draft of the
  wrong-offset test computed the true end of file as `end+1` because its
  line helper dropped the final newline; the helper was fixed.
- **Disproved by a check:** "the reader can be made to accept an older name
  set by appending copies of earlier records." A differential run of 4,000
  random tampers on a real 15-record log (truncation at a line boundary, up
  to three copied lines appended, a torn tail, a flipped byte in the last
  3,000 bytes) found no case where the new reader accepted a log the
  whole-log reader refused, except byte flips in records before the last
  two, and no case where both accepted with different authority.
- **Disproved by a check:** "the offset check is redundant with the
  sequence check." With the offset comparison removed, a copied consecutive
  pair of records passes the log reader.
- **Disproved by review trace:** "two records can share an offset," "a
  copied acquisition record or a record from an earlier lease can fill the
  second-to-last slot," "`\"offset\":0` spelled out gives a second valid
  encoding," and "forcing the whole-log path loses the offset check." Each
  fails the offset, sequence-0, identity, or canonical-bytes check, or the
  whole-log sequence check accepts only a prefix of the log as written.
- **Allowed by decision:** corruption of records before the last two goes
  undetected, and a clobbered final newline rolls back like truncation
  (Limits Kept).

Revisit when another reader of `.freeside-rig.lock` appears outside
`daemonlock`, or when amendments stop being serialized by the bind gate.
