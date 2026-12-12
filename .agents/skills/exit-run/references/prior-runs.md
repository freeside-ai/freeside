# Prior Exit Runs

A digest of the exit runs so far: what each proved, what broke, and the
defects that recur. The tracker comments are the record; this file is the
pattern list a new run reads before preflight so it looks for known failure
modes on purpose. Update it when a run teaches a new pitfall or changes a
pattern; a routine run needs no row.

## Runs

| Run | Tracker | Target and result | Mode | What it taught |
| --- | --- | --- | --- | --- |
| Wave 6 exit, 2026-08-28 | #835 | gh-imgup#72 to PR #103, merged by the owner | CLI (label intake) | The review was clean, so adjudication, remediation, and re-review ran as no-ops; the shadow arm had no evidence because its configuration was never approved. One harness defect (#996: supervision never reached `published`). The daemon had stopped before the merge, so no completion fact was recorded. |
| Wave 7 exit run 1, 2026-09-04 | #1001 | gh-imgup#80 to PR #105, merged by the owner | CLI | Every exit-proof checklist item passed while the operator could not tell which card or run was live; the owner adopted a second closure core of seven legibility units. Specification rejected for a trailing newline (#1123, fixed in-run: the daemon was rebuilt from `f5fb30d1` before attempt 2). Attempt 1 failed export on gitignored `dist/` (#1132). Ready-card actions lost because the PR was merged first. About USD 6 of Claude spend. |
| Wave 7 exit run 2, 2026-09-06 | #1001 | gh-imgup#78 to PR #106, merged | CLI | A crash between ward export and the export-record commit stranded a dispatched invocation that held the execution slot for hours with no log or item (#1181). Review completion evidence resolved to nothing, so a clean pass and a silent no-op were indistinguishable (#1182). Unblocking needed a direct `outbox` edit, which made `state-80` unclean evidence. Ready-card actions lost the same way a second time. |
| Wave 7 blockers run, posted 2026-09-07 | #1001 | gh-imgup#77 to PR #107, merged | CLI | The reviewer could not reach the repository, returned exit 0 with empty findings, and Freeside accepted it as clean (#1212). Six exit blockers (#1212 to #1216, #1187): review progress on the clients, docs-versus-allowed-paths conflicts, prospective verification claims, branch conventions, and the walkthrough and restore path. |
| Wave 7 rerun, 2026-09-08 | #1001 | gh-imgup#79 to PR #108, left unmerged | CLI | The first attempt never ran: a historical-data compatibility regression kept backup health from becoming ready (#1226). Preflight rejected the inherited reviewer-configuration approval, correctly. A specifier decode rejection (`unknown field "comment"`) cost one attempt. The rerun gave the first live `open_pr` and `mark_seen` on both clients; the return-to-agent feedback path failed (#1234, #1235). Supervised restoration timed out with `registered=false`, and the new-input preparation reused a stale publication body. |
| Wave 7 controlled challenge, 2026-09-12 | #1001 | freeside-review-challenge#1, left unmerged | CLI, dedicated challenge repository | The first full live chain with a genuine Codex finding: classification, adjudication, remediation, re-review, clean final round, publication, verifier (#1275). The host killed the harness and `real-work-session.sh recover` completed the session as designed. Relaunching the Mac client re-registered the normal daemon beside the campaign daemon. The remediator prompt package described a workspace state the driver does not produce. |
| #1211 run-82, 2026-09-15 to 16 | #1211 | gh-imgup#82 to PR #110, merged | Client target | Preparation was blocked twice before launch: no production submission-policy configuration (#1360), then an expired Codex token at composition preflight (the recovery gap is #1363). The client-created run produced 19 findings mapped to 21 units, 13 required for exit. The PR merged without the `Closes #82` its template required, which started tracker #1445. |
| #1211 run-70, 2026-09-21 | #1211 | gh-imgup#70 to PR #111, ready for review | Client target | Implementation aborted at ten minutes on the writer stop timeout (fixed in-run, PR #1456, validated on a resumed implementation of about 29 minutes). Publication blocked because a stale implementer prompt package was reused. Nine findings (#1457 to #1465); the recommendation held exit only on Stop working from a real client (#1457). The owner then narrowed the gate to a live Stop check and made the next run also the #1445 proof. |
| #1445 run-113 after #1535, 2026-09-25 | #1445 | gh-imgup#113 to PR #120, merged | Client target | The first passing policy-approved closure proof: `verify-source` receipt, stored authoring, a `propose_site` proposal, a policy approval, and publisher-written `Closes #113`; the merge closed the issue. The first session died at preflight because Claude Code auto-update pruned the pinned judgment CLI. `return_to_agent` worked live for the first time: the feedback run republished onto the same PR. Two clean reviews still passed a PR missing the decision note its repository's AGENTS.md required, because the review rubric only admits defects with a failure path (#1542). The successor publication raised a self-clearing "repair external state" card (#1544). Restore stalled at `registered=false` again. |
| #1445 run-114 human gate, 2026-09-25 | #1445, #1211 | gh-imgup#114 to PR #121, merged by the owner | Client target | The human-gated proof passed and closed #1445: the PR stayed a draft with `Refs #114` until the closure card was approved on the iPhone, then the publisher wrote `Closes #114`. The first session died at preflight because a review-prompt bump (PR #1546) invalidated the onboarded reviewer digest. The reviewer flagged the missing decision note live (#1542 working), but the adjudicator recommended parking an in-scope fix twice; two Discuss rounds reached `remediate` (#1550). A #1211 sketch exercise afterwards bricked the daemon with a durable stop once its clarified spec was ready (#1556). Restore stalled at `registered=false` a third time, probably because nobody was handed the menu Start step. |
| Wave 8 exit run 2, 2026-10-12 to 13 | #1613 | gh-imgup#116 to PR #127, merged by the owner | CLI | The pull request waited overnight for its merge, and the run's daemon stopped itself twice meanwhile: a GitHub 500 on the janitor's token mint (#1997), then the backup producer refusing the run's own effect-proposal artifact twelve hours after start (#1996). Stopped, it could not see the merge, recorded no completion, and so could not raise review growth. That stop was the first real stopped-state evidence on an exit run. The first real external review superseded the ready card and reached the Mac as a card, but the adjudicator's batch parked, no remediator ran, and the card offered only discuss and stop (#1989, #1990). The spine drove the Mac client through computer use; the iPhone never connected (#1514), so no phone proof exists. Three owner decisions changed this skill (devlog/2026-10-13-1002-exit-run-owner-decisions.md). |
| Wave 8 exit run 3, 2026-10-14 to 16 | #1613 | gh-imgup#117, no pull request; ended final with `base_advanced` | CLI | The run reached a second internal review round and the harness's observation deadline expired while the run waited on the review-dispute card; `--resume-session` then refused because the run had not published (#2040, #2041). The per-finding review-dispute decision ran live for the first time, on the internal review, with a remediation and re-review behind it. A retained root's open system-health items hold the next run's admission (#2043), and `inspect` cannot list items on a stopped root (#2042). Resumed on 2026-10-16 after those fixes merged: the verifier refused the retained checkpoint on a drifted backup payload map (#2053, fixed in-run), a decline-only final round durably stopped the daemon at publication (#2055, fixed in-run), and the third resume ended final because gh-imgup's `main` had advanced after admission and an unpublished run has no base-advance re-entry (#2058, owner: Required). The first phone-side per-finding decision ran on the iPhone. |
| Wave 8 exit run on gh-imgup#125, 2026-10-22 to 23 | #1613, #1616 | gh-imgup#125 to PR #144, merged by the owner; completion recorded | CLI (deputy, rehearsal first) | The rehearsal pass did its job: on a disposable target it found that the agent image's CLIs refused the #1616 picks (#2195) and that the Codex reviewer had the account's connected GitHub tools and the provider web tool (#2196), both fixed in-run before the real run. It also cost three builds, because each fix and one `main` advance restarted it (#2221). The operator was away, so the spine drove the installed Mac app and every gate decision was the agent's under delegation; no iPhone took part. The closure card held the PR in draft before the merge, visible only in the inbox (#2224, #2226). The held-work and review-growth alerts raised after completion were superseded at creation on both passes and never delivered (#2217, owner: Required); the rehearsal's reading missed it. Specifier and implementer models showed in their transcripts, judgment calls in the inference ledger; a cross-role task line was refused (#2211, #1431). Process friction went to tracker #2228. |
| Wave 8 exit run on gh-imgup#132, 2026-10-25 | #1613, #1616 | gh-imgup#132, no pull request; stopped at the first specification invocation, run ended by the owner | CLI (deputy, fixture pass first) | The first fixture pass failed at import on the table's Haiku model, because the CLI's stderr lands in the transcript (#2307); the second ran the Claude roles on Opus as a recorded departure and completed, with held-work and review-growth staying open after the completion fact (#2217 working), though no device was paired to receive them. The real run's Fable specifier wrote a sentence of prose before its JSON and the decoder rejected it (#2314, owner: Required), which no pass could catch because the fixture runs other models. A failed specification run has no retry inside its task, so under the one-task rule the run ended there (#2315). The #1616 cross-role task line was admitted unattended for the first time. The operator was present with both devices; the iPhone's standing notices took over its screen (#2313). |
| Wave 9 mid-wave rehearsal, 2026-11-06 to 09 | #2386 (unit #2396) | freeside-review-challenge#2 to PRs #5 and #6, merged; four attempts, the fourth accepted by the owner | Fixture pass only (deputy), two writer agents on two pools | Routing past a window seeded with `auth seed-exhausted` passed on the first attempt, whose only failure was that an unattended writer turn's usage never reached the collector (#2716). The next two attempts stopped before a pass completed, both on the agent image's CLI: it couldn't run the table's Haiku 5.5 (`admission_policy_refused`, fixed by #2895), then every writer role failed admission as `agent_selection_inactive` (#2922). Neither had a tracker comment until the fourth attempt's. The fourth passed after the fixture tree was migrated with `freesided auth migrate-tree` (#2923 had retired agent and offer documents that day). The quota park was proved on a live `quota-park` scenario instance, since #2421 ships the injection only through the scenario. The pool the router passed over recorded no reading, because the collector reads only a writer turn's usage; the owner accepted that for the rehearsal and left both pools' readings to the exit proof (#2395). |

