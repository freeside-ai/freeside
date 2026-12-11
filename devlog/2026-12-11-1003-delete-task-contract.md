# Task Soft-Delete Contract

Issue #4600, the contract half of soft-delete from plan revision 158
(`devlog/2026-12-10-2231-manual-completion-soft-delete.md`). The daemon
behavior is #4604 and the app is #4603. These are agent decisions within the
issue contract and its plan comment.

## Decisions

- **Rebuild `intake_occurrences` and keep its `CHECK` lists.** Chose a table
  rebuild that widens the `state` list with `released` and the
  `supersession_reason` list with `task_deleted`, keeping every other column and
  constraint as the baseline wrote them, over dropping the lists
  while the table is open anyway. SQLite can't alter a `CHECK`, so admitting
  the new values needs the rebuild; removing the lists is a separate owner
  choice that `devlog/2026-11-07-1113-enum-columns-go-validation.md` leaves
  open. No table references `intake_occurrences` by foreign key, so the
  rebuild moves no child rows.
- **The receipt keeps a cancellation ID, not a snapshot.** `DeleteTaskRecord`
  and the `task_delete_commands` row hold the request and a nullable
  `cancellation_request_id` that references `task_cancellations`, over
  copying the cancellation into the receipt as the Stop receipt does. The
  new tables are store-once (`devlog/2026-11-25-2231-store-once-new-tables.md`),
  and the task's own `cancellation` field already shows the live state. Null
  means the delete committed in the accepting transaction.
- **Retire the intake key in place.** Recording a deletion rewrites the task's
  `task_intake_keys.intake_key` to `deleted:<task_id>:<original key>`, over
  deleting the row or adding a column. Every task read requires the row and
  checks its key against the task's source, so the row stays; the rewrite
  frees the original key for a new task from the same source, and the
  embedded original lets a later restore (#4595) recover it. A task read
  unwraps a retired key only for the same task with a `task_deletions` row,
  and fails otherwise.
- **No stored pending flag.** A delete is pending when its command names a
  cancellation that isn't confirmed, the task has no `task_deletions` row,
  and the task still holds WIP. Storing a flag would be a second copy of
  those facts that could disagree with them; #4604 derives the state.
- **`task_deleted` only supersedes an open proposal.** As with the other
  reasons, a `released` occurrence carries `task_deleted` only when the
  delete superseded its still-open admitted proposal. The store refuses
  `task_deleted` on any other state, and `label_removed` or `issue_closed` on
  `released`.
- **Register the feature now, advertise it later.** `task_delete` joins
  `AllDaemonFeatures` and the OpenAPI enum here, but `GET /health` leaves it
  out, and signet answers `delete_task` 400 `unknown_command_kind` until
  #4604 serves the command. The mock server serves it, so the app can build
  against both paths.
- **Compatibility level 6, floor 0.** The new `CommandResult.record` arm is
  breaking under `api/README.md`, but only an app that sends `delete_task`
  receives it.

## Rejected Options

- **Delete the `task_intake_keys` row.** Breaks every read of the deleted
  task, which must stay readable for restore and audit.
- **A `deleted` column on `tasks`.** Duplicates the `task_deletions` row and
  leaves the original key held, so the same source couldn't start a new task.
- **A cancellation snapshot in the delete receipt.** Repeats
  `task_cancellations` columns in a new table.

## Refute-First Findings

A fresh-context reviewer tried to break the migration, the retired-key read,
command-ID uniqueness, and the signet gating, and found no blocker.

- **Disproved by trace:** the rebuild loses no column, constraint, or row,
  and nothing references or indexes `intake_occurrences`; no live key starts
  with `deleted:`, and a key is retired at most once, so a retired key can't
  collide with a new task's; every command writer passes the shared
  command-ID check, which now reads `task_delete_commands`; `/health` and the
  dispatch can't serve or advertise `delete_task`.
- **Confirmed and fixed:** the mock still served a deleted task's run
  timelines; it now answers 404 for them.
- **Allowed by decision:** the mock doesn't hide a deleted task's attention
  items, deliveries, conversations, or schedules, because which of those a
  task owns is #4604's derivation, and the plan scoped the mock to the task
  and its timeline. The app treats `deleting` as not active, as the plan
  says; #4603 owns the display. `PutTaskDeleteCommand` doesn't check the
  epoch, version, or cancellation state, unlike the Stop store write;
  nothing calls it yet, and #4604's handler must check them in the
  accepting transaction.

Revisit when the owner decides to drop the enum `CHECK` lists, or when
restore (#4595) needs a key form the retired prefix can't carry.
