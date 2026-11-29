# Verify a Cordoned Candidate as Checks on Its Host

Issue #3627. Tier A (verification verdicts, the choice of room, runner
admission). Builds on `2026-11-26-0355-cordoned-check-launch.md` (#3626),
`2026-11-26-0454-recipe-binding-no-image.md` (#3620), and
`2026-11-28-1911-onboard-no-image.md` (#3621).

## Decision

A candidate that only cordoned runs wrote runs its `macos_host` commands as
cordoned check launches on the daemon's host. A project with no project
image runs every command that way. The engine picks the room from its own
record of the runs that wrote the candidate (`engine/candidate_writers.go`);
the recipe and the candidate never pick. A writer of any class but the
cordoned or the warded one holds the verification, because no room exists
for it yet (#3628). Each command's room, class, and host are stored with the
report, and the run timeline shows them as `verifications`.

## Why One Admission per Verification

A verification asks for its place in the host's cordoned count once, before
any command runs, as it already asks for the slot executor and its memory.
Chose that over one admission per command, which would let a verification
stop halfway through its recipe on a full host. With one admission, a
refusal holds the task with nothing run.
The admission records how many commands it covers, so the release knows
every check run it can have started, each named by the verification and the
command's ordinal.

## Why a Place Is Freed Only on a Proven End

A check whose end the cordon can't prove may still be running, so its
admission keeps the place. The verification's next pass first settles every
check name an earlier pass can have left. Once the verification has stored
its report, or its task has ended, no pass runs its checks again, so each
later pass of the daemon retries the proof instead, in a goroutine that
holds the run so it never races a verification. Rejected freeing the place on a timeout: the
count exists to bound what runs at once, and a place freed under a live
process breaks that bound. No operator command releases such a place yet.

## Why Every Command of a No-Image Recipe Runs as a Check

A project with no image has no ward room and no slot cache, so there is no
other room to send a command to. Its recipe is read from the repository at
the recipe binding's commit and checked against the binding's digest. A
recipe missing at that commit is refused for good. A commit the
checkout lacks is retried, not durable as the plan said, because git can't
tell a commit that will never arrive from one a fetch hasn't brought yet.

A command that asks for git history can't run as a check, which runs in a
copy of the verifier's workspace with no history environment. A first cycle
records it as a failed verification naming the command; a re-entry or
handoff check stops on it with the same line. Rejected sending such a
command to a ward for a no-image project, since that project has no ward
room.

## Why a Check Uses the Cordon's Stall Limit

A check ends stalled when its command is silent longer than the cordon's
configured `-cordon-stall-limit`, and the step fails. Chose the shared
limit over one of its own: a check is a cordoned run with no agent, and a
second limit is a second setting to keep right. A recipe with a long,
silent command needs a higher limit until a check gets its own.

## Why a No-Image Project Is Served Only Alone

The carried comment on #3621 asked that a no-image project run beside
projects with images. The composition can't do that: `ClaudeDriverConfig`
holds one `AgentImage` and one `RecipeBinding`, so "no image" is a property
of the whole composition, and splitting it touches every composition site
that reads the image. Chose to serve a no-image project only when it is the
one servable project, and to leave it out with a `project_left_out` card
otherwise. #3825 carries the per-project choice.

The refusal moved, rather than going away. `servingProjectAuthority` refuses
a no-image project's tasks under any composition that doesn't serve it
alone, because the stored settings read can't see what a start serves.

## Smaller Choices

- **Checks admit only on the daemon's host.** Writers are offered only that
  host until #3784, and a check is placed as a writer is.
- **The check port lives on `cordonGate`.** The gate already owns the
  daemon host's launcher, its detach, and the pre-job probe, so a check
  takes the same proof and shutdown rules as a writer.
- **No guard against the workspace changing while it is copied.** No
  candidate code has run in it then: the verifier makes a fresh workspace
  for each command.
- **The timeline field is optional in the schema.** The plan said
  required. Every RunTimeline field added after `admissions` is optional so
  an app reads a daemon built before it, and the schema's rule wins.
- **A verdict's class is cordoned when any command ran as a check.** The
  verdict is no stronger than its weakest room. Otherwise it is the class
  every placed command shares, and null for a mix, where the commands name
  each.

## Refute-First Findings

One fresh-context reviewer read the diff against the issue and plan,
prompted to refute. It confirmed three findings; each was traced, fixed,
and given a regression test that fails with the fix reverted.

- **Confirmed and fixed: a leftover run could reuse a name.** A pass that
  stopped after its first check left that run under its name, and the next
  pass ran the same ordinal again under the same name before proving the
  old one ended. The room now settles every name the admission covers
  before its first check (`TestCordonedCheckRoomEnds`,
  `TestCordonedSelfCheckAdmitsRunsAndReleases`).
- **Confirmed and fixed: a finished verification's place was held.** The
  end-of-task release waited for the task to end, but a verification that
  stored its report with an unproven check never runs again while its task
  goes on to review or publication. A stored report now counts as ended
  (`TestCordonedSelfCheckAdmitsRunsAndReleases`, its last case).
- **Confirmed and fixed: the history refusal came before the hold.** In a
  no-image project, a history command failed the candidate for good even
  when its writer's class should only hold it. The route is chosen first
  now (`TestNoImageHoldComesBeforeTheHistoryRefusal`).

The reviewer found sound, and the pass disproved a fault in each of:

- The selection rule's order and its reading of the engine's own writer
  record, never the recipe's or candidate's claim.
- The admission gate's re-check of the host's durable proof and the shared
  per-host count, which writers and checks fill together.
- The no-image recipe read against the binding's digest, and the refusals
  it replaces.
- `ParseReport`'s refusal of a step with only half a placement.
- The workspace copy, which copies a symlink as a link and never follows it.

A second fresh-context reviewer read only the three fixes and found no
defect. It asked for a test that another verification's stored report
leaves an admission's place held, which was added and fails with the
report read keyed by run. Declined: settling every leftover name under
the first command's timeout can waste a pass, but a leftover still
running blocks that pass anyway, and the retry converges.

Allowed: an unproven end holds its place with no command to free it. The
count bounds what runs at once, so the safe direction is a held place; an
operator raises the host's count meanwhile.

Revisit when #3825 serves projects with and without an image together, or
when a check runs on an extra host.
