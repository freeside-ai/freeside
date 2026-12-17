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

## An Open Question Closes Only On A Press

**Decision (owner, the comment on #4866 about the picked answer in an open
form):** once the operator picks an offered answer and moves on, the question
keeps its prompt and shows the pick on one `Answer` line with `Edit`. The
owner left open what counts as moving on:

- **A press moves on; an arrow key doesn't.** Closing the list on every
  change of pick would take it away from an operator who is still comparing
  options with the keyboard. Tabbing into another question's list, or
  `Edit`, also moves on.
- **Only a pick made here closes a list.** A recommendation isn't a pick, and
  an answer carried over from before hasn't been looked at again. An own
  answer stays open because its words live in the note, so a closed line
  would have nothing exact to show.
- **A pick belongs to the question it was made for.** If the daemon changes
  the question, its pick is dropped, so an answer is never sent to words the
  operator didn't read.
- **The note sits after the last question.** The design draws it under one
  question, but the command carries one note for all the answers.

Revisit the opt-in `readerTreatment()` environment value when the last #4877
unit lands and nothing draws the old treatment.
