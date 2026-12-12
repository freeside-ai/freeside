# Admit a Host Check as a Cordoned Check With No Run

Issue #4714. Tier A (runner admission, a table rebuild). Builds on
`2026-11-28-2153-cordoned-self-check.md` and
`2026-12-12-0148-two-check-lanes.md`.

## Decision

`freesided check-host` runs the default branch's recipe on one host, so a bad
host update shows up before a candidate meets it. It holds one ordinary
cordoned check place, recorded in `cordoned_check_admissions` with no run. A
missing run is the record's whole meaning: an operator started this check, and
no task owns it.

The rules that follow from having no run:

- **Class:** always `cordoned_host_process`. The question is whether the host
  can run the recipe the way an ordinary candidate's check does, so a
  project's Simulator and desktop-control settings don't widen it.
- **Places:** always one. A second place only saves time, and a host check
  isn't worth one.
- **Host:** only the named one. Moving to another host would answer a
  different question.

## Why No Run Instead of a Second Table or a Made-Up Run

- **A second table was rejected.** The host's count, the Simulator and
  desktop-control holders, host removal, and restart readiness all read open
  checks. Each would have to read both tables, and a reader that missed one
  would let a host go over its count.
- **A made-up run was rejected.** It would put a row in `runs` that no task
  owns, which every reader of runs would have to know about.

SQLite can't drop `NOT NULL`, so the migration rebuilds the table and copies
every row, as `0144_daemon_reservations.sql` did.

## Why It Waits Without a Place in the Order

A host check must never cost a waiting task its turn. It is admitted only
when the host has a free place and no cordoned launch waits, for any host and
not only for this one. Once it runs, it isn't displaced: a launch that comes
later waits for the place, as it would for a candidate's checks.

It records no wait, because a recorded wait would hold back the launches
behind it. So a host with steady work can keep a host check waiting. The
command says what it waits for, and the operator can interrupt it.

## Why the Sweep Needs to Know What Is Running

The daemon's sweep releases open checks whose run is finished or gone. A host
check has no run to ask about, so the engine keeps the running ones in
memory and the sweep passes over them. Memory is the right place: after a
restart nothing drives the old check, so the sweep should release it, and it
does so only once every command's end is proven.

A stored "running" mark was rejected. It would outlive the daemon that wrote
it, and the next one would have to decide whether to believe it.

## What the Refute-First Review Found

A reviewer with no knowledge of the reasoning read the change before it was
committed and tried to refute it.

- **Confirmed and fixed: printed output could carry a credential.** A check
  launch is given none: no token, a minimal environment, and no input. But the
  cordon's rule file denies a list of known credential files and allows other
  reads, so a command can print one the list misses, such as `~/.npmrc`. The
  whole kept output is now matched against `internal/credentialpattern` before
  its end is cut for printing, and withheld on a match. That catches known
  credential shapes only.
- **Confirmed, text corrected: stopping the daemon doesn't always stop the
  check.** The stop cancels the check and detaches the cordon gates at once.
  When the detach wins, the check outlives the daemon and its place stays held
  until the next daemon's sweep proves the end, which is the rule for every
  check.
- **Allowed: raw output can carry terminal control sequences.** The operator
  asked to run the project's own default branch, and running its recipe by
  hand prints the same bytes.
- **Confirmed and fixed: one unreachable host could hold another's place.**
  The sweep settles the checks of one run together and stops at the first it
  can't prove. Leftover host checks share an empty run, so it settled them as
  one group. Each is now settled on its own.
- **Disproved: the sweep can end a running host check's place.** The engine
  records the check as running before its row exists and forgets it only after
  its release.
- **Disproved: a host check can exceed the host's count or pass a waiting
  launch.** The count, the waits, and the insert share one write transaction.
- **Disproved: a place can be released while a check runs.** A release needs a
  proven end, or proof of no run, for every command.
- **Disproved: the migration can lose a row, scratch cleanup can reach another
  directory, or the shared control stream changes onboarding.**

A second reviewer read the fixed change with the same brief and found nothing
that blocks it. It confirmed one limit every check shares: recovery waits for
a check's end and never cancels it. A check whose host drops the connection,
or that outlives the daemon, has no time limit left, so one that hangs while
still printing keeps its place until someone kills it. The release rule
allows that, since the check is still running.

## Revisit When

A host check should run on a schedule or after a launcher update without a
person. It would then need a place in the launch order, or a bound on how long
it may wait.
