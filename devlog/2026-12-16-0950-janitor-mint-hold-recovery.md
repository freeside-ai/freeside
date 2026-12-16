# Retry The Start When A Janitor Mint Hold Ends

Work unit: #4785. Scope: `daemon/cmd/freesided/`,
`daemon/internal/daemoncompose/`, `daemon/internal/publish/` (tests only),
`daemon/README.md`, and this note.

Chose to rerun the whole start in the same process at the latest hold's end
over a launchd restart or an operator's `execution resume`, because a mint
hold is the one composition failure with a known end and no fix. The durable
hold itself ([durable holds](2026-10-14-1254-durable-mint-holds.md)), its
69-minute length, its release proof, and the start's coverage requirement
for every registration are unchanged.

## Decision

- **Only a hold-only failure retries.** `startJanitorSession` now inspects
  every uncovered registration and returns `JanitorMintHoldsError` only when
  each one's causes are all `JanitorMintHeldError` leaves with a deadline. A
  hold beside churn, a credential fault, or another registration's fault
  returns the joined error as before, so the start fails as it always did.
  `JanitorMintHoldsOnly` accepts that error only through single-cause
  wrapping, so a session-close failure joined beside it also disqualifies
  the retry.
- **The card keeps `composition_failed`.** A new internal
  `ExecutionJanitorMintHeld` state renders the existing code with each held
  installation, the latest end, and that the daemon retries then. Chose that
  over a new card code because the code is part of the operator contract and
  the fix differs only in that none is needed.
- **The classification travels typed.** The driverless retry stores the
  holds in `StoredExecution.MintHolds` instead of the composition error, so
  the card, the health notice, and the scheduled retry come from the same
  value. Only `prod`'s serve path sets `recoversMintHolds`; a deputy run keeps
  the generic card and never promises a retry.
- **Health re-renders from the card's reason.** `inspect health` appends the
  retry sentence to `hold_reason` when the execution-configuration item's
  reason matches the whole rendered sentence, anchored. Chose re-rendering
  over storing a new field because the health JSON shape and storage stay
  unchanged.
- **One wait per deadline.** The serve loop waits only for a deadline later
  than the one it last waited for, so a start that meets the same hold again
  serves driverless instead of spinning. A later hold schedules another wait.
- **Stopping cancels the retry.** The process signal context outlives each
  attempt; a signal while waiting ends serving without a new start, and a
  start after a retry checks the process context before composing again.
- **Readiness prints once.** Standard output carries the first start's
  readiness; each start republishes the same-host readiness file, which
  same-host clients read.

Rejected: retrying any composition failure (most have a named fix and would
loop), and restarting through launchd (the pause's authority waiter does
that, but the contract asks for recovery without a process restart and
`KeepAlive` has nothing to loop on).

## Shutdown Evidence

No shutdown change was needed. `Shell.Close` cancels the shell context, then
joins its goroutines (`wg.Wait`) before it closes the App authority and the
store, and the scheduler joins its in-flight handlers before `Run` returns.
The janitor detaches its mint (30 seconds) and revoke (10 seconds) from
cancellation and commits the outcome before returning. Store-backed tests now
pin each outcome of a pass canceled at mint dispatch, and a `synctest` test
pins a hung mint giving up at its limit with the hold kept.

## Refutation

Each claim below was tried against the change and settled as stated.

- **A second mint before the hold ends:** disproved. The retry runs the
  janitor's ordinary start, which reads the durable row before every mint.
- **A hold released early:** disproved. No hold row is written or deleted by
  this change.
- **A token persisted or printed:** disproved. The card and health text carry
  installation ids and deadlines only.
- **A non-hold fault retried as a hold:** disproved by
  `TestJanitorSessionRetriesOnlyWhenEveryMissingCauseIsAMintHold`.
- **A duplicate or early retry, or one after stopping:** disproved by
  `TestMintHoldRecoveryRetriesOnceEachHoldEnds` under `synctest`. The retry
  fires once `time.Now()` is no longer before the latest `HeldUntil`, the
  same comparison the janitor uses to treat a hold as held.
- **A second signal no longer kills a wedged teardown:** confirmed by the
  fresh-context review and fixed. Each attempt's stop only cancels its own
  context, so after the first signal the process kept catching the second
  during a failed start's cleanup or a retry's teardown. `main` now restores
  the default disposition as soon as the process context ends, in every
  phase; a retry's own cancel never does.
- **The retry binds without waiting for Tailscale:** confirmed by the
  second review round and fixed. The retry reused the driverless rerun's
  zero listen wait, though it runs an hour after the first start's wait, so
  a reconnecting Tailscale would drop it to loopback. It now keeps the
  installed one-minute wait.
- **A sleeping Mac retries late:** accepted as plausible and fixed. Go's
  timers run on the monotonic clock, which may not advance while a Mac
  sleeps, so the wait now re-checks the wall clock at least every minute.
- **A signal during the retried start exits 1:** allowed. A signal during
  any start already exits 1; the retry keeps that behavior.
- **The card still promises a retry after the daemon stops while waiting:**
  allowed. The next start reruns the decision and replaces the card, and the
  text is wrong only while no daemon runs.
- **Readiness is stale after the retry:** allowed, as the decision above
  says; the readiness file is republished.

## Revisit When

A second composition failure gains a known end with no operator fix, or the
janitor stops requiring coverage for every registration at start.
