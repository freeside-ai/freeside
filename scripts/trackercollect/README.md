# Trackercollect

`trackercollect` gathers advisory, stamped GitHub evidence for Freeside's
post-merge tracker reconciliation. It writes `snapshot.json` and `report.md`;
it never writes to the forge and does not decide wave state, path overlap,
startability, or mergeability. Its `contracts` subcommand reports contract
occupancy instead, its `unit` subcommand reports one issue's relationships
and claim state, its `schedule` subcommand reports issues that escape
scheduling, and its `claims` subcommand reports claim states a tracker's
text can't show; see Contract Occupancy, Unit Coordination Evidence,
Scheduling State, and Tracker Claims below.

The runtime requires Go 1.27.4 and an authenticated `gh` CLI with access to the
target repository. Run it from this module:

```sh
go build -o /tmp/trackercollect .
/tmp/trackercollect --repo github.com/freeside-ai/freeside --pr 910 --out /tmp/trackercollect-910
```

The pull request must already be merged. The command exits 0 for a complete
collection, 2 after writing artifacts that contain one or more `AMBIGUOUS`
entries, and 1 for a hard failure. A non-merged pull request fails before the
output artifacts are written. A prompt-backed direct unit has no forge issue
that proves its origin, so pass `--direct` to assert that provenance. Without
the flag, zero attributed closing issues produce an `AMBIGUOUS unit-origin`
entry; using the flag when the forge attributes a closing issue is a hard
failure.

A tracker's Units section may list a pull request directly with no work-unit
issue. `snapshot.json` (schema version 3) marks each unit's `kind` (`issue` or
`pull_request`). A pull request unit carries its PR facts (state, merged flag,
head and base refs, head repository, and stamp) and no Dependencies,
closing-PR, or stacked-on evidence, and is not read for issue comments. A
tracker whose Units section lists the merged PR's own number counts as a
containing tracker.

Run the built binary when its exact exit code is required. `go run` reports a
child exit status but returns its own nonzero status, so it cannot preserve the
collector's distinction between exit 1 and exit 2.

Every GraphQL connection has a finite page cap. Reaching it preserves the
partial evidence, records an `AMBIGUOUS` truncation entry, and returns exit 2.
Before using a snapshot for a tracker edit, follow the inventory-aware
freshness recheck in `docs/coordination.md`.

## Contract Occupancy

`trackercollect contracts` reports which open `kind:contract` issues hold an
active claim and whether the `coord:contract-active` label matches. It is
read-only: it reports label drift and people repair it. The label's lifecycle
is in `docs/coordination.md` (Contract Occupancy Label); the cap and the claim
gate it supports are in `AGENTS.md` (Contract Changes).

```sh
/tmp/trackercollect contracts --repo github.com/freeside-ai/freeside --out /tmp/contracts
```

`--cap N` sets the cap the active count is printed against (default 2). The
command writes `contracts.json` and `contracts.md`. Each open contract issue
gets one state, the first that applies:

| State | Rule |
| --- | --- |
| `active-daemon` | A daemon claim: the Freeside App's claim comment naming a `freeside-task-` task, of any age, whose marker is still present. |
| `active-pr` | An unreleased claim comment, expired or not, whose branch has an open PR from the canonical repository, by an author the claimant rule below counts, that closes the issue. |
| `active-lease` | An unreleased claim comment before its expiry. |
| `active-pr-legacy` | An open PR, by an author the claimant rule below counts, that closes the issue with no unreleased claim comment behind it. This is the usual state of a unit after its PR opens, since the claimant deletes its claim comment then. The name predates that rule. |
| `reserved` | A planning reservation comment less than 48 hours old. |
| `dormant` | A `deferral` with no milestone. |
| `expired` | An unreleased claim comment at or past its expiry. |
| `idle` | None of the above. |

