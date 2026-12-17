# Reader Fills A Question's Answer And Drops All-Cap Headings

**Decision (owner, through the approved Reader design on #4877, carried out
first in #4866):** the task page and the question card move to the Reader
treatment. It revises two earlier owner decisions, on these two surfaces
only. Every other card keeps the old rules until its own #4877 unit.

- **The fill.** "No Fill Without A Recommendation"
  (`devlog/2026-11-18-2245-no-fill-without-recommendation.md`) left every
  action outlined when nothing was recommended, because a filled button reads
  as advice. In Reader, the fill marks the group's one primary action, and
  advice is said in words. So `Answer and Retry` is filled on a question, the
  one card whose action only sends what the operator picked.
- **The headings.** "Approved Visual Hierarchy"
  (`devlog/2026-10-02-2212-approved-visual-hierarchy.md`) set section heads
  as spaced capitals. Reader sets them in Title Case at the context size.

## What The Fill Does Not Do

- **It grants nothing.** `DecisionCardComposition.readerPrimary` is a drawing
  rule. Eligibility, confirmation, and priority come from
  `DecisionActionRanking` as before.
- **It isn't a recommendation.** Return still sends only a recommended action
  (`DecisionKeyboardGate.canTakeRecommendation`), so a filled
  `Answer and Retry` has no new shortcut.
- **It has no understudy.** When the primary is disabled, needs a
  confirmation, or the recommendation is destructive, no other action takes
  the fill.

## A Closed Question Reads Its Recorded Answer

Chose the command record's structured `question_answers` over parsing the
recorded message, because a label the operator's note happens to repeat would
parse as a pick. When the record has no answers that match the item's
questions, the card shows the recorded message whole. With no message it says
the answer text is unavailable. It never fills the gap from the
recommendation, which would report a choice nobody is known to have made.

Revisit the opt-in `readerTreatment()` environment value when the last #4877
unit lands and nothing draws the old treatment.
