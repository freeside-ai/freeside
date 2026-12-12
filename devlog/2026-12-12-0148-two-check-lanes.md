# Run Two Cordoned Checks at Once

Issue #4569. Tier A (verification verdicts, runner admission). Amends
`2026-11-28-2153-cordoned-self-check.md`: a verification may now hold two
places. Its other rules stay, one admission per verification among them.

## Decision

A cordoned verification whose applicable commands all run as its checks may
run two of them at once. It asks for the second place when it is admitted and
gets one only if the chosen host has a place to spare and no other launch
waits in the cordoned order. Everything else runs one command at a time, as
before.

The owner chose this scope on 2026-12-12 ("Rescope to two cordoned lanes").
The issue first asked for one queue per room class. That pairs a ward command
with a cordoned one, and a project in cordoned mode has no ward room, so the
queues would have had nothing to run together where Freeside is going.

## Why the Second Place Is Taken Once and Never Waited For

The second place only saves time, so it must never cost another launch its
turn. A verification that waited for one, or took one later, would compete
with launches that can't start at all. Deciding once, in the admitting write,
also means one stored number is true for the admission's whole life: a restart
reads it back, and every count of the host's launches adds it.

Giving a place back once the last command starts was rejected. A check whose
end isn't proven may still run, so a place freed before every end is proven
could put the host over its count.

A count of waiting launches above zero, not just of those ahead, refuses the
second place: a later task's launch would otherwise wait for a speed-up. An
uncordoned launch joins no launch order, so it doesn't stop the grant.

## Why the Result Is the Serial Run's

The report is evidence a person and the publish gate read, so it must not
depend on timing. The lowest failing ordinal decides. Commands before it
always finish, because one of them may fail too and would then decide. A later
one is canceled, waited for, and dropped, even when it had already passed or
broken. Canceling the earlier command on a later failure was rejected: it
would report a failure the serial run never reaches.

A dropped command's end may be unproven. Its run name is among those the
admission covers, so the release asks for its end too and keeps both places
until the cordon proves it.

## Why a Command Is Named by Its Ordinal

A room counted its calls to name each run. With two lanes, the order of calls
is a race, so a run could have recorded another command's name. The verifier
now passes the ordinal, and the room refuses one it wasn't routed or has
already run.

## What the Refute-First Review Found

A reviewer with no knowledge of the reasoning read the change before it was
committed and tried to refute it.

- **Confirmed and fixed: a canceled check could take a host's proof.** The
  probe a check runs first on a named host read its own cancellation as a
  silent host, and every later unattended launch there was refused until the
  next full pass. A second lane cancels checks as ordinary work. The fix is in
  `cordon_proofs.go`, outside the issue's declared scope, because the lanes
  aren't safe to turn on without it.
- **Confirmed and fixed: two probes at once could refuse each other.** Each
  took the lock that marks a full pass only to read the proof.
- **Confirmed and fixed: settling earlier runs spent a command's time.** The
  second lane waited for it with its own timeout running, so a slow recovery
  could fail a command that a serial run would pass. The verifier now settles
  before any command's time starts.
- **Confirmed and fixed: no test showed a review counting both places.**
- **Disproved: the second place can take a host over its count.** It is
  granted in the write that counts the host, and every count adds the stored
  number.
- **Disproved: a later failure can decide the result.** Tests compare each
  failure with the serial run's report byte for byte.
- **Allowed: a held admission keeps its places and command count.** A pass
  that resumes one with a longer recipe is an older gap, and this change
  doesn't widen it.
- **Allowed: a command beside another runs slower under the same time
  limit.** One that ends close to the limit alone could pass it with two
  lanes. The slowest command timed below took 13 minutes of its 45.

A second reviewer read the fixed change with the same brief and found nothing
to fix.

## What Two Lanes Saved

Freeside's cordoned recipe from PR #4666 ran under the cordon on a Mac mini
(M6, 24 GB), with every command forced to apply and nothing else loading the
host. A two-lane run had to take at most 75% of the serial time.

| Run | Wall time | Of serial | Result |
|---|---|---|---|
| One lane | 1,176 s | | passed |
| Two lanes, first | 827 s | 70.3% | passed |
| Two lanes, second | 830 s | 70.6% | passed |
| Two lanes, third | 746 s | 63.5% | passed |

The script suites bound it: 409 s alone, 703 to 787 s beside another command.
The daemon command took about as long either way, 431 to 504 s against 506 s.

An earlier set, taken while CI jobs and other sessions loaded the host, is
not evidence for either side. Its first two-lane run took 76.7% of its serial
run. The other two stopped on a test that fails about one time in twenty
without lanes (#4710), so the clean set ran on a scratch commit whose only
change retries that test's last bind.
