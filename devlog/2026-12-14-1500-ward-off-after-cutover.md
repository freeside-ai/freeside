# The Ward Is Off Once Every Project Has Moved

Work unit: #4722. The owner decided on 2026-12-14, in chat, that a daemon
start must not wait on ward checks once no project uses an image. Planning
wrote the rule into the issue, and this note records why it has that shape.

## Decision

The ward is off when no served project has a project image and every served
project's authority reads `MovedToCordoned`. A refused or failed read counts
as in use. The daemon decides at start and at each scheduled pass. A running
daemon that finds the ward off retires every ward proof and stays off until it
restarts.

- **Chose "moved" over "no image" alone**, because a project with no image
  still runs its specifier and reviews in the ward until its move is recorded.
  Skipping the proof on "no image" would hold that specifier for good.
- **Chose admission's own authority source over a separate read**, so the rule
  and admission can't disagree about a project. Settings that give a moved
  project an image again count as in use too, because admission reads those
  settings at once while the served project changes only at a restart.
- **Chose to retire the proofs and stay off over deciding afresh each pass.**
  A proof nobody renews would otherwise go stale while still admitting work.
  Turning the ward back on in a running daemon would need a full pass in the
  middle of serving. A restart already does that at a safe point.
- **Chose every project served since start over those served now.** A disabled
  project's tasks can still be running, and "off" can't be taken back. This
  holds within one daemon lifetime: a restart counts only what it serves, as
  the rule says, so warded work left by a project disabled before it is held.

## Effects Outside The Proof

Three things depended on the ward proof running, so they changed with it:

- **The drain lift.** The lift sat inside the ward proof. With the ward off it
  runs at the same point on its own, so it still comes before the start's first
  launch. A same-build restart under its own drain now starts and stays
  drained, because only the ward proofs wait for the drain.
- **The writer-role check.** It read the warded adapter row, which nothing
  writes once the ward is off, so it would have held every admission. It reads
  the cordoned rows instead.
- **The doctor.** An empty tracked set files a blocking item. The daemon now
  tells the doctor that the ward isn't in use. An empty set without that
  statement stays unhealthy.

A fourth effect came up during implementation. A held cordoned adapter proof
was retried on a scheduled pass only after a ward image was proved again.
With no ward image that retry would never have come, so a scheduled pass with
the ward off runs it directly.

## Why An Unproved Ward Is Safe

The ward backend declares only what a proof published. A start with the ward
off restores and runs none, so a warded writer or specifier is refused as
unproved, and no code path proves the ward for it. The cost is that a task
admitted before its project's move is held for good. The cutover (#4617)
finishes or stops those tasks first.

## Adversarial Review

A self-review and one fresh-context reviewer tried to find a path that starts
a ward check with the ward off, or skips one with it in use.

- **Confirmed and fixed:** an image project found unusable inside the ward
  proof, after the first decision, was left out of the start but still counted,
  so every scheduled pass would have proved the ward again until a restart. The
  rule now counts what the start ends up serving.
- **Disproved: a queued pass proves the ward after it turns off.** Passes and
  the decision share one lock, and a pass checks again once it holds it.
- **Disproved: a failed retire leaves the ward declared.** Retiring unpublishes
  the proof before it writes the record, and the next pass retries the write.
- **Disproved: a project in ward mode with a recipe binding reads as moved.**
  The settings check refuses that pair, and a refused read counts as in use.
- **Allowed:** a held cordoned adapter proof can now run on a scheduled pass
  under an update drain. The scheduled cordon proofs already do.

Revisit when the ward wiring is deleted (#4629, #4631); the rule goes with it.
