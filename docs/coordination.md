# Coordination Protocol

The mechanics behind AGENTS.md's coordination gates: the work-unit issue
shape and wave-state terms, the claim protocol, the session-start
queries, session end, deferral escalation, the relationship types, the
migration protocol, reading a rebase, Freeside's additions to the tracker
format in `docs/tracker-format.md`, and the shape of a proof unit. Read this
file before claiming a unit, filing a deferral, starting an issue-backed
session, creating or updating a tracking issue, or writing or changing a
proof unit.

AGENTS.md holds the binding gates and is the authority where the two
disagree; this file carries only the procedure that implements them. Section
names cited below that do not appear in this file (Branches, Commits, Work
units, Decision notes, the finish line, Monorepo scope discipline) refer to
AGENTS.md.

## Work-Unit Issues

AGENTS.md (Work Units) says which work needs an issue; this section holds
the issue's shape and the wave-state terms the gates use.

One issue per issue-backed work unit, created from the work-unit template:

- Source devlog entry (optional; cite the originating decision note's filename
  only when the issue genuinely started there).
- Objective.
- Non-goals (`none` allowed).
- Affected interfaces/contracts: the interface surfaces the unit touches, not
  the whole work contract; the issue as a whole is the contract.
- Acceptance: the fixture/test list is the spec.
- Scope / declared paths.
- Dependencies: `starts-after`, `merges-after`, and `stacked-on` (see
  Relationship Types), never untyped issue refs. Record an unknown or
  materially ambiguous relationship as `starts-after` until the planner
  resolves it. Two tools read the field mechanically: trackercollect
  reports a line it can't type, and merge cleanup's tracker refresh holds
  a unit off **Startable now** when it can't parse a `starts-after` line.
  So the field takes one shape:
  - Each line is one relationship with its targets first, then any note
    after a colon: `starts-after #10, #11: the record both define`.
    Targets are issue numbers (`#N`) joined by `,` or `and`. A note names
    no relationship keyword, and no parenthetical sits between two
    targets.
  - A `stacked-on` line names the base PR as its target and the base
    branch in its note: `stacked-on PR #12: feat/store-snapshot-meta`.
  - Or the field is one bare `none` line.
  - Nothing else goes in the field: history, readers, and planning notes
    go in a later section at the same heading level (such as Dependency
    Notes), never in a subsection under Dependencies.

  After writing or changing the field, check it with both readers:
  `scripts/trackercollect unit` must report no `UNKNOWN relationship`
  entry on the issue, and, when a tracker lists the unit, the merge-cleanup
  skill's `tracker-refresh.sh` run against that tracker must leave no unit
  held for a field it cannot parse. Both only read the forge.

  To file several units that cite each other, use
  `scripts/file-unit-batch.py` (usage in its header). It creates the
  issues, writes their numbers into the bodies, reads each body back, and
  runs the `trackercollect unit` reader on each new issue;
  `tracker-refresh.sh` remains the second reader once a tracker lists
  them.

Labels: `kind:*` for type, and `tracker` for an issue that tracks other
issues. Milestones carry the phase (1A, 1B). Each wave has a tracking issue
listing its units, maintained by the planner (AGENTS.md, Work Units).
Every tracker, wave or ad hoc, follows Tracking Issues below.

Wave state resolves per the §11 three-state resolver over open issues that
carry the `tracker` label and a milestone: exactly one is active-wave state,
none is inter-wave state, and more than one is an invalid authority state for
planner repair. The scheduling door exists only in active-wave state, because
it needs an open current tracker to list the unit. Fiat (`Plan #N`, `Handle
#N`) is independent of wave state and may proceed in either state after all
ordinary gates pass.

**Scheduled** means both a milestone and a listing on the current tracking
issue. The planner changes those fields as one planning operation; either
field alone is a planner-repair error and does not open the scheduling door
(fiat remains independent). The wave tracker carries the milestone without
being a unit, so it is neither scheduled nor a planner-repair error.

## Claiming

A claim records occupancy only; authorization comes from scheduling or
fiat (see Pickup), never from the claim itself. Issue-backed implementation
work is claimed with an issue comment, the agent-setup work claim, that the
claimant deletes when its PR opens. The planning stage never claims its
issue: its planning reservation under Stages blocks implementation of that
issue while planning is active, but does not authorize planning or
implementation. Direct no-issue work needs no claim: it is not eligible for
concurrent or multi-session execution, and gets promoted to an issue before
that changes (see Work units).

Claim arbitration covers the unit's own issue and nothing else (AGENTS.md,
Coordination Gates). Claims conflict only when they name the same unit, and a
planning reservation blocks a claim only on its own issue. After posting,
every contender rereads the issue and orders its unexpired claim comments by
`created_at`, with the numeric comment ID as the tie-breaker. The earliest
wins. A competing claim either predates a contender's reread and is seen
there, or is posted later and sees the first claim on its own reread.

To claim a unit:

1. Confirm the issue is authorized (scheduled or fiat-assigned), then fully
   page its comments and claiming PRs. If it has an active planning
   reservation, stop until the reservation is replaced by a current plan or an
   explicit release marker. If it has an active claim, pick another unit.
2. Choose the branch name (per the Branches section) and post a claim
   comment on the issue: the marker, a `**Claim:**` line naming the run or
   thread that holds the claim and its branch, and an `**Expires:**` line
   giving a UTC time 48 hours after posting.

   ```markdown
   <!-- work-claim:v1 -->

   **Claim:** <run or thread name>, branch `feat/example-slug`
   **Expires:** 2026-12-06T18:30Z
   ```

3. Re-read the issue's comments and claiming PRs. An active planning
   reservation on the issue blocks the claim. Among unexpired claims, the
   earliest `created_at` wins; the numeric comment ID is the deterministic
   tie-breaker (lower wins). Ordering is by creation time; comment edits,
   including an edit to the expiry, do not reorder claims.

