# The Operator May Watch a Running Reviewer

Plan revision 152 lets the operator watch a running reviewer, the routed
reviewer or the shadow reviewer, under the same five conditions revision 132
set for a writer: read-only, the daemon pulls, scanned before display,
grants nothing, and labeled unverified and inert. Chose that over leaving
reviewers unread while they run, because the owner decided on 2026-12-08
that having no live view outside implementation is a problem, and a review
can run long with nothing to show. Discussion replies and every other
judgment call stay unread while they run. #4398 builds the view; #4411
carried this revision.

## How a Reviewer Differs From a Writer

Revision 132's argument
([note](2026-11-19-1526-live-writer-view.md)) leans on two facts that hold
less firmly for a reviewer.

1. **The writer's transcript is out of the agent's reach by path.** It sits
   in a root-only directory the agent can't open, and the agent writes it
   only through the descriptors it was started with. A reviewer has no such
   directory. Checked at `a48803495`: each of the three review commands
   (`codexReviewCommand`, `claudeReviewCommand`, and
   `antigravityReviewCommand` in `daemon/internal/ward/`) creates the output
   directory from the same shell that then starts the CLI, with no change
   of owner or mode and no privilege drop, and the CLI's tools run as the
   same user. So the reviewer can reach its own output by path. The
   harnesses' own limits don't change that. Codex runs in its read-only
   sandbox. Claude's `--allowedTools Read Grep Glob` only pre-approves
   those tools, beside `--dangerously-skip-permissions`, so the CLI still
   offers Bash and Write
   ([2026-09-30 note](2026-09-30-1020-claude-web-tools-under-provider-only.md)).
   Antigravity denies `write_file` but allows `git`. A Claude or
   Antigravity reviewer can run any command as root, and the revision
   doesn't rely on any harness limit.
2. **The writer's run is the only one holding its credential.** A reviewer's
   run holds the review credential too: a Codex sign-in linked into its
   home, a Claude setup token in a file on the snapshot volume that the
   launch reads into the CLI's environment and that stays readable for the
   whole run, or an Antigravity home mounted read-only. Any of them can
   reach the output if the CLI or a tool prints it.

So the reviewer's view rests on the read itself: the daemon's own fixed
read, at a place the daemon fixes, of a regular file there, following no
link, treating the bytes as untrusted, and never reading the credential or
the reviewer's home. A link or a replaced file at the fixed place is
refused, not followed. That is what #4398 must show for whatever route it
takes.

The writer's read is not enough as it stands. At `a48803495` it
(`liveTranscriptReadScript` in `daemon/internal/ward/live_transcript.go`)
checks that the last path component isn't a link and is a regular file,
then opens the path. That holds for a root-only directory the agent can't
touch. Where the reviewer can write, it leaves three gaps: a linked parent
directory is followed, a swap between the check and the open is followed,
and a hard link to another file on the same filesystem passes as a regular
file. #4398 has to close them, for example by refusing a link at every
component and checking the file it opened rather than the path it
checked, or the plan's "follows no link" and "never reads the credential"
don't hold. A fourth gap no path check closes: the writer's read runs
`sh`, `tail`, and `head` inside the container, and a reviewer runs as root
on a writable root filesystem, so it can replace those programs (for
example, a Claude reviewer through Bash, or an Antigravity reviewer
through a `git` alias), and the daemon's next read then runs the
reviewer's code. So the
plan now says the pull runs nothing the agent can change, and #4398 must
read from outside the reviewer's container or with a program the reviewer
can't change. The read must also stay off the run's mounted volumes, where
the setup-token file and the Antigravity home sit; collection never reaches
them, assuming the runtime's filesystem export leaves out mounted volumes,
which this unit didn't verify. If these
rules ever fail, the exposure is bounded: the read runs as root, as the
reviewer's tools do (no review image sets a user), so it reaches only what
the reviewer could read and print itself, and the scan still runs.

That bound is why this is a constraint on #4398, not a reason to keep
reviewers unread. For a writer, "follows no link" rests on the
transcript's directory being root-only, so the agent can't place a link in
it. A root preparation step that runs repository code before the privilege
drop could weaken that, as it could the programs the read runs; both are
#4414.

## Who Already Sees a Reviewer's Output

Review collection already reads the same place after the reviewer ends,
for every provider, Antigravity included
(`readCodexReviewOutput` in `daemon/internal/ward/codex_review_collection.go`
exports the stopped container's filesystem and extracts the fixed events,
result, and status files as regular files). The view reads no new source.

