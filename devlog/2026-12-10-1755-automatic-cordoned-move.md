# Move A Project To Cordoned Mode By Itself Once Its Launches Are Proved

Chose to have the daemon move a project to cordoned mode by itself, as a
durable record written once every cordoned launch the project needs has
passed conformance, over an operator command, setting, or approval card,
because the owner decided on 2026-12-10, in #4423's contract, that the move
needs no operator action and has no undo. The operator's way to keep work in
wards stays ward mode, for a project or a task. The owner wrote the contract
and plan; the agent implemented them and made the choices below where the
plan left them open.

## The Record Is Its Own Table

The execution-mode setting can't hold the move: an unset mode already
means cordoned writers with every other role warded. So an add-only
migration adds `project_cordoned_modes`, one row per project holding
either the move's time or what the move still waits on, never both. The
store's upsert updates a row only while it has no move time, so no later
write, the evaluator's own included, can undo a move. `inspect modes`
reads the same row.

## Every Unproved Condition Is A Wait

The evaluator counts any error from the class proof, a role check, the
reviewer's coverage check, or the recipe read as a wait, and moves only
when none is left. It doesn't tell a refusal from a transient read
failure, because a move is permanent and a missed minute costs nothing:
the next evaluation retries. Unlike the start-time writer check, it also
waits on a generation the credential-integrity check marked: the role
check stops at the mark before it reads the launch's conformance row, so
ignoring the mark would move a project whose launch was never checked.

The reviewer waits unless its line routes to Claude, the only adapter with
a cordoned review launch (#4422). The shadow reviewer isn't checked,
because the contract gives it its own hold after the move. For a project
with an image, the recipe at the base's tip must be the approved recipe
with no `history` command (#4003). The answer, a mismatch included, is
kept per tip commit and approved digest, so a waiting project reads the
tip's ref every minute but fetches only when the tip or the approval
changes; only a failed read is retried at once.

The class check behind the move counts only an unattended daemon's proof.
An attended daemon admits cordoned launches without a recorded proof of
the class, and a move it recorded would outlive it into an unattended run
that refuses them.

## A Task Keeps The Mix It Started Under

The plan kept a task on today's mix only when its specifier had run in the
ward. The contract says the move applies to tasks first admitted after it.
A task admitted before the move with no specifier admission, such as an
adopted hand-back, would otherwise switch its review class and
verification route mid-run. So a task's own "moved" answer is false when
any of its admissions predates the move's time, as well as when its
specifier ran warded outside ward mode. Admission times and the move time
both come from the daemon's clock.

## Refute-First Findings

- **Confirmed and fixed: the recipe answer outlived the tip.** Keyed by
  the approved digest alone, a matching read stayed cached after the base
  moved to an unapproved recipe, so a later evaluation whose roles had
  since been proved could move the project. The key now includes the tip.
- **Confirmed and fixed: a marked generation skipped the role's proof.**
  See Every Unproved Condition Is A Wait.
- **Confirmed and fixed: `inspect modes` showed a stale wait.** A project
  switched to ward mode kept its last `waiting_on`; the read now shows it
  only while the project's mode is cordoned.
- **Confirmed and fixed: an attended daemon could move a project with no
  class proof.** The class check returns early outside unattended mode,
  and `-operating-mode` defaults to attended; the move's check now
  refuses an attended daemon's proof.
- **Confirmed and fixed: a waiting recipe was fetched every minute.** A
  mismatch is now kept per tip and approval like a match.
- **Allowed: a writer admitted while the move commits.** A task with no
  specifier whose first writer is admitted between the move's time and
  its commit takes the moved review and verification route. Its writer is
  cordoned either way and the moved route admits only proved launches, so
  no ward starts or is skipped wrongly; the specifier case of the same
  race keeps the mix through the specifier clause.
- **Declined: a warning each minute for a no-image project set to ward.**
  The settings resolve to an error that admission refuses too; a loud log
  for a misconfigured project is the intended failure.
- **Declined: a project onboarded at runtime waits for a restart.** The
  served set is fixed at composition for the driver and every project
  loop, so such a project runs no task before a restart either.
- **Declined: refused settings stop evaluation without a log.** A
  project whose settings the gate refuses can't run anyway, and the
  evaluator retries it each minute; a log there would repeat each minute.
- **Gap, stated in the PR: the stored-record end-to-end starts at
  verification.** The specifier's cordoned admission in a moved project is
  pinned by #4419's test with "moved" set on the authority, and the
  stored record reaches the same answer through `StoredProjectAuthority`.

## Revisit When

A cordoned Codex review lands (#4422), or Freeside's own recipe drops its
`history` commands (#4003): either changes which projects can move, not
how the move is made.
