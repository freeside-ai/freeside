# Inspect Chooses Its Answer in the Hold That Starts the Work (#3936)

Chose to have the stage driver's `Inspect` choose its answer in the same lock
hold that starts, or finds running, a current-policy check or a recovery, over
holding back the test fakes so the goroutine can't finish first, because the
race was in the driver, not the tests. Gating the fakes would have made five
tests pass while production's answer stayed racy against the order its own
comments promise.

Source: issue #3936's contract and implementation plan. Builds on
`devlog/2026-11-30-0030-keep-refusal-hold.md`, which made the kept refusals.

## Cause

`Inspect` started the goroutine in one `d.mu` hold and picked its answer
(`runningUnlessRefused`) in a second. A goroutine that finished between the
two wrote its result first, so the call that started it answered with it:

- **Recovery path:** a recovery that refused the relaunch kept that refusal
  first, so the starting call answered the refusal instead of running. This
  is both CI failures of `TestKeptRefusalEndsWithItsCause`.
- **Check path:** a check that passed dropped the kept re-check refusal first,
  so the starting call answered running instead of the refusal.

The documented order is that the starting call answers running or the refusal
kept before it, and a later `Inspect` reports what the goroutine found. A 20 ms
sleep in the gap fails both paths' tests every time.

## Decision

- **The answer is chosen in the starting hold.** `startRecovery` returns it,
  and `inspectIntent` returns it for the check path, both read under the hold
  that starts or finds the goroutine (`runningUnlessRefusedLocked`).
- **Nothing else moves.** What `Inspect` starts, skips, or authorizes, the
  check and recovery themselves, and when a kept refusal is set or dropped
  stay as they were. The hold grows by two map reads and reaches no I/O.
- **The tests keep their cadence.** No assertion changed; the code now
  matches what they asserted.

## Production Effect

Small. The engine saw a relaunch refusal one call early, or running one call
early after a check that passed. A kept refusal only chooses `Inspect`'s
answer, so neither started, skipped, or authorized anything.

## Refute-First Record

The same 20 ms sleep, placed where each old second read was, failed six
kept-refusal tests before the fix and passes them after it, along with the
whole `stage` package. One fresh-context reviewer read the uncommitted change,
prompted to show it alters anything besides the starting call's answer, holds
the lock across I/O, or can deadlock, and ran the package's refusal, inspect,
recovery, and check tests 30 times under `-race`. It found nothing that does.

- **What starts, or a refusal set or dropped, changed: disproved by trace.**
  Both start paths run from the same branches, and every refusal write is
  untouched; the new locked read only reads the two refusal maps.
- **I/O or deadlock under the lock: disproved by trace.** The locked read does
  the same map reads and error wrapping the base did under the lock, never
  takes the lock itself, and neither start waits on its goroutine.
- **A one-value `*checkAnswer` that allocates per call: allowed.** It carries
  "checking" and its answer together, so neither can be read without the
  other, and the cost is one small allocation on a call that starts or finds
  background work.
