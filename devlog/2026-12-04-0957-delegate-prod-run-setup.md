# A Delegated Proof Session Sets Up, Submits, and Watches Its Run (Plan Revision 147)

Chose to widen the one-run `prod` delegation to the commands that set up,
submit, watch, and restore a proof run over having the owner paste those
commands at set points during the run, because they need no judgment and
the owner had already decided agents should run them.

Decider: the owner, 2026-12-04, in the `Plan #3475` session, on the
owner's 2026-12-03 answers in
[`2026-12-03-1119-proof-substitution-answers.md`](2026-12-03-1119-proof-substitution-answers.md)
(Who Acts). Work unit: #4040.

## Evidence

On 2026-12-03 the owner decided that agents run every `settings`,
`execution-host-count`, `set-pool-limit`, and `execution-host` command, the
restarts, the submissions, and the watching for #3475 and #3876. Plan
revision 139's delegation was a closed list of lifecycle commands, and
"no other command against `prod`'s database" was on it, so planning #3475
found the two in conflict on 2026-12-04. The same commands recur in #3876
and #3634.

## Decision

- **The closed list grows; its shape stays.** Against `prod`'s database it
  adds `settings set` and `settings set -clear` for the sections the
  proof's contract names, `execution-host-count set` and `clear`,
  `set-pool-limit`, `submit` of a new task for the issues the owner or the
  contract names, and the read-only `settings show`, `inspect`, `auth
  list`, and `execution-host list`. The grant is still one run long, in the
  owner's own words in that run's session, enforced by the owner's harness
  permission rules, and closed.
- **Record, then restore.** Before its first change to a settings section,
  a host's count, or a pool's limits, the session records the current
  value. At close-out it restores each one unless the proof's contract says
  to keep the new value, and reports any value it couldn't restore. A
  run's setup should not silently become `prod`'s standing configuration.
- **`execution-host list` joins; the other `execution-host` verbs
  don't.** The owner's 2026-12-03 answer named every `execution-host`
  command, but `add` and `remove` add or drop a host the daemon trusts,
  which is authority, not run setup, and `public-key` prints the
  daemon's own key, writing one under its state directory when none
  exists, which setup doesn't need. `list` is the only read of a host's
  id and its count override, which `execution-host-count` needs.
- **`settings import` and four `submit` flags stay out.** Import
  rewrites the records from a file in one step, and `-replace` abandons
  another task; neither is setup a proof needs. A `submit
  -retry-submission-id` replays a saved submission's inputs, `-replace`
  included, without the flag in its text, so it stays out too. So do
  `-task-line`, since choosing a task line chooses which credential runs
  and Section 5.4 keeps that with the operator, and `-attach`, which
  copies any file the session can read onto a task agents read.
- **A recipe approval through `settings` stays the owner's.** A `settings
  set` of a project's `approved_recipe` or `recipe_binding` approves a
  recipe by digest, as `freesided onboard` does for a project that runs
  cordoned only, and the store checks only the value's shape. The
  onboarding approval was already the owner's, so the rule names these
  sections rather than trusting the contract to leave them out.
- **The grant's phrase changes** from `Delegate prod lifecycle for this
  run` to `Delegate prod lifecycle and run setup for this run`, so a phrase
  an owner learned under revision 139 doesn't silently grant the wider list.
- **The session checks what a permission rule can't.** `settings set
  -value` and `submit` carry free-form arguments, so a rule matching their
  text can't tell a named section or issue from another. The exit-run skill
  asks the owner to pin `-section` to the contract's sections and to refuse
  any flag the submit row doesn't name, and the session checks the
  contract itself, as it already does for the installer's commit.

Rejected: the owner pasting the commands at set points during the run.
It keeps the owner at the keyboard for steps that need no judgment, which
the 2026-12-03 answers set out to end.

Revisit when `prod` carries real work (Stage 1 of tracker #3201), or when a
restore fails in a run.