4. A losing claimant deletes its own claim comment, stops, and reports the
   winning claim (it may re-claim later with a new comment). A claimant that
   finds an open PR, by an author the rule below counts, now closing the
   issue deletes its claim comment, stops, and reports the PR.

5. The winner creates its dedicated worktree/branch from the freshly
   updated default-branch tip (per Branches) and begins work. No empty
   claim commit: the branch's first commit is real work.

When the PR that closes the issue opens, the claimant deletes its claim
comment. The open PR is then the claim, ordered by its own `created_at` and
numeric PR ID when arbitration needs a key. Closing that PR unmerged releases
the unit; merging closes the issue normally. A claimant that stops without a
PR releases the same way, by deleting its comment. A claim comment left
behind would still win the next contender's reread until it expires, so
release promptly; keep the claim while waiting on an owner question.

A claim lives until its written expiry. The holder may extend it by editing
its own `**Expires:**` line before that time passes, and the edit never
reorders the claim. A holder rereads the issue before it resumes after a
wait, extends, or releases. A claim past its expiry no longer counts: the
next authorized claimant posts its own comment, and a holder whose claim
expired deletes its old comment and claims again with a new comment and the
reread above before it resumes. The owner may delete a dead claim's comment
at any time.

A preparation unit (Tracking Issues, Proofs) opens no PR, so its claim names
a branch that is never created and the claim comment is its whole claim:
the session extends its expiry while it works and deletes the comment when
it closes the unit or records its stop, so a reopened unit isn't seen as
claimed.

