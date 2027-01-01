# Answer 400 or 409 for Definitive Decision Refusals

Work unit: #3732. Mandatory note: it touches a Tier A path
(`daemon/internal/signet/http.go`). The change only alters what a refused
decision answers; it accepts nothing new. So `signet/service.go` and
`signet/discuss.go` don't join the Tier A list.

A 500 from `POST /commands` tells the client the command may have committed.
Three refusals that roll back and record nothing answered 500, so the app kept
the decision pending and every retry got another 500.

## Decision: Discuss Reuses `ErrTaskStopped`

Chose returning `signet.ErrTaskStopped` from `applyDiscuss` over adding
`store.ErrTaskCancellationFenced` to the 400 list. The retry refusals of #3566
already use that error and its message
(`devlog/2026-11-26-1047-refuse-retry-stopped-task.md`). The store sentinel
fences many other starts, so listing it would turn any of them that reached
this handler into a 400 without anyone checking that nothing was recorded.

The check stays in `applyDiscuss`, after the command is saved, because the
same write transaction rolls the command back.

Operator completion and a closed pull request also set a task's cancellation,
so Discuss on such a task's open card says "the task was stopped" too. The
retry refusals already share that wording.

## Decision: Closed and Stale Checks Run Before the Publication and Retry Checks

Chose moving the closed-item and stale-version checks up over mapping each
later error for stale cards. A phone that still shows an answered card needs
the 409 and its replacement item, whatever else is now true of the run.

One more answer changes: a malformed failure retry on a closed or stale card
gets 409, not 500. On an open, current card it stays a 500.

## Decision: List `store.ErrPublicationCompleted` Directly

Chose listing the store sentinel over wrapping it in a new signet error. Signet
reaches it at two sites, both in `Submit`'s write transaction before the
command is saved, and it has one meaning at both.

Revisit when a path reachable from `POST /commands` can return it after a
commit. That path would need its own error.

## Decision: `domain.ErrParentKeyMismatch` Stays a 500

It can mean that stored records disagree, which is a fault to surface, not a
refusal to explain. The stale feedback retry no longer reaches it, so the
client case is fixed without listing it.

## Refute-First Findings

The pass was one fresh-context reviewer from another provider, reading the
diff at a fixed revision, plus the author's own traces.

Disproved by a check:

- **A 400 after a commit.** Both sentinels return inside the write
  transaction. Every other caller of `RequireIncompletePublication` and
  `OperatorFeedbackRetryParent` is in the engine's or the store's own work, not
  in a hook signet calls after a commit.
- **A caller that needs the old Discuss error.** No reader of
  `store.ErrTaskCancellationFenced` gets its error from signet.
- **A worse answer from the earlier checks.** None found beyond the malformed
  retry above.

Declined:

- **Discuss on a run card with no `Subject.RunID` skips the Stop check.** The
  store accepts a card that names its run only by `Subject.ID`, but every
  producer of a card that offers Discuss sets `RunID`. The gap predates this
  unit and never answered 500.
