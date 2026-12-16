# Keep Lookup Validation Local to the SQLite Connection

For #4816, reuse successful attention lookup checks in read transactions
on an exclusive writable store. The public revision omits internal
writes. A process-wide record could also survive a replaced connection
or claim a correction that rolled back.

Keep three independent checks on the SQLite connection. One covers
open-item lookup columns, one covers the list of closed tasks, and one
covers the most recently selected run. Temporary triggers record old
and new attention IDs for each established check on insertion, update,
and deletion. A successful check clears only its own changes. A
different selection, sync epoch, connection, or external data version
requires full validation. The markers and changed rows roll back with
the transaction. Read-only stores, raw transactions, and writes use
the direct checks.

This records no authorization. Run and task lookup checks still use
their original SQL and Go decoders, including their different treatment
of duplicate keys, folded keys, and deeply nested JSON. A first attempt
to filter closed tasks with json_extract missed a duplicate Subject key
that pointed to a closed task. A warm-path regression test exercises
that case. A separate test makes sure validating the global columns
cannot clear a hidden run binding before a timeline read.

Before skipping any closure write, validate every closed task's lookup
over the full history on the first pass and over changed rows thereafter.
A timeline read rechecks the run-specific SQL on the same basis. The
extra body check for open run history still runs in full. This preserves
unrelated-row error isolation.

The open-item query narrows the list of closure writes. Every proposal
is a candidate regardless of its subject task. Discovery errors fall
back to trying each closure independently. Retirement authenticates the
episode again within the write. Runs with stages still check their
workflow immediately before processing. Other runs share a read snapshot
and fetch approval markers in one Signet read. That read converges due
snoozes once, validates each snapshot, and reports a bad binding in
run order so it cannot stall earlier runs. The write path still checks
that the workflow is open before adding a card or stage.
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
