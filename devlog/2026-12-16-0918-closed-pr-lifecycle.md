# End Active Work When the Pull Request Closes

The owner wants a closed pull request to end active work. On #4794 a
merge during re-verification left a pending run with no remaining action.
The completion sweep stopped observing the divergent merge and emitted
an advisory, while the run continued to count as active.

Chose the existing cancellation and acknowledgement path over assigning
completion to an unreviewed head. It fences new work and keeps WIP until
the runtime confirms teardown. The cancellation records whether the pull
merged. Only a matching work-unit completion can satisfy dependencies.

This revises the [foreclosure decision](2026-08-10-1838-completion-foreclosure.md)
and the [ended-cycle hold decision](2026-12-09-0926-ended-cycle-hold-merge.md).
Closing without merging now initiates teardown automatically, so the owner
no longer needs a stale card to stop the run. Reopening permits later
completion evidence without restarting the closed episode.

The reconciliation tests challenge open pulls, outstanding proof work,
refused proofs, repeat observation, and a later exact merge. A closed
pull can end only the current run of its own task. An unconfirmed stop
keeps the task's capacity reserved.

An existing rebase proof can still establish completion. A changed head
first seen after closure starts no new work. A held pull request keeps
its observation binding after its card expires, so closing the bound
issue later still supplies evidence. If that evidence arrives during
teardown, keep the slot until acknowledgement and preserve completion.

## Which Decisions End

The owner chose the closing episode's captured runs, including proposals
they produced. An explicit Stop covers every captured run. Closing one
pull request has narrower scope, even though cancellation captures the
task's full run history. After confirmation, the decision gate, card
cleanup, and quarantine check use the same producing run and episode.
Filtering solely on the displayed lifecycle would leave decisions live
because the task displays as finished. The store test challenges a card
before confirmation and one from an earlier captured episode.

Review found two ways the boundary could fail. A bound issue read error
discarded a verified merge. Keep the error visible and retry the issue
for completion while the verified closure triggers teardown. Also use
the same episode check for pending run outcomes so an earlier abandoned
run keeps its outcome after a later pull request closes.

An operator completion during teardown can supersede the held card
before it expires. Keep observing its binding in either case. The app
checks the completing run against the current episode because older
results can arrive last.

Review also found that waiting for teardown could prevent administrative
abandonment from releasing a slot. Honor an explicit abandonment bound to
the current start even after a late completion. An automatic intake release
does not carry that authority.

An explicit Stop can join the same cancellation, even after confirmation.
The recorded command then extends its scope to all captured runs. Checking
the original trigger alone would silently ignore part of the Stop.

A still-current held-work notice has its own automatic resolution pass.
Leave it to the episode-scoped expiry pass during PR teardown so an
execution fence alone cannot resolve an earlier episode's notice. A
changed or cleared hold still resolves independently.

Recording closure separately from the fence allowed a crash and reopen
to lose teardown. Commit them together under the engine's Stop guard.
This orders the fence against dispatch and cancels already registered
work immediately. Reconciliation still checks previously recorded facts.

A positive proof can arrive during the forge read. Defer teardown if
the effective merge binding moved, giving the new proof a chance to earn
completion. An explicitly abandoned workflow rejects further completion
writes. Treat that race as a stale observation so one abandoned task
cannot stop reconciliation for other projects.

An unavailable repository recheck or invalid issue response also withholds
issue evidence. Keep the initial verified merge for teardown, report the
lookup failure, and retry. Malformed repository coordinates remain a hard
identity failure.