## Recurring Pitfalls

Look for each of these before and during the run; most have bitten twice.

- **Merging before the pre-merge evidence.** The ready card resolves on
  merge and takes its actions with it, and an external review can no longer
  be posted. Collect what the contract needs from the open pull request
  before handing the owner the link.
- **An in-run fix the run never ran.** "Fixed in-run" is earned only when
  the fix is merged and the exercised runtime carries it, with the affected
  evidence repeated: Wave 7 run 1 rebuilt the daemon from `f5fb30d1` before
  attempt 2, and run-70 validated #1456 on a resumed implementation. A fix
  that is only an open PR leaves the finding suggested to block on and the
  evidence on the SHA that ran.
- **Stale inputs.** A prompt package, settings file, or client build from an
  earlier run proves the earlier run. Take prompts from the approved
  default-branch commit and rebuild each client the contract names from the
  tip.
- **A copied settings file carries its lineup.** Wave 9's real root copied
  the previous root's settings, so gh-imgup#147 was written by Haiku at
  `low` and the go-ahead never named it (#3024). Choose the lineup under
  docs/production-walkthrough.md, Choose The Real Run's Writers, and name
  it in the go-ahead.
- **A routing policy set after the real submit.** The router reads the
  policy at a task's first admission. Wave 9's real task for gh-imgup#134
  was submitted at 19:45:53Z and the policy set at 19:54:46Z, so the task
  ran on the lineup with no task lines, and the routing gate needed a
  composite proof from other tasks (#2386). With a routing gate, set the
  policy and read it back once `auth prepare` has adopted the enrollments
  and before the real submit (SKILL.md, Run the Deputy, step 1).
- **Credentials that expire between runs.** Check the Codex token and the
  provider identity before onboarding; preflight rejects them after the
  expensive steps.
- **Old state roots.** A clean-break migration retires a retained root at
  daemon startup. Decide fresh-versus-retained in preflight. A retained root
  also carries its open health items; see "A retained root holds admission
  on old health items" below.
- **Stranded submissions.** Before the per-session `submission-id`
  (2026-09-16), identical inputs re-attached to an earlier run and runs
  escaped with an attempt marker in the specification body. Now a lost
  submit is recovered with `--retry-submission-id`; an edited resubmit
  creates separate work, and a store edit is never the answer.
- **Silent capacity holds.** A stranded dispatched invocation or an orphaned
  rig-cleanup reservation refuses every later run with no signal. Inspect
  the store and the rig before starting.
- **Network in the way.** A Mac VPN can block the tailnet range the iPhone
  pairs through.
- **Clean reviews prove less than they look.** Zero findings leaves
  adjudication, remediation, and re-review unexercised. Plan a controlled
  defect when a gate needs a non-empty round, and check that the review's
  completion evidence actually resolves.
- **Two runs of Stop, duplicate submit, and retry.** These are the
  task-lifecycle gates a client-target run is asked to prove; each needs a
  real item and its own recorded evidence.
- **Store mutations taint evidence.** A direct write to the production store
  leaves the state root inconsistent; back it up, record the edit, and carry
  the caveat in the tracker comment.
- **Supervised restore is gone.** The retired harness stopped the
  supervised daemon for each run and restored it afterwards, and
  restoration stalled at `registered=false` more than once (run-114,
  run-113). Since #2080 the production daemon keeps running driverless
  through a deputy run, so nothing is stopped or restored.
- **Auto-update prunes a pinned CLI.** A judgment pin that points into
  Claude Code's auto-updated `versions/` directory disappears between runs.
  Copy the binary into the run root and pin that copy by path and SHA256.
- **`open -b` can launch a stale build.** Several app bundles share the
  bundle ID, and `open -b ai.freeside.app.macos` once launched an old wave7
  build whose daemon refused the current store. Launch
  `~/Applications/Freeside.app` by path.
- **Run the deputy as a tracked background task.** Started that way (not
  with `nohup` or `disown`), the retired harness kept its rig holder for
  the whole multi-hour run; start the deputy the same way.
- **Clean review doesn't mean the repository's rules were followed.** The
  reviewer is told the target's AGENTS.md but admits only defects with a
  failure path, so a missing required note or doc passes. Check the
  target's mandatory-note list yourself before handing over the merge.
- **The operator's Mac is shared.** When the operator is working on the Mac,
  windows move and a synthetic click can land in their terminal. Hand the
  Mac actions to them instead.
- **A killed run is recoverable.** The retired harness's `recover`
  completed a session the host killed. A deputy the host killed releases the
  App-authority writer lock on exit and its next start on the same root runs
  startup recovery (`docs/production-walkthrough.md`, Recover An Interrupted
  Deputy); a fresh root would be a different run.
- **Inherited approvals get rejected.** Preflight refuses a reviewer
  configuration approval from an earlier deployment; expect to approve the
  current proposal before the first submission. A review-prompt version bump
  changes the reviewer configuration digest, so check `git log` for prompt
  changes since the last onboarding and re-run onboarding with the new
  `-review-config-digest` before launch (run-114 lost a session to this).
- **A recommended park route can be wrong.** An adjudication card's
  recommendation isn't proof that accepting it moves the run. Per the engine
  code (not yet observed live), accepting `park_revision` or
  `park_separate_work` records no disposition and starts no remediation, so
  the run would stall. When the fix fits the declared paths,
  answer with Discuss and ask the adjudicator to return compatibility and
  route `null`, so the engine's `allowed` verdict gives `remediate` (#1550).
- **Pair the Mac through loopback.** Run-114's Mac client couldn't pair
  against the campaign's tailnet URL; launched with
  `-FreesideServerURL http://127.0.0.1:<port>` it paired at once (#1557). The
  iPhone pairs through the tailnet URL as before.
- **Run a sketch exercise after every proof you need.** Answering a sketch's
  clarification questions put the daemon in a durable stop once the spec was
  ready (#1556). Until that's fixed, run sketch or clarification checks last
  in a session, and don't Acknowledge or doctor the stop: it's evidence.
- **A stopped daemon answers `/health` and records nothing.** A durable
  stop keeps reads serving, so `/health` stays 200 while the daemon cannot
  mint a GitHub token, see a merge, or record a completion. The stop state
  is the Stopped notice above the client's list, or an open
  `daemon_durable_stop` finding in Settings > System Health, which
  `freesided inspect health` lists; "janitor is not active" in the log is
  a cue to read it, not proof, because a janitor that is absent or still
  starting logs the same error.
  Read the stop state right before handing over the merge, again while the
  merge waits, and before waiting on the completion fact. Hand the link
  over with the deadline: until #1996 lands, a daemon that has made an
  effect proposal stops at its next backup pass, at most twelve hours after
  start. If it stops before the merge, tell the owner at once, because a
  merge the stopped daemon can't see leaves no completion fact.
- **Acknowledge does not clear a stop.** It is record-only. Resume is
  offered only after a fresh daemon start, and a restarted daemon stops
  again while the cause remains. Once a run's daemon has stopped for a
  cause the run can't remove, record the stop as evidence and wind the run
  down.
- **External review needs an admitted reviewer and the open pull request.**
  Admit the reviewer's login at onboarding and post the review before the
  merge; the ready card is superseded within seconds. Expect a parked
  batch: no remediator runs and the card offers only discuss and stop
  (#1989, #1990). The real target proves the alert; remediation proof needs
  the challenge repository.
- **Confirm the phone reaches the run daemon before the first submission.**
  A phone that cannot connect loses every phone proof in the run, and the
  daemon's log shows only that a notification was submitted, never that it
  arrived.
- **An agent can press a card's buttons, not the menus.** Background app
  control drives the Ephemeral client's cards without taking the pointer,
  so it is safe on a shared Mac. The card's More Actions menu needs
  full-screen control, which the owner approves each time. The menu-bar
  Start and Stop needed it too until #1988 gave them a command; a deputy
  run needs neither, since `prod` keeps running (#2080).
  Record that the agent, not the operator, drove: a card the agent reads
  is not an operator's unprompted reading.
- **The liveness probe logs its own notices.** `probe.log` beside the
  installed probe script records "sent recovered notice"; read it to
  confirm the recovery notice after restoration.
- **Private details leak through the run record.** The first Wave 7 comment
  posted a tailnet address and a device name; the template now asks for
  build commits only.
- **Session logs carry the pairing code.** The daemon log prints the startup
  pairing code on one line, and so does the deputy's readiness line on
  stdout. Filter it out (`grep -v pairing_code`) before tailing or grepping
  either into a transcript. The retired harness's failure paths dumped an
  unfiltered `tail -50` of that log (#1559).
- **Reading the store after the daemon stops.** `freesided inspect` reads a
  stopped root itself, under the daemon lock (daemon/README.md, Read A
  Task's Record), so use it first. Since #3064 it covers what the Wave 9
  run read with SQL: a card's offers (`items[].alternate_agents`), an
  admission's enrollment, model, and effort (`runs[].admissions[].agent`,
  and `runs[].review_admissions` for a review), the task's lines
  (`task_lines`), and conversation text (`freesided inspect
  conversations`). Query the database only for a fact no read prints, and
  name that fact in the run record as a gap. A `?mode=ro` open fails once
  the daemon is gone. Copy `freeside.db` with
  its `-wal` and `-shm` files, if present (never the neighboring key
  files), to scratch and open the copy normally. Copying the database alone, or opening it with
  `?immutable=1`, skips commits still in the WAL after an unclean exit.
- **Decide cards promptly; nothing times out now.** The retired harness's
  observation deadline (`FREESIDE_REAL_RUN_TIMEOUT_SECONDS`) once ran
  through the specification approval and every review-dispute card and
  expired while the operator was away (#2041). The deputy has no deadline
  and serves until it is ended. A run that waits still gives the target's
  `main` time to move (next item).
- **The target's `main` must hold still until publication.** The
  publisher audits the target's base when it decides to publish. A merge to
  the target's default branch after admission ends an unpublished run final
  with `base_advanced` (trust rule `target_base_advanced`); only a published
  candidate re-enters on a base advance. Until #2058 lands, ask the target's
  maintainers not to merge while the run is open, and check `main` against
  the run's base before every resume. Run 117 lost its publication to a
  merge (gh-imgup#128) made the day before its resume.
- **Watch the items, not the log.** A `review_dispute` card after a re-review
  leaves no daemon log line, so a watch armed on new log lines can miss it.
  Wait on the run with `freesided follow -until card=review_dispute
  -timeout <duration> -approved-recipe <digest>` (daemon/README.md,
  `freesided follow`; without the recipe, an item carrying verification
  evidence fails the read), which exits
  0 when the card opens and 1 at the timeout, instead of a watcher loop
  over `inspect`. It sees only the run's own items: read the closure card
  in `closure_cards` and system-health items in `freesided inspect health`,
  comparing `as_of_revision`, so no card sits unattended.
- **A retained root holds admission on old health items.** Open blocking
  system-health notices from earlier runs (a durable stop, for one) hold the
  next run at admission with `blocking_system_health` until an operator
  resolves them in a client; advisory notices never hold it. The pre-spend
  record's `health_items` lists them before launch, but resolving one
  needs a client on the running daemon (Settings > System Health since
  #2920), so the SKILL.md Preflight bullet "The state root is usable" sets
  the expectation and Run the Deputy step 2 (the pairing checkpoint) says
  how to resolve and record them before the first approval (#2043).
- **Retained-session resume is gone.** The retired harness's
  `--resume-session` replaced the production daemon and needed an exact
  install-and-recover order whenever a resume failed or moved to a new
  build (#2040, PR #2051). The deputy keeps no session to resume: after an
  in-run fix merges, end it, build the new tip, and start it again on the
  same root (`docs/production-walkthrough.md`, Replace The Runtime).
- **Have a route ready for every parked finding.** A `review_dispute` card
  lists each finding's routes with none recommended; the adjudicator's lean,
  confidence, and rationale do not reach the client (#2059), and on run 117
  every finding was parked as `park_unknown`. The operator will ask which
  route to take. Read the finding, the target's scope, and its decision-note
  rules first, and give a recommendation with one line of reason.
- **Most runs lost a launch before the work began.** A startup race, a
  Stop that could not work, a missing input, an expired credential, and a
  phone that could not connect each cost a relaunch or the operator's
  time, and every relaunch left another task in the clients (#1934). The
  fixture pass (SKILL.md, Rehearse Before The Operator) is the response:
  the launch, inputs, credentials, publication, and alerts fail on the
  fixture before the operator is asked for anything.
- **Read a raised alert back; don't assume it opened.** `raise-item` prints
  an item ID even when the item is born closed. On run 125 the held-work
  and review-growth items sat in `items[]` as `superseded`, concluded before
  their own creation, with no deliveries (#2217). Read each item's `status`,
  `conclusion`, and `deliveries` after raising it; `items[]` alone passes a
  born-closed item. Since #2217 merged, both stay open after completion
  (run 132's fixture pass), but delivery still needs a paired device, and
  since #2931 one whose notifications switch is on.
- **The image's agent CLI must serve the lineup's models.** A built image
  can carry an older CLI than its pin (#2209). Before the real run, run
  `freesided probe-lineup` on the real run's root (daemon/README.md, Probe
  The Lineup Before A Run, #2208); the fixture pass runs the fixture's
  models, not the real lineup. Run 125 lost two rehearsal builds to this
  (#2195).
- **Recheck the Codex reviewer's tools after a CLI upgrade.** Under ward's
  review flags, Codex 0.146 and 0.162 still exposed the ChatGPT account's
  connected apps and the provider web tool, which run outside the sandbox
  and the egress allowlist (#2196, check in #2198).
- **A Freeside `main` advance restarts the fixture pass only when it
  changes the runtime.** Before launch, run `scripts/runtime-diff.sh
  <pass-sha> <run-sha>`: exit 0 carries the pass to the new tip and the
  record names both SHAs and the verdict (#2221); any other exit means a
  new build, root, and pass. Wave 8's third rebuild (#2193, #2184) would
  have carried.
- **The fixture's settings and reset are fixed in the walkthrough.** Run
  125's rehearsal derived its settings from the real run and its target
  per project; the fixture pass does neither (Rehearse Before The Real
  Run). Its private canonical issue reads through a read-only installation
  token since #748, so the research allowlist must include
  `https://api.github.com`. Every pass onboards the fixture on its fresh
  root, a review-configuration change needs re-onboarding, and preflight's
  `daemon_build` needs the `-X main.version=<sha>` ldflag (#2206).
- **Pass `-resume` on every onboarding call until approval, and a long
  `-install-wait`.** The intent expires after `-install-wait` (ten minutes
  by default, #2205). Once it has, a call without `-resume` silently opens a
  new intent and changes the approval digest, so the reviewed digest is
  refused (#2203). Pass `-install-wait 1h` so an operator round trip fits.
- **A lease left by an older-schema build recovers with `rig recover
  -migrate`.** When the lease records review volumes or networks, the
  current build refuses the older database and names its schema, this
  build's schema, and the newest migration file at the older schema.
  Rerun `freesided rig recover -state-root <root>/daemon -confirm
  -migrate` to migrate the database forward first; that is one-way,
  since a build at the older schema can no longer open it (a build at
  that schema is the other way out). A lease with only containers
  recovers across schemas. `freesided deputy` no longer takes or recovers
  a rig lease (#4618; only `freesided prelaunch` still takes one until
  #4630 prunes it), so a stale lease for any root blocks `prelaunch` and
  `prod` until `freesided rig recover -state-root <root>/daemon -confirm`
  clears it (#2201).
- **Check the specification's criteria against the stage.** The specifier
  can write a criterion the implementer can't meet, such as opening a
  follow-up issue with no forge access. Read the criteria before approving
  (seen on run 125; not filed).
- **A retained root's old cards may never clear.** Closure cards for a
  merged work unit stay open (#2218), and a card can reopen after its
  approval (#2219). `freesided inspect proposals` lists the root's open
  proposal cards (#2226); read them there and leave them for the owner
  rather than deciding them.
- **A failed specification stage ends a one-task run.** `freesided
  reattempt` retries the implementation run, which exists only after spec
  approval, so it refuses a task whose specification failed; the
  `execution_failure` card offers only discuss and stop; Stop cancels the
  task, and a cancelled task refuses any retry; `--retry-submission-id`
  replays a lost submit and returns the same task. Don't press Stop until
  the owner has decided. A second task is an owner-approved departure
  only: `submit` refuses a second unfinished task for the same
  specification, so settle the first with `freesided abandon`, which
  closes it without cancelling (#2315, run 132).
- **The fixture pass doesn't test the real lineup's output format.**
  `probe-lineup` checks that each model is served, not that the stage's
  output decodes. On run 132 the Fable specifier wrote prose before its
  JSON while Opus returned bare JSON on the same prompt (#2314). Until that
  is fixed, expect the real specifier's first invocation to be the first
  test of its output.
- **The fixture table's Haiku and Sonnet models fail at import** until
  #2307 merges: the CLI warns on stderr and the warning lands in the JSONL
  transcript. Run 132 moved the fixture's Claude roles to Opus as a
  recorded departure.
- **The private fixture can't serve PR research reads.** The research
  fetcher authenticates only the scope repository's issue endpoints, so a
  specifier that asks for one of the fixture's pull requests gets a 404 and
  the specification fails (#2311, run 132's line-4 check).
- **The liveness probe's topic is its own.** It is not the device topic in
  the client's Settings > Notifications, and it works with no daemon. Hand the
  operator the probe topic privately (never in a record) to subscribe in
  the iPhone's ntfy app before the environment check. Uninstall the dev
  probe as soon as the deputy ends, or it reports the stopped deputy as a
  dead daemon.
- **Spend is a lower bound.** Usage isn't recorded for the implementation
  writer or the reviewer (#2212); the implementation transcript's result
  event carries `total_cost_usd`.
- **A freshly paired device gets no notifications.** Since #2931 a
  device's notifications are off until its switch goes on, and the daemon
  then owes it only items opened afterwards. A phone paired to a fresh root
  has a topic it has never subscribed to, and the client shows Copy Topic
  only with the switch on, so even `notify-test` has nowhere to arrive
  until the operator turns it on and subscribes. Do both at the pairing
  checkpoint, and only for a gate that names a notification; everywhere
  else an item with no `deliveries` is the designed result.
- **System-health findings are not in the inbox.** Since #2920 every
  `system_health` finding shows in Settings > System Health on both
  clients: the daemon's stop notices, and the `stall` and `held-work`
  alerts an exit run raises. A task whose only open item is one reads
  Working, not Needs You. Tell the operator where to look, or a raised
  alert reads as missing.
- **A pool shows a usage reading only after a writer turn ran on it.** The
  collector reads a writer turn's usage, so a pool the router passed over,
  a seeded one included, has neither a reading nor `unsupported`. A gate
  that reads both pools' windows needs a turn on each (#2396's fourth
  attempt).
- **A quota refusal can't be injected into a deputy pass.** #2421 ships
  the injection only through the scenario driver. Run a live scenario
  instance on the run's build and read the hold while the task is parked:
  the Go test alone isn't the run's evidence, and after the resume the
  record no longer names the quota cause (#2947).
- **Another session's `container` build holds the rig gate.** The lease
  release refuses while any `container` process runs on the machine, so a
  project-image build in another session can leave this root's prelaunch
  lease stale. `rig recover` clears it once that build ends. It is an
  environment collision, not a defect.
- **Record a rehearsal attempt when it stops.** An attempt that ends
  before a pass completes still gets its Exit Preparation comment then
  (SKILL.md, A Mid-Wave Rehearsal).
- **A first deputy start can fail checks prelaunch just passed.** #2396's
  fourth attempt failed `repository_base` and `publication_authority` with
  generic evidence a minute after prelaunch passed both, and a restart
  passed them with nothing changed. One occurrence with no cause in the
  record; file it if it recurs.

## Mode And Flags Past Trackers Required

- #1530 found that `Please handle <URL>.` saves no publication source issue.
  For a closure-specific client-target run, give the bare canonical issue URL
  before submission. Runs before #2081 also required the harness's
  `verify-source` receipt before specification approval; the deputy has no
  equivalent read. Client URL provenance is `recommended`; the receipt
  proved eligibility, not closing authority or a later proposal. Correcting a
  source requires a fresh task, never editing the old run's binding.
- #1211 required the task to come from the client composer
  (client-target mode) with the human specification gate on, and a live Stop
  from a real client.
- #1445 requires the deputy's `judgment` settings group (the daemon's four
  `-judgment-*` flags when it ran) and a target whose
  PR template needs a close reference; without the group the author falls
  back to recipe v1 and the proof cannot pass.

## What A Run Proves

- The deployment at one `main` SHA, on one target, through the human gates
  as configured. Record the SHA, and repeat integration evidence if the base
  moves before exit.
- Actions that ran on real items, on the devices they ran on. Test coverage
  stands in for actions the run produced no item for, and the record says
  which.
- Nothing about a known reachable defect that happened not to fire. The exit
  claim is about the deployment, not the sample.
