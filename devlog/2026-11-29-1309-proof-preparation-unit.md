# A Proof Is Prepared Before the Owner Is Booked

Work unit: #3847, adopted by the owner on 2026-11-29 from a three-member
review panel's ranking (the issue's Background has the scores). Scope: the
exit-run and plan-wave skills, `docs/coordination.md`,
`docs/production-walkthrough.md`, `scripts/read-host.py` and its test, and
one comment in `scripts/exit-root.sh`.

## Bottom Line

Each proof is two units: a preparation unit that an agent runs alone, and
the proof, which keeps only what needs the owner. The exit-run skill sends
the owner nothing about a proof until a ready record exists that is current
for the build the run will use.

**What this changes.** The real-configuration rehearsal ran after the
owner's go-ahead (#3753). It now runs before it, so the go-ahead no longer
authorizes its spend. The `Budget:` line does: a count of rehearsal
attempts the owner sets when the proof is scheduled.

## Decisions From Planning

- **The unit closes when its ready record is posted, and the proof names it
  in a note section.** Rejected: a `starts-after` line from the proof to
  its preparation. A merged prerequisite is never undone, but a ready
  record lapses and is redone. The line would read as satisfied after a
  lapse, so the gate reads the record instead.
- **It runs on a host that has the `container` CLI and an exit-root machine
  file.** Its Acceptance lists both in `read-host.py`'s terms, and the
  session checks them before claiming. Rejected: starting anywhere and
  finding the gap mid-run.
- **Headroom is a script report plus a stated rule.** `read-host.py` prints
  three `sysctl` facts; the skill compares them with a figure the
  walkthrough derives. Rejected: a check done by hand, which reads
  different numbers each time and leaves nothing to record.
- **`macos_host` recipe commands run directly on the host, outside the
  slot, and the record says so; history commands are listed as not
  covered.** Rejected: a new daemon command that runs a recipe command in a
  slot outside a task. It would be new Tier A surface for a screen that
  onboarding and the run's own verification repeat.
- **A proof with no preparation unit gets the same steps from its own
  exit-run session.** The six open proofs have none. Rejected: exempting
  them, which would keep booking the owner first on exactly the proofs that
  run next.
- **A record is current by digest.** It carries the template and
  machine-file digests, the lineup, and the build SHA, which
  `scripts/runtime-diff.sh` can carry forward. Rejected: a session judging
  from memory that nothing changed. A moved base ref in the managed project
  doesn't lapse it, because onboarding's recipe proof checks the new tip.

## Decisions From Implementation

The contract left these open. The owner can veto any of them in review.

- **The unit names its target, and preparation writes the real run's
  template when none exists.** `exit-root.sh --rehearse` refuses a template
  without the target's files. Rejected: rehearsing with placeholder files,
  whose digest would lapse the record on every run.
- **Each project of a proof is rehearsed on its own template**, and each
  rehearsal is an attempt. Rehearsing one project would open the gate with
  the other's recipe never run.
- **An in-run fix is exempt from the gate**, its build and the image pins
  it changes in the machine file, as it is from a new fixture pass, whose
  rule the contract says the record follows. Rejected: lapsing on it, which
  would stop a live run at every fix.
- **The gate's last check is before the first submit on the real run's
  root.** The root is rendered by then, so a later edit of a file that every
  proof on the host shares can't change it. Rejected: checking to the end,
  which would strand a paid run and its open pull request.
- **A unit that stopped refuses a new claim** while its budget is spent or
  its ask is unanswered. A stopped unit stays listed in an active wave, so
  scheduling would otherwise hand it to the next session.
- **Preparation runs the clause check of #3846, and a refusal is a stop.**
  An exit run stops on one too, so a record made over it would book the
  owner for nothing. The preparation unit itself is not a proof unit and
  carries no clause fields.
- **A lapse found after the hand-over stops the run**, and only the Hand
  Back To `prod` list still goes out. Rejected: withholding that list too,
  which would leave `prod` paused with nobody told.
- **The template digest covers a base pass too**, because `exit-root.sh`
  merges the pass that `pass.json` names.
- **The headroom figure is 5888 MiB**: the builder, the registry, and one
  proof container at once, each with its 256 MiB of overhead. The
  rehearsal's builder doesn't set `ManageBuilder`, so the runtime picks the
  builder VM's size and no source line names it. `BuilderSize` stands in
  for it, and a larger running builder adds the difference.
- **A host stays short of memory** when the check still fails 30 minutes
  after it first failed. Until then the session reads again between other
  work.
- **A proof with no unit has a budget of one attempt per project** unless
  the owner's word that started the run names a count; a later word starts a
  new count. Rejected: no bound, since nothing else in that session limits
  the spend before the go-ahead.
- **Attempts are counted from roots as well as records.** Each rehearsal
  root is named `prep-<issue>-<k>`, so an interrupted attempt that recorded
  nothing still counts on that host.
- **The claim names a branch that is never created**, since no pull request
  takes the lease over, and the closing or stop comment carries the release
  lines. Rejected: a claim with no branch, which `trackercollect` can't
  parse.
- **A `macos_host` command runs with the slot's environment, not the
  session's**, so it inherits none of the session's variables and fails
  outside the slot for fewer reasons that aren't findings.
- **A private repository's rehearsal may stop at the builder's anonymous
  404**, confirmed by a visibility check. The image, its recipe commands,
  and the lineup probe are then not covered.
  Rejected: treating that stop as a failure, which would leave a private
  project with no way to a ready record.
- **An exit run whose tracker has no proof issue follows the same gate**,
  with its record on the tracker. The mid-wave rehearsal doesn't: it takes
  the App lock and has no real configuration.

## Limits

`review-wave` stops unless every unit in the flat list is closed by a merged
pull request, and a preparation unit never is. That skill is outside #3847's
declared paths, so a follow-up issue carries the fix, which has to land
before a wave that has a preparation unit reaches its review.

The rehearsal stops before onboarding's review and approval, `prelaunch`,
and the submit, so a defect there still surfaces with the owner present.
The headroom check is one reading and reserves nothing: an executing `prod`
can launch after it. This unit ran no preparation; the first real one
belongs to a later unit, and #3786 covers the first real runs of the
rehearsal and the host report.
