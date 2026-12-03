# The Owner's Answers on #3848's Substitutions and Proof Run Order

## Bottom Line

On 2026-12-03 the owner accepted all five substitutions that
`devlog/2026-11-29-2145-live-step-classification.md` proposed for #3216,
answered parts of three of its six questions, and set the order of the
live runs. The owner answered in a working session, not on PR #3882, which
merged with no answer recorded; this note is the only record of the
answers, since the earlier note froze with its PR.

- **S1 to S5 accepted.** #3216's clauses 4 to 8 are to be shown by #3871,
  #3878, #3873, and #3872 instead of a live run on `prod`.
- **#3875 closes as not planned, and #3216 drops its edge.** Accepting S3
  and S4 removes the need for a runtime stall, as #3875's own Objective
  says; a not-planned issue never merges, so the edge would block #3216
  for good.
- **#3208 gates three proofs.** #3216, #3475, and #3634 each start after
  #3208, since each needs an executing `prod` serving Freeside.
- **Run order:** #3208, then #3475, then #3876 and #3634.
- **Agents run as much of #3475 and #3876 as they can.** The owner acts
  only where nobody else may.

## Substitutions

Chose the substitutes over building #3875 because a runtime stall of one
project's calls means new code in the token-bearing GitHub, git, and
research transports (Tier A paths: `internal/publish/`,
`internal/gitrun/runner.go`, `internal/specify/fetcher.go`), and, for
provider calls, egress control over writers that call the provider from
inside their ward or cordon, all to stage one proof. What the live run stops
showing is listed per substitution in the earlier note.

How each acceptance is recorded follows `docs/coordination.md` (Replacing a
Clause):

- **S5 (clause 8) is marked now.** It changes no tracker Exit bullet and no
  plan exit, so #3216's clause 8 gets `Replaced by: #3872 once merged`.
- **S1 to S4 (clauses 4 to 7) wait for #3874.** They change plan §11's
  Stage 2 exit sentence, so their `Replaced by:` lines and the edits to
  #3201's Exit bullets 4 and 5 wait for that plan change to merge.
- **#3216 starts after #3872, #3873, and #3874.** With #3875 closed, nothing
  can stall one project's calls on a running daemon, so clauses 6 and 7 can
  only be shown through their substitutes. #3871 and #3878 aren't
  prerequisites: clauses 4 and 5 can still run live if they haven't merged.
  #3874 must also settle whether the resource limits number four or five,
  so #3216 waits on that owner answer too.
- **The substitutes start later, as one batch.** The owner holds the start
  of #3871, #3872, #3873, #3874, and #3878; #3208 is the binding blocker
  now.

## Answers to the Earlier Questions

- **The proofs and #3208:** yes for #3216, #3475, and #3634. #3417 is left
  out until its instance is settled.
- **The writer class for #3475:** set Freeside's `writer_class` to
  `cordoned_host_process` just before the run and restore it after, with the
  host count and the usage pool's launch limit. The question also covered
  #3634, which isn't answered.
- **#3876:** the mini's root install belongs in the fleet repository, under
  the owner's authority.
- **Still open:** four resource limits or five, #3418's fence, which
  instance #3417 runs on, and #3634's writer class.

## Run Order

Chose #3208, then #3475, then #3876 and #3634, over running them as each
becomes possible:

- Each needs `prod` serving on a current build, which #3208's run
  establishes.
- Moving Freeside's writers to the cordon for #3475 while #3208 runs would
  change the conditions #3208 proves.
- The mini's launcher must match `prod`'s build, or the host reads
  `other_build` and takes no launch; set it up once `prod` is current.

No `starts-after` records #3475 before #3876 or #3634: no code or setup of
one is written against the other's result. The order stays the owner's, kept
by when the owner starts each, which every one of them needs as owner-run
work.

## Who Acts

The owner asked that agents handle as many steps of #3475 and #3876 as
possible. The owner acts only for:

- The go-ahead to change and restart `prod`, and to submit real issues.
- Secrets: the mini's administrator password, given through a secret
  prompt rather than typed by the owner at the mini.
- The console on the mini: granting Screen Recording and Accessibility,
  and keeping the run account logged in.
- Judgment: the cards the runs raise, which issues to run, and the results.

An agent does the rest: computing the agent CLI's digest, every `settings`,
`execution-host-count`, `set-pool-limit`, and `execution-host` command, the
restarts, the submissions, watching memory and the launch count, the
fleet-side install, the key install, and the records and filed findings.

## Revisit

- #3874 is declined or changes what Stage 2's exit claims.
- An agent can't perform a step listed above for it; that step's owner
  share is then recorded on its proof.
