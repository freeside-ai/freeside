# Place Every Role and Judgment Call on Any Eligible Host

Chose to let every agent role's cordoned launch and every judgment call run
on any eligible execution host, under any admitted provider, over keeping
the specifier, the researcher, the reviewer, the shadow reviewer, and
judgment calls on the daemon's host. Import, publication, credential probes,
every forge credential, and every durable record stay the daemon's. Plan
revision 155 updates Sections 5.4, 5.7, 5.13, 7, 10, 11, 13, and 14 of
`docs/plan.md` (#4395). Nothing in it is built yet.

## What This Supersedes and Revisits

- **Revision 94's decision 14 is superseded.**
  `devlog/2026-10-22-1042-execution-hosts.md` kept review launches on the
  daemon's host "in the first increment", to be filed "when placement
  evidence shows review launches waiting". It was held for sequencing, not
  safety. The owner's decision of 2026-11-24
  (`devlog/2026-11-25-0151-cordoned-runs-on-hosts.md`) was already wider:
  "Every stage is independent in principle and runs on any capable host,
  except where locality argues otherwise."
- **Revision 150's decision 6 is revisited.**
  `devlog/2026-12-09-0934-cordon-every-role.md` kept the newly cordoned
  roles on the daemon's host for that revision, to be revisited "when fleet
  placement for those roles is scheduled". This revision is that
  scheduling. Decision 6 isn't reopened for revision 150: #4419, #4420, and
  #4422 still build those roles' cordoned launches on the daemon's host
  first.

Neither note is edited. Both stay as the record of their revisions.

## Owner Decisions (2026-12-09)

1. **Import, publication, and credential probes stay on the daemon's host.**
   Chose keeping them the daemon's own work over placing them with the
   roles. "Import and publication can stay on daemon, I'd say credential
   probes too". They hold the forge credentials and the durable records,
   which no host is trusted with.
   - *Revisit when:* a later revision moves the daemon itself or a forge
     credential.
2. **Judgment calls may run on any host.** Chose placing them like any
   launch over keeping them on the daemon's host. "not sure there's a reason
   to keep judgement calls there".
   - *Revisit when:* a site's answer must be trusted further than its host,
     or the fallback below turns out to carry most calls anyway.
3. **No placement rule separates a review from its candidate's writers.**
   Chose no rule over sending each review to a host other than its
   writers'. "Unless you can make a good case I don't see a need for that
   rule". No good case was made: such a rule blocks a poisoned shared cache
   but not the candidate's own content steering its reviewer, and the plan
   already names the project's CI and the owner's review as the independent
   checks. The plan names what remains the shared-host review residual.
   Review of this revision found two more things a rule would block, which
   the decision didn't weigh (Refute-First Findings, below). One
   compromised host could supply both a candidate's passing checks and its
   clean review. And on a host that honors the Simulator or desktop-control
   setting, an uncordoned writer runs outside the rule file, so an injected
   one can plant what its own candidate's review later runs there, or
   reach another candidate's review running beside it and the credential
   that review holds, with no host compromised. Before this revision every
   review ran on the daemon's host, which never honors those settings. The
   decision stands in the plan text, which states both as residuals, and
   the PR puts them to the owner as the case the decision asked for, with a
   narrower rule as an option: no review on a host that honors either
   setting. Its cost isn't small: on a fleet where every extra host holds
   an uncordoned proof, it sends every review back to the daemon's host.
   - *Revisit when:* a review is found steered by something a writer left
     on a shared host outside its candidate, or the owner judges either
     case worth a rule.
4. **Codex and Antigravity run wherever Claude does.** Chose provider-blind
   placement over a per-provider host rule. "We're going to want codex and
   antigravity on all the fleet. They're just different providers... they
   should be swappable wherever." Each harness still runs cordoned only on
   its own conformance record, which is a proof, not a placement rule.
   - *Revisit when:* #4394 finds a credential that no cordon rule can keep
     from a run's commands.
5. **The owner signs Antigravity in on each host,** as fleet setup, into a
   home Freeside owns there, over the daemon carrying one sign-in to every
   host. "the way we did fleet for google before is we signed in manually
   for t3 on each host. We might need a version of that". The daemon still
   never reads, refreshes, copies, stages, or substitutes the sign-in.
   - *Revisit when:* Google offers a supported way to provision a sign-in
     without a person at each host.
6. **One Antigravity account may be signed in on every host,** as T3 Code's
   is, over one account on one host. "if t3 did it we probably can too". It
   stays one identity, with no pool and no routing across accounts. The
   terms weren't re-read for it: this is the owner's reading, on that
   precedent.
   - *Revisit when:* Google's terms or enforcement treat several signed-in
     machines as sharing or pooling.

## Planning Defaults (the Owner's to Change)

The owner decided none of these. The revision states each as the plan's
rule so the text is complete, and the PR lists them again for review.

- **Placement order.** The specifier, the researcher, the reviewer, and the
  shadow reviewer go to the least loaded eligible host. Starting with the
  host that holds the task's worktree stays a rule for writers and checks,
  which use that worktree.
- **Judgment-call fallback.** The daemon's host can always run every call,
  outside the cordon as today, and placement falls back to it when no extra
  host can take the call. Nothing moves a running call. A call lost with
  its host fails like any failed call and its site returns its fail-safe.
  Without the fallback, a fleet outage would turn every fail-safe into an
  interruption.
- **A call on an extra host runs under the cordon,** started by the program
  that starts runs, as every cordoned launch there is. It keeps the call launch
  shape and its per-build proof, and it takes no place in the host's
  cordoned count. The no-tools proof, not the cordon, is still what makes a
  call safe.
- **Administrator policy file.** An extra host takes a harness's call
  launches only while its current proof shows that harness's administrator
  policy file absent. A host that has one is closed to those call launches
  only. This settles for extra hosts a question #1424 leaves open; the
  daemon's host keeps today's residual until #1424 settles it.
- **Codex.** A Codex launch's access-only credential file travels with its
  launch, and the daemon keeps and refreshes the store on its own host. The
  rule is stated for every provider, and a cordoned Codex launch still
  needs its conformance record. Whether a run's commands can read the file
  is unmeasured until #4394 reports. If the spike finds no rule that keeps
  it from them, the plan sends the question back to the owner before a
  Codex launch runs cordoned on an extra host.

## Consequences Chosen While Writing

These follow from the decisions and defaults above, and each is also the
owner's to change.

- **The sign-in check runs on its host.** Whether a host's Antigravity
  sign-in is current can be found only on that host, because the sign-in
  never leaves it. So it is the one credential check that doesn't stay on
  the daemon's host, an exception to owner decision 1 that decision 5
  forces. It uses only the CLI's supported interfaces and reads no
  credential.
- **Two host states close a host to one kind of launch.** A missing or
  lapsed Antigravity sign-in closes a host to Antigravity launches, and an
  administrator policy file closes it to that harness's call launches. The
  host stays eligible for everything else. Placement states both without
  naming a provider.
- **A lost host's specification, research, and review launches** are
  recovered as a writer's are: the stage waits, and outputs are accepted
  only from a run whose end the returning host shows.
- **Antigravity's fallback is the issue contract's.** If #4394 finds that
  a run's commands can read a per-host sign-in and no rule denies it,
  Antigravity stays in a ward on the daemon's host until a rule does. For
  Codex the same finding returns to the owner instead, as the
  implementation plan asked: owner decision 4 would then need a second
  look. That gate is on an extra host only; #4422's cordoned Codex review
  on the daemon's host stays under revision 150's conformance rule.
- **Left open for the units.** How an enrollment's generations, its
  standing approval, and its identity lease record a sign-in per host:
  today a generation is appended at each sign-in, the approval ends when
  the owner signs in again, and one lease keeps a sign-in apart from every
  run, so read as written one host's sign-in would supersede every host's
  runs. Also which eligible host takes a call; whether the pre-job probe
  runs before each call on an extra host; and how a cordoned Antigravity
  launch keeps the telemetry and update hosts away under `host_open`, which
  the ward's allowlist does today.

## New Residuals the Revision States

Section 14 carries each of these, and none is hidden behind an earlier
acceptance.

- **A host supplies what the daemon validates.** A specification, a
  research report, review findings, and a judgment answer from a host are
  untrusted input, validated on the daemon's host. Validation can't tell an
  honest output from a well-formed dishonest one, so a compromised host can
  report a clean review or return any answer inside its site's bounds. A
  check's verdict was already the host's, so one compromised host can pass
  its own candidate through both its checks and its review. Import's gates
  on the daemon's host, the project's CI, and the owner's review stay
  behind them.
- **The run account differs by host.** Revision 150 accepted the specifier,
  researcher, and reviewer residuals for the daemon's host, where the App
  key and the owner's credentials sit on the same account behind the
  denials. On an extra host the owner's unconfined sessions share `agent`,
  so such a run reads their environment and whatever else on `agent` the
  denials don't name.
- **A stored sign-in.** A host that stores an Antigravity sign-in exposes
  it to everything inside that host's trust for as long as it lasts, and
  one account signed in on every host is exposed by any one compromised
  host.
- **A Codex file on disk.** A Codex launch's access-only file sits on its
  host while the run lives, and on a lost host until it is recovered, and
  stays valid until it expires. Whether the run's own commands can read it
  is unmeasured (#4394), and no credential rule names its shape, so a scan
  wouldn't catch it in a transcript.
- **Nothing checks the one account.** No supported interface names the
  signed-in Antigravity account, so only the owner's statement at each
  sign-in shows that every host holds the same one. A host signed in to
  another account would route launches across accounts unseen.

## Refute-First Findings

An independent refute-first pass and then one fresh-context review each
read the draft at a fixed commit and tried to prove it wrong. Each finding
is recorded here so it doesn't come back.

- **Credential probes "never move" against the on-host sign-in check:
  confirmed, fixed.** Four sentences said flatly that credential probes
  stay on the daemon's host while Host states ran one on an extra host.
  Each now names the exception, and it is listed above as a consequence of
  owner decision 5.
- **"A sign-in on one host changes nothing on another": confirmed, fixed.**
  It contradicted three unchanged rules (a generation per sign-in, an
  approval that ends at the next sign-in, one identity lease). The plan now
  states the conflict and leaves the records to the per-host sign-in's
  unit, before any Antigravity launch runs on an extra host.
- **"Never which account runs it" can't be enforced: confirmed, stated.**
  The account binding is the operator's statement. Section 5.4 and Section
  14 now say nothing checks that every host holds the same account.
  Allowed by owner decision 6, which the PR flags.
- **Adjudication listed as a daemon-host gate: confirmed, fixed.** The
  adjudicator is a judgment call and may run on a host, the one that
  returned the findings included. Only its schema and ceiling check are the
  daemon's, and the plan says so.
- **"A fail-safe never depends on the fleet": confirmed, fixed.** True only
  at placement. A call already running on a lost host still fails and
  returns its fail-safe. Four sentences now say a call never waits for the
  fleet.
- **The rejected separation rule was undersold: confirmed, stated; owner
  decision 3 stands.** Beside a poisoned shared cache, a rule would keep
  one compromised host from supplying both a candidate's checks and its
  review. Sections 7 and 14 now say so, and the PR puts it to the owner as
  the case the decision asked for.
- **Codex stated as settled in Sections 5.7 and 14: confirmed, fixed.**
  Each mention of the access-only file now carries the unmeasured caveat
  and #4394, and Section 14 adds that no credential rule names its shape
  and that a lost host keeps the file.
- **Section 13 labelled a planning default as an owner decision:
  confirmed, fixed.** The fallback to the daemon's host moved to the
  planning defaults, and the consequences above are listed there too.
- **"Revision 94's decision 14" has no such item in the history:
  confirmed, fixed.** The numbers are the notes'. Section 13 now cites and
  links each note.
- **Smaller wording: confirmed, fixed.** The specifier's inputs include
  the repository; "until #4394 reports" now also says "and a cordoned
  launch passes conformance" wherever it lifts Antigravity's hold; the
  cordoned conformance record no longer claims the ward proves that no
  command can open the CLI's memory; and which host takes a call is named
  as the unit's to settle.
- **"Daemon-side inference" as a stale name: disproved.** It names the
  contract the daemon applies before anything leaves for a host, which is
  unchanged. Section 5.13 says where the call itself runs.
- **An uncordoned writer and its own review on one host: confirmed,
  stated; put to the owner.** Found by the fresh-context review. The plan
  already said an uncordoned run reaches everything `agent` can, other
  runs' worktrees included; what is new is that a review can now be one of
  those runs. Sections 7 and 14 state it, and owner decision 3 above
  records the narrower rule the PR offers.
- **A call's credential "on an inherited pipe": confirmed, fixed.** A Codex
  call's credential would be a file. The call's credential now reaches a
  host as its harness's launch credential does.
- **"Every launch there" is cordoned: confirmed, fixed.** Uncordoned
  launches run on extra hosts. The text now says every cordoned launch, and
  Placement says a call on an extra host is cordoned work for eligibility,
  the count aside.
- **Antigravity's hold-lift conditions disagreed: confirmed, fixed.** One
  paragraph now lists them: #4394 and conformance lift the hold, and a
  launch on an extra host also waits on the per-host records and the
  telemetry answer. The usage reading and the model-list check, which
  assume one home, are named as the per-host unit's to settle.
- **The Codex gate reached #4422: confirmed, fixed.** "Before a cordoned
  Codex launch runs on any host" would have gated the daemon's host. It now
  gates an extra host only. The unmeasured list also names the other two
  facts #4394 measures.
- **The separation rule as worded wouldn't block the compromised-host
  case: confirmed, fixed.** Checks can run on a host that wrote nothing.
  The rule is now described as keeping a review off the hosts that wrote
  and checked its candidate.
- **The policy-file check is point-in-time: confirmed, stated.** Section 14
  says the check is as fresh as the host's proof.
- **Prose: confirmed, fixed.** "A ward cannot serve both", an ambiguous
  "its report", revision 150's narrative reading as a live rule, and "T3
  Code" with no gloss.
- **A re-check of those fixes: confirmed, fixed.** It found the telemetry
  answer scoped to extra hosts in one sentence and to every cordoned launch
  in the next, a cross-reference pointing at the wrong paragraph, the
  uncordoned residual missing a review that runs beside the run, and the
  narrower rule offered without its cost.
- **Nothing found:** a provider named in Placement; a mismatch between
  Section 13 and the history entry; a new reach for a `submit_only` device
  token, which the cordon keeps in the keychain it denies; and a changed
  non-goal.
