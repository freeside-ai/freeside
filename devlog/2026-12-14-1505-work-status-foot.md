# Work Status Moves to the Foot, With Back

The owner reviewed the list's tools row on 2026-12-14 and chose to move the
Work Status button beside Settings on both clients, with Back in the Mac foot
while it shows (#4744). Work Status is a place to go, as Settings is, not a tool
that acts on the list.

## What This Reverses

- **#3240, where the view opens:** the button no longer sits in the list's tools
  row. The rest of that decision stands: a chosen count still narrows the list,
  and the Mac keeps the view beside it.
- **#3066 (`fe6de227b`), the Mac foot:** it held only the gear and the sync dot.
  It now holds Work Status too, and Back replaces all three while the view shows.
  Hiding the dot there is safe because the standing notices still name a stale or
  failing sync in the window.
- **`devlog/2026-11-01-1005-iphone-bottom-bar.md`:** the bar held only Settings
  and New Task. Its "Revisit when a second iPhone surface needs a place in the
  bar" is this case. The owner chose a button in the gear's group over tabs, so
  Work Status still pushes and the system back button returns.

## What the Owner Declined

- The two views at the foot's leading end, with the gear beside the sync dot.
- Back in the Work Status button's own place, with the gear and the dot kept.
- Work Status in a window of its own, because choosing a count narrows the list
  beside it.

## What Back Returns

Chose to return the page Work Status replaced over clearing the column, so a
look at the counts costs the reader nothing.

- **The narrowing survives.** A route to a row the narrowing hides normally drops
  the narrowing. Back keeps it and draws the restored row beside the counted
  tasks, because the reader chose the count after the page. The kept row is now
  any row, not only a task's, since a project or system item can be the page.
- **A missing page gives the empty column.** That covers a page that is gone and
  one that a project filter chosen meanwhile hides. Choosing a filter that hides
  the selected page already clears it, so Back doesn't undo the filter.
- **Place is kept two ways.** A task page returns to its section through
  `TaskPageMemory`, as Back to Task does, because its content can change above the
  reader and a raw offset would then name different text. A card or a run had no
  memory, and a hosted check showed each one returning to its top, so
  `ColumnPlaceMemory` holds its scroll distance.
- **Work Status before the list loads is drawn but disabled,** because it would
  say no task is active when the app doesn't know yet.

Revisit when the foot or the bar gains a third destination: the Usage window is
the next one, and if more follow, buttons beside the gear may stop reading as a
short group and tabs become worth their space.
