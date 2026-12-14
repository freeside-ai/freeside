# Serve Clients Before the Start-Up Checks Run

Issue #4723. Tier A, because the execution pause and the update drain change.
Supersedes one rule from #3999: the drain used to lift just before the ward
proof.

## Decision

A start that will compose a driver now serves HTTP and the control socket
first, then runs the host checks and composes. The checks, their order, and
what they prove are unchanged, and the engine's loops still start only after
composition. The daemon can answer reads and record decisions for the minutes
a proof takes, because neither needs a driver.

## The Drain Lifts When Serving Starts

The lift must come before the first client write, or a decision made on the
new build could be lost to an undo. So it now happens just before HTTP starts
instead of just before the ward proof.

The cost is a narrower undo window. An update whose new build crashes or hangs
in the checks before the ward proof could be undone; now it can't, because the
drain lifted when that build began serving. Lifting later was rejected: `undo-update` would then
replace a database that clients had already written to.

## Checking Is a Health Item, Not a New Stop Kind

A blocking `system_health` item with the code `start_checks_running` holds
admission while the checks run. The admission gate, the app's sync, and the
System Health pane already know how to carry one.

A new kind in `unattended_operation.stops` was rejected. It would change the
API schema and every generated client to say something the item's diagnostic
code already says. The price is that the app reads the named item's code to
word its notice as "Checking". Until that item has synced, it shows the
generic finding sentence.

The item opens for any start that composes a driver, so a fake-driver or
scenario start leaves one concluded item in its history too.

## Cards From an Earlier Failed Start Close First

A start that will compose concludes an open execution-configuration card, such
as `composition_failed`, when it opens the checking item. Leaving it open
would show a cause that may already be fixed beside a check that is deciding
exactly that, and the app would count two stops. A start that fails again
opens a new card, so each failed start leaves its own record.

## `executes` Means the Driver Is Composed

`execution status` can now be read while the checks run, so `executes` and
`checking` say different things: `checking: true, executes: false` is a daemon
still deciding, and both false is one that serves without a driver. The
installer compares the old and new daemons only once `checking` is false.

A `prod` that is checking may hold the App-authority writer lock while it
reports `executes: false`. It refuses a pause until the checks end, so anyone
who needs the lock waits and reads the status again.

## What the Pre-Push Review Changed

Serving before composition meets hooks that read an unset part as "nothing to
check". A daemon without a driver can act that way; one that is about to have
a driver can't.

- **Review-configuration adoption.** The accept path skips its effectiveness
  check when the effective digest is empty. While the checks run the digest is
  now a value no profile can hold, so the adoption is refused and its card
  stays open. Computing the real digest first was rejected: it depends on the
  agent tree and the enrolled agents, which composition reads.
- **Full control commands.** Their routes now register after the checking item
  closes, not when composition ends, so none can act in between.
- **Agent and usage choices.** An alternate-agent retry, a parked-task move, a
  routing-policy change, and a usage refresh are refused with a reason that
  names the checks. The alternate-agent retry is a card decision, so it is an
  exception to "decisions are recorded": its answer is checked against the
  agent tree that composition loads.

A stage that a stopped daemon left half-started still resumes at the end of
composition, after the proofs pass and just before the checking item closes.
That is unchanged, so the rule is that no new work launches while checking.
Holding the resume until the item closes was rejected: the same gates have
already passed, and it would reorder composition.

Declined finding: the installer counts an unreadable `execution status` as not
checking, because an older build gives no such field.

## The Installer After #4724

#4724 landed first. It leaves a new daemon that is still checking at the time
limit running, and it recognized one by a lifted drain and no answer. The
daemon now answers while it checks, so the installer also reads `checking`: an
answer alone no longer counts as reopened, and it counts as proof that the
drain lifted even when the log can't be read. A re-run that finds the daemon
checking installs nothing, as #4724 decided. A drain request made during the
checks is refused with this unit's text, so the installer matches that too and
says to leave the daemon running.

## Revisit When

- A check stops being a gate on every launch. Releasing work one runner class
  at a time would need more than one blocking item.
- A client needs to pair while the checks run. The pairing code still waits
  for the start to finish.
