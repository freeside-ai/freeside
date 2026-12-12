# Tracker Comment Templates

Six records: five an exit run or its preparation writes on the tracker,
and the Ready For Owner Record, which goes on the proof issue (on the
tracker when there is none). The diagram follows
`docs/tracker-format.md` (§status) with Freeside's additions in
docs/coordination.md (Tracking Issues); this file only fixes the section
order so consecutive runs read alike. Replace every bracketed placeholder;
delete a section that has nothing to say rather than leaving it empty.

## Exit-Run Comment

````markdown
<!-- freeside-<tracker>-exit-run:<run label> -->
## <Tracker Name> Exit Run: <Target> (<run label>)

**<Bottom line: can the tracker close? If not, what stands between here and
closure, in two sentences.>** Proposal: <every finding that isn't fixed
in-run Deferred; the ones suggested to block on, in one line>. Dispositions
below are a proposal until the owner adopts them.

*Status revision <date>: <what changed since the comment was posted>.*

Evidence basis: the run itself from `main` at `<sha>`, the state root
`<name>`, the operator's reports on <devices>, and screenshots attached to
<issues>. No unit issue's checklist was edited.

**Delegation:** <"<the owner's grant, in their words>" (owner, <date>),
then each delegated `prod` command and its result, one per line, with the
backup recorded as taken and never its path; then each settings section,
host count, or pool limit it changed, one per line, any host path or
secret cut: its old value, its new value, and its restore result, "kept:
<the contract's clause>", or "not restored: <why>"; or "none: every `prod`
command was the operator's">.

**Handover:** <whoever ran the commands, operator or delegated, one case:

- "not paused: `prod` wasn't executing (`"executes":false`,
  `"pause":null`)", and nothing more in this entry;
- "paused by the run (<operator or delegated>)": before, the status's
  `"executes":true` and `"pause":<value>`; `execution pause`: <its last
  line, or the error>; after, `"executes":false` and
  `"pause":{"state":"released"}`;
- "found paused": before, `"executes":false` and
  `"pause":{"state":"released"}`, which doesn't show whether `prod`
  executed before that pause. When this run recorded the pause before it
  stopped and continued, copy that handover's values here too and link its
  comment;
- "stopped at the handover": what each command that ran printed, and
  whether a pause was recorded; or
- "not reached", for a run that stopped before the handover, and nothing
  more in this entry.

Give the values the status printed, and cut any path or secret from quoted
output.>

- **Under the pause:** <each deputy pass that ran under it (rehearsal,
  seeded, real run) and whether it completed; or "none">
- **Hand-back:** <"pending: the pause is in force" until Close Out, or
  "pending: a pause may be in force" when no status could be read; then
  "<date> (<operator or delegated>)", the `execution resume` result, and
  the status after it: `"pause":null` and `"executes":<value>`, which must
  be `true` when `prod` executed before the run; or "did not complete
  (<date>)", what each command printed, a rig-lease warning included, or
  that none ran, and what is left to do; or "none" when the handover
  stopped and the status showed no pause in force>

### The Run

| Step | Result |
| --- | --- |
| Configuration rehearsal | <link to the Ready For Owner Record this run started from (SKILL.md, Prepare Without The Owner); its build SHA and the base ref's tip it built; when the run's build SHA differs from a surface's, that SHA and the `image` and `macos` lines of `scripts/runtime-diff.sh --surfaces` from the surface's SHA> |
| Rehearsal | <fixture pass: the pass's build SHA, and when the real run started from a newer tip, that SHA and the `scripts/runtime-diff.sh` verdict line; root; settings digest; canonical issue; task and run ids; `billable_cost`; record checks, alerts raised, clean shutdown: passed or the finding> |
| Seeded pass, <gate> | <the mechanism and its command; build SHA; root and each difference from the rehearsal, or the scenario's name; task and run ids; the record fields that show the response; `billable_cost`> |
| State root | <fresh or retained; onboarding profile; anything the current daemon refused; if retained, the system-health items resolved at the pairing checkpoint (id and action) and any advisory ones left open, with why> |
| Clients | <each client in the run, its build commit only, and the clause that names it or the condition that brought it in, or "none: no clause names a device"; no addresses, device names, or pairing codes; the iPhone's notifications switch: off, or on from `<time>` for <gate>> |
| Campaign <n>, specification | <run id; outcome; with the gate on, the clause that tests it, who approved, on which device, and which actions the card offered; otherwise "accepted by policy, gate off"> |
| Campaign <n>, implementation attempt <k> | <run id; outcome; if failed, the finding and whether an item was raised> |
| Review | <review id; model and reasoning; instruction digest; round outcomes> |
| Task record | <`freesided inspect task` read: task id, `as_of_revision`, publication outcome and its head; each record check passed or failed; ready item and its offered actions> |
| Publication | <PR link; base to head; branch; whether merged and by whom> |
| Completion fact | <the recorded completion row after the merge, or why none> |
| Spend | <per role; total; review cost owner> |