Freeside's specification comment
([docs/plan.md §5.11](plan.md#the-specification-comment)) is also a claim,
the daemon's. The project's Freeside App posts it on a label-intake task's
bound issue when the daemon accepts the task's specification. It carries the
same marker, a `**Claim:**` line that names the task, not a holder and
branch, because the daemon can't know its publication branch that early, and
an `**Expires:**` line that says `none`:

```markdown
<!-- work-claim:v1 -->

**Claim:** freeside-task-<task-id>
**Expires:** none
```

A daemon claim has no expiry and no PR handoff, because a task can run for
days before it publishes. `none` is valid only on a daemon claim; on any
other claim it is a malformed expiry, and a daemon claim carrying a date is
malformed too. A daemon claim stands until the daemon edits the comment to
remove the marker, which is its release, or until a person deletes the
comment; a closed issue needs no claim. The daemon releases it when the task
ends with no open pull request of its own for the issue. It never deletes the
comment, because the comment also carries the specification's rendering;
removing the marker is the one comment edit that changes claim state. The
daemon never reads claims and won't stop for one, so a daemon claim wins
arbitration against any other claim on the unit, whatever their order. A
session that finds one deletes its own claim comment, stops, and reports the
overlap to the owner.

The active claim for a unit is therefore: an unexpired claim comment; or an
open PR from a claim comment's branch with the issue's close keyword; or an
open PR with the issue's close keyword and no claim comment behind it; or a
daemon claim whose marker is still present on an open issue. An open PR
counts only when its author passes the marker author rule below or is the
project's Freeside App; a claimant ignores any other such PR and reports it.
An open PR with no claim comment uses its PR `created_at` and numeric PR ID
when deterministic ordering is needed; a claim comment left behind after its
PR opened keeps the comment's key. A bare cross-reference (`Refs #N`) is
never a claim. One claim per unit: if an active claim exists, pick another
unit. Do not create new empty claim commits; drop any legacy one in the next
branch rewrite (the fold-fix rules under Commits). Claim state is verified,
never assumed: a comment or PR API read or write failure at any step fails
closed, and work does not begin (or continue past the failed step) while
claim state cannot be verified.

A claim or reservation marker counts only when its author is the
repository's owner, a member, or a collaborator (author association `OWNER`,
`MEMBER`, or `COLLABORATOR`), or is the bot account of the project's own
Freeside App, identified by its numeric account ID. GitHub reports an App's
comments with an author association outside those three, so the App needs its
own rule. The App's marker counts only as a daemon claim, a work-claim marker
whose `**Claim:**` line names a `freeside-task-` task; it never posts
reservation markers, and its other comments claim nothing. A claimant ignores
any other author's marker, and any other App marker, and reports it.
Adversarial comment editing by a counted author is outside this protocol's
threat model.

The work claim replaced Freeside's own `freeside-work-claim:v1` comment on
2026-12-04 (`devlog/2026-12-04-1235-agent-setup-work-claim.md`). Three
choices came with it: a claimant deletes its comment on release and at PR
open, so the `freeside-work-release:v1` release comment is retired; the
daemon claim states `**Expires:** none` instead of omitting the line; and
the template's `in-progress` label is not adopted, so an unexpired claim
comment alone marks occupancy. During the transition, a
`freeside-work-claim:v1` comment posted before the switch still counts as a
claim, with its `Claim: <branch>` line, an expiry 48 hours after its
`created_at`, and its PR handoff, and a `freeside-work-release:v1` comment
by a counted author still releases the legacy claim whose numeric ID its
`Releases-claim:` line names. Release such a claim by deleting it. The
legacy reading ends once 48 hours have passed since the switch merged and a
`trackercollect contracts` run counts no legacy claim as live (#4046).

`scripts/trackercollect unit` (its README) may collect the evidence these
reads use: the issue's typed Dependencies, its claim and reservation state
with each claim comment's ordering key, and the open trackers listing the
issue. It is optional and replaces none of the reads or gates here. Run it
afresh for the read after posting a claim. An `UNKNOWN` entry in its report
means that state is not established. Its `exclusive-with` output and its
`contracts` subcommand's cap and label checks predate the current rules and
gate nothing (#2357).

`needs-human` deferrals use the fiat door defined under Deferral escalation,
never self-selection: after the maintainer acts, fiat assigns the issue to a
session; the session verifies the external state and records the audit
diff in the ordinary close-keyword PR, adding a decision note only when
the outcome hits a Decision notes trigger or the mandatory-note list.

## Session Start

1. Read docs/plan.md front matter (revision), resolve wave state through the
   §11 three-state resolver over open issues carrying the `tracker` label and
   a milestone, and read the plan sections that cover the surfaces your work
   will change: an issue-backed unit names them in its
   Affected interfaces/contracts field, and a direct, session-contained
   assignment takes them from its declared scope (its prompt-backed work
   contract, and its PR's Scope line once that PR exists). In active-wave
   state (exactly one match) read that tracker for phase, wave, and active
   front; inter-wave state (no match) is a valid observed result with no
   active front, recorded rather than treated as a blocker; more than one
   match stops and escalates to the human as an invalid authority state.
2. When resuming an existing unit, read its issue or PR and any decision
   note it links (Decision notes section).
3. Status queries:
   - claims and the planning reservation on the unit you intend to claim:
     the paginated reads under Claiming;
   - wave state per the §11 resolver above: in active-wave state, the open
     current tracker; in inter-wave state, no current tracker (fiat may still
     proceed; scheduled self-selection may not).
4. Resolve every typed relationship before starting:
   - verify each `starts-after` prerequisite's PR is merged;
   - record each `merges-after` prerequisite for the handoff report; it does
     not block start for any unit (Relationship Types);
   - for each `stacked-on` relation, use the named branch explicitly while its
     base PR is open, and verify any existing child PR still names that base.
     If the base has merged, treat the relation as satisfied: start unbegun
     work from the current default branch, or verify an existing child PR was
     retargeted there. A base closed unmerged fails closed until it reopens or
     the planner repairs the relationship; record the relation for the
     handoff and integration checks.
   An unknown or materially ambiguous relationship is `starts-after` until the
   planner resolves it.
5. When the unit's plan (Stages) or a preparation unit's Acceptance lists
   host needs, fetch `origin` and run `python3 -I scripts/read-host.py`
   before claiming. If the host lacks one, don't claim or start. Ask the
   owner a host question instead: move the unit to a host that has it, or
   accept a named stand-in that the PR then records. Never substitute a
   stand-in on your own.

Nothing else gates the start: a session doesn't compare its scope with other
claims or open PRs, doesn't wait on another unit's reservation, and doesn't
count open contract units (AGENTS.md, Coordination Gates). The host check in
step 5 is not a coordination gate either. It decides only whether this host
can run the unit's verification, and it compares nothing with other work.

## Stages

AGENTS.md declares the work-unit stages and their binding mutation boundaries.
Planning is optional: an implementation unit whose issue has no planning-stage
handoff follows the ordinary implementation workflow. When planning does run,
its issue-body contract and plan comment carry the handoff across sessions.

Exactly one implementation-plan comment is current for a planned unit. Revise
that comment in place or mark it explicitly non-current before publishing its
replacement; never leave two comments that both appear current. The issue-body
work contract remains authoritative over its plan. AGENTS.md remains
authoritative project policy, and dependencies and current code reality may
invalidate a plan assumption. Implementation executes the plan rather than
replanning it, but surfaces any such conflict and follows the authoritative
source.

Only the planning stage's comment is an implementation plan. Freeside's
specification comment
([docs/plan.md §5.11](plan.md#the-specification-comment)) is not one: it is
screened agent text written for the issue's readers, and it leaves out the
research, owner answers, and implementation detail a planning-stage plan
carries. `Handle #N, implementation plan in comments` never accepts it as the
plan; a session that handles such an issue reads it as context.

Apply AGENTS.md's Forge Edits policy throughout planning and recovery. The
existing reservation coordinates cooperating sessions; it is not a forge lock.

Planning reserves its assigned issue before it can change the authoritative
contract. The planning session reads the issue's claims and reservations
using the paginated queries under Claiming. If the issue has no active work
claim or planning reservation, write one comment on it with this marker and
visible line:

```text
<!-- freeside-planning-reservation:v1 -->
Plan: #N
```

The reservation blocks any implementation claim or scheduled pickup for its
own issue and no other unit. It does not authorize either stage and is not a
work claim. Verify the saved reservation and recheck the issue before
editing the contract. If a competing claim or reservation appears, release
this reservation and coordinate before continuing. On a completed plan,
revise the reservation in place into the single current implementation-plan
comment; on a blocked attempt, revise it in place with an explicit release
marker. An implementation session pages its issue's comments and stops on an
active reservation before claiming or starting, even when its scheduling or
fiat authorization is otherwise valid.

The current implementation-plan comment's first line is this marker; the
in-place revision replaces the reservation marker with it:

```text
<!-- freeside-implementation-plan:v1 -->
```

Marking a plan non-current removes the line. The daemon reads it: when a
specifier fetches a task's bound issue's first page of comments, a comment
counts as the current plan only when it is the one comment on that page
whose first line is the marker and whose author is the repository's owner, a
member, or a collaborator. The specifier then treats the issue as planned
(`daemon/README.md`, on reading an issue through the research fetcher). A
plan without the marker, such as one written before it existed, is read as
ordinary issue text.

A plan whose verification depends on facts about the host lists them in
its Verification section, in the terms `python3 -I scripts/read-host.py`
prints: the Apple `container` CLI and its version, an installed `prod` and
its build, whether it serves and executes, the exit-root machine file, and
the identities `prod`'s store records. A plan whose checks all run on
stand-ins says so. The implementing session checks the list before claiming
(Session Start, step 5).

A reservation is active only while unreleased and less than 48 hours past its
forge-issued `created_at`. Expiry ends the holder's planning-write authority.
Read the holder's reservation and check its deadline immediately before each
planning write. A write may be issued only when enough reservation margin
remains to complete that write and its post-write verification before
the deadline. At or after the deadline the session makes no further planning
mutation; when the remaining margin is insufficient, it first obtains a fresh
reservation through the procedure below.

The margin is a pre-write fence, not an atomic visibility guarantee. If
verification nevertheless completes after expiry, the mutation remains visible
but unverified. The session makes no further planning mutation and does not
claim the planning finish line. Its sole post-expiry write is one recovery-only
comment on the assigned issue reporting the exact partial state; that comment
is not planning output or authority to continue planning. A successor reads
the report and the affected authoritative records during recovery before
writing.

Any owner-authorized `Plan #N` session, whether the original planning
session resuming or a successor, may recover an expired reservation using the
same checks as a new reservation. The original planning session may also
replace its own unexpired reservation when too little margin remains. In
either case: re-read the issue's claims and reservations; stop if a successor
claim or reservation is present; revise the old reservation comment with an
explicit release marker; then create a fresh reservation and verify it as
above. Replacing one's own reservation is not a takeover; no session takes
over another holder's unexpired reservation, and it stops for the active
planning session or owner to release it.

Before changing Dependencies, discover every open tracker that lists the unit
and the inputs needed to refresh its Status section: tracker membership and
diagram, each listed unit's contract and Dependencies,
prerequisite merge state, relevant open PRs, and stacked base/child lifecycle
and target state. If a required input cannot be verified,
stop the dependent writes and report the missing evidence. Do not require
exclusive control of those inputs or an atomic multi-record update.

Ground source claims in one immutable default-branch commit and name it in the
plan. At handoff, check whether the branch advanced and report any advance as
a freshness gap for the implementing session to assess. A known change to a
plan assumption requires revalidation; unrelated branch movement does not
require restarting planning.

Retire and verify any invalidated current plan before changing its contract.
Read each target's current text before editing, preserve unrelated content,
and verify the saved result. Update the authoritative issue first, refresh
every affected tracker, then publish the single current plan by replacing the
reservation. These writes are separate and may temporarily disagree. If a
write fails or conflicts with another edit, reconcile from current records
within the active reservation and authorized scope. If the work remains
incomplete, put the successful writes and remaining repairs in the
reservation's release edit, and do not claim planning complete.
The expiry rules above govern recovery-only reporting after the deadline.

After implementation, the human merge gate remains unchanged. A session that
records a verified merge applies the tracker refresh under
[Session End](#session-end) and [Tracking Issues](#tracking-issues), then
reports the post-merge results required by AGENTS.md.

## Splitting a Unit

Keep a unit whole unless its parts differ in a way that matters. Split it
only for the contract default below or one of these reasons, and name the
reason and its evidence. An owner's recorded decision to keep a unit whole
overrides both:

- **Correctness or safety:** the parts need different treatment, such as a
  change that is wrong to ship before something else is true, or a risk
  that has to be proven or undone apart from the rest.
- **Order:** one part must merge before work outside this unit can start.
  Parts that only build on each other are commits in one unit.
- **Value alone:** someone would use a part if the others never landed.
- **Parallel work:** the parts don't wait on each other, and separate
  sessions will build them at the same time. A chain of `starts-after`
  parts gets none of this.

**Contract default:** a contract change splits from the behavior using it
without needing one of those reasons. A new field and that behavior are two
units, even when the field alone looks trivial, unless the contract unit
carries its first behavioral consumer under the conditions below.

**Size is never a reason.** No line count, estimate, migration, contract
field, or mock state makes a unit too big. A layer isn't a reason by
itself either: persistence and the behavior consuming it, a happy path and
its hardening, or a daemon projection and the app presentation stay
together unless a reason above separates them. Decision record:
devlog 2026-11-29-0906-retire-unit-size-budget.md.

Each part of a split is a logical, independently passing unit. A
sequential dependency between parts is `starts-after` by default, or an
intentionally declared `stacked-on` pull request on a non-contract base; a
contract-first split's dependent always waits for the contract unit to
merge.

Planning proposes a split in the plan comment; applying one is a planner
or owner action. A proposal holds nothing: until it is applied, the unit
is one unit. One exception: when the plan proposes a split for the contract
default, order, or correctness or safety, the implementation asks before
building across it, unless the owner already said to keep the unit whole.

**An implementation ends at its acceptance criteria, whatever its size.**
The tests, docs, and same-class fixes that project rules require belong to
them. Other work defers as a tracked issue. Deferring
acceptance-required work first needs the owner or planner to rescope the
unit's contract.

In an older issue or plan, a size estimate, an instruction to count lines
or check the budget, and any split proposal, hold, or deliberately-larger
reason that rests on size alone are retired: they gate nothing, no
acceptance criterion turns on them, and nobody sweeps for them. The planner
deletes them when it next edits that text, keeping any owner decision to
keep the unit whole. A tracker fence that rests on size alone holds until
the planner removes it.

**A contract unit may carry its first behavioral consumer.** One unit
then holds the contract change and the first behavior that uses it,
when both conditions hold:

- **The two can be understood and verified together.** A reviewer reads
  the contract change and the behavior as one change, and one
  verification run exercises both.
- **No other unit is waiting on the contract alone.** The combined
  unit's pull request stays open longer than the contract change alone
  would, so the fold doesn't apply when another scheduled or reserved
  unit `starts-after` this unit and needs only the contract change.

The split stays the default. Keep it when the parts are each valuable
alone, when the contract serves several consumers, or when splitting
isolates design uncertainty in the contract.

The combined unit owes everything a contract unit owes. It stays
`kind:contract`, declares every component it touches, and gets contract
review and regenerated-output verification. Every further consumer
waits for its merge.

Check both conditions where the unit is shaped: at wave decomposition,
and again at planning. The Dependencies fields supply the evidence.
Folding a consumer into a contract unit is a planner or owner action, as
applying a split is; planning proposes the fold in the plan comment.

**Regenerated output is verified, not weighed line by line.** Output is
regenerated when a documented command reproduces the file from tracked
inputs. The reviewer confirms that the command reproduces it, then scans
the diff for change the other lines don't explain; a golden's diff is
still reviewed (`daemon/README.md`). A fixture edited line by line isn't
regenerated output. Regenerated output covers:

- the generated API client under
  `app/Sources/FreesideAPI/GeneratedSources/`, with the app schema mirror,
  the daemon spec copy (`daemon/internal/signet/openapi.yaml`), and the
  contract compatibility constants regenerated alongside it
  (`bash scripts/check.sh app generate`);
- golden files rewritten by `go test -update`
  (`daemon/internal/golden`);
- any other fixture a documented command rewrites.

A reviewer of a mechanical commit listed in `.git-blame-ignore-revs`
(AGENTS.md, Commits) confirms that it changes no behavior instead of
weighing each line.

## Session End

Write or update the unit's decision note only when a Decision notes
trigger or the mandatory-note list applies. Additionally: deferrals
discovered mid-unit follow Deferral escalation below; when your PR
merges, apply the refresh in `docs/tracker-format.md` (§refresh) to every
open tracker that lists the unit, as one edit per tracker (Tracking Issues
below), or note partial state on the issue. A closed tracker, including a
completed wave's, is never reopened or mutated. No open containing tracker is
a valid zero-work result, not an error.

For post-merge reconciliation, `scripts/trackercollect` may collect the merged
unit's advisory forge evidence into a stamped `snapshot.json` and compact
`report.md` before judgment begins. Apply AGENTS.md's Forge Edits policy before
using them to edit a tracker. Recheck containing-tracker membership, the target
text, and the unit, dependency, and PR facts that determine the projection.
Inventory or `updatedAt` changes are reasons to inspect the affected evidence,
not automatic reasons to repeat the whole collection. Refresh that evidence
and recompute **Startable now** when contributing facts changed; use a fresh
collection when needed to recover a reliable baseline. The artifacts replace no required
claim, relationship, or integration check.

Before final handoff, check every `merges-after` prerequisite and name any
that has not merged in the handoff report, so the owner can order landing
(AGENTS.md, Integration Ordering and Merge-Result Audit). A stacked child also
remains non-mergeable until its base PR merges and the forge retargets the
child PR to the default branch; verify both facts from the current PR object.
These checks do not replace the review or verification gates in AGENTS.md.

## Deferral Escalation

Actionable work deferred out of a unit's scope gets a tracker issue
before handoff (per the finish line); the escalation follows these
rules:

- **Provenance when a note exists**: the issue form's optional
  `Source devlog entry` field cites the originating decision note's
  filename; the note may carry a plain `Follow-up: #N` historical link.
  Most escalations originate in the work itself and leave the field
  blank. Historical entries are frozen: never write markers or other
  mutations back to them.
- **Shared-package needs use `kind:contract`** plus the **`deferral`**
  origin label.
- **For non-contract work, `kind:*` by the work's nature** (deferred scope:
  feature; known gap: fix; hygiene: chore), plus the **`deferral`** origin
  label.
- **Maintainer-only actions** (repo settings, credentials, App
  administration) get **`needs-human`**. Self-selecting
  sessions and future scan initiators never pick up `needs-human` issues.
  The lander's pull-request hand-back is `needs-rework` (AGENTS.md, Landing
  Record), not `needs-human`.
- **No milestone at escalation.** Open + `deferral` + no milestone is the
  unscheduled queue; the planner schedules eligible items during wave planning's
  deferral sweep and skips `needs-human`, which remains unmilestoned and
  fiat-only. Do not add status labels; milestone presence is the status.
- Closure is ordinary: a work-unit PR with a close keyword; the issue
  carries the item's whole status lifecycle.

**Pickup: labels never authorize work.** An issue (deferral, adversarial
finding, or anything else except `needs-human`) becomes agent-actionable
through exactly two doors: **scheduling** (a planner sweep assigns its
milestone and lists it on the current tracking issue, from which sessions
self-select; this door is open only in active-wave state per the §11 resolver,
since it needs an open current tracker) or **fiat** (the human hands its number
to a work-unit session, which covers urgent items and is independent of wave
state). A `needs-human` issue uses only fiat after the
maintainer acts, as Claiming defines. A session must never select work
directly by label or by browsing open issues. Sweep cadence: at every
planning session while waves exist; at phase boundaries after; ad hoc
whenever the human runs one. Between sweeps the unscheduled queue is dormant
by design; the Phase 1B scan initiator is the intended replacement for
human-cadence sweeping.

## Relationship Types

The Dependencies field in each unit issue is authoritative for relationships;
trackers derive views from it. A claim remains an occupancy signal only and
never creates a relationship or authorizes work.

- **`starts-after`:** A prerequisite's PR must merge before the dependent unit
  starts. Record it only when the dependent must be written against the
  prerequisite's result (AGENTS.md, Coordination, rule 3): working on the
  same subject or expecting a textual conflict needs no order. Example: wave
  5 unit #653 `starts-after` #652 in the contract chain.
- **`merges-after`:** A unit may start independently, but its PR must merge
  after the prerequisite's PR. This constrains landing order, never start
  order, for any unit, a contract unit included. Example: two disjoint
  documentation units may proceed in parallel while the later vocabulary
  consumer declares `merges-after: #791` so the defining change lands first.
  No tool reads the relation at landing: `land-approved-prs` orders a batch
  by approval time or by the owner's `--order`, so the relation holds only
  through the order the owner approves PRs or types. The planner tells the
  owner at handoff when a unit needs one, and the unit's handoff report
  names a prerequisite that has not merged (Session End).
- **`stacked-on`:** A unit intentionally bases its branch and PR on another
  unit's open PR branch. Example: #65 was stacked on #91's
  `feat/store-snapshot-meta` branch so it could use the unmerged store snapshot
  reads. The Stacked PRs section in AGENTS.md defines the branch and PR
  mechanics. Once the base merges, the relation is satisfied; unbegun work
  starts from the current default branch, while an existing child resumes only
  after the forge retargets it there. A base closed unmerged leaves the
  relation unsatisfied until it reopens or the planner repairs it.

**Retired relations.** #2020 retired `exclusive-with` and the contract
assessment without converting them: a pair that must be ordered gets a
`starts-after`, and everything else resolves at landing. Such a line left in
an older issue's Dependencies field is historical and gates nothing; the
planner deletes it when it next edits that field.

Unknown or materially ambiguous relationships serialize as `starts-after`
until the planner resolves and records the intended type. Coupled work still
forms one unit, an explicit relationship chain, or a declared stack; worktree
isolation alone never establishes independence.

## Migrations

Migrations keep their contiguous numbering: the store pins each applied
migration by name and digest, so every database has the same history and a
renamed or rewritten applied file is refused. Numbering runs on from the
migration baseline, `0120_baseline.sql`, which replaced `0001` to `0120`.
Two open migration PRs therefore land by renumbering, not by ordering their
units:

1. Take the next number after the highest one on your base.
2. If another migration lands first, rename yours behind it at rebase with
   `git mv`, replace every reference to the old file name under `daemon/`,
   and rerun `bash scripts/check.sh daemon`. The rename is safe because the
   only persistent database that runs branch builds is the `dev` tier, whose
   state is disposable. A `dev` tier that ran the branch refuses the renamed
   history; clearing it is the operator's act, so report it rather than
   delete it.
3. Declare every name a migration removes (a table, column, index,
   trigger, or view) with one `-- drop:` line each.
   `TestMigrationsDeclareDrops` fails on an undeclared removal, on a declared
   name that is still there, and on a malformed line.

A squash replaces the oldest migrations with a new baseline and keeps the
rows databases recorded for them in `daemon/migrations/squashed_history.txt`,
so a database created before it still opens; one whose history stops below
the baseline is refused. A squash is due when 60 migrations sit above the
baseline. The new baseline sits at least two weeks behind head, once each
instance that keeps its database is confirmed at or above it. It is a
`kind:contract` unit of its own, and an open migration PR rebases onto it
like any other.

The commands are in `daemon/README.md` (Adding a Migration, Squashing
Migrations). The test
doesn't see a constraint change lost in a table rebuild, or two migrations
rewriting the same rows. In both cases the second must be written against
the first's result, so the planner orders them with `starts-after` (rule 3).

## Reading a Rebase

Tests can't detect everything a rebase changes. A conflict resolution is
folded into the branch's own commits, where no diff shows it separately, and
it can drop another unit's change without failing a check. So after a rebase
that conflicted, whoever rebased reads what the resolution changed:

1. Keep the branch head from before the rebase (`git rev-parse HEAD` first,
   or `ORIG_HEAD` and the reflog afterward) and its old base.
2. Run `git range-diff <old-base>..<old-head> <new-base>..HEAD` and read
   every commit pair it marks as changed.
3. Record, for each conflicted commit, what the resolution kept, combined,
   or dropped.

The record has two forms, and `scripts/landing-measures.py` counts both as
rebase records, with the limits its header states: a lander comment counts
when posted before the merge or within two hours after it, and a hand-back
comment never counts.

- **The author's:** after a rebase the author ran, the reading goes in the
  PR's Verification section, as a bullet that names `git range-diff` and
  says what each resolution changed.
- **The lander's:** when a `land-approved-prs` batch rebased the PR through
  a conflict or reworked it beyond a clean rebase, the batch posts a PR
  comment that says what changed and why and includes the range-diff (that
  skill's Comments and the Batch Report).

A clean rebase needs no record, but it can still change the branch's diff,
for example by following an upstream rename. The merge-result audit's scope
check catches a path that moved out of scope (AGENTS.md, Integration Ordering
and Merge-Result Audit), and the `required` check reruns on the pushed
result.

## Tracking Issues

Every tracker takes the shape in [`docs/tracker-format.md`](tracker-format.md):
a wave tracker, and an ad hoc tracker over a set of units (a feature or
backlog tracker) alike. That file is the owner's shared format, copied
verbatim from the agent-setup skill except one sentence in its `label`
section, which states that the §11 resolver reads the `tracker` label
(`devlog/2026-11-18-2135-tracker-label-local-rule.md`); don't edit it
otherwise. Read it before
creating, rewriting, or refreshing a tracker. It fixes the title, intro,
Status diagram and legend, Units, Exit, Notes, the merge-time refresh, and
style. A tracker carries start order only: it has no **Mergeable next**
bullet and no Implementation order section. The rules below are Freeside's
own additions to that format.

- **Labels and milestone.** Every tracker carries the `tracker` label. A wave
  tracker also carries the phase milestone its units get at scheduling, and
  no other tracker carries a milestone, because the §11 resolver identifies
  the wave tracker by the label plus a milestone. A wave tracker is titled
  `Wave N: <Name>`; tooling never reads the title. An ad hoc tracker's intro
  says that it isn't a wave tracker and that its units start by fiat.
- **Units.** Units form one flat list. A `needs-human` unit is owner-run: it
  goes under `### Owner-run` after that list, takes the `owner` class, and
  never appears in **Startable now**. An Owner-run entry isn't a scheduling
  listing: the unit stays unmilestoned and fiat-only, and the half-scheduled
  check skips it.
- **Proofs.** An owner-run proof, on any tracker, is scheduled as two units:
  the proof, and a preparation unit an agent runs with nobody booked
  (`.claude/skills/exit-run/SKILL.md`, Prepare Without The Owner). A
  maintainer prerequisite and a mid-wave rehearsal aren't proofs and get
  none. The proof's Acceptance follows Proof Units; the preparation unit's
  doesn't.
  - The preparation unit is a `kind:chore` issue without `needs-human`, on
    its own line in the flat Units list. Its Dependencies field takes the
    same `starts-after` lines as the proof's, because it rehearses the
    build those units produce, and its Scope is "none". Its Objective names
    the exit-run skill, so a session that reads only the issue runs that
    and opens no pull request. Its Acceptance is the ready record, and
    lists the host needs (the `container` CLI and the exit-root machine
    file).
  - It names its proof, its tracker, the target once chosen, and the
    template's location once one exists. The template holds the target's
    own files, so a unit with no target doesn't start.
  - Its Acceptance carries a line `Budget: <n> rehearsal attempts`. The
    owner sets the count when the proof is scheduled: the planner asks for
    it and never picks it. A unit with no budget doesn't start.
  - The proof names it in a Preparation section after Dependencies
    (`Preparation unit: #N`), never in the Dependencies field. A
    `starts-after` line would read as satisfied once the unit closes, even
    after its ready record lapsed; the exit-run skill's gate checks the
    record itself.
  - Dropping `needs-human` grants no start. On an ad hoc tracker the unit
    starts by the owner's `Handle #N`; in an active wave it can be
    scheduled. Either way the owner's attended time is no longer the start
    condition.
  - It closes as completed, with no pull request, when its ready record is
    posted, and then counts as merged: the closing session ticks its line
    and applies the format's refresh on each open tracker that lists it. A
    session that finds the record lapsed reopens the unit, unticks the
    line, and redraws the node (single border, and `startable` by the rule
    below), because the refresh never removes a tick.
- **Relationships in the diagram.** The diagram draws `starts-after` edges as
  the format says. Freeside's other typed relationships appear this way:
  - `merges-after` draws as the format's dotted `-.->` edge, because it never
    blocks start.
  - `stacked-on` draws as a labeled arrow, `A -- stacked-on --> B`.
  - The `contract` class marks the classification and implies no relation.
  - When the diagram carries a dotted or `stacked-on` edge, an **Edges:**
    bullet under Status says what each means, because the verbatim legend
    covers only `starts-after`.
- **Critical path.** When a tracker is planned or a Dependencies change
  redraws its diagram, draw `==>` along the longest chain of unmerged units
  linked by `starts-after`, counted in units, and along every chain that
  ties it. A merge doesn't move it, because the format's refresh leaves
  edges alone. With no unmerged chain left, draw no thick arrows.
- **Startable now.** A structural projection: an open unit whose
  `starts-after` prerequisites have all merged and that no fence holds. A
  `stacked-on` unit also needs its named base PR open with any existing
  child still based there, or merged with no child yet or with its existing
  child retargeted to the default branch; a base closed unmerged has to
  reopen or have its relationship repaired. The projection leaves out
  volatile claim occupancy: as the format says, a claim or an open PR
  doesn't remove a unit, only its merge does, so every session queries
  claims live before claiming or starting. Write each entry as a bare `#N`,
  or `#N (contract)` for a contract unit. The projection never authorizes
  work or replaces a PR's verification and review gates. A status session
  checks the projection by running merge cleanup's read-only
  `tracker-refresh.sh` on each open tracker, where `OK changed` means
  drift, and checks claims on tracked units with `trackercollect claims`
  (`scripts/trackercollect/README.md`); neither repairs anything.
- **Exit.** A tracker's close sentence requires its units merged and
  its Owner-run entries resolved, because an owner-run item may close
  without a PR. A preparation unit closed as completed counts as merged
  (Proofs). A wave tracker's Exit carries the §11 adversarial review as a
  bullet ending `Evidence: findings summary on this issue`: the review runs
  after every unit merges, so no unit supplies its proof.
- **Fences.** The `fenced` class and **Fenced:** bullet mark a unit held by
  something outside its Dependencies field, such as an owner decision or an
  external event. Name the fence in the bullet.
- **Repair with the change, as one operation.** Whoever changes a tracked
  unit's Dependencies field (a rescope, a planner repair, a new unit) updates
  the diagram and **Startable now** of every open tracker listing the unit
  in the same operation, mirroring the milestone-plus-listing rule under
  Work units in AGENTS.md. A session that opens, reopens, closes unmerged, or
  manually retargets a tracked `stacked-on` unit's PR refreshes **Startable
  now** the same way. When a merge should retarget stacked children
  automatically, the session recording that merge waits for and verifies
  each retarget before refreshing; if the retarget isn't observable yet, it
  records partial tracker state, and the child session refreshes once it
  verifies the retarget. A merge itself triggers only the format's refresh
  (§refresh). Apply Forge Edits to all of these: "one operation" means
  completing the related repairs in this work unit, not an atomic forge
  transaction. Coordinate with known writers to the same tracker, verify
  each saved result, and report any repair that remains incomplete.
- **Pins carry no authority.** The §11 resolver reads the `tracker` label and
  milestone, never pins, so an interrupted pin change can't misstate wave
  state. Wave planning pins the new wave tracker and unpins the prior one for
  visibility. Standing ad hoc trackers stay pinned for their own purposes;
  GitHub caps pins at three per repository, so when no slot is free the
  owner picks which tracker to unpin. The plan-wave skill's artifact check
  catches an interrupted wave-planning run: it stops for resume-or-repair
  direction rather than creating a second wave tracker.

## Proof Units

A **proof unit** is a unit whose Acceptance a live run on a real host
evidences: a wave's exit-proof unit, or an owner-run proof on an ad hoc
tracker. A mid-wave rehearsal unit isn't one, because it runs only the
fixture pass, which is already the cheaper option. Nor is a preparation
unit (Tracking Issues, Proofs): it rehearses and evidences no clause.

A live run costs real spend, and often the owner's time, so a proof unit's
author says clause by clause why the claim needs one and who acts. Decision
record: `devlog/2026-11-29-1215-proof-clause-fields.md`.

### Clause Fields

A clause is one top-level list item under the issue's Acceptance heading.
Its text is the claim, and three labeled lines sit under it, in this shape:

```markdown
- [ ] <the claim, in one sentence>
  - Why live: <why no test, fixture pass, or rehearsal shows it, naming each one considered>
  - Host: <what the host must have, each with its evidence, or `none`>
  - Actor: <one or more of: owner's judgment, owner's authority, owner's device (iPhone), owner's device (Mac), agent>
```

- **`Why live:`** says why nothing cheaper than a live run shows the claim,
  and names each cheaper option considered: a test, a fixture pass, a
  rehearsal.
- **`Host:`** says what the host must have, or `none`. A host or code
  precondition counts only with its evidence: a `file:line`, a quoted fact
  from `python3 -I scripts/read-host.py` output read on that host, or
  `created by #N`. A precondition no unit creates becomes a unit, and the
  proof lists every unit it waits on as `starts-after`.
- **`Actor:`** names who acts, separated by commas. `owner's judgment` is a
  decision only the owner can make, `owner's authority` an act only the
  owner may perform, such as a merge, and `owner's device` something only
  the owner's own iPhone or Mac shows or does. The device is always named,
  because the run asks only for the devices its clauses name.

A clause that only records the run or files its findings carries the same
lines, and its `Why live:` says which clauses it follows. For example, with
made-up numbers:

```markdown
- [ ] The iPhone shows the parked task's reset time while the task waits.
  - Why live: the client tests show the screen over a stand-in daemon, and the fixture pass pairs no device, so neither shows a real park reaching the phone; the real-configuration rehearsal starts no daemon.
  - Host: Apple's `container` CLI (`read-host.py`: `"version": "1.1.0"`); the reset time in the sync record, created by #1234
  - Actor: owner's device (iPhone), agent
- [ ] A comment on the tracker records the run, and each finding has an issue.
  - Why live: follows clause 1, whose run it records.
  - Host: none
  - Actor: agent
```

**A proof unit isn't ready, and no exit run starts on it, until the check
passes on its body:**

```sh
gh issue view <n> --repo freeside-ai/freeside --json body --jq .body |
  python3 -I scripts/check-proof-clauses.py
```

The check sees that the fields are there, not that they are right. Its
header says what it refuses.

### Replacing a Clause

A cheaper substitute replaces a clause only when it evidences the same
claim, and in this order:

1. **The agent proposes it,** naming the clause, the substitute's unit, and
   what the live run stops showing. Nothing changes yet.
2. **The owner accepts it.** Without an answer, the clause stands as
   written.
3. **One operation records the acceptance,** made by the planner or by a
   work unit whose scope declares these edits (AGENTS.md, Forge Edits):
   - Add `- Replaced by: #N once merged` under the clause, where #N is the
     substitute's unit. The clause keeps its other lines.
   - Edit the tracker's Exit text that cites the clause, so that it still
     ends in the `Evidence:` form `docs/tracker-format.md` (§exit)
     requires, and repair the tracker's derived parts (Tracking Issues). For
     an Exit bullet that cited the proof #M alone, that is
     `Evidence: #N, then #M` while other clauses of #M still support the
     bullet, and `Evidence: #N` when none do. Until #N merges, the bullet
     says the live clause stands until then.
   - Ask the owner, in the same report, for one start covering every
     substitute unit. An acceptance starts nothing by itself.
4. **The clause stays live until #N has merged and its evidence exists.** A
   run that starts sooner runs the clause. The exit-run skill reads each
   `Replaced by:` line and checks this when it derives the contract, so the
   merge itself needs no further edit.

A substitution that changes a plan-level phase exit goes through its own
plan change (AGENTS.md, Document Gating), and the `Replaced by:` line waits
for that change to merge.

### The Measure

The rule is working when a proof gets shorter and asks less of the owner:
live clauses per proof, and the share of clauses whose actor is the owner.
The check's `summary:` line gives the clause count, the count marked
replaced, and the count with an owner actor. A run takes a replaced clause
out of both its counts, the live clauses and those with an owner actor, only
once step 4 holds.

## Repository Skills

The repository's `audit-performance`, `exit-run`, `plan-wave`, and
`review-wave` skills are available to both Claude Code and Codex. Edit their
shared source in `.claude/skills/`, then copy each changed skill folder,
references included, to `.agents/skills/`; a new skill gets its copy there
too. The copies are plain files, not symlinks: Freeside's workspace seed
refuses a tracked symlink (#339), so a symlink would keep Freeside from
working on this repository. `bash scripts/check.sh scripts skill-mirrors`
fails when a copy is missing, differs, or has no source, and CI runs it
whenever either folder changes.

In Codex, invoke them as `$audit-performance`, `$exit-run`, `$plan-wave`, or
`$review-wave`, followed by the inputs the skill needs. Claude Code uses
`/audit-performance`, `/exit-run`, `/plan-wave`, and `/review-wave`. For
example, `$plan-wave 8` and `/plan-wave 8` select the same workflow. Codex
finds them through its
[skill discovery](https://learn.chatgpt.com/docs/build-skills#where-codex-loads-local-skills).
If a skill does not appear after updating the checkout, restart Codex.
