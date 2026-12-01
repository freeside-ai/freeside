# The Desktop Fallback Lifts per Host

Work unit: #3911, plan revision 145. This meets the "#3602 lands" Revisit of
`2026-11-25-0151-cordoned-runs-on-hosts.md`. The measurement, and what was
built on it, are in `2026-11-29-1648-approval-reach-measurement.md`.

**Decision:** chose to lift the fallback for one host at a time, on that host's
own current cordoned pass, over lifting it for every host and over keeping it.
The measurement was made on one host, under one macOS build. What keeps the
approvals from a run is a private attribute that an update may change, so only
a pass on the host, under the approvals it holds now, says whether it works
there. Keeping the fallback would dedicate every approved host to
desktop-control projects although its pass shows its cordoned runs are kept
from the approvals.

## What Stays Refused

- **A host that can't have the pass** keeps the fallback: the launcher is in an
  app bundle, is started from a terminal, or holds only one approval. The plan
  names these three because a reader would otherwise take a later proof to
  lift them.
- **A Simulator-only run** stays refused on an approved host. Nothing shows
  that its runs are kept from the approvals.
- **The daemon's own host** runs no cordoned work while its program holds
  either approval. Its runs could be kept from the approvals the same way, and
  a pass could show it. Chose not to: that host offers no desktop control, so
  its approvals serve no run, and the owner's credentials and Freeside's App
  key sit on the same account.

## What the Plan Claims

The plan says that a pass shows the launcher's approvals don't reach a cordoned
run. It doesn't say that a run can't capture or type by any route, because the
pass doesn't try System Events. That route acts with its own approvals, and a
pass that tried it would put a prompt on the screen each time. It was refused
to a disclaimed run when measured, and whether a person's Allow would open it
wasn't.

## Two Accepted Risks

- **Code planted for a desktop-control run.** The owner accepted this on
  2026-11-30, in #3602's note. Refusing it would keep cordoned work off every
  approved host.
- **An approval of a program a run can start.** Planning proposed, and the
  owner accepts by merging this unit's PR, that cordoned work runs on approved
  hosts while #3912 is open. Refusing it would mean new code that keeps
  cordoned work off those hosts until #3912 lands. #3912 covers the agent CLI,
  `sh`, `bash`, and `zsh`. What it doesn't cover, such as any other program, an
  approval given during a run, or consent to System Events, stays accepted
  after it. The risk needs a person to approve such a program, or to answer
  Allow to a prompt in its name, and `daemon/README.md` tells the operator not
  to. It's inferred, not measured, and the plan says so, so the row can't be
  read as a rule that something enforces.

The plan doesn't say that the pass finds an approval of the shell its probe
runs under, as #3602's note and this unit's plan do. #3912's planning found,
and this unit reproduced on macOS 27.2.1 with no approval held, that macOS
charges a disclaimed shell's Apple children to the shell and any other child
to itself. The probe is one of the others, so it asks about itself. The owner
therefore accepts the second risk with no detection behind it. #3912 corrects
the code comment, the README, and the note.

Only the first risk had a decider when planning ran. Both are named in
`docs/plan.md` §14, each with who accepted it.

Revisit when #3912 settles the second risk for its four programs, when a
cordoned proof fails at `reach the desktop`, or when macOS changes how it
charges a disclaimed program.
