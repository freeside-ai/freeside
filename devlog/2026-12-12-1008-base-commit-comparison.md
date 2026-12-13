# Compare a Failed Check With Its Base

Issue #4713. Tier A (verification verdicts, publication decisions, runner
admission). Plan revision 166.

## Decision

When a cordoned or uncordoned check's command exits above zero and fails the
verification, Freeside runs that one command again on the cycle's base commit,
on the same host and in the place it already holds. The card says whether the
base passed, failed too, or couldn't be compared, and why. The candidate stays
failed in every case.

The result decides one thing. A handoff merge check whose command also fails
on the target tip alone ends in `publish_blocked`. It used to start a
remediation, which paid an agent to fix something its change didn't break.
When the tip passes, or there is no comparison, the remediation starts as
before: a missing answer must not stop work that used to run.

## Why the Result Lives Outside the Checkpoint

The verification checkpoint is what the publication gate reads, and its
evidence digest is bound into the candidate's authorization. A comparison in
there would change both, and a later reader could start to trust it. So it has
its own row beside the checkpoint, written in the same transaction, and only
the code that builds a card or decides a handoff conflict reads it. The
verifier returns it outside the report and the evidence, after both are built.

Because the row and the checkpoint commit together, a restart finds both or
neither, and a card rebuilt from them carries the same attachment. A
checkpoint written before this change has no row, which reads as no
comparison, so its card stays as it was.

The remediator doesn't see the comparison either. Its input is still the
failed verification's report and transcript.

## Why Only an Exit Above Zero Is Compared

A stall, a timeout, or a lost check has no exit code. Running it again costs
up to another full time limit, and a second timeout says little about the
cause. The same reasoning makes a base run that ends that way "missing", not
"failed on the base".

## Why the Base's Output Isn't Attached

The exit code answers the question the card asks. The base's output would be a
second transcript to screen, store, and keep apart from the candidate's, and a
person who wants it can run the command on the base.

## Why the Card Names No Cause

A base failure on one host fits a broken host and a broken default branch
equally well. The card names both and says Freeside can't tell which.

## What the Refute-First Review Found

A reviewer with no knowledge of the reasoning read the change before it was
committed and tried to refute it. Nothing it found blocked the change.

- **Confirmed and fixed: the README's account of handoff blocks was stale.**
  It listed every case that blocks instead of remediating, without this one.
- **Allowed: a dropped connection to a named host reads as "missing".** A
  candidate check that loses its connection is retried on the next pass; a
  base run isn't, because the verdict it explains is already decided. At a
  handoff the remediation then starts, as it did before this change. The
  place stays held until the base run's end is proven.
- **Allowed: the handoff block's reason text still says to start a new run**,
  which fails the same way while the tip is broken. The attachment says what
  happened; the reason is a contract string outside #4713.
- **Disproved: the comparison can reach the verdict or the gate.** It runs
  after the evidence is built, and a test compares the stored checkpoint byte
  for byte across all three outcomes.
- **Disproved: a shutdown is stored as "missing".** The context is done before
  the cordon detaches, so the verification returns an error and runs again.
- **Disproved: a restart can leave a place held or freed wrongly.** Both the
  settling and the release walk the candidate's and the base's run names.

## Revisit When

- Cards often show a failure on the base: running the base on a second host
  would separate a broken host from a broken default branch.
- The extra run holds places long enough to delay other launches.