Whether a client already sees those bytes depends on the run, which is why
the plan states the reviewer's residual directly and doesn't argue that the
view only shows them sooner:

- **A routed reviewer whose output is kept.** `CodexReviewCollection.retained()`
  copies the events, result, and status into the review outcome, and
  `GET /runs/{run_id}/review/{round}/evidence`
  (`daemon/internal/signet/review_evidence.go`) serves them to paired
  clients, which show them as raw retained output. No credential scan runs
  on that path (#4412). For this run the view shows the same bytes sooner.
- **A routed reviewer whose output isn't kept.** A canceled review, one
  lost to a daemon restart, and one whose events pass the size bound or
  whose status file is missing keep no collection
  (`codex_review_source.go`, `codex_review_collection.go`). No client would
  otherwise see that output.
- **A shadow reviewer.** Its output is kept, but only the routed review gate
  writes a review request (`PutReviewRequest` in
  `daemon/internal/engine/production_review_gate.go`), so the evidence route
  never serves a shadow round. Its findings, raw text included, reach a
  review-dispute card as observation-only claims
  (`shadowReviewFindingClaims` in `daemon/internal/engine/shadow_review.go`);
  its raw output reaches no client.

Showing a shadow reviewer's output to the operator doesn't route it: the
view is never a finding, and nothing reads it back into the run.

## Antigravity

Plan §5.4's invariant says the daemon never reads, refreshes, copies,
stages, or substitutes an Antigravity credential. The reviewer runs in a
container that mounts the CLI's home read-only, and the view reads neither
the home nor the sign-in, only the reviewer's output. The invariant holds. A
sign-in the reviewer prints into its output is agent output: the credential
rules name Google's access- and refresh-token shapes
(`daemon/internal/credentialpattern/credentialpattern.go`), so a plain copy
ends the view, and any other form falls under the residual below. The plan
says so in §5.4 so a reader doesn't see a conflict.

## The Residual

What is new for a reviewer, beside the writer's residual (content the rules
miss is shown while the agent runs, and content shown before a later match
can't be taken back):

- **The review credential can reach the operator's clients.** A reviewer's
  output can carry the credential its run holds, an Antigravity sign-in
  included, in a form the rules miss.
- **Some credentials match no rule at all.** The rules name Anthropic and
  Google token shapes but no OpenAI or Codex shape, so a Codex reviewer that
  prints its sign-in plainly passes the scan. The retained writer transcript
  and the export scan share that gap; the view shows it while the reviewer
  runs, to the operator's own clients, rendered inertly.
- **For some runs the exposure is new.** For a shadow reviewer, and for a
  routed reviewer whose output isn't kept, no client would otherwise see
  the raw output, so what the rules miss is shown for the first time.
- **No later match withholds the kept copy.** For a writer, a match also
  withholds the whole retained transcript. A routed reviewer's kept output
  is served with no credential scan at all, so a match in the view ends the
  view and nothing else. That unscanned copy predates this revision and is
  #4412; the plan names it in §14 beside this residual rather than fixing
  it here, since changing how a reviewer's result is kept is outside #4411.

The owner accepts the residual by merging the revision's pull request; the
pull request quotes it and asks for that acceptance in so many words.

## Scope

- **Covered:** the routed reviewer and the shadow reviewer, each a ward
  role launched from the same review gate. The revision decides the shadow
  reviewer's residual (above); whether #4398 builds that view first or
  later is its call.
- **Not covered:** discussion replies, triage, and every other judgment
  call. Steering stays a writer's: nothing sends input to a running
  reviewer.
- **No runner class or host named.** #4380 (cordoned reviewers) and #4395
  (reviewers on other hosts) are open; the conditions name neither, so the
  text holds whichever lands first.
- **The Claude reviewer prints one document at the end** today, so its
  view shows little until then. Streaming it is #4410, not this revision.

## Refute-First Findings

Recorded per `docs/agent-workflow.md` §refute-first, from five rounds of
fresh-context review, each asked to refute the change against the daemon
code at `a48803495`, and from checks run while writing it. The first round
found:

- **Confirmed and fixed: the first draft said no reviewer copy is kept.**
  The daemon keeps a reviewer's whole output and serves it unscanned
  (above). The plan now says so in §5.7, §5.4's Antigravity passage, and
  §14, and the gap is #4412.
- **Confirmed and recorded for #4398: the writer's read has three gaps
  where the agent can write** (a linked parent, a swap between check and
  open, a hard link), and must stay off mounted volumes. Above.
- **Confirmed and fixed: "the agent's own output only" contradicted
  steering,** which records operator messages in a writer's transcript.
  The condition now says the pull reads one fixed record.
- **Confirmed and fixed: the Claude setup token sits in a file for the
  whole run,** not only in the CLI's environment. Above.
- **Recorded: "follows no link" now binds the writer's view, which checks
  only the last component.** It holds for a writer while the directory
  stays root-only; the fifth round found a root preparation step could
  break that too, so it joins #4414.
- **Declined: the researcher is neither covered nor excluded.** The old
  text was equally silent, and #4411 covers reviewers only. The view stays
  limited to writers and reviewers, so a researcher stays unread.
- **Checked and holding:** each review command creates its output directory
  from the shell that starts the CLI, with no privilege drop; Codex runs
  read-only with its auth file linked into its home; Claude prints one
  document at the end; Antigravity allows `git` and denies `write_file`; collection is shared by all three providers; the
  rules name Anthropic and Google shapes and no OpenAI or Codex shape; the
  plan text names no runner class or host and adds no path, command, type,
  or field name.

A second fresh-context review of the revised change found:

- **Confirmed and fixed: the shadow reviewer's output reaches no client
  today,** so "earlier, not more widely" was false for it. The plan now
  states its residual separately in §5.7 and §14.
- **Confirmed and fixed: an in-container read runs programs a root
  reviewer can replace.** The plan's "daemon pulls" condition now says the
  pull runs nothing the agent can change; the constraint on #4398 is
  above.

A third fresh-context review found:

- **Confirmed and fixed: a routed reviewer's output isn't always kept.**
  Canceled, lost, and oversized reviews keep nothing, so the claim that the
  view only shows kept bytes sooner was false for them too. After two
  rounds of exceptions to that comparison, the plan dropped it and states
  the reviewer's residual directly, naming the runs where it is new.
- **Confirmed and fixed: shadow findings do reach a client,** on a
  review-dispute card; only the raw output doesn't. The plan says "raw
  output", and the note's citation now names the routed review gate as the
  only writer of a review request.
- **Confirmed and fixed: Antigravity's `git` allowance runs any shell
  command through an alias,** which makes the in-container gap easier to
  reach. The conclusion stands.
- **Not verified:** that the runtime's filesystem export leaves out
  mounted volumes. The note says so where it relies on it.

A fourth fresh-context review found no defect in the plan text, and:

- **Confirmed and fixed: the note said Claude's reviewer is held to read
  tools.** `--allowedTools` only pre-approves them. Corrected above; the
  plan relied on no harness limit.
- **Confirmed as a question and filed: the writer's view may not meet "runs
  nothing the agent can change".** The writer's launch runs the project's
  preparation command as root in the workspace before the privilege drop,
  in the container whose `sh`, `tail`, and `head` the read runs. A recipe
  that evaluates repository code could replace them. The condition stays,
  because it is what the view needs; whether the built writer read meets
  it is #4414.
- **Declined for the plan: the §5.4 sentence depends on the export leaving
  out mounted volumes.** It doesn't: the sentence says only that a printed
  sign-in is agent output wherever it shows. Whether today's collection
  copies the mounted home is a question about collection, not this view.
- **Fixed: §11 read as though the reviewer's view is built,** and "one
  fixed record" didn't fit a reviewer's several output files.

A fifth fresh-context review found no blocker, and these, all fixed: the
writer's "follows no link" rests on the same root-only premise #4414
questions, so #4414 now covers path following too; the plan now cites
#4414 beside the built writer view; a note sentence described an
in-container read; and §11 read as though tracker #3461 holds the
reviewer's view.

## Alternatives Rejected

- **Reviewers stay unread while they run.** That is what the plan said
  until now. It leaves the operator a long review with nothing to read,
  which the owner called a problem on 2026-12-08.
- **A separate, weaker set of conditions for reviewers.** A reviewer's run
  holds a credential as a writer's does, and its output is no less
  agent-controlled, so nothing earns a weaker bar. One passage and one list
  keeps the two from drifting.

## Revisit When

#4398 picks a route that reads anything but the fixed output, that
follows a link or a path the reviewer can choose, or that runs a program
the reviewer can change, or the runtime offers no route that avoids all
three, in which case the reviewer's view isn't built; a reviewer gains a way
to take input while it runs; or the review credential takes a shape the
rules can't match and the owner wants the residual closed rather than
accepted.
