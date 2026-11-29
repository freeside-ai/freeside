# The Unit Size Budget Is Retired

The owner chose on 2026-11-29 to drop size as a reason to split a unit, over
keeping the 1,500-line budget or raising it to 2,000. A unit now stays whole
unless its parts need different correctness or safety treatment, one must
merge before work outside the unit can start, someone would use one alone,
or they can be built in parallel (`docs/coordination.md`, Splitting a Unit).

This replaces the budget, estimate, amplifier, and checkpoint rules of
`devlog/2026-08-18-0818-unit-size-budget.md`,
`devlog/2026-10-05-1014-unit-sizing-revision.md`, and
`devlog/2026-11-07-1006-unit-size-budget-1500.md`, and the size step of
`devlog/2026-10-21-2333-plan-wave-from-code.md`. The October note's rule
that a contract unit may carry its first behavioral consumer stays.

## Changed Assumption: Large Units Land Worse

The 11-07 note rejected dropping the budget because landing failures ran
higher above 1,500 lines, and the split seams and amplifiers helped at
planning. Neither has held up. The owner kept overriding the splits planning
proposed, and those units landed cleanly.

- **Overrides:** 11 issues record an owner decision from 11-15 to 11-29 to
  keep a unit whole over a size split (#988, #2082, #2083, #2338, #3198,
  #3205, #3211, #3241, #3414, #3598, #3627). Eight had merged when counted
  on the morning of 11-29. Another eight merged whole after a proposal,
  with no recorded decline found (PRs #3228, #3534, #3540, #3554, #3569,
  #3661, #3704, #3712). The owner applied four splits (#3149, #3215, #3218,
  #3266).
- **Outcome:** those 16 whole PRs had a median of about 3,300 authored
  lines. One was handed back (#3661, a rebase conflict), and none had a red
  head before its merged one. At 1,500 lines each they would have been about
  42 PRs.
- **The owner's own line:** for #988 on 11-26, "split for correctness, don't
  split the size one."

All 270 PRs merged 2026-11-15 to the morning of 11-29, authored lines
counted about as Unit Sizing did:

| Authored lines | PRs | Handed back | Red head | Median claim to PR | Median landing |
| -------------- | --- | ----------- | -------- | ------------------ | -------------- |
| under 1,500    | 210 | 15 (7%)     | 7 (3%)   | 0.6 h              | 11 min         |
| 1,500 to 3,000 | 39  | 2 (5%)      | 2 (5%)   | 1.6 h              | 12 min         |
| over 3,000     | 21  | 1 (5%)      | 2 (10%)  | 2.2 h              | 11 min         |

- **Landing takes about as long at any size.** "Landing" is the gap since
  the previous merge, for the 188 PRs already approved by then. Landing is
  one PR at a time, so each extra PR adds a slot.
- **Implementation grows slowly with size.** Over 245 PRs with a claim,
  doubling the lines goes with about 30% more claim-to-PR time, so two
  1,500-line units built one after the other take about 2.6 hours against
  1.7 for one 3,000-line unit.
- **Review rounds grow with size, but far less than in proportion.** PR
  bodies state a mean of 1.2 rounds under 1,500 lines and 1.4 above, among
  the 149 that state any. Transcripts show more rounds than bodies do (#3812
  states one and had seven), and cover only 51 of the 270 PRs.

## Rejected

- **Keep 1,500.** Its landing-failure evidence didn't repeat.
- **Raise it to 2,000,** which the 11-07 note's revisit condition pointed
  to. The band above 2,000 lines shows no rise either: 3 of 38 handed back
  (8%) against 15 of 232 below (6%).
- **Keep the estimates without the budget.** With no figure to read them
  against, an estimate and its recorded actual decide nothing. #2755, which
  broke the landing measures down by size to recalibrate the budget, has no
  use left.
- **Keep the seams as defaults.** Persistence first, happy path then
  hardening, and daemon then app split by layer, which makes `starts-after`
  chains that can't run in parallel and wait for approval at every link. A
  layer is split only when one of the four reasons separates it.
- **Keep the pickup hold on a proposed split.** It made a proposal block
  work until the owner overrode it. A proposal now holds nothing. A part
  that has to land first is a `starts-after` edge once the split is applied.
  Until then pickup isn't blocked, but an implementation whose plan proposes
  a contract, order, correctness, or safety split asks the owner before
  building across it, unless the owner already said to keep the unit whole.

## Unchanged

The contract-first default, its first-consumer exception, the stop on work
outside the acceptance criteria, and the reading rules for regenerated and
mechanical changes. The last two were stated only in Unit Sizing, so they
move rather than go.

## Limits of the Evidence

- **Not controlled.** Small PRs are often different work, and many of their
  hand-backs came from one run of CI and test changes. The owner also chose
  which units to keep whole.
- **Red heads rise with size per PR,** 4 of 60 at 1,500 lines and up against
  7 of 210. That is too few to separate from chance.
- **Escaped defects are unproven.** The only check was later fix PRs that
  cite an earlier one, too crude to settle it. The owner's review effort
  leaves no forge trace.
- **Parallel halves can finish sooner** (about 1.3 hours against 1.7 by the
  same fit), which is why parallel work stays a reason to split.
- **One-off.** Claim-to-PR is wall time. The line counts approximate the
  regenerated exclusions, and the script wasn't kept.

Revisit when large PRs are visibly sent back, handed back, or followed by
fixes more often than small ones, or when the owner finds them too large to
review.
