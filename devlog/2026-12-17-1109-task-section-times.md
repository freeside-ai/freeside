# Task Rows Count From the Event That Put Them in Their Section

Work unit: #4880. The owner set the meaning of each section's time in the
issue; the agent chose how the app finds each start.

## Owner Rules

- **Needs You** counts from when a person's action became necessary.
- **Working** counts wall time from submission, and restarts only when a
  person hands the task back. Automatic waits neither pause nor restart it.
- **Finished** counts from the event that ended the task, and sorts by it.
- A deadline is separate from elapsed time. An unknown age is omitted, never
  guessed, and an undated Finished row sorts last.

## Decisions

- **Chose the app's recorded evidence over a new daemon field** because every
  start the rules name is already recorded: attention items and their
  conclusions, lifecycle facts, confirmed cancellation, task lines, holds, and
  milestones. `last_activity_at` keeps its meaning and dates no section.
- **Chose the oldest request still open over a chain through replaced cards.**
  When the daemon replaces a card, the row counts from the replacement's own
  creation. A chain would show a wait longer than any request the person can
  still answer.
- **Chose a fixed list of actions that return work over "any decision".**
  Approving, retrying, answering, and routing return the task to Freeside.
  Dismissing, declining, acknowledging, stopping, snoozing, and discussing
  don't, so they leave the Working time alone. The switch has no default, so a
  new action must be classified before the app compiles.
- **Chose the latest recorded start over the task's creation.** Label intake
  creates a task when the issue is labeled, then waits for a person to press
  Start. That decision's card doesn't name the task, but the start is recorded
  on it. Every recorded start is a submission, an unattended start made at
  once, or a person starting or reopening the task, such as with
  `freesided reattempt`. Intake never retries an unattended start it refused,
  so an automatic wait can't move this time. Retries and later runs record no
  start.
- **Chose the typed refusal over the hold's reason for a task without a card.**
  Only a current admission refusal that names an unserved agent part moves a
  task to Needs You, because only then does nothing proceed until a person
  changes the agent. A quota wait with an optional move, an admission refusal
  without that detail, and a health notice stay out.
- **Chose a recorded release over any agent change as the end of that wait.**
  An operator's line change restarts Working only when it falls inside an
  admission refusal that later cleared. Moving a quota-parked task to another
  agent always counts, because the move itself clears the hold and resumes the
  task. The wait before it stays in Working: the move is optional, so nothing
  was asked of a person.
- **Chose the run's own end over a later card's close for Finished.** When a
  person stops on the failure card of a task whose run had already ended, the
  row counts from when the run ended, because closing the card ends nothing.
- **Chose loading history after each sync over loading it as rows appear.**
  The refusal's detail and some end times exist only in a task's history.
  Loading on appearance would make the Needs You count depend on scrolling.
  The app asks only for tasks whose section or time needs it, four at a time.
  A failed read leaves that row without the fact and doesn't mark the app as
  out of sync, so one unreadable task can't block commands. An unreachable
  daemon is asked again at the next heartbeat, a refused read at the next full
  sync.

## Evidence the Records Don't Hold

- A finished task whose run ended as handed off, stopped, abandoned, or
  unobserved, with no task-level fact, has no recorded end. Its row shows no
  time and sorts last.
- A pull request handed back for rework on GitHub closes its card with no
  decision, and only the free-text reason says a person did it. Working keeps
  its earlier start. `freesided reattempt` run instead of answering a failure
  card leaves the same gap. Follow-up for both: #4887.
- A past admission refusal doesn't keep which part was refused. An operator's
  agent change made during one that then cleared restarts Working even when
  something else cleared it.
- A run recorded before hold history was kept can't show which line change
  released it, so that change doesn't restart Working.
- Until a refused task's history has loaded once, the row stays in Working.
  After that the app keeps the last history it read while a newer one loads,
  as long as the current task still reports the refusal.

Revisit when the daemon records a section start of its own, or when undated
Finished rows become common in real use.
