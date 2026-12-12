# Task Soft-Delete Behavior

Issue #4604, the daemon half of soft-delete from plan revision 158. The
contract is in `devlog/2026-12-11-1003-delete-task-contract.md`. These are
agent decisions within the issue contract and its plan comment.

## Decisions

- **One fence for closed and deleted tasks.** `ErrTaskDeleted` wraps
  `ErrTaskWorkflowClosed`, and `RequireRunWorkflowOpen` and
  `RequireItemWorkflowOpen` raise it, over a second check beside every
  existing one. Callers in `store`, `engine`, `publish`, and `daemoncompose`
  that already skip a closed workflow skip a deleted task with no edit.
- **Two writes pass the fence.** `RecordWorkUnitCompletion` and
  `RecordTaskCompletion` check only for a closed workflow, so a merge after
  the deletion is still recorded. Nothing else writes new work to a deleted
  task.
- **A pending delete doesn't depend on WIP.** The contract note said a
  pending delete's task "still holds WIP". That was wrong: a merge recorded
  during teardown ends WIP, and the delete would then vanish without an
  answer. A delete is now pending when its command names a cancellation of the
  task's current start, the task isn't deleted, and no abandonment follows
  that start. When several deletes share the cancellation, the earliest
  command is recorded as the one that deleted the task.
- **A delete releases the issue, not one label.** An issue task can hold one
  `present` occurrence per intake label, and some may have no admitted
  proposal. Leaving one present would keep the issue from starting over, so
  the delete releases every occurrence of the issue except one admitted to
  another task. The row records no project, so when two projects take in the
  same issue, an unadmitted occurrence is released for both. The other
  project's next pass allocates a new one.
- **A deletion that can't commit holds back only its own task.** The commit is
  all or nothing, so one item the store refuses to write keeps the whole
  delete pending. The stop reconciler logs that, backs off, and tries again,
  over returning the error, which would end the workflow loop for every task.
  A plain stop already tolerates the same item by confirming without it; a
  delete can't, because it would then leave an open item behind.
- **Items the fence would refuse are expired.** An open item in a closed
  episode, or a task item with no episode, can't be superseded through
  `ConcludeByDaemon`. The delete expires it, over leaving an open item that
  belongs to a deleted task.
- **Unsent posts are dropped.** An approved follow-up issue, issue comment,
  or review reply that hasn't been sent when its task is deleted isn't sent.
  Closing a workflow already does this.
- **A deleted task's pull request is watched for completion only.** That
  includes a held one, whose item the delete closes. The watch records the
  merge and raises no item, over a separate late-merge watch that would
  duplicate the reconciler.
- **Work that had already ended still closes out.** When a task was abandoned
  and then deleted, its leftover executions still record how they ended.
  These are observations and start nothing.
- **Visibility is decided in `signet`.** `store.ListTasks` stays unfiltered
  because WIP counts, cancellation reconciliation, and stored-row checks need
  every task. Each signet read loads the deleted set in its own transaction
  and answers as if the task never existed.

## What Stays Visible

- **`GET /work-hours`** still counts a deleted task's past runs. It reports
  totals and names no task, run, or item, and a delete shouldn't change past
  usage.
- **`GET /attachments/{digest}`** is addressed by content, which several
  tasks may share.
- **An exact command replay** returns its original receipt, as the contract
  requires.
- **System notices** aren't owned by a task, even when their text names one.
  A notice that a pull request closed without its issue, or that a
  verification's memory is still held, stays until someone dismisses it.
- **`freesided inspect`** still reads a deleted task. It's a local operator
  tool, and the record is kept for audit and for restore (#4595).

## Rejected Options

- **Close the task's workflow as part of the delete.** A closure blocks the
  late-merge record and is a separate operator decision. The issue rules it
  out.
- **Filter deleted tasks in `store`.** Hidden tasks would drop out of the
  reconcilers that finish their teardown and record their merges.

## Reviewed Claims

A fresh-context review found no blocker. Its one reproduced defect, a failing
deletion that ended the whole cancellation pass, is fixed as described above.
The shared-issue release and the system notices are allowed as decided above.
It also noted that a discussion request left on a deleted task may log a
warning on each pass; a stopped task already does the same, and nothing
advances.

Revisit when restore (#4595) lands, because it has to undo the retired intake
key and decide what happens to released occurrences, or when #4639 decides
what re-intake does while the deleted task's pull request is still open.
