# Retire a Stopped Task's Cards and Refuse Their Fresh Decisions

Work unit: #4784. Mandatory note: it touches Tier A paths
(`daemon/internal/engine/production_workflow.go`) and adds a refusal at
decision acceptance in `daemon/internal/signet/service.go`, which the unit
treats under the Tier A bar. The refusal only withholds a decision and grants
nothing, so `service.go` doesn't join the Tier A list.

## Decision: A Confirmed Stop Expires Every Card Its Runs Own

Chose expiring every open decision whose producing run is one of the Stop's
captured runs over the earlier rule, which expired only the
`execution_failure` cards the Stop's own cancellation raised. The earlier rule
left a genuine failure from before the Stop, operator feedback, ready,
publication, quarantine, and run-backed proposal cards open on a task that can
never start again. Their actions looked live: a Verify Again on a stopped
task's publication card was accepted and then dropped, because the engine's
start fence refused the work it asked for.

This revises the 2026-11-26 note's choice to leave open cards untouched when a
Stop arrives (`devlog/2026-11-26-1047-refuse-retry-stopped-task.md`). Its
assumption was that a Stop might not end the task's work, so a card's facts
had to stay live. That holds while the Stop is `requested` or `failed_to_stop`,
and this unit keeps those cards open. Once the Stop is confirmed, no action on
the task's runs can take effect, so leaving the card open only invites a
decision the daemon will drop. The rewrite still happens off `StopTask`: the
confirming write and the Reconcile sweep expire cards, as before.

- **Ownership:** the card's authenticated producing run, the same lookup
  workflow closure uses (`attentionItemRun` in
  `store/task_workflow_closure.go`), must be in the Stop's captured runs. The
  Stop captures every run of the task, not only the current episode's, and
  that is intended: the Stop fences every start on the task, so a card from an
  earlier episode can't take effect either. A run added after the Stop,
  another task's run, and an unrelated proposal stay open.
- **Stopped means `DisplayLifecycle` is `stopped`:** completion keeps
  precedence, because operator completion also requests a cancellation and has
  its own card cleanup. Deletion concludes its cards in its own commit.
- **Left alone:** a legacy task card with no recorded producing run and an
  image-policy proposal, which names no run. A held-work notice records its
  run, so its own reconciler usually resolves it first, and the Stop expires it
  if it is still open.
- **A bad card is skipped:** a card whose producing run can't be read is
  logged and skipped, so it can't keep the task's other cards open while
  Signet refuses their decisions.
- **Quarantine:** a quarantine for a run a confirmed Stop owns isn't recorded
  again, so the expired occurrence doesn't come back as a new one each pass.

## Decision: Refuse in Signet Before Cleanup, With an Action-Neutral 400

Chose refusing a fresh decision on a current open card a confirmed Stop owns,
with 400 (`signet.ErrTaskStopped`) and no recorded command, over relying on
cleanup alone, because confirmation commits before cleanup and cleanup can
fail without holding it back. Between those writes, a saved decision would be
accepted and dropped again. The gate runs after the closed-card and
stale-version checks, so an expired or stale card keeps its 409 with the
replacement, and an accepted command still replays exactly. The message drops
"retry" ("the task was stopped, so this decision can't take effect") because
the gate now covers every action.

The Signet prefilter reads only the card's task and its lifecycle before the
run lookup, so a card on a task that isn't stopped takes no new error path.

## Refute-First Findings

A fresh-context review found no blockers. It found that one unreadable card
failed the whole task's cleanup, which the per-card skip above fixes, and
inaccurate claims about held-work notices and proposal scope, corrected here.
Declined: the sweep's per-task listing scans every card row, but the old sweep
already ran it for each stopped task with an open failure card, and this change
leaves fewer stopped tasks with open cards.

- A run created after confirmation (a legacy or late start) isn't in the
  captured runs, so its card stays open and decidable; the Stop's fence still
  refuses any work the decision asks for. Covered by a boundary test.
- A proposal card's task comes from its instance's resolved policy run,
  which `GateEffectProposal` requires to equal the declaration's run, and the
  run tested against the Stop comes from the gated declaration itself.
- Cleanup and the sweep read the same ownership predicate as the gate, so the
  set of cards Signet refuses is the set the daemon expires. The exception is a
  card whose producing run can't be read: Signet answers it with an error and
  cleanup skips it.

Revisit when a Stop can be cleared or a stopped task restarted: both decisions
assume a confirmed Stop is final.
