# Reader Rows Drop Their Borders And Notices Share One Block

**Decision (owner, through the approved Reader design on #4877, carried out
here in #4867):** the task list and the standing notices move to the Reader
treatment. The three-line scan ("Three Line Rows", 2026-12-14) and the Work
Status foot (2026-12-14) stand unchanged. The points below are the
implementing agent's readings of that design where it left a choice open.

## What It Revises

- **Rows have no border.** An unselected row was a bordered card. Reader sets
  rows apart by space. Selection is a quiet neutral wash and one amber
  stripe. Increased Contrast still outlines every row, because space alone
  doesn't mark an edge for someone who asked for stronger ones.
- **Focus is drawn apart from selection.** The wash and stripe say what is
  open, so on the Mac a ring says where the keyboard is. A click doesn't draw
  it, because the system's own focus ring doesn't follow a click either.
- **The list and its detail pane draw no empty-state glyph.** Other empty
  states keep theirs until their own #4877 unit.

## Notices Are Ordered By Consequence

Chose a failed connection first, then a current stop, stale data, unsaved
prompt history, and last a stop known only from the last refresh. The design
drew the history notice first. A failed connection turns actions off and
makes every other statement on screen old, while an unsaved history loses
nothing the daemon holds. A stop that can't be confirmed goes last because it
may already be over.

An operator's pause and an update drain take the accent in the notice, since
someone asked for them. A finding keeps wax. The Mac menu panel keeps wax for
both, because it is outside this unit.

## Large Text Closes The Notices To One

At the largest text on a small iPhone, one full notice took half the screen
and cut off its own cause. Chose to close the block to its most consequential
notice, with the cause in the title and the recovery action under it, over
two alternatives:

- **Letting it scroll away with the list** would hide a failed connection,
  which must stay visible.
- **Scaling the text down** would undo the reader's own setting.

A chevron opens every notice in full within half the screen. VoiceOver reads
the whole sentence while the block is closed, so nothing is sight-only.

Revisit when a notice needs more than one action.