**Gates:** the contract's gate table (`references/checkpoints.md`) with a
Result column: passed, failed with the finding, or not measurable as
recorded before launch.

| Gate | Trigger | Expected on Mac | Expected on iPhone | When | Result |
| --- | --- | --- | --- | --- | --- |
| <gate> | <real, synthetic, seeded, or none> | <expected> | <expected> | <point in the run> | <result> |

**Exit-proof unit (#<n>):** <each Acceptance clause's claim in its own words
(actor: <its `Actor:` line>): evidenced by <row or record>; out of this run,
replaced by #<m>, merged with <its evidence>; or not evidenced and why> ...
The unit's checkboxes and state are untouched until the owner accepts the
run.
**Measure:** <live> of <total> clauses live; <owner> of <live> live clauses
with an owner actor (`scripts/check-proof-clauses.py` summary: <its line>).
Findings first seen in preparation: <n> (<issues, or none>); first seen in
the owner phase: <n> (<issues, or none>). Owner turns in the owner phase:
<n>, the messages the owner or operator sent between the go-ahead message
and Close Out.

**Actions exercised on real items:** <action (card, device)> ...
**Not evidenced this run:** <action: why; what covers it instead> ...
**Synthetic-trigger proofs:** <alert: `freesided raise-item` command; item
ID and its `status` in the task record, or for `stall` its listing in
`freesided inspect health`; where the card showed and what it said,
per device; the notification only where the gate expected one> ... These
items were raised by command, not by the condition: they prove the item
reaches the clients and how it displays, and the daemon's tests prove the
condition raises the item.
**Seeded-condition proofs:** <gate: the mechanism and its command; the
pass it ran on; the record fields that show the response, such as a line's
`passed_over` or a run's hold and reset> ... These conditions were seeded
or injected, not produced by the provider: they prove what the daemon does
once the condition holds.

### Findings

Severity and exit disposition are separate. "Deferred" means
deferral-labeled now and swept at the next planning; the proposal defers
every finding that isn't fixed in-run. The owner's answer can make one
"Required" (merge before exit) or "Investigate" (diagnose before exit and
fix any proven gap); those rows appear with the status revision that
records it.

**Suggested to block on:**

- #<n>: <which stated outcome it contradicts, in one line>.

| Issue | What's wrong | Sev | Disposition | Reason or trigger |
| --- | --- | --- | --- | --- |
| #<n> | <one line> | P<1-3> | Fixed in-run, PR #<n> | <why every run would hit it> |
| #<n> | <one line> | P<1-3> | Deferred, suggested to block on | <which stated outcome it contradicts> |
| #<n> | <one line> | P<1-3> | Deferred | <trigger that promotes it> |
| #<n> | <one line> | P<1-3> | Required (owner, <date>) | <which stated outcome it contradicts> |
| #<n> | <one line> | P<1-3> | Investigate (owner, <date>) | <what a proven gap would require> |

Not filed: <symptom>, covered by #<n>; <symptom>, appears covered by #<n>,
please confirm.

Conditionally blocking, needs one check before deciding: <#n: the check>.

### Start Order (For The Adopted Exit Set)

<Leave this section out of a proposal. Add it with the status revision that
records the owner's Required and Investigate findings.>

Prerequisites: <what is already merged; `main` at `<sha>`>.

**Startable now (structural only):** <each unit as a bare `#N`, or
`#N (contract)`; or why none is startable>.

**Typed chains:** <every arrow is `starts-after` unless marked>.
#a → #b → #c; #d → #e. <Units with no relationship start freely and are
not listed here.>

**Critical path:** <chain>, <n> units.

**Landing order:** <each `merges-after` pair, which only the owner's
approval order or `--order` enforces; or none>.

**Tier A units:** <units on a Tier A path, which keep refute-first, a
fresh-context review, and a decision note; or none>.

```mermaid
flowchart LR
    i<A>[["#<A> <three to five words>"]]
    i<B>["#<B> <three to five words>"]
    i<C>["#<C> <three to five words>"]
    i<A> ==> i<B>
    i<B> -.-> i<C>
    classDef contract fill:#fde2c8,stroke:#c2410c,color:#000
    classDef owner fill:#e5e7eb,stroke:#6b7280,stroke-dasharray:5 5,color:#000
    classDef startable stroke:#15803d,stroke-width:3px
    classDef investigation fill:#fff2cc,stroke:#a80,color:#000
    class i<A> contract
    class i<B> startable
```

**Legend:** thick arrow critical path · arrow starts-after · double border merged · green outline startable now · orange contract · grey dashed owner-run.

**Edges:** dotted arrow `merges-after`; a `stacked-on` edge is labeled.
Yellow fill marks a required investigation. Deferred issues are omitted.

**Authority:** each unit issue's Dependencies field is authoritative; this
digest and diagram are projections, and where they diverge the issue wins
and this comment and the body index get repaired. Grounded at `main`
`<sha>`.

### What I Verified And What I Didn't

- Passed: <the pipeline end to end; the task record from `freesided inspect task`; checks on in-run fix branches>.
- Checked: <read-only inventories; source traces, with file:line>.
- Not run: <walkthrough steps not done; devices unavailable; any fix>.
- Caveat: <store edit with backup path; anything that makes the state root unclean evidence>.

### Decision-Note Disposition

<This comment records the run and proposes dispositions; it changes no
policy. If the owner adopts <the reinterpretation>, that is a lasting
decision and gets a devlog note in its own PR.> Reusable run mechanics live
outside the repository at <redacted location>.
````

## Ready For Owner Record

One comment on the proof issue, posted when every preparation step has
passed (SKILL.md, Prepare Without The Owner). It holds no pairing code,
credential, device identifier, or address, and no value from the machine
file. Quote no output that carries one. Count one only from an owner, member,
or collaborator (docs/coordination.md, Claiming): the repository is public.

The digests compare this record with a later run, so take them with these
commands, just before the rehearsal and again before posting, and record
only the hexadecimal digest. When the template's
`pass.json` names a `base`, `exit-root.sh` merges that pass in from the
checkout it runs in, whatever `--build` names. Run the first command in
that checkout's `scripts/exit-root/passes/<base>` too, for the record and
again in the run's checkout for the comparison:

```sh
(cd <template dir> && find -L . -type f ! -name .DS_Store -print0 | LC_ALL=C sort -z | xargs -0 shasum -a 256 | shasum -a 256)
shasum -a 256 <machine file>
```

The image-input digest covers only what the image builder reads from the
template and machine file: each template's `repository` without
`base_sha` (the base pass's too, when there is one), and the machine file's
`settings.repository` without `base_sha`, its `exit_root.onboard_args`,
`exit_root.repositories`, and `exit_root.rehearsal` (`builder_flags` and the
`sources.json` render in `scripts/exit-root.sh`). A credential or lineup
change leaves it alone, so it lapses only the lineup probe (SKILL.md, When
it lapses). Record the three hexadecimal digests, or two with no base pass:

```sh
jq -cS '.repository // {} | del(.base_sha)' <template dir>/settings.json | shasum -a 256
jq -cS '[(.settings.repository // {} | del(.base_sha)), .exit_root.onboard_args, .exit_root.repositories, .exit_root.rehearsal]' <machine file> | shasum -a 256
```

```markdown
<!-- freeside-<proof issue>-ready-for-owner:<short build sha> -->
## Ready For Owner: <Proof Name>

**Preparation passed on build `<full sha>`. The owner phase needs about <n>
minutes of the owner.** <What wasn't covered that the owner should know
before booking, in one sentence, or leave this out.>

<With more than one project, repeat the project rows below and the What
Passed lines for each.>

This record is current for a run while each surface below is (SKILL.md,
Prepare Without The Owner, When it lapses): each lapses on its own, judged
by `bash scripts/runtime-diff.sh --surfaces <its sha> <run sha>` from the SHA
its row names, and by the digests and lineup below.

### What Was Rehearsed

| Input | Value |
| --- | --- |
| Build | `<full sha>` |
| Project tip | `<owner/repo>` `<base ref>` at `<sha>` |
| Template | <location, relative to the home directory or the repository>; sha256 `<digest>`; base `<name>` sha256 `<digest>`, or no base; with several targets, one digest for each, naming the one rehearsed |
| Machine file | sha256 `<digest>` |
| Image inputs | template sha256 `<digest>`; base sha256 `<digest>`, or no base; machine file sha256 `<digest>` |
| Lineup | <each writer role's model and effort; judgment's; review's> |
| Root | `<root name>` |
| Attempts | <used, across reopenings> of <budget> |

### Surfaces

| Surface | Proven on | Evidence |
| --- | --- | --- |
| Image and recipe proof | build `<sha>` | <this record's root, or a link to the record that carried it> |
| Lineup probe | build `<sha>` | <this record's root, or a link to the record that carried it> |
| `<each macos_host argv>` | project tip `<sha>` | <this record, or a link to the record that ran it>; <none in the recipe> |
| `freesided macverify check` | build `<sha>` | <this record, or a link>; <or the settings name no executor> |
| `prod`'s image serves the tip | build `<sha>` | project tip `<sha>`; tip recipe digest `<digest>`; `prod` build commit `<sha>`; verdict `<serves or blocked: reason>`; <or not a proof on the installed `prod`> |

### What Passed

- Host: <OS and CPU; `container` version; each `not read:` section, with whether the proof needs it>.
- Headroom: pressure level <n>; <free> of <needed> MiB, read at <UTC time>.
- Rehearsal: image `<image ref>`; recipe commands run in the image: <n>; lineup probe: <result per role>.
- `macos_host` commands, each run outside the executor slot from a `git archive` of the project tip: <each argv: exit code; both results when it ran twice>, or none in the recipe.
- `freesided macverify check`: <exit code>, or the settings name no executor.
- `prod`'s image: <`serves`, with the admitted image's ref and recipe digest; or `blocked`, with its reason>, or not a proof on the installed `prod`.

### Blockers

- <Each blocker: what blocks the run, and the owner action that clears it, from `prod-serves-tip.py`'s `owner_action`.> <Or: None.>

### Not Covered

- Onboarding's review and approval.
- `prelaunch`.
- The submit.
- A private repository's image: <not this project; or the image, its recipe commands, and the lineup probe, first run at onboarding>.
- <each history command's argv>: no candidate exists before the run.
- <each `macos_host` command that failed only because it ran outside the slot: the line that shows it, quoted>.

### Findings First Seen In Preparation

- #<n>: <one line; fixed by PR #<n>, or why it fails no step>. <Or: none.>

### Owner Actions, In Order

| # | Action | Where | Minutes | Source of the estimate |
| --- | --- | --- | --- | --- |
| 1 | <action> | <Mac, iPhone, GitHub, chat> | <n> | <an earlier run's record, linked, or "agent's estimate, not timed"> |
```

A record that lists a blocker keeps the gate closed (SKILL.md, Prepare
Without The Owner): the session's one ask is its owner action, and the
Owner Actions table below is for the run after it clears.

The owner actions are the contract's and the checkpoint lists'
(`checkpoints.md`) this proof will use, in the order the run reaches them,
for only the devices a live clause's `Actor:` line names.
The bottom line's minutes are their sum.

## Exit-Preparation Comment (Preparation Attempt)

One comment on the tracker per attempt that ends with no ready record, and
one for a stop that spent no attempt (SKILL.md, Prepare Without The Owner).
The no-secrets rule above applies.

```markdown
## Exit Preparation: <Proof Name> (#<preparation unit, or the proof when it has none>), Run <k>, Attempt <n, or none spent> of <budget>

**<Bottom line: which step failed, and whether another attempt follows, in
two sentences.>** <For a stop, the one ask: the budget, the enrollment
(its command goes in the session's last message, not here), the host's
memory, or the finding to assign.>

Evidence basis: build `<sha>`, project tip `<sha>`, root `<name>`. No
operator took part.

| Step | Result |
| --- | --- |
| Clause check | <its `summary:` line; its `refused:` lines; or no proof unit> |
| Host | <as the ready record's Host line> |
| Headroom | <pressure level; free and needed MiB; time; "no attempt spent" when it failed> |
| Rehearsal | <passed; or the step it reached and the refusal or error, verbatim; whether it reached the image build> |
| `macos_host` commands | <each argv: exit code; or not reached> |
| `macverify check` | <exit code; not reached; or no executor> |

**Handover:** <"not reached" from a preparation session; otherwise as the
exit-run comment's Handover entry, with its Under the pause and Hand-back
lines>

**Attempts used:** <n> of <budget>, across reopenings.

**Findings:** #<n>: <one line>. <Or: none.>
```

## Exit-Preparation Comment (Run Blocked Before Launch)

```markdown
## Exit Preparation: <What Blocked It>

The requested exit exercise targets <target link>, in <mode>, with the
source text: > <exact text>.

**Blocked by <#n or condition>.** At `main` `<sha>`, <one sentence on why
the run cannot start>. <What a workaround would test instead, and why that
is not the requested path.>

Preparation verified: <target prerequisites closed; no open PR for it;
credentials; app access; environment>. Not verified: <list>.

**Delegation:** <"<the owner's grant, in their words>" (owner, <date>),
then each delegated `prod` command and its result, one per line, with the
backup recorded as taken and never its path; then each settings section,
host count, or pool limit it changed, one per line, any host path or
secret cut: its old value, its new value, and its restore result, "kept:
<the contract's clause>", or "not restored: <why>"; or "none: every `prod`
command was the operator's">.

**Handover:** <as the exit-run comment's Handover entry, with its Under
the pause and Hand-back lines>

No production run, submission, specification approval, or target PR was
created. <Anything that was created or spent: onboarding, images, a filed
issue.> The tracker stays open.

Resume after <condition>, using <the documented path>.
```

## Exit-Preparation Comment (Mid-Wave Rehearsal)

One comment per attempt, posted when the attempt ends, whether or not a
pass completed (SKILL.md, A Mid-Wave Rehearsal).

```markdown
## Exit Preparation: Mid-Wave Rehearsal (#<unit>), Attempt <k>

**<Bottom line: did a pass complete, and which of the unit's Acceptance
lines does this attempt evidence, in two sentences.>** <What stopped it, or
what needs an owner call.>

Evidence basis: `main` at `<sha>`, the state root `<name>`, and the task
record. No operator took part beyond the Handover entry's commands, and no
unit issue's checklist was edited.

**Handover:** <as the exit-run comment's Handover entry, with its Under
the pause and Hand-back lines>

### The Pass

| Step | Result |
| --- | --- |
| Rehearsal | <as the exit-run comment's Rehearsal row; for an attempt that stopped, the step it reached and the refusal or error, verbatim> |
| Seeded pass, <line> | <as the exit-run comment's Seeded pass row> |
| Spend | <per role; total> |

**Acceptance (#<unit>):** <each line in its own words: evidenced by <row
or record>, not evidenced and why, or needs an owner call>.

### Findings

<The exit-run comment's Findings section, with the proposal.>

### What I Verified And What I Didn't

- Passed: <...>.
- Checked: <...>.
- Not run: <...>.
```

Record the owner's answer as a dated status revision under the bottom
line: the pass accepted, and any Acceptance line the owner narrowed or
moved to the exit proof.

## Tracker Body Update

Make these edits to the body in the same operation as the comment, after
reading the current body:

- When the exit set isn't empty, add one bullet to `## Exit` linking the
  exit-run comment as the owner-approved (or proposed) exit follow-up,
  ending with `Evidence:` and the exit-set units, chained as
  `Evidence: #N, then #M` when the proof lands in steps, so "all units
  merged" is no longer read as sufficient on its own. If Exit already
  has six bullets, the format's maximum, extend the closest existing
  bullet's text and Evidence instead. A clean run adds no Exit bullet: the
  comment is the record, and the owner ticks the existing bullets.
- Add the exit set, the findings the owner made Required or Investigate
  before exit, to `## Units` as bare `- [ ] #<n>` lines in its one flat
  list. On a wave tracker, listing is half of scheduling (AGENTS.md Work
  Units): set the phase milestone on each in the same edit. An ad hoc
  tracker schedules nothing and sets no milestone. A `needs-human` finding
  in the exit set goes under `### Owner-run`, unmilestoned.
- Keep a deferred finding out of Units and the diagram on either kind of
  tracker. Record the adopted dispositions in the Notes block, one bullet
  per disposition group with its date and a link to the comment, for
  example `**Deferred beyond exit (owner-adopted <date>):** #<n>, #<m>.`
  The comment's table stays the full record.
- Refresh the Status section: add the exit-set units as nodes with their
  edges and recompute **Startable now**, so the body and the comment
  project the same state.
