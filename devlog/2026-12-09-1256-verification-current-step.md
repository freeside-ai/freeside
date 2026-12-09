# Verification Reports Its Running Step, for Display Only

The run timeline gains `current_verification_step`: the recipe command a
running verification has started, its place in the recipe, and when it
started. The task page's Current Run panel shows it as a "Step" row. Contract
and acceptance: #4399, split from #4356, found by #3475's exit run. Before
this, the page read "Verifying" from start to finish, so a slow step and a
stuck one looked the same.

## A Callback Inside a Tier A Path That Can't Change a Verdict

`verify.Options` gains an optional `Progress func(StepProgress)`, called in
`runRecipe` just before each command that runs, never for a skipped one. It
is the first code a caller hands into the verifier's command loop, and that
loop is Tier A: its output is the verdict publication trusts. Three choices
keep the callback out of that output:

- **It returns nothing.** It can't fail a step, skip one, or stop the run,
  and a run's `Result` is the same with and without it (tested in
  `internal/verify`).
- **It carries only the trusted recipe's own step.** The ordinal, the
  recipe's command count, and a copy of the argv the recipe parsed for the
  binding. Never command output and never text from the candidate tree, so
  untrusted input can't reach the display through it.
- **It carries no time.** `Options.Now` is fixed to the export's or the
  re-entry's recorded instant because it stamps evidence. The engine's
  callback stamps the wall-clock start itself.

The engine's callback stores one value under a mutex and does no I/O, so it
can't hold a step. Chose a callback over having the engine read the room's
activity, because only `verify` knows which commands it skips and in what
order it runs them.

## Chose Memory Over a Recorded Fact

The step is kept per run in an engine holder that daemon composition hands
to both verification paths (the first cycle and re-entry) and to signet.
It is never stored. Recording each step would add a write per command to a
verification and a fact nothing else reads, and it would move the sync
revision for display state. A restart ends any running verification anyway,
so an in-memory value lost on restart says nothing false. The plan's
revision guarantees name this field as their one exception.

## Chose an App Poll Over Moving the Revision

The app refetches a run's timeline only when the sync revision moves, and an
unrecorded value never moves it. While the current run's newest verification
milestone is `verification_started`, the task page refetches that one run's
timeline every 5 seconds without marking it loading, and adopts any response
at or past the revision it holds. Rejected bumping the revision per step,
which would wake every client's full sync for one row on one page.

## Refute Pass

A fresh-context review tried to refute the change and found no path from
the callback into a verdict:

- **Disproved: untrusted text reaches the field.** The argv comes only from
  the parsed trusted recipe and is copied at each hop; no candidate-tree
  text or command output enters it.
- **Disproved: one verification clears another's step.** Every caller of
  `verify.Verify` runs inside the run's own lane, so one run never verifies
  twice at once, and no code in the path recovers a panic that could skip
  the clear.
- **Confirmed and fixed: the app kept a stale step across a relaunch.** It
  saved the timeline, step and all, to its cache. It now drops the step
  before saving, so a relaunch shows none until the daemon answers.
- **Confirmed and fixed: the spec overstated the step.** The step reports
  before the command's setup and stays until the next command starts, so
  the schema now calls it the command started most recently.
- **Allowed: the poll can outlive a verification.** A verification that
  ends by an error before its checkpoint records no result milestone, so the
  page keeps polling while the task is active. The panel exists only for an
  active task, and each poll is one timeline read.
- **Allowed: elapsed time ignores clock skew** between the app and a remote
  daemon. It is clamped at zero and shown in whole minutes, for display
  only.

Revisit when another live, unrecorded value joins the timeline: a second one
argues for a live channel on the run rather than another poll.
