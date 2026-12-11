# Operators Complete and Delete Tasks

Plan revision 158, unit #4594 on tracker #4605. Owner decision of
2026-12-10. The plan states the commitments; this note records why, what
was rejected, and which mechanism each commitment maps to.

## The Gap

`stop_task` was the only operator command that ended a task, and it leaves
the task `stopped`. A `completed` lifecycle fact needs a work-unit binding
that only a verified GitHub completion (`bound_pr_merged` or
`bound_issue_closed_by_merged_pr`) supplies, so an operator couldn't mark a
task finished when its work ended outside Freeside or needed no tracked PR.
Nothing could hide a task or free its issue for re-intake without breaking
SQLite foreign keys or the usage and audit ledgers.

## Decisions

- **Chose a distinct `operator_completed` lifecycle fact over writing a
  GitHub completion record**, because `work_unit_completions` is what
  `depends_on_issues` reads. A fabricated merge would tell a dependent task
  that work merged when it didn't. The new fact only changes the display
  (`finished`) and WIP.
- **Chose soft-delete over a hard purge**, because the task's rows are
  referenced by runs, attention items, usage observations, and audit
  ledgers. A purge would cascade through foreign keys or orphan ledger rows,
  and would rule out a restore (#4595). Deletion is durable state on the
  task; projections in `signet` filter it out and direct reads answer 404.
- **Chose teardown before terminal over hiding or finishing an active task
  at once**, because an agent may still be writing. Routing both commands
  through `TaskCancellation` reuses the one proof of quiescence the daemon
  has, and its `failed_to_stop` remedy (`freesided abandon`). The task shows
  `completing` or `deleting` until the cancellation is `confirmed`, and the
  outcome commits in that same transaction.
- **Chose to let these two commands request a cancellation in any phase that
  holds WIP**, final review and quota holds included, over the Stop's
  narrower phase list in §4, because a task waiting at final review is the
  commonest one an operator will want to mark finished.
- **Chose one pending outcome at a time** over letting a delete replace a
  pending completion, so the confirming transaction commits exactly one
  known outcome. The other command is refused until it commits.
- **Chose to end a pending outcome uncommitted on `freesided abandon`.**
  Abandon closes the task's workflow, so a later confirmation of the failed
  cancellation must not commit a stale outcome over whatever the operator
  did next. The abandoned task holds no WIP, so a new command gets its
  outcome at once.
- **Chose to have a command join a Stop already in flight** over refusing
  it, because a task has one cancellation record and the operator's later
  intent (finish or delete rather than stop) should still land when that
  cancellation confirms.
- **Chose to keep watching the bound PR for completion only** over dropping
  the watch, because a later merge must still reach `work_unit_completions`
  for dependency truth, and the specification comment's claim must still
  release when the PR closes. This is the existing `completionOnly` watch in
  `daemon/internal/daemoncompose/active_resource.go`, which a stopped task
  already uses.
- **Chose to release intake only on a confirmed delete**, and to do it in
  one transaction: the `task_intake_keys` row is retired and the intake
  occurrence moves to a new terminal `released` state (beside `present`,
  `absent`, and `closed` in `daemon/internal/domain/enums.go`). One
  transaction means no concurrent intake can see the key free while the
  occurrence still points at the deleted task.
- **Chose to retire episode items on completion but leave `effect_proposal`
  items**, because an effect proposal (an issue closure or follow-up filing)
  can still matter after the operator calls the work done; on delete, every
  open item goes, admitted `task_proposal` items included, because nothing
  should still ask about a hidden task.
- **Chose to name both kinds in the `submit_only` refusal** even though the
  default already refuses an unnamed kind, because §5.14 says a later kind is
  refused "until this plan names it", and naming it removes the doubt.

## Rejected

- **A hard SQL purge.** Breaks foreign keys and the usage and audit
  ledgers, and loses evidence that §5.12 says no request deletes.
- **Fabricating GitHub completion records.** Corrupts dependency truth for
  every issue that depends on the task's issue.
- **Hiding or finishing an active task before teardown confirms.** Shows an
  outcome while execution may continue and holds WIP invisibly.
- **Reusing `CloseTaskWorkflow`.** The administrative `freesided abandon`
  calls it (`daemon/cmd/freesided/abandon.go`), so it isn't dead code, but a
  closed workflow makes `RecordTaskCompletion` refuse: it calls
  `RequireRunWorkflowOpen` first (`daemon/internal/store/task.go`). A later
  GitHub merge then couldn't record its completion. Whether to remove or
  adopt it is #4598.

## Mechanism Map

| Plan commitment | Mechanism |
| --- | --- |
| `operator_completed` fact, displayed `finished` | A new `TaskLifecycleFactKind` beside `completed` |
| GitHub stays the only completion truth | `work_unit_completions` and `depends_on_issues` unchanged |
| Completion-only watch of the bound PR | `completionOnly` in `active_resource.go` |
| Intake key retired on confirmed delete | `task_intake_keys` |
| `released` intake occurrence | New `IntakeOccurrenceState` member |
| Teardown before terminal | `TaskCancellation` confirmation transaction |

Follow-up: #4639 decides what re-intake does while a deleted task's own PR
for the issue is still open, since that task keeps its daemon claim.

Revisit when `TaskCancellation` fencing becomes per-episode (#4597): a
re-labeled stopped task could then start again, and the rule that a
manually completed task is never re-admitted would need its own fence.
