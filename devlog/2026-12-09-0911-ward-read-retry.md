# Retry a Ward Read That the CLI Exited On, and Log Its Stderr

## Bottom Line

A `list` or `inspect` call that the `container` CLI ran and exited non-zero
on is now retried up to 10 times, one poll interval (500 ms by default)
apart, before the handoff check that made it fails (#4357). Each failed
attempt writes the call, its target, the attempt number, the exit error, and
the CLI's screened 512-byte stderr tail to the daemon log. The error text,
and so every `ConformanceFailure.Reason` and card, is unchanged: it still
ends at the exit status. The owner settled both choices in the #4357
contract on 2026-12-09.

## Why the Stderr Goes to the Log, Not the Error

Chose the daemon log over the error because round 31 of
`devlog/2026-07-16-1720-ward-handoff-backend.md` still holds: `list` and
`inspect` stderr can name an object the gate didn't create, and the error
becomes `ConformanceFailure.Reason`, which must carry no identity the runtime
reported. `TestListInspectExportWithholdStderr` still pins that, unchanged.
The log is where an operator reads a failure's cause, and the tail passes
through `domain.ScreenFailureEvidence` first, so a credential the CLI echoes
is redacted. Putting stderr in the error would reverse round 31; it was
rejected for that reason.

## Why a Retry Can't Pass a Check That Should Fail

The retry sits under the gate, in a wrapper `ward.New` puts around the
runtime it is given. It retries only an error marked as a CLI exit with the
context still live. It returns either a read that succeeded, which every
caller then checks exactly as before, or the last error unchanged. A decode
failure, a report for the wrong object, a killed CLI, and an ended context
carry no mark and fail at once, as before. No create, start, stop, delete,
copy, export, or exec is retried, since none is idempotent.

## Why About Five Seconds

The failures seen in #3475's run came in bursts of one to two seconds, while
several runs stopped and were torn down together, and a retry inside the
burst fails the same way. Ten retries at the poll interval outlast that.
This is an inference from timing; nobody has read the CLI's stderr for one
of these failures yet. The logged stderr is what a later unit would start
from.

## Cost

A read that keeps failing now takes about five seconds longer to fail. Two
paths read on purpose to prove an object absent and treat any error as
absence: the never-launched proof (`never_launched.go`) and the suite's
reaped-container check (`suite.go`). They stay correct, since a retry can
only find an object present, but if the CLI exits non-zero for an absent
name, each probe there takes about five seconds. Whether it does is not
known on this branch.

Revisit when the logged stderr names the cause, or if a failure outlasts the
retry window.
