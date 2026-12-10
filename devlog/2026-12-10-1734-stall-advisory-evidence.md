# Give the Writer-Stall Advisory CPU Evidence

## Bottom Line

The writer-stall notice (`invocation_stalled`) stays an interrupting,
nonblocking advisory, and its reason now carries the one progress signal
the daemon already samples: the CPU time the writer's container used
during the provider silence (#4013). With that reading the notice says the
writer looks busy (a tool command is most likely running, nothing needs
doing) or idle (check the live transcript, and use Stop Task if its last
tool command is stuck). Without it, the notice says a quiet provider is
all the daemon observed and gives the idle action. When the notice opens
and resolves is unchanged.

## Why This Is Tier A

The change edits non-test files under `daemon/internal/ward/`, which
AGENTS.md lists as Tier A by path. It also decodes one more field from the
`container stats` output, an external call's returned object. The field
grants nothing: it only picks the notice's wording. The unit kept the
Tier A bar anyway (refute-first, a fresh-context review, and this note).

## Kept the Advisory Rather Than Moving Silence to the Run View

Chose to keep the advisory and add evidence over moving ambiguous silence
to the run view without an interrupting notice, for three reasons:

- **The run view needs new surface.** Showing silence there needs a new
  run-view field, an API change, and an app change. The live transcript
  already shows a running tool to an operator who opens the run.
- **The evidence belongs where the question is asked.** During #3208 the
  operator questioned the notice because it offered nothing to tell a long
  tool command from a stuck wait. A notice that answers that, and says
  when nothing needs doing, fixes the complaint without hiding stalls.
- **CPU use must not decide whether a notice exists.** Letting a busy
  reading suppress or delay the notice would let agent-controlled CPU use
  steer the stall heartbeat, which plan §5.12 forbids (it may only
  accelerate a stall notice, and agent output can't influence it). CPU
  use here changes only the wording of a notice that provider silence and
  memory pressure already opened.

## Why CPU Time and Not Transcript Content

The ward already reads the writer's stats every 30 seconds for memory
pressure, and Apple `container` 1.1.0's stats include `cpuUsageUsec`, so
this adds no new read. The last tool command from the live transcript
would say more, but copying it into the notice would carry agent text past
the live transcript's credential screening into a stored, delivered
record. The notice points the operator at the live transcript instead.

## How the Reading Works

- The stall watch's CPU window starts at the first stats sample taken at
  or after the heartbeat (writer start or the last provider byte) and ends
  at the latest sample. A window with no later sample, or a counter that
  went backwards, reads as unobserved.
- The reading is fixed when the notice opens. A change in CPU use alone
  doesn't produce a new report, so a writer that turns idle later keeps
  its busy notice until the silence ends. That avoids a new push each time
  the reading flips; the hard budget still bounds the writer.
- `cpuUsageUsec` is read as a running total since the container started.
  That comes from its name and one observed value, not a spec. If it were
  a rate, the CPU-used figure would be wrong; a reset drops to unobserved.

## The Busy Threshold Is a Starting Value

Busy means the writer used at least 5% of one core over the window
(`writerBusyCPUShare`). The value is a guess. Too low marks a stuck
process that polls as busy; too high marks a light tool as idle. Either
error changes only the wording: the notice still opens, and the unchanged
hard budget still ends the writer.

## Refute-First and Review Findings

A fresh-context reviewer and the author's own pass tried to prove the
change wrong. Outcomes:

- **Confirmed and fixed: nothing tested the CPU wiring.** Moving the CPU
  capture below the memory checks' early returns, or dropping it from the
  handoff's poll closure, would have made every notice read as unobserved
  with no failing test. The thrash watch's table test now checks every
  read keeps a CPU sample until the writer ends, and the handoff thrash
  test checks its first stall report carries CPU evidence.
- **Disproved by trace: a retried report reopening the notice.** The
  reason text now embeds CPU figures, so a retry after a committed write
  would replace the notice and push again. `store.Write` returns an error
  only before its commit or when the commit fails, so a hook error means
  no notice was written.
- **Allowed: the raised test alert reads as unobserved.** The operator's
  raised stall marker has no CPU evidence, so that wording is accurate.
  The app's screenshot fixture still holds the old reason text; the
  contract rules out app changes, and the fixture's text changes no
  behavior.
- **Allowed: a short or stale window.** A failed stats read keeps the
  previous sample, and a stall interval under a minute may leave one
  sample. The notice reports the window it actually measured, or reads as
  unobserved, and only the wording changes.
- **Allowed: the writer controls the busy wording.** A writer can spin a
  core to read as busy. The notice still opens, and the hard budget still
  ends it.
- **Confirmed and guarded: microsecond overflow.** Converting the CPU
  delta to a duration overflows past about 106 days of CPU time in one
  window, which only a garbled counter could report. Such a delta now
  reads as unobserved (gosec's G115 flagged the conversion).
- **Unverified: what `cpuUsageUsec` counts.** Whether it covers only the
  container's processes or also the VM's own overhead wasn't checked on a
  host; constant guest overhead would bias toward busy.

Revisit when: operators report a busy notice on a writer that was stuck
(or an idle one on a writer that was working), or stall notices start
covering cordoned writers, which have no stall hook today.
