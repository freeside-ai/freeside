# Check Uncordoned Candidates on Named Hosts, and Say When There Is No CI

Issue #3628. Tier A (verification verdicts, the choice of room, check
admission, the settings gate, the workflow audit, prose sent to GitHub).
Builds on `2026-11-28-2153-cordoned-self-check.md` (#3627),
`2026-11-28-0947-uncordoned-classes.md`, and
`2026-11-29-0036-desktop-control-host.md` (#3629).

## Decision

A candidate an uncordoned run helped write runs its host commands only as
check launches of that uncordoned class, on a host whose run account isn't
the daemon owner's. The operator can send cordoned candidates, one project's
or one task's, to the slot executor. The pull request of a project with no
CI says that no independent check ran.

## Why the Checks Take the Writers' Class

Chose the class that covers every resource any uncordoned writer of the
candidate had, over the project's class today. Code written with the
Simulator or the desktop runs only where those settings are honored, and a
run that mixed the two needs the combined class. A cordoned or warded writer
beside an uncordoned one doesn't lower it: what an uncordoned run wrote is in
the candidate either way. A hand-back doesn't lower it for the same reason.

## Why a Setting Turned Off Holds

The project's current settings are re-checked at each admission, because a
setting that was on when the writer ran may have been withdrawn. When they
no longer allow the class, the verification holds and a notice names the
setting. Rejected falling back to the cordoned class, which would run that
code on the daemon's host under a verdict that hides what wrote it, and
rejected failing the verification, since no command ran.

Settings that current policy refuses hold too. Reading them as unset would
send a cordoned candidate the operator meant for the slots to a check, and a
refused record is a fault to repair, not a choice.

## Why a Place Is Asked For at Its Own Host

An admission names its host, so recovery and release ask that host's port
and no other. A host the daemon composes no port to, or can't reach, answers
nothing, and the place stays. Chose that over asking the daemon's own cordon,
which knows no run on another host and would answer that the check never
started. The same rule covers a check seed still being staged: recovery that
finds one leaves it, because the launch behind it may still start.

A refused verification gives its place back too, once its checks are proven
ended, since a setting turned off can stay off and the place would keep the
host's Simulator or desktop from every other run.

## A Host Declared Lost

#2167 landed while this unit was in review. A lost host's attempts end
without asking it, but a check on it keeps its place: this unit's contract
never reads a host that can't answer as a check that ended, and #2167's
declaration names launches, not checks. The gate sends a lost host no check
and no recovery, gives up a wait the declaration interrupts, and a returned
host's report names a live check run as it names a writer's, so `lost` can't
clear over one. A host that never returns therefore keeps its check's place
for good. Ending those checks needs the declaration to name them, which
changes its contract, so it is deferred (#3849).

## What the Review Passes Found

The refute-first pass and one fresh-context review found no path that runs
an uncordoned candidate's command in another room. Confirmed and fixed:

- The CI rule counted a `branches` list only with `**`, so a list such as
  `feat/**` gave a project with CI the line that it has none.
- A Simulator check whose command passed, held past the step timeout by a
  stray device, read as a command timeout, so a passing candidate failed.
  The cancellation marker outranks a clean exit so a canceled writer never
  exports. A check never exports, so its own result keeps the exit.
- A verification refused after it was admitted kept its place.
- A check could be sent to a host declared lost during its probe or while its
  workspace was copied. Its result was dropped and `lost` couldn't clear, but
  the gate promises to send nothing.

Allowed:

- A check's request still on its way to the launcher when the connection
  drops leaves nothing there to find, so recovery can answer that no such run
  exists before the request arrives and starts it. It takes a drop, a seed
  small enough to be in transit whole, a new connection that overtakes the
  old one's data, and a release with no retry: a retry reuses the run id, so
  the launcher refuses one of the two. Closing it needs the launcher to
  confirm the seed and start only on the client's answer, which changes the
  protocol, so it is deferred (#3845).
- A launcher restarted with another control root answers for the runs under
  the new one. The operator moved it with runs alive, and a writer has the
  same window.
- A pull request published before audits recorded the fact may get one body
  edit, when an audit of the same digest has recorded it since.

## Why the Slot Setting Can't Move an Uncordoned Candidate

The setting is read only when the record of the writers picks the cordoned
self-check. The slot executor runs on the daemon's host, where no uncordoned
run's code may run, so no setting reaches that choice. It also needs a project image: a slot's other room is a ward room built from it.
The settings gate refuses the pair, and the route ignores a setting stored
before the project lost its image.

## What Counts as CI

An active workflow file that a pull request or a push to its branch starts,
or a check that branch protection or an enforced ruleset requires. The plan
for this unit counted a `push` trigger only with no branch or tag filter.
Three filters that still reach every pull request branch count too
(`branches-ignore`, a `branches` list with a wildcard entry, and path
filters), because a project with CI must not be told it has none. A wildcard
that doesn't match the pull request's branch therefore drops the line when it
could have said something, the harmless mistake. A required workflow rule counts
as a required check does. A `dynamic/` workflow doesn't count: it is the
platform's automation, and its file can't be read. A service that only
reports optional statuses leaves nothing to read, so the line says what
Freeside found.

## Why the Line Comes From the Audit

Every publication takes a workflow audit that already reads the workflow
files, branch protection, and rulesets. The fact is a pure function of the
evidence its digest covers, and the drift gate holds publication to the
profile's digest. So the fresh audit and any recorded audit of that digest
give one answer, and convergence, which takes no audit before it composes,
renders the same bytes from the recorded one. Rejected a second read of
GitHub at convergence, whose answer could differ, and rejected storing the
line with the publication, which would be a second copy of the fact. An
audit recorded before the fact says nothing, and no line appears.

## Revisit When

- Checks of cordoned candidates run on named hosts, as #3784 lets their
  writers, so every self-check is placed as these are.
- A project relies on CI that reports only optional statuses, and the line
  misleads its reviewers.
