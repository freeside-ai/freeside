# Three-Line List Rows

#4729 shortens the rows in Needs You and Working so that more of them fit
the sidebar without scrolling. The owner chose the layout from a board; this
note records the rule, the earlier decisions it revises, and what was
declined.

## The Rule

Chose three lines, each with one job, over packing every fact a row knows:

1. **Keyword line:** the unviewed dot, the keyword, its marks, any chips, and
   the time, flush right.
2. **Title:** one line, cut at its end. Accessibility text sizes still wrap it.
3. **Context:** the project, the task's issue and pull request numbers, then a
   look-alike row's marker or a parked row's hold reason.

The vertical padding goes from 10 to 7 pt on the Mac and from 11 to 8 pt on
iPhone, and the gap between rows from 8 to 6 pt. A viewed row keeps no room
for the dot, so its keyword starts at the row's edge.

A section's outer edges keep their 4 pt. Only the space between rows shrinks,
so the section heads and the gap under the Draft row stay where they were.
The Draft row takes the new padding and keeps its text, sizes included.

System Health draws its findings with the same row view, so the time sits on
the keyword line there too. Those rows keep their padding, two-line title, and
context text size.

## Earlier Decisions This Revises

- **Rows Say Round, Not Run** (`2026-10-30-1628-unified-list.md`): the row no
  longer draws the round or the stage. A Working row's keyword already names
  the stage, the task page has the rest, and the two facts often pushed the
  context onto a second line.
- **Rows Trail a Bare Time** (same note): the time is still bare, but it ends
  the keyword line instead of the context line. A Working row keeps the bare
  form past a day (`3d`), where it used to switch to a date and clock time.
  That form wouldn't fit the keyword line, and it read as a second grammar
  beside the Needs You rows' `2d`.
- **A closed item row's project and work unit** (#4354): only the project is
  drawn. Two closed items of one project, kind, and reason now look alike.
  The withdrawn proposals that motivated #4354 no longer get a row in Finished
  (#4726).

## Issue and Pull Request Numbers Stay

#4729 first took the issue number off every row. After seeing the rows built,
the owner asked for it back with the pull request beside it (14 Dec 2026), so
this overrides that line of the issue. The same request covers compact
Finished rows, which keep the issue number #3671 gave them.

- **A glyph and a bare number,** not `· #4729`. The glyph says which number is
  which, and the shorter form leaves room for both on one line at the
  sidebar's width.
- **Drawn glyphs over SF Symbols.** At 11 pt `arrow.triangle.pull` reads as a
  squiggle, so `ForgeGlyph` draws the familiar issue and pull request marks.
- **Dim ink, no state color.** The client knows when a pull request merged,
  but not whether an issue or an unmerged pull request is still open, so a
  green mark would be a guess.
- **Issue first,** the order the task page lists them in, so the issue number
  doesn't move when a pull request opens.
- **No new API field.** The number comes from what the client already holds:
  the completion record, the task's timeline, or an open item's reference.
  Finished rows load no timeline, so they show a pull request only once it
  merges, and the number never depends on which pages were opened.
- **Declined: a new context line on a Finished task with no issue.** It keeps
  its one-line row.

## VoiceOver Keeps What the Row Dropped

Chose to keep speaking the stage, round, and work unit over speaking only what
is drawn. The facts left the row to save height, and speech has no
height to save. `TaskDisplay.ContextLine` therefore carries the drawn and
spoken text as a pair, so a caller can't pass one and forget the other. The
tests read the rows' accessibility trees, because a render can't show a
dropped spoken fact.

## Declined Layouts

- **The project leading the row, with the keyword last.**
- **Two lines, with the keyword, project, and time on one.**
- **The dot after the time,** with or without a column of its own.

Revisit when operators open task pages mainly to learn a row's stage or issue,
or when look-alike closed items still reach Finished after #4726.
