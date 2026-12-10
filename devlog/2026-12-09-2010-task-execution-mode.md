# A Project's Execution Mode and the Tighten-Only Rule

Chose to replace the writer-only `writer_class` setting with a project's
**execution mode** (`cordoned`, the default, or `ward`), to record the task's
mode on every execution admission, and to make that mode only tighten once
the task has an admission (#4416, tracker #3462). It implements the "Two
modes" paragraph of `docs/plan.md` §5.7 that
`devlog/2026-12-09-0934-cordon-every-role.md` records.

## Names

Planning chose the names, and this unit keeps them.

- **The type is `domain.ExecutionMode`, never a bare `Mode`.** "Mode" alone
  already means the operating mode (`domain.OperatingMode`). The plan's term
  for the pair is "execution mode".
- **The setting was renamed, not reinterpreted.** The stored value changes
  from a runner class name to a mode, so the section became `execution_mode`,
  the task table `task_execution_modes`, the command
  `freesided task-execution-mode`, and the deputy key
  `repository.execution_mode`. A reader that kept accepting `writer_class`
  would hide a value whose meaning changed (AGENTS.md, Contract Changes), so
  no reader accepts the old section, command, or key. Migration 0162 rewrites
  the stored revisions and task rows.
- **`ErrWriterClassChanged` keeps its name.** It still names the one refusal
  left to it, a change of class among a run's cordoned writers, and its
  notice id prefix is stored in existing attention items.

## The Mode Is Recorded on the Admission and Read by Task

Chose a new `execution_mode` field on `ExecutionAdmission`, in its body and
its content-addressed id, over deriving a task's mode from the runner class
of its earlier admissions.

- **The class can't stand in for the mode.** Until a project moves to
  cordoned mode (#4423), a cordoned-mode task admits a warded specifier. A
  rule that read classes would call that task a ward-mode task after its
  first admission.
- **One place answers.** `(*Engine).taskMode` reads the task's setting and
  every admission of the task, across its runs, and answers the mode and
  whether the project has moved. The mode is ward when the current settings
  resolve ward or any earlier admission of the task was in ward mode.
- **Every `ExecutionAdmission` records it,** the specifier's as well as the
  writers'. Only the implementer and the remediator take their class from
  it. Review, research, and check admissions write no `ExecutionAdmission`
  and record nothing yet; the unit that makes one follow the mode records it
  there and adds it to the rule's read (#4420, #4421).
- **The specifier is now refused too** when its task is in ward mode and the
  project has no project image. Before, only a writer resolved the setting,
  so a specifier ran and the writer after it held.

## Admissions With No Recorded Mode

Admissions written before this unit record no mode. Chose to count one as
ward mode only when it is a writer's (implementer or remediator) and its
class doesn't run under the cordon, and to ignore a specifier's.

- **Why the writer's class is safe to read there.** Until this unit a
  writer's class was its task's mode, so the class of an old writer admission
  is the mode it would have recorded.
- **Why not a migration.** Backfilling the field would change each stored
  admission's content-addressed id, which other records cite.
- **What it changes for old runs.** A run admitted warded before cordoned
  writers were the default used to hold until its project set the ward. It
  now stays warded with no setting.

## The Per-Run Pin Is Narrowed, Not Removed

The pin held a run's writers to its first writer's class and refused any
change with `ErrWriterClassChanged`. The task-level rule replaces it between
the ward and the cordon: a move to ward mode applies at the next admission
with no hold, and a move to cordoned mode never applies to an admitted task,
so there is nothing left to refuse.

The pin stays among the cordoned classes. The Simulator and desktop-control
settings still pick a cordoned writer's class, they are a non-goal of this
unit, and a change to either during a run still holds the run's next
cordoned writer. The pin now reads the run's first writer admission that
runs under the cordon, so a ward admission earlier in the run doesn't pin
anything.

## No Stored Room for the Move

The answer carries `movedToCordoned` beside the mode, because a project with
an image has three states until #4423 lands and two mode values can't say
which. Planning decided to reserve no stored shape for it: the seam is
`engine.ProjectAuthority.MovedToCordoned`, which no loader sets and a test
can. #4423 writes the durable record and sets the field from it.

## The Verification Route When Modes Mix

Tightening makes a candidate that an uncordoned writer and a warded writer
both wrote reachable; the pin had made it unreachable.
`selectVerificationRoute` sent any candidate with an uncordoned writer to
uncordoned checks. A warded writer now wins, so the candidate is verified as
a warded candidate.

One case keeps its old answer by design: in a project with no project image,
a candidate with a warded writer still takes the cordoned self-check, because
there is no image to verify it in. It is reachable only when a project loses
its image after a warded writer ran, and admission then refuses every later
admission of that task.

## The Refusal's Hold

`ErrWardModeWithoutProjectImage` had no entry in the hold classification, so
it ended the dispatch pass for every task. It now holds only the refused
invocation, under `admission_policy_refused` with no check detail, as
`ErrProjectImageUnserved` does. The ward mode can come from an earlier
admission, so a task admitted in ward mode whose project then drops its
image holds until the project has an image again or the task is stopped.

## Two Old State Keys Are Still Read Outside the Daemon

`scripts/prod-onboard.sh` records in a directory's state file what it has
already set, so a re-run leaves an operator's later change alone. Chose to
keep reading the two keys it wrote under the old name, over dropping them as
the contract's "old names are gone from `scripts/`" asks: `writer_class`,
for the mode the script set itself, and `config_class`, for the class the
config named, read as that class's mode. A directory onboarded before this
unit holds only the old keys. Without them a re-run would set the mode again
over an operator's later setting, and a set to ward mode keeps every task
admitted after it in ward mode. The script writes only the new keys.

## Refute-First Findings

- **Disproved by a check: the renamed resolver changes an answer.** The old
  `ResolveWriterClass` and the new `ResolveExecutionMode` were run over 98
  generated cases (seven project values, seven task values, with and without
  an image). Every outcome matched, and each mode's writer backend equalled
  the old class.
- **Disproved by a check: `json_set` changes bytes Go wrote.** The migration
  was run over revisions whose setters hold `<>&`, U+2028, quotes,
  backslashes, tabs, and a nanosecond `set_at`. Each migrated body equalled
  Go's encoding of the expected revision.
- **Disproved by a check: the tests pass without the rule.** With the
  earlier-admission read removed, the stays-in-ward tests fail; with the
  unrecorded-writer reading removed, the no-recorded-mode case fails.
- **Confirmed by a reproduction: a re-admission off an away host into the
  ward was refused.** The fresh-context review found it. A stale cordoned
  admission on a named host that is unreachable was re-admitted with a ward
  offer plus that host as a closed host, which the store refuses for a class
  that doesn't run under the cordon, and the unclassified refusal ended the
  dispatch pass. The pin had held this case before it got that far.
  Re-admission now names closed hosts only for an offer that runs under the
  cordon, and `TestReadmissionMovesAnAttemptOffAnAwayHostToTheWardItsTaskMovedTo`
  covers it.
- **Confirmed by a reproduction: the old `config_class` state key.** The
  review found that the onboarding script kept the old key for a mode it set
  itself and not the one for a class the config named. Both are read now.
- **Disproved by a trace: re-admission reads after the supersede.**
  `readmitStaleAdmission` computes its fresh offers while the stale row is
  still in `execution_admissions`, and `SupersedeUnstartedExecutionAdmission`
  replaces that row in a later write. No path deletes an admission.
- **Allowed by an explicit decision: the read and the write are separate
  transactions.** Two admissions of one task computed at once could each
  miss the other's mode. The dispatch pass admits one invocation at a time,
  the pin this rule replaces read the same way, and the next admission
  reads both.

## Revisit When

- #4423 records a project's move: set `MovedToCordoned` from that record, and
  decide then whether an unrecorded warded specifier admission still needs
  ignoring.
- A review, research, or check admission starts writing an
  `ExecutionAdmission`: it must record the mode and join the rule's read.
