# Omit Transcript Prompt on Incremental Polls

**Decision (#4563):** add an optional `omit_prompt` boolean query parameter
to `GET /runs/{run_id}/invocations/{invocation_id}/transcript` so clients
that already hold the invocation's prompt can skip reading, strict-decoding,
re-checking, and resending it on every incremental poll, while leaving
`x-compatibility-level` at 4 and `x-compatibility-floor` at 0.

Related notes:
- [Invocation Transcript Read](2026-11-20-1057-invocation-transcript-read.md)
- [An App Decides Compatibility From a Level and a Floor](2026-11-12-0950-compatibility-floor.md)

## Optional Query Parameter Over Automatic Omission

Chose an opt-in `omit_prompt` query parameter over omitting `prompt` on
every `after > 0` request automatically.

- **Rejected alternative:** omitting `prompt` whenever `after > 0` without a
  parameter. `RunningTranscriptSheet` in apps built before this change
  assigns `prompt = answer.prompt` on every poll and copies `answer.prompt`
  into its kept sheet, so an automatic `prompt: null` on incremental polls
  would blank the prompt in older apps and require raising both
  `x-compatibility-level` and `x-compatibility-floor`.
- **Both directions of version skew keep working at level 4, floor 0:**
  - An older app against a newer daemon never sends `omit_prompt`, so the
    daemon reads, re-checks, and returns `prompt` at every `after`, matching
    its prior behavior.
  - A newer app against an older daemon sends `omit_prompt=true` on
    `after > 0` requests; the older daemon ignores the unknown query
    parameter and returns the prompt, which the newer app accepts because
    `RunningTranscriptSheet.heldPrompt` takes any non-nil prompt.

## Polling Rule and Re-Check Tradeoff

`SyncCoordinator.invocationTranscript` sets `omit_prompt=true` only when
`after > 0`, and never when `after == 0`. Initial reads, retries before any
live record arrives, and reads after `offsetRefused` resets the live buffer
all use `after == 0` and still read and re-check the prompt.

`RunningTranscriptSheet` keeps its loaded prompt across incremental answers
that carry `prompt == nil`, takes a non-nil prompt from any answer, replaces
its prompt with whatever an `after == 0` answer carries (including `nil`),
and hands its held prompt to the kept sheet once the transcript is saved.

While the sheet polls incrementally at `after > 0`, the daemon does not
re-read or re-check the held prompt against the invocation's admission. The
prompt was already admission-checked on the initial `after == 0` read, and
skipping repeated full intent reads and SHA-256 checks every three seconds
is the purpose of this change. Revisit when the daemon holds a lighter
authenticated prompt record or per-entity revision token that makes repeated
validation cheap.

## Refute-First Findings

One fresh-context reviewer tried to prove the change wrong.

- **Disproved by a check: the parameter could reach a gate or a reader
  with a bad value.** The handler accepts only exactly one `true` or
  `false` and answers 400 otherwise, before the store, the live reader,
  or the prompt reader runs; the signet test counts the prompt reader's
  calls for each malformed query and each accepted one.
- **Disproved by a check: an older peer breaks.** The compatibility check
  passes at level 4 and floor 0, and the daemon at the base revision reads
  only `after`, so it ignores `omit_prompt`.
- **Confirmed and allowed by the contract: a first read that misses the
  prompt leaves it missing.** If the `after == 0` read answers a null
  prompt because the daemon's prompt read failed transiently, every later
  live poll omits it, so the sheet and its kept sheet show no prompt until
  an offset refusal resets the read. Before this change the next poll
  re-read it. The contract fixes the rule as "exactly when `after > 0`",
  and the prompt is display-only; asking for it until the sheet holds one
  is #4609.
- **Confirmed and allowed by this decision: a held prompt is not
  re-checked.** A prompt whose re-check would start failing mid-run stays
  on screen while the sheet polls incrementally, as the tradeoff above
  states.
