# Run A Moved Cordoned Task's Claude Review Under The Cordon

Chose to run the routed and shadow Claude reviews of a task in a project
moved to cordoned execution, whose mode resolves to cordoned, as a review
launch on the daemon host's cordon, over keeping them in the ward, because
the plan's two execution modes put every agent role under the mode with no
mixing (`devlog/2026-12-09-0934-cordon-every-role.md`, #4420). Codex and
Antigravity reviewers have no cordoned launch, so their cordoned reviews are
refused and hold the run. The owner wrote the issue's contract and plan;
the agent implemented them and made the choices below where the plan left
the mechanism open.

## The Floor Is The Read-Only Given Root

A review launch is a fourth cordon kind beside writer, check, and probe. Its
checkout is a copy of the retained review workspace placed at
`given/checkout`, which the rule file already reopens read-only, so the
agent can't write, create, rename, link, or remove anything in it and the
rule file gains no allowance. The instructions are the request's trusted
bytes at `given/CLAUDE.md`, never read from the checkout.

The class's suite proves the refused write, through a stand-in checkout
target. The adapter proof doesn't try a write: it proves what the adapter
controls (instruction delivery, structured output, read tools, and context
severance), and severance is judged from the launch's empty MCP server and
plugin lists, as the writer launch's is.

## The Launch Shares The Warded Launch's Arguments

The cordoned launch passes the warded launch's model, effort, findings
schema, `--no-session-persistence`, `--safe-mode`, and `--allowedTools Read
Grep Glob`, with the token on descriptor 3. Chose stream-json output over
the ward's single JSON result, because the cordon fixes stream-json input,
and the CLI takes both only together; the findings come from the final
result event's structured output through the warded launch's parser.

## One Journal, Two Sources

A cordoned review uses the ward journal's request and outcome rows, with
no intent rows, over a journal of its own, so the engine's review gate,
readiness, and recovery read one record for either class. A dispatcher picks
the warded or cordoned source per invocation from the stored admission's
class, and fails closed: an admission it can't read is a transient
failure, never a warded launch, and the warded source refuses a cordoned
request before it writes anything. Ward recovery skips a cordoned review's
outcome, since only its own source knows whether its run has ended, and an
unreadable request skips that review's recovery instead of guessing its
class. A cordoned start that fails before its run launches for a lasting reason
(a refused admission, a missing token) records a ready failed outcome, so
its place and the run's review wait end with it; a transient failure
records nothing, so the engine's retry relaunches the same review without
spending a round.

## A Third Launch Proved At Start

The start-time adapter proof now runs a review launch as a third entry in
its launch list, beside the writer and specification launches, on the
daemon's host only (the only host a cordoned review runs on), and holds
no place. It keeps the list's rule that each launch records its own row
and recovery record, so a failed review proof costs no other launch its
row. It proves with the implementer's Claude subscription rather than
the reviewer's, because a Codex or Antigravity reviewer has no Claude
credential to launch it with; the row covers the adapter, not a
subscription.

## Coverage Waives Auxiliary Inference

The review launch's coverage check waives auxiliary inference control, as
adapter selection already does for review roles: a review makes no
auxiliary calls, so a row need not prove it. The waiver is a parameter of
the coverage rule, named at the one caller that grants it.

## Refusals Hold The Run

A missing coverage row, a missing class proof, and a full place count hold
the run (`admission_policy_refused`, `backend_not_conformant`, and
`cordoned_launch_cap`) instead of failing the review as a configuration
error, so a fixed proof or a freed place lets the same review go on. A
refused shadow review is abandoned at once with an advisory item, so the
routed review is never held for it; a full count waits within the shadow
window as a capacity refusal does. A cordoned review reserves no ward
memory, since it starts no VM.

## Where A Place Ends

A cordoned review holds a place from admission, while its run can launch,
and from its recorded request until its outcome is ready. On a run that
ends by itself the source records the outcome after the run-end proof. A
stopped review records its stopped outcome and then cancels the run, as a
warded review does, so its place can end a few seconds before the run
does; the contract asked for the place to outlast the proof, and the fix
reorders the source's stop and recovery paths (Follow-up: #4518).

## Refute-First Review

One fresh-context review of the branch found five candidate defects.
Three were confirmed and fixed in the commits that own them: a start that
failed after its request was stored kept its place, the source dispatch
fell back to the ward when the admission read failed or was missing, and
a refused shadow review that had waited for a place kept its wait and
hold. Two were declined. A cordoned result carries the same approved
review configuration digest as a warded one because the issue's planning
choice keeps one digest for both classes, so no trust profile needs
re-approval. The review's class isn't re-read at launch because the
launch runs the class's pre-job proof and `ReviewAdmission` re-checks
coverage, and a writer's mode is likewise read once at admission.

A second review of the fixed revision found that a relaunch refused at
admission still kept its place, that recording every start failure spent
a round on a transient probe failure, and that a relaunch could race a run
finishing; all three were fixed. It also found that ward recovery reads a
request that fails current validation as warded. Declined: both sources
validate a request before storing it, so only a validation change between
versions reaches that path, and the harm is one place freed early, while
failing closed there would add a recovery error for warded reviews too.

The landing batch handed the PR back for a contract case that timed out
under CPU contention. The cause was a race, not slowness: a stop that came
after the source claimed a review but before the cordon made its run found
no run to cancel, and the launch then went ahead and ran the rejected
review to its end. Each launch now runs on its own context, and a stop
cancels it, which the cordon honors at every stage. A third review of that
fix found no blocker. It noted that skipping the proof settle on a stopped
launch could miss a real probe failure that ended at the same moment;
settle only reconciles the host's condition with its stored proof, so the
fix keeps settling after every failed launch instead.

Revisit when the start-time proof's three launches, run one after the
other, make the daemon's start slow enough to matter: sharing one run
across launches then becomes worth its cost.
