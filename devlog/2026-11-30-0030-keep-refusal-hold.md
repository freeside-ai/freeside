# The Stage Driver Keeps a Refusal Until Its Check Passes (#3894)

Chose to have the stage driver's `Inspect` repeat a current-policy refusal
until the refused check passes over teaching the engine to tell a check in
flight from a passed one, because only the driver knows which it is. Since the
check moved off the driver's lock (#3268), "running" no longer means the
policy passed, and the engine's hold was recorded and deleted in turn.

Source: issue #3894's contract and implementation plan.

## Decision

- **A kept refusal only chooses `Inspect`'s answer.** It is read by `Inspect`
  alone. It starts, skips, and authorizes nothing, and no check or recovery
  asks it, so a wrong one can hold an attempt and can't launch or import one.
- **It answers only in place of "running, not live".** A live session and
  every terminal status are answered as before. An authority that can't be
  reached, or a check whose context ended, leaves it standing.
- **Two refusals are kept, each with its own end.** The re-check's ends when
  that check passes, off the lock or under it. A refused relaunch's ends when
  the relaunch is allowed or the host shows the run started. Both also end
  when the phase moves, a session is registered, the intent ends, or its host
  is declared lost.
- **They live beside the check records, not in them** (agent). The plan put
  the re-check's refusal on the check's record. Its own map leaves the check's
  states, its cadence, and #3654's notice untouched.
- **Recovery drops the relaunch's refusal itself** (agent). The plan dropped
  it when a recovery returns nil. A recovery that skips because another is
  running also returns nil, and says nothing about the relaunch.
- **Memory only.** After a restart the first check answers "running" and the
  hold's span starts again.

## Rejected

- **An engine-side delay before clearing the hold.** A check can reach GitHub,
  so no pass count or time bounds it.
- **A typed "check pending" answer.** It changes a shared contract, and what
  every caller sees during a first check.

## What Callers Lose

Two engine paths got past a refusal only because "running" alternated with it.
Both are engine code, which the contract excludes (Follow-up: #3905).

- **An expired specification or discussion attempt** was canceled on the first
  "running" after its limit. It now holds until the refusal clears or a Stop.
  That is what the comment at the call has said since #761, and the hold now
  raises its notice after 15 minutes, but it changes when such work ends. After
  a restart the writer itself may still be running, past its limit, since the
  same refusal holds the recovery that would end it.
- **A refused attempt in a closed run** now keeps that run's later unsettled
  attempts uncollected on every pass instead of on alternate ones.

## Refute-First Record

Twenty single edits to the new driver code, each breaking one rule, were run
against the new tests, which fail under all of them. One fresh-context reviewer
read the uncommitted change, prompted to refute it, and two more the commit
before its push, the second after the first's fix. Each ran scratch tests. None
found anything that launches, recovers, collects, or grants more than before.

- **Session that can't save, fixed:** a session holding an export it couldn't
  write was answered with the kept refusal, because the retry fails before the
  refusals were dropped. They are now dropped first, with a test.
- **Moved intent that can't be loaded, fixed:** a recovery in flight can
  advance its intent while a check for the old phase refuses. When the released
  export then couldn't be authenticated for now, the load failed before the
  refusal was dropped, so it was answered for an exported or ended intent. The
  phase the file records now drops it, unauthenticated, since a drop permits
  nothing. The pre-push reviewer reproduced it.
- **Expired specification attempts and closed runs, deferred:** above (#3905).
- **Readmission's notice, left to #3893:** a started attempt whose outbox
  entry is still pending may no longer get the notice that its configuration
  changed, which is raised only when `Inspect` succeeds. #3893 owns that path.
- **Liveness timestamps, declined:** an attempt's observation stops advancing
  while it is refused. It is display only, and the hold states why.
- **Refusal answered for a live session, declined:** the locked load can refuse
  one, and that refusal isn't kept, so the hold restarts once when the session
  ends with its intent still running. It predates this unit, it can't
  alternate, and the contract makes a live session an end of the kept refusal.
- **Errors that aren't policy refusals, declined:** a check's other permanent
  error is kept too. For an open run it stops the engine's loop when first
  answered, so nothing reads it again.

Revisit when `exec.Inspection` can say that a check is pending, since the
engine could then tell the two apart itself.
