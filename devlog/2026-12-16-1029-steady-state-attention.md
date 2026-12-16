# Keep Lookup Validation Local to the SQLite Connection

For #4816, reuse the successful global attention-column check on an
exclusive writable store only in read transactions. The public revision
omits internal writes. A process-wide record could also survive a replaced
connection or claim a correction that rolled back.

SQLite keeps a single row in a temporary table on that connection. The
same transaction validates the original SQL predicate and records
`total_changes() + 1` (including the marker write) and `data_version`.
Any local row change invalidates the match, including unpublished writes
and epoch rotation. External commits change the data version. Rollback
undoes the marker, and replacement loses it entirely. Over-invalidation
after rollback costs another check. Read-only stores, raw transactions,
and writes use the direct check.

This records no authorization. Run and task lookup checks still use
their original SQL and Go decoders, including their different treatment
of duplicate keys, folded keys, and deeply nested JSON. A first attempt
to filter closed tasks with json_extract missed a duplicate Subject key
that pointed to a closed task. A warm-path regression test exercises
that case.

Before skipping any closure write, validate every closed task's lookup
over the full history. On the same exclusive connection, temporary
triggers track old and new attention IDs on insert, update, and delete.
Run both validators on those rows for every closed task before clearing
the set. These changes roll back with their transaction. A different
task list, sync epoch, connection, or external commit requires full
validation. This keeps the simpler global column check independent of
the stricter task checks and their unrelated-row error isolation.

The open-item query narrows the list of closure writes. Every proposal
is a candidate regardless of its subject task. Discovery errors fall
back to trying each closure independently. Retirement authenticates the
episode again within the write. Runs with stages still check their
workflow immediately before processing. Other runs share a read snapshot
and report a bad binding in run order so it cannot stall earlier runs.
Signet still reads the full delivery history so a miskeyed attempt cannot
disappear behind an item filter.

The original SQL lookup and run-to-task resolution agreed with the
optimized reads on 2,048 generated cases, including cross-project
lookups. A rolled-back repair, an internal update without a revision,
and a replacement connection all forced detection of a hidden open
item. The task and project lookup results live only in a read transaction.
Recommendation validation can remove a stored suggestion but cannot
supply a missing one.

For a full list, read decision surfaces, dispute sets, and view times
in one query. Keep the raw fields in that read transaction only. Each
card still passes the ordinary reconstruction and policy checks. A view
belongs to one decision digest. Older digests still use point reads.
An authenticated run snapshot also supplies the task and campaign for
episode selection in the same transaction. The lifecycle facts and run
ordering still determine the episode.

Closed publication observation waits for its own run to finish. Waking
the scheduler for that completion made every idle pass schedule another
busy pass. Only this joined observation omits the wake. Background work
still wakes the loops, and neither the busy nor the idle interval changes.

Revisit the lookup marker if the store permits concurrent use of a
transaction, changes connection ownership, or modifies lookup inputs
outside ordinary SQLite row writes.
