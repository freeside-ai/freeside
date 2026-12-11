# Let the Cordoned-Mode Move Accept a Codex Reviewer

Unit #4610. Tier A: `internal/daemoncompose/cordoned_mode_move.go` is on
the Tier A path list.

## Decision

Chose to let the automatic move to cordoned mode (#4423) accept a reviewer
line on Codex when the daemon host's cordon pins a Codex CLI and the
reviewer's cordoned `review` launch passes
`engine.CheckCordonedReviewCoverage`, over keeping the Claude-only guard.
The guard predated the cordoned Codex review (#4422, PR #4551) and kept
every Codex-reviewed project, `freeside` on `prod` among them, from ever
moving. A reviewer harness with no cordoned review launch (Antigravity)
still holds the move.

## Why the Move Checks the Pin Itself

Chose to read the Codex CLI pin from the composed cordon, over relying on
the adapter's conformance row alone. The row isn't bound to the pin: a row
passed under an earlier pin, or one left from before the pin was removed,
would pass coverage while the cordoned Codex review refuses at launch with
`errNoCordonedCodexCLI`. The move would then send the project's reviews to
a launch that can't run, and the move is never undone. The pin is read
from the same `ComposedCordon` backend the cordoned review source
launches on, once at composition, which matches the backend: a pin change
takes effect only at the next start, which re-proves it.

## Why No Second Coverage-Refusal Test

The new test covers only the move's own rule, which harnesses have a
cordoned review launch and when. A missing or failed Codex `review` row is
already asserted through `engine.CheckCordonedReviewCoverage` by
`TestACordonedCodexReviewProofKeepsItsOwnRow`, and the move calls that
same check for every reviewer it accepts. Asserting that refusal again
here would be one refusal at several layers (AGENTS.md, Test shapes).

## Refute-First Findings

A fresh-context reviewer tried to make the move accept a Codex reviewer
that can't run a cordoned review.

- **Disproved: the pin is read from another backend.** `wiring.cordon` is
  the same `cordonBackend` `claude_driver.go` hands to
  `newCordonedReviewSource`.
- **Disproved: a composed Codex source lacks Codex access.**
  `newCordonedReviewSource` refuses to compose a Codex source without it,
  so the daemon fails to start instead.
- **Disproved: a stale row passes with no pin.** The move checks the pin
  itself, and the adapter proof skips the Codex review launch when no CLI
  is pinned.
- **Allowed by the contract: the line drifts from the composed source.**
  The move reads the reviewer line on every evaluation, while the review
  source's vendor and Codex access are fixed at start. A daemon started
  with a Claude reviewer whose line later switches to a Codex enrollment
  with a passing row can move, and its reviews are then refused at review
  admission until a restart. The same gap already existed from Codex to
  Claude. The issue contract names this check a non-goal, because review
  admission already refuses the drift for either vendor; the move stays
  fail-closed, at the cost of a moved project whose reviews wait for the
  restart.

## Revisit When

- The cordon's Codex CLI pin becomes reloadable at runtime; the move must
  then read it per evaluation.
- A composed cordoned Codex review source can exist without Codex access;
  the move must then check that access too.
- Antigravity gains a cordoned review launch.
