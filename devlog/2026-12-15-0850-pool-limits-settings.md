# Pool Limits in Agents Settings

Source: #4756.

- Include every identity ID on each bootstrap pool. A separate pool-list
  endpoint could disagree with the snapshot, and enrollments can repeat or
  omit identities.
- Send only edited limits and preserve field presence through replay.
  Sending both displayed values could overwrite a concurrent edit.
- Record a receipt even when limits stay unchanged. Without it, a retry
  after another edit could restore the old value.
- Reuse the operator scope and transaction gate. A new scope would duplicate
  existing authority, and exposing the local `/usage-pools/limit` route would
  bypass paired-device command checks.
- Raise level 6 to 7 for the new response arm. Raising the floor above 0
  would exclude compatible readers. Only senders of the new command see
  its receipt, and older clients tolerate added bootstrap fields.
- Keep the contract and first consumer in one PR. Splitting them would
  separate the schema from the save, receipt, and refresh that verify it.

Revisit when another unit needs the contract alone or #2443 changes how
slots count after a decrease.

## Refute-First Record

Tier A by path: `internal/signet/http.go` decides which routes and command
kinds a `submit_only` device reaches. Each attack below was disproved by a
check, apart from the last, which is allowed by decision.

- A `submit_only` device sends a valid `set_pool_limit`: refused 403 before
  dispatch, and the transaction gate refuses it too
  (`device_scope_test.go`).
- Another device replays the command ID: `ErrImmutableConflict`
  (`TestPoolLimitReplayAfterAnotherWriter`).
- A replay changes which fields it omits: a conflict, not a new write
  (`TestOperatorCommandsAcceptAndReplay`).
- A null limit, in any key case, clears or half-applies a request: 400 with
  the server revision unchanged (`TestOperatorCommandsHTTP`).
- A revoked or inactive sender commits a change: `gateActiveCommandSender`
  runs inside the receipt transaction.
- Allowed: a daemon clock behind the stored pool time makes the write
  `ErrStaleWrite` (500) and leaves the app's save unconfirmed. The CLI refuses
  the same way, and the other usage commands share that mapping.
