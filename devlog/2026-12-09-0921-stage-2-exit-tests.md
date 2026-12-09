# Stage 2's Exit Says Which Clauses Automated Tests Show

## Bottom Line

Plan revision 149 rewrites Stage 2's exit (`docs/plan.md` §11, One Daemon
for Every Project, in Three Stages) for the substitutions the owner
accepted on 2026-12-03, and records the owner's 2026-12-09 answer that
Stage 2 counts five resource limits. Earlier notes:
`devlog/2026-11-29-2145-live-step-classification.md` proposed the
substitutions and `devlog/2026-12-03-1119-proof-substitution-answers.md`
records the acceptance; this note doesn't repeat them.

## The Five Limits

The owner answered on 2026-12-09, in the plan-and-handle session that ran
#3874: the resource limits number five, and the fifth is the cordoned
count on each host. This note is the only durable record of that answer.

- Plan §5.4 already listed five, and Stage 2's text already said five, so
  the plan's wording didn't change.
- #3216's step 5 and clause 9, and #3201's Exit bullet 5, said four.
  Chose to correct them to five without waiting for the plan merge, since
  the plan already said five and the correction changes no exit.

## How the Exit Splits

Chose three groups, following revision 140's wording for Stage 1, over
moving every substituted clause out of the live run at once:

- **Live:** two projects on different images in flight at once, and the
  only waits observed. No test can show that nothing else made a task wait
  on the installed daemon.
- **Live until a test merges:** overlapping verifications (#3871) and
  per-project readiness (#3878). A live run can still show both, so the
  exit holds whichever merges first, and neither unit blocks #3216.
- **Tests only:** stalled GitHub, research, and provider calls (#3873,
  #3872). #3875 closed as not planned, so nothing stalls one project's
  calls on a running daemon, and these clauses have no live form.

The plan names no test or unit; the revision entry does, as revision 140
did.

## What Stays as It Was

- **S5 (#3216 clause 8)** changes no plan exit and already carries its
  `Replaced by:` line, so this revision leaves it alone.
- **The forge records for S1 to S4** wait for the merge, under
  `docs/coordination.md` (Replacing a Clause): #3216's `Replaced by:`
  lines on clauses 4 to 7, and #3201's Exit bullets 4 and 5, are applied
  by the session that records the merge.

## Revisit When

- The owner reopens #3875, declines a substitution, or changes the limit
  count.
- A substitute's Acceptance narrows below what the exit says its test
  shows.
