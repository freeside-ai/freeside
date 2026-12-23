# Run the Daemon Without the Ward

#4629 takes the ward, the macOS slot executor, and container memory out of
`engine` and `daemoncompose`. The packages themselves go in #4631. This note
records what happens to work, tokens, and records the old build left, and why.
Tier A by path.

## Leftover Ward Work Stops Execution

Chose to run no agents while any ward work is unfinished over composing and
refusing that work alone. This build can't list containers, so it can't prove
a run ended. A run it wrongly took for ended could still write, on a
credential, beside a new one.

- **Every start asks, whether from flags or stored settings.** A stored start
  keeps serving and names the leftover on its card. A start from flags exits
  with the same reason, as it does for any other fault in composing.
- **An unreadable record counts as a leftover.** The other answer would guess
  that a container is gone.
- **The way out is the previous build**, which can still finish or stop the
  work. Forcing a release from this build was rejected: it would record a
  proof nobody made.
- **A reviewer's vendor and a configured shadow image no longer matter.** The
  cordon runs reviews of every vendor, and nothing runs a shadow reviewer. The
  start logs a configured shadow image, so its silence isn't mistaken for
  agreement.
- **An unfinished shadow review counts as a leftover too**, even a cordoned
  one. Nothing in this build polls it, so it would keep its cordoned place and
  usage-pool slot for good. A Stop therefore finds only shadow reviews that
  ended, and checks each one's stored end before it confirms.

**Accepted cost:** a task that ended can become a leftover again. A Stop sent
to a finished one that used a container can't be proved, and a `reattempt` of
an abandoned one opens it with its old container run still on record. The next
start then refuses to run agents. Loosening the check was rejected, because a
Stop on such a task really can't be proved. Guarding `reattempt` was too:
abandoning the new attempt undoes it, and no new container run can add a case.

This replaces the "ward off" rule of
`2026-12-14-1500-ward-off-after-cutover.md`. That rule let a project that
hadn't moved keep the ward in use. No ward is left to keep, so an unmoved
project is now served, its warded roles are refused, and the running daemon
can still move it.

## A Finished Ward Run Still Authenticates

Chose a small gate that reads the journal record over one that refuses
everything. The stage driver authenticates a stored export each time it loads
the intent, so refusing all of them would make finished work unreadable. The
gate accepts a completed record that names that exact export directory. It
refuses to recover or cancel, because it has no way to do either.

## Digests Are Pinned Before Anything Moves

The review configuration digest names what the owner approved. A changed
digest voids that approval and pauses reviews. A golden test for each routed
vendor and the shadow reviewer came before the first move, and the code that
the digest hashes moved unchanged, retired container templates included.

## A Token Only in a Volume Is Absent, Not Damaged

Chose to refuse that one enrollment over stopping the start or reading the
volume through a container. Marking it damaged was rejected: the token may be
sound, and a damage mark is cleared only by enrolling again. That is the fix
here too, but the reason should say what is wrong.

Operator commands that still read volumes keep doing so until #4630, so
preflight can pass on a token the daemon can't use.

## Slot-Routed Work Is Refused, Not Moved to Checks

A candidate that the slot setting routes is refused once, and the refusal is
recorded so later passes don't repeat it. Sending it to cordoned checks was
rejected, because the setting records an operator's choice of where the work
runs. The refusal says to put the project in cordoned mode, clear the
setting, and submit the task again.

It covers the whole candidate, checks that needed no slot included. A partly
checked candidate would still fail, and would spend launches first.

A card from the old build that says every slot is quarantined no longer closes
by itself, because nothing serves a slot again. It stays until its task ends.

## The Missing Container CLI No Longer Restarts Prod

`2026-12-16-1400-recover-missing-container-cli.md` made `prod` wait for a
missing container CLI and start again when it returned. No start check looks
for that file now, so nothing can raise the cause, and the recheck, its typed
error, and its status field are gone.

## The Cordon Stops Protecting the Executor's Directory

The slot executor's root was a protected root of every cordoned launch while a
daemon ran jobs in it. Chose to drop that with the ports. The install is owned
by root, the daemon trusts nothing in it any more, and its settings may name a
directory that is gone, which would then stop the cordon from starting.

## Refutation Checks

- **Confirmed and fixed:** a Stop could never finish on a task that once had a
  shadow review, because this build had no source to ask about it.
- **Disproved by comparing each check:** the retired gate accepts an export
  the ward's own gate would have refused.
- **Disproved by the golden test and by tracing:** a moved digest changes, or
  a daemon path still reads a token from a volume.
- **Disproved by tracing:** this build can leave a memory reservation that
  blocks its own next start. Cordoned checks reserve none, and image-bound work
  is refused first.

Revisit the start check once #4633 drops the tables it reads.