A claim comment is the agent-setup work claim (`docs/coordination.md`,
Claiming): the `<!-- work-claim:v1 -->` marker, one
`` **Claim:** <holder>, branch `<branch>` `` line, and one
`**Expires:** <YYYY-MM-DDTHH:MMZ>` line. Its expiry is the written UTC
time, and editing that line extends it without reordering the claim. The
daemon's form names a task instead, `**Claim:** freeside-task-<task-id>`,
with `**Expires:** none`; `none` on a branch claim, a date on the daemon
form, a branch starting `freeside-task-`, or the daemon form posted by a
person is a malformed marker. So is a missing, repeated, or unparseable
line. A claimant releases a work
claim by deleting it, so this tool never sees a released one.

A `freeside-work-claim:v1` comment from before the switch is a legacy claim:
its `Claim: <branch>` line names the branch and it expires 48 hours after
its `created_at`. Legacy and work claims are ordered together by
`created_at`, then ID. Besides deletion, a legacy claim is released by a
release comment on the same issue whose `Releases-claim` names the claim
comment's ID; a release comment naming a work claim releases nothing. The legacy reader can
go (#4046) once 48 hours have passed since the switch merged and a
`contracts` run counts no legacy claim as live; a legacy claim that handed
off to a PR then reads `active-pr-legacy`, so only its ordering key is lost.

A PR closes the issue when the
forge lists that issue, matched by node ID, among the PR's closing issues, or
when the PR body carries a close keyword for its number. The body is read
because the forge lists no closing issue for a PR based on a branch other
than the default one, which is every stacked PR. A keyword quoted in a code
block, or in a code span that opens and closes on one line, closes nothing;
a span that crosses a line break is read as plain text. An open PR from a
claimed branch that does neither is named and keeps no claim alive. For an
`active-pr` or `active-lease` unit the report prints the ordering claim: the
earliest unreleased, unexpired claim comment by `created_at`, then ID.

A daemon claim has no expiry and no PR handoff, and a release comment naming
it releases nothing: it stands until an edit removes its marker or the
comment is deleted. It wins arbitration over any other claim on the unit, so
an `active-daemon` unit's ordering claim is its earliest daemon claim
whatever the order of the others, and its status in the claim list is
`daemon`.

The claimant rule (`docs/coordination.md`, Claiming) decides which markers
count. A marker counts when the forge gives its comment's author association
as `OWNER`, `MEMBER`, or `COLLABORATOR`, or when its author is the Freeside
App's bot account and the marker is a daemon claim. Any other marker, and
any other marker the App posts, is not counted and adds an
`AMBIGUOUS untrusted-marker-author` entry naming the comment. An open PR that
closes the issue follows the same author rule: it counts only when its
author association is one of the three or its author is the App. Any other
such PR is not counted and adds an `AMBIGUOUS untrusted-pr-author` entry
naming the PR, the unit it closes, and its association. Only a PR closing a
unit the report derives is judged, so an outsider's PR against an unrelated
issue adds nothing. The merged-PR collection above applies the marker rule
too: an uncounted marker is left out of `marker_comments` and its entry makes
the run exit 2.

`--app-account-id N` names the App's bot account by its numeric account ID
on the merged-PR collection and the `contracts`, `unit`, and `claims`
subcommands. The default is this repository's App,
`freeside-bennelsonweiss[bot]`, account 308829240. `0` trusts no App, so
every App marker and App PR is reported. A stale default fails safe the same
way: if the App is registered again under a new account, its markers and PRs
read as untrusted until the flag or the default names the new account. Look
the ID up from the `app/<slug>` author of the daemon's PRs:

```sh
gh api 'users/<slug>%5Bbot%5D' --jq .id
```

The four `active-*` states count toward the cap and expect the label.
`reserved` is counted separately and expects none. The findings are
`missing-label` (an `active-*` unit without the label) and `stale-label` (the
label on any other unit). An active count over the cap is stated and is not a
finding. For each unit the report names the open trackers whose Units section
lists it.

Exit codes: 0 for complete evidence with no findings, 3 for complete evidence
with findings, 2 when any `AMBIGUOUS` entry exists (artifacts are still
written), and 1 for a hard failure, including a usage error. With any
`AMBIGUOUS` entry the report states no active count, finding count, or clean
verdict, and `contracts.json` carries `complete: false` with null counts. The
entries are a truncated inventory, PR list, closing-issue list, or comment
page, a malformed marker comment, a marker comment or closing PR the
claimant rule doesn't count, an issue with more labels than one
page holds, and a tracker whose Units section is missing, repeated, or holds
an invalid issue number.

Known limits:

- A released reservation is one whose comment no longer carries the
  reservation marker. A reservation comment that keeps the marker reads as
  `reserved` until it is 48 hours old.
- Only open PRs are read. A claim whose PR closed unmerged before the
  claim's expiry still reads `active-lease`, so it can show a false
  `missing-label`.
- A released claim whose PR stays open with the close keyword reads
  `active-pr-legacy`: the PR would still close the issue on merge.
- Only the forge's current state is read. A claim comment left behind after
  its PR opened, or one whose PR arrived after the claim expired, reads
  `active-pr` with the claim comment as its ordering key. The unit is active
  either way; only the ordering key differs.
- A legacy `Claim #N` commit is not read: commit messages are never
  fetched. An open PR that claimed its unit only that way would read
  `idle`. None was open when this mode was added, and the protocol allows
  no new claim commit.
- A marker is read only in its canonical form: the marker alone on a line,
  outside a code block or list item. Any other form is not a marker and adds
  no `AMBIGUOUS` entry.

## Unit Coordination Evidence

`trackercollect unit` gathers, for one open issue, the evidence the Claiming
reads in `docs/coordination.md` ask for. It is read-only and optional. It
replaces none of those reads and decides nothing: whether the session may
claim or start is the session's call under the Coordination Gates in
`AGENTS.md`.

```sh
/tmp/trackercollect unit --repo github.com/freeside-ai/freeside --issue 1727 --out /tmp/unit-1727
```

The command writes `unit.json` and `unit.md`. Nothing is cached, so the
second Claiming read after posting a claim is a second run. The report holds:

- **Dependencies.** Each line of the issue's Dependencies section that leads
  with `starts-after`, `merges-after`, `stacked-on`, or `exclusive-with` and
  names at least one `#N` or `PR #N`, or that leads with `none`. An indented
  line that leads with no relationship belongs to the line above it.
- **`UNKNOWN relationship` entries.** Every other line of that section, word
  for word, and a Dependencies section that is missing or repeated. From
  every other open issue: an `exclusive-with` line with no target, and a
  line that carries both `exclusive-with` and the issue's number without
  declaring the pair. Either may declare a relationship the report cannot
  type. An open issue with no Dependencies section is searched whole for a
  line carrying both. On the issue itself, a typed line that carries
  `exclusive-with` and a `#N` outside its declared `exclusive-with` targets,
  and an `exclusive-with PR #N`, are entries too.
- **The direct exclusivity set.** The issue, the issues it declares
  `exclusive-with`, and the open issues that declare `exclusive-with` it.
  The set is not transitive.
- **Each member's claim state.** One state from the Contract Occupancy
  table, by the same rules and the same marker-author rule, with every claim
  and reservation comment's ID and `created_at` and every PR's number. Two
  more states exist here. `not-open` is a declared partner absent from a
  complete open-issue inventory: closed, or not an issue; its comments are
  not read. `UNKNOWN` is a member whose state the evidence does not
  establish; claims and reservations found for it are still listed, as
  retained evidence, with no ordering claim.
- **Open trackers.** Every open `tracker` issue whose Units section lists the
  issue, with its milestone.

`UNKNOWN` entries come first in the report. Each names evidence that was not
read or not understood:

- A page cap reached on the open-issue inventory, the open-PR list, a PR's
  closing issues, or a member's comments. Partial evidence is kept.
- A failed read of the open-PR list, a PR's closing issues, or a member's
  comments. The `contracts` command stops on these; this one keeps going.
- A malformed marker comment, or a marker the claimant rule doesn't count,
  among a member's comments, or an open PR closing a member whose author
  that rule doesn't count.
- An issue with more labels than one page holds, and a tracker whose Units
  section is missing, repeated, or holds an invalid issue number.
- A `kind:contract` issue. Its contract conflict set and the cap are not
  computed (AGENTS.md, Contract Changes); `trackercollect contracts` reports
  contract occupancy.

An unread comment page leaves that member `UNKNOWN`. An unread open-PR list
or closing-issue list leaves every open member `UNKNOWN`, because any of
them may hold a PR-backed claim. A truncated open-issue inventory leaves an
absent partner `UNKNOWN` and may hide reverse declarations and trackers.
With any `UNKNOWN` entry the report calls no list empty.

Exit codes: 0 when every read finished and every Dependencies line was
typed, 3 when every read finished and at least one `UNKNOWN relationship`
exists, 2 for any other `UNKNOWN` entry (artifacts are still written), and 1
for a hard failure with no artifacts: a usage error, a failed open-issue
inventory read, or an issue that is closed, missing, or absent from a
truncated inventory. Exit 2 wins over exit 3.

Limits, beyond those of the claim states above:

- Only the Dependencies section is read. On an issue that has one, a
  relationship stated elsewhere in the body is not seen. A comment is never
  read for relationships.
- A line inside a fenced code block or an HTML comment is not read.
- The keyword is read only as `exclusive-with`. "Exclusive with #N" on
  another issue is not reported.
- A relationship counts only when it leads its line. On another open issue,
  a mid-line `exclusive-with` that names no target and does not mention this
  issue's number is not reported.
- Prose wrapped onto an unindented line becomes its own `UNKNOWN
  relationship` entry.
- A pull request is never a set member. `exclusive-with PR #N` on another
  issue is an entry only when `N` is this issue's number.
- Other open issues are scanned for `exclusive-with` only. The targets of
  `starts-after`, `merges-after`, and `stacked-on` are listed, not read.
- The contract conflict set and the cap are not computed.

## Scheduling State

`trackercollect schedule` reports the open issues whose milestone and
tracker listing disagree, and the open issues no deferral sweep selects. It
is read-only and repairs nothing: the wave-planning sweep runs it and
repairs what it lists (`.claude/skills/plan-wave/SKILL.md`). The rule that
milestone and listing publish together is in `docs/coordination.md`
(Work-Unit Issues and Tracking Issues).

```sh
/tmp/trackercollect schedule --repo github.com/freeside-ai/freeside --out /tmp/schedule
```

The command writes `schedule.json` and `schedule.md`. It reads the open-issue
inventory once; each open `tracker` issue's Units section supplies the
listings, and a tracker with no Units section lists nothing, as the wave
tracker does between its creation and Close Out. An entry under a `### Owner-run` heading is not a scheduling
listing, so it neither schedules its issue nor needs a milestone. Only a
tracker that carries a milestone schedules: that is the wave tracker, and an
ad hoc tracker's units start by fiat without one. Trackers are never
entries. Each entry has one of three kinds, and an issue can carry more than
one:

| Kind | Rule |
| --- | --- |
| `milestone-unlisted` | An open issue carries a milestone, and no open tracker with that milestone lists it outside Owner-run. |
| `listed-unmilestoned` | A milestoned tracker lists an open issue outside Owner-run, and the issue lacks that tracker's milestone: it has none or another one. |
| `invisible` | An open issue has no milestone and none of the `deferral`, `needs-human`, or `tracker` labels, so neither the scheduling door nor any sweep selects it. |

Every entry names the open trackers that list the issue in any group, so a
fiat unit an ad hoc tracker lists reads as `invisible` with that tracker
beside it.

Exit codes: 0 for complete evidence with no entries, 3 for complete
evidence with entries, 2 when any `AMBIGUOUS` entry exists (artifacts are
still written), and 1 for a hard failure, including a usage error. With any
`AMBIGUOUS` entry the report states no entry count or verdict and
`schedule.json` carries `complete: false`. The entries are a truncated
open-issue inventory, an issue with more labels than one page holds, and a
tracker whose Units section is repeated or holds an invalid issue number.

Known limits:

- A listing is read only from a `- [ ] #N` or `- [x] #N` line in the Units
  section. Exit and Notes may cite an issue without listing it.
- The Owner-run heading is matched by its text alone, at any level; a group
  runs to the next heading at its level or above.
- Closed issues are not read. A merged unit still listed on a tracker is no
  entry.

## Tracker Claims

`trackercollect claims` reports, for each open `tracker` issue, the claim
states its text can't show. It is read-only and repairs nothing; a status
session runs it beside merge cleanup's `tracker-refresh.sh`, which checks
**Startable now** drift (`docs/coordination.md`, Tracking Issues). It
decides no authorization or startability, so claims are still queried live
before claiming.

```sh
/tmp/trackercollect claims --repo github.com/freeside-ai/freeside --out /tmp/claims
```

The command writes `claims.json` and `claims.md`. It reads the open-issue
inventory and open PRs once, then each open listed unit's comments once,
however many trackers list it. A tracker's units are every entry in its
Units section, Owner-run included. Its fences come from the Status
section's one Mermaid block, the way `tracker-refresh.sh` reads them: a
node on its own line, `id["label"]` or `id[["label"]]`, maps to the first
`#N` in its label, and a `class <ids> fenced` line marks it. The
**Fenced:** bullet is prose and is not read. Claim state comes from the
same code as the `unit` and `contracts` subcommands, so the claim,
release, expiry, and marker-author rules match theirs.

| Finding | Rule |
| --- | --- |
| `fenced-but-claimed` | A unit the diagram fences is `active-daemon`, `active-pr`, `active-lease`, or `active-pr-legacy`. Someone is working on it anyway, which often means a fence was lifted somewhere the tracker doesn't record. |
| `stale-claim` | A unit has a claim past its expiry, no daemon, live, or PR-backed claim, and no open PR closing it. The finding names each expired claim's comment ID, branch, and `created_at`. |

An expired claim beside a daemon claim or behind a newer live one is no
finding: the unit is occupied.

These are `UNKNOWN` entries, never findings, for what they affect:

- **A unit:** an unreadable comment or PR page, a page cap reached, a
  malformed or untrusted marker, a closing PR from an untrusted author, or
  truncated labels.
- **A whole tracker:** a repeated Units section, an invalid unit number, a
  task-list line in Units that isn't `- [ ] #N`, a missing or repeated
  Status section or Mermaid block on a tracker that lists units, a
  `class` line that doesn't parse, a listed unit with no node line of its
  own, or a node ID labeled with two units. A fence or a unit could hide
  in any of these. `tracker-refresh.sh` also rejects the unit-line,
  `class`-line, and node-line cases.
- **A listed unit missing from an open-issue inventory that stopped at the
  page cap.**

Exit codes: 0 for complete evidence with no findings, 3 for complete
evidence with findings, 2 when any `UNKNOWN` entry exists (it wins over 3;
the findings retained evidence supports are still listed), and 1 for a
hard failure: a usage error, a failed open-issue inventory read, or an
artifact write failure. With any `UNKNOWN` entry the report states no
finding count or verdict and `claims.json` carries `complete: false`.

Known limits:

- A tracker with no Units section lists nothing and is skipped, as the
  wave tracker is before Close Out.
