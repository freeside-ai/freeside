# Each Proof Clause Says Why It Needs a Live Run

The owner adopted on 2026-11-29 (#3846) that a proof unit isn't ready until
every Acceptance clause says why a live run is the cheapest thing that shows
its claim, what the host must have, and who acts. The rule is in
`docs/coordination.md` (Proof Units), the planning and exit-run skills cite
it, and `scripts/check-proof-clauses.py` checks that the fields are there.

Nothing asked the question before. #3755 asked it after the fact for two
proofs and found that most of their steps can leave the live run once six
small units land (`devlog/2026-11-28-1153-proof-step-classification.md`).

The owner had asked three reviewers (GPT 6.2 Astra, Gemini 4 Neon, and
Claude Opus 5.5) how proofs should change so that the owner takes part only
where their judgment, authority, or devices are needed. Of ten changes
scored blind, twice by each, this one scored highest (mean 8.85 of 10), and
all six scorings put it first.

## The Run's Defaults Reverse

- **The specification gate was on unless the contract said otherwise. It is
  now off unless a clause tests it.** With it off, policy accepts the
  specification and implementation starts with nobody in between. Most
  proofs claim nothing about that card, so the old default cost an owner
  turn on every run and evidenced no clause. The fixture pass already ran
  with it off.
- **The devices were the Mac and the iPhone on every run. They are now the
  ones a clause's `Actor:` line names,** which can be none. The Mac still
  comes in for a retained root's health item that only a client action
  closes, and for client-target mode's composer row.
- **The go-ahead message states both,** with the clause behind each, so the
  owner can correct either before any spend.
- **The visibility seed is the exception.** Its own policy file keeps the
  gate on in every run, because an accepted seed would run to
  implementation.
- **Client-target mode's setting is the operator's file,** so the run reads
  it and reports a difference at the go-ahead, and never edits it.

## Rejected

- **Keep the gate on by default, and let a clause turn it off.** A clause
  has no reason to mention a gate it doesn't test, so silence would keep
  asking the owner.
- **A check that judges whether a field is right.** Whether a test shows a
  claim is a judgment a script can't make, and one that tried would be
  trusted for it. The check sees only that the fields are there.

## Two Risks the Panel Named

- **The fields become boilerplate.** `Why live:` must name each cheaper
  option considered, a `Host:` precondition counts only with its evidence,
  and the planner or owner who reads the proof still has to believe them.
  The check can't hold this, and the measure below is what would show it.
- **A live check that mattered is classified away.** An agent only proposes
  a substitute, the owner accepts each one, and the clause stays live until
  the substitute has merged and its evidence exists. The exit run checks
  that merge itself when it derives its contract.

## The Measure

Live clauses per proof, and the share of clauses whose actor is the owner.
The check's `summary:` line gives the counts, and each run's record on its
tracker carries them, so later proofs can be compared with earlier ones.

## What This Does to the Open Proofs

None of the six open proofs (#3208, #3111, #3216, #3417, #3475, #3634)
carries the fields, so an exit run on any of them stops at the clause check
until its body does. That stop is the rule working. #3848 adds the fields to
#3216, #3417, #3475, and #3634; #3208 and #3111 get theirs through their own
`Plan`, and their steps stay live until their substitutes merge.

Revisit when proofs written under this rule don't get shorter or ask the
owner for less, when their `Why live:` lines repeat one another's wording,
or when a run finds a defect that a replaced clause would have caught.
