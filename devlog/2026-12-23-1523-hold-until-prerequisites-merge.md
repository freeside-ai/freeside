# Hold a Task Until Its Prerequisites Merge

Chose to accept a dependent task and hold it over refusing it until its
issues merge (#4974). Refusing keeps the wait outside Freeside, where a person
or a script has to remember to submit.

## What Clears a Prerequisite

Chose either of two facts: a Freeside task for the issue with a work-unit
completion its merge supports, or an issue GitHub shows closed by a merged
pull request or a commit. The second covers work done outside Freeside and a
merge against a superseded binding. Such a merge still completes no task.

A closed issue alone clears nothing, because an issue closed as not planned
leaves the base without the work. An operator-marked completion clears nothing
for the same reason. For the second fact, the latest observation decides, so
an issue the daemon sees reopened before the release holds the task again.
Every named issue is therefore read until the launch, not only the ones still
open, and an observation older than the submission doesn't count. The first
fact stands after a reopen: the merge is in the base whatever the issue says.

Every doubt keeps the hold. A failed read, an answer for another repository
ID, or a project with no bound repository leaves the issue unmerged. Early
release is the worst failure here: the task would build on a base that lacks
what it needs, and nothing downstream would notice.

## Where the Hold Sits

Chose the engine's dispatch, before the issue prefetch, over the admission
gate. Admission runs after the issue text and the base are read, so a hold
there would plan against text and code that are out of date by launch. The
hold ends for good at a task's first launch: a retry or a later cycle after
it already has a base with the prerequisite in it. It also comes before the
delivery check, so a waiting task can't fail on its inputs. Once the daemon
has read the task's own issue, a launch still waiting for capacity isn't held
again: the text is already read, and would be out of date after a second wait.

## WIP

Chose not to count a waiting task over raising the cap. With a cap of 1, a
counted dependent would keep its own prerequisite from starting, and neither
would ever finish. The count reads the hold row, so the row goes as soon as
the last prerequisite clears, even when something else delays the launch.

Accepted, because each only admits less work and ends by itself: a new task
counts until the first dispatch pass writes its hold, and a waiting task counts
while a daemon-wide hold, such as an operator stop, replaces its row. Also
accepted: a waiting task starts without a second cap check, as direct
submissions do.

## Findings That Changed the Change

Confirmed by a refuting review, each with a run that showed it:

- **A retry skipped the hold.** The plan applied it only to the first
  specification request. A task could fail before it ever launched, and its
  retry then ran with the prerequisite open. The hold now asks only whether
  the task has launched.
- **An old merge cleared a reopened issue.** A cleared issue was never read
  again, and a stored closing commit cleared a later submission at once. This
  is why every named issue is read until launch and old observations don't
  count.
- **An issue closed by a GitHub project never said so.** The closure read
  refused that closer as unknown, so the hold stayed but never said the issue
  closed without a merge. It now reads as a closure with no commit.

Declined from the same reviews: a length limit on the issue list. Only a
paired device can send one, and it can already submit any number of tasks.

Confirmed while testing:

- **A stopped task kept polling.** Its unadmitted intent stays pending after
  Stop, so the gate would rewrite its hold and the reconciler would read its
  issues forever. Both now skip a task with a Stop.
- **A released task stayed outside the WIP count** while another reason
  delayed its launch, because the old hold row stayed. Release now removes it.
- **An unused watch failed the whole reconcile pass** in a composition with no
  repository-ID reader. It now fails only when there's an issue to read, as
  the tip watch does.

Revisit when typed relationships (#884) replace the plain issue list, or when
someone hits a cycle: Freeside doesn't detect one, and only Stop ends it.
