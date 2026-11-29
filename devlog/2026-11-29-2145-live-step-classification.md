# Which Steps of #3216, #3417, #3475, and #3634 Need a Live Run

Work unit: #3848, assigned by the owner on 2026-11-29. Scope: this note, and
the four proofs' Acceptance and Dependencies. The substitutions below are
proposals. An answer on #3848's pull request accepts or declines each one;
merging it accepts none.

## Bottom Line

| Proof | Live steps today | If every substitution is accepted | What still needs the owner |
| --- | --- | --- | --- |
| #3216 (Stage 2) | 13 | 8 | the onboarding, the enabling, and which findings block the exit |
| #3417 (overnight window) | 6 | 6 | the queue and its cap |
| #3475 (six writers) | 3 | 3 | raising the daemon host's count |
| #3634 (day-one list) | 16 | 16 | watching and steering one run from the Mac |

- **Five substitutions are proposed, all on #3216,** S1 to S5. None can be
  proposed on the other three: each of their outcomes is one real run on
  real hardware, and a test elsewhere doesn't show that claim.
- **#3475 and #3634 can't start yet.** Both need the cordon composed on
  `prod` (#3850), which neither listed, and then a project moved off the
  warded class, which onboarding sets and #3850 doesn't change. #3634 also
  needs #3702, #3709, and the Mac mini's setup (#3876).
- **#3216's stalled-call steps can't be run on `prod`.** Nothing can stall one
  project's calls on a running daemon. #3875 was filed and added to its
  Dependencies. Accepting S3 and S4 removes the need.
- **The owner is the actor for far less than before.** The old lists made the
  owner run every clause. Now a clause names the owner only where their
  judgment, authority, or device is needed: 11 of 38 clauses. Accepting all
  five substitutions leaves 7 of 33.
- **Most of #3634 can be agent-run,** once its host is set up. Watching and
  steering one run needs the owner's Mac.

## How the Clauses Were Read

- **Counts** come from `scripts/check-proof-clauses.py`, after splitting each
  old line that made several claims. One set of clauses serves every column.
- **A named test counts** because it exists at `f8ccb474e`, I read its body,
  and I saw it pass there. The evidence list names what each one fakes. A
  fresh-context review refuted the first draft's use of E5, E8, and E12; each
  is corrected below.
- **Opt-in live suites** (`FREESIDE_*_LIVE*`) are named and never counted.
- **Closure test** (exit-run skill, Propose Exit Dispositions): a substitute
  must show the tracker's stated outcome. #3619's Exit says "each observed on
  the Mac mini", and #3418's says a window "produces ready pull requests", so
  a test on another host or over fakes can't show either.

Exit column: `b4` is the tracker's fourth Exit bullet; `§11 S2` is plan §11's
Stage 2 exit. `follows` marks a line that only records or files the run.

## The Proofs

### #3216, Two Projects in One Daemon

| Row | Clause | Why live | Host | Actor | Exit |
| --- | --- | --- | --- | --- | --- |
| 1 | gh-imgup is onboarded in `prod`'s database beside Freeside with the documented procedure. | `TestOnboardInDaemonLetsOtherProjectsWorkAndHoldsNewProject` runs the onboarding beside a served project with a fake driver, a fake builder, and a fake GitHub, and the fixture pass and rehearsal onboard nothing; only `prod` has the real installation, image build, and database. | an executing installed `prod` that already serves Freeside (`daemon/README.md:3774`; Freeside's own onboarding is part of owner-run #3208, put to the owner as a question on #3848's PR); the in-daemon onboarding (`daemon/cmd/freesided/onboard_control.go`) | owner's authority | #3201 b4 (setup), §11 S2 |
| 2 | Both projects are enabled, and `prod` serves both. | no test starts the installed `prod` from its own stored settings for two projects; the readiness tests and the scenario daemon compose the daemon in process, and the rehearsal runs a deputy. | each project's `enabled` switch and `writer_class` warded (`daemon/README.md:3799`); created by #3219 and #3796, both merged; the one pause and resume that onboarding ends with (`:3803`) | owner's authority | #3201 b4 (setup), §11 S2 |
| 3 | Tasks from Freeside and gh-imgup, on different images, are in flight at once in the one daemon. | `TestScenarioTwoProjectsEachPublishTheirOwn` holds two projects' tasks at once on separate images, but fakes the driver, the forge, and the images, and the fixture pass and rehearsal run one project. | the two projects' images, built by `prod` (`daemon/README.md:3787`); created by clauses 1 and 2 | agent | #3201 b4, §11 S2 |
| 4 | Their verifications overlap while slots are free. | no merged test holds two projects' verifications in the room at once (`TestOverlappingVerificationsSurviveARestart` holds two runs of one project); the fixture pass and rehearsal run one project. S1 of #3848 proposes #3871 as the substitute. | follows clause 3's run; two free verification slots and memory for both rooms (`daemon/README.md:2960`, `:2881`) | agent | #3201 b4, §11 S2 |
| 5 | Breaking one project's readiness holds only that project. | `TestProjectReadinessPerProject` breaks one of two projects on a readiness set it builds by hand, and `TestComposedDaemonAppliesTheReadinessGateWhereWorkStarts` drives the composed gates for one project, so no merged test composes the set a served pair gets; the fixture pass and rehearsal serve one project. S2 of #3848 proposes #3878 as the substitute. | clause 2's two served projects; the break is the owner's, such as a trust profile revision | owner's authority | #3201 b4, §11 S2 |
| 6 | With one project's GitHub and research calls deliberately stalled, the other project still dispatches, verifies, and publishes. | `TestScenarioStalledProjectHoldsUpNoOther` stalls git, GitHub, and research in a test daemon over fakes, and stops no row at the publisher's own calls or push; the fixture pass and rehearsal run one project. S3 of #3848 proposes it with #3873. | a way to stall one project's calls on a running daemon, created by #3875 | owner's authority, agent | #3201 b5, §11 S2 |
| 7 | With that project's provider calls deliberately stalled as well, the other project still dispatches, verifies, and publishes. | the scenario daemon composes no judgment runtime, so no merged test stalls a provider call; the fixture pass and rehearsal run one project. S4 of #3848 proposes #3872. | a way to stall one project's calls on a running daemon, created by #3875 | owner's authority, agent | #3201 b5, §11 S2 |
| 8 | No judgment call falls back because another task was calling, with two calls per site. | `TestBusySiteWaitsAtThePoolLimit` shows the wait on one client over a fake driver, and `TestJudgmentRolesNameTheirPoolAndItsCallLimit` shows a composed role read its pool's limit, but nothing shows the daemon's own sites wait; the fixture pass and rehearsal make no contended call. S5 of #3848 proposes #3872. | `set-pool-limit -max-calls-per-site 2` on the pool (`daemon/README.md:2806`) | owner's authority, agent | none |
| 9 | The only waits observed are the resource limits (memory, pool, verification slot, builder), a project's own state, and the bounds kept on purpose. | no test or rehearsal can show that nothing else made a task wait on the installed daemon, which is the point of the run; a test shows one named wait at a time. | clauses 1 to 3; `freesided inspect` and the task timelines (`daemon/README.md`, Read A Task's Record) | agent | #3201 b5, §11 S2 |
| 10 | Evidence for each step (timeline excerpts, `freesided inspect` output, the cards) is recorded in a comment on #3201. | follows clauses 1 to 9, whose run it records. | none | agent | follows |
| 11 | Any wait observed outside clause 9's list is filed as a defect against commitment 3. | follows clause 9, whose finding it files. | none | agent | follows |
| 12 | Every finding has an issue. | follows clauses 1 to 9, whose findings it files. | none | agent | follows |
| 13 | The owner has marked which findings block the tracker's exit. | follows clause 12; only the owner decides it. | none | owner's judgment | follows |

### #3417, the Unattended Overnight Window

| Row | Clause | Why live | Host | Actor | Exit |
| --- | --- | --- | --- | --- | --- |
| 1 | Prelaunch's window check ran before leaving and refused nothing. | `TestPrelaunchWindow*` shows each refusal over seeded settings; only the real root shows what this window meets. The fixture pass and rehearsal run no overnight window. | the real root's settings and database, read by `freesided prelaunch` with its window (`daemon/cmd/freesided/prelaunch_window.go:26`) | agent | #3418 b5 (setup) |
| 2 | The queue holds only planned issues, and its cap is set from the token report and the provider's allowance readings, starting at 2 or 3 units. | the report and the readings are this account's own, so no test or rehearsal holds them; `scripts/test-token-report.sh` shows only the report's arithmetic. | the report (`scripts/token-report.py`, #3416 merged) and the queue on that root | owner's judgment | #3418 b5 (setup) |
| 3 | Nobody answers a question or card overnight. | follows the window in clause 4; it describes the run, and no test or rehearsal lasts a night. | none | agent | #3418 b5 |
| 4 | An unattended overnight window (about 00:00 to 08:00) produces ready pull requests. | the outcome is the real window on real issues, which no test, fixture pass, or rehearsal has; those run attended or over fakes. | the installed `prod`, executing and its writers warded (`scripts/prod-onboard.sh:181`, #3796 merged; part of owner-run #3208), or the real-root deputy with `repository.writer_class` warded (`daemon/README.md:8374`), and the unattended grant a fresh passed proof gives; which instance is a question on #3848's PR | agent | #3418 b5 |
| 5 | A run record on this issue gives the units that reached ready, the attention items raised (the gate-free report), failures and their causes, and tokens per ready pull request. | follows clause 4, whose run it records. | none | agent | follows |
| 6 | An issue exists for each finding that stopped a task. | follows clause 4, whose findings it files. | none | agent | follows |

### #3475, Six Cordoned Writers on the Mac Studio

| Row | Clause | Why live | Host | Actor | Exit |
| --- | --- | --- | --- | --- | --- |
| 1 | At least six cordoned writers run at once on the installed daemon. | `TestCordonedCountDefaultsToFour` and `TestCordonedCountOverrideChangesOneHost` show the default of four admitted and an override bounding one host, not six, and nothing shows six real agent CLIs sharing one machine, its memory, and its provider; the fixture pass and rehearsal run no cordoned writer. An attended, hand-started daemon with `-cordon-agent-cli` would be cheaper, but it isn't the installed daemon the clause names. | the cordon composed on `prod`, created by #3850; the project's `writer_class` `cordoned_host_process` (`daemon/README.md:3493`), since onboarding sets warded (`:3645`) and #3850 moves no project off it; an executing `prod` serving the project, part of owner-run #3208 and put to the owner as a question on #3848's PR; the count raised to six on the Mac Studio with `execution-host-count set -host daemon -count 6` (`daemon/README.md:3341`, default four); every launch placed on the daemon's own host, so no named host takes one; the Studio's memory, unread here | owner's authority | #3462 b5 |
| 2 | A tracking comment on #3462 records the count, peak memory, swap, wall time, and each run's outcome. | follows clause 1, whose run it records. | none | agent | #3462 b5 |
| 3 | Each finding from the run is filed as an issue. | follows clause 1, whose findings it files. | none | agent | follows |

### #3634, the Day-One List on the Mac Mini

| Row | Clause | Why live | Host | Actor | Exit |
| --- | --- | --- | --- | --- | --- |
| 1 | A run takes a screenshot of a Mac app window. | `TestLiveDesktopRun` is an opt-in live suite, with its own stand-in window and no agent, and `TestDesktopFullProvesTheEffectsInARealLaunch` fakes the screen facts; neither is a run of the installed daemon. | the mini set up and approved, created by #3876; the project's desktop and Simulator settings on (`daemon/README.md:3498`); the cordon composed on `prod`, created by #3850; the project's `writer_class` `cordoned_host_process` (`daemon/README.md:3493`), since onboarding sets warded (`:3645`) and #3850 moves no project off it; an executing `prod` serving the project, part of owner-run #3208 and put to the owner as a question on #3848's PR | agent | #3619 b1 |
| 2 | A run builds an app, boots an iOS Simulator device, and uses it. | `TestLiveSimulatorRun` is an opt-in live suite that starts no daemon; `TestRecoverEndsASimulatorRun` fakes the device; the fixture pass and rehearsal have no Simulator. | Xcode and an iOS Simulator runtime on the mini, created by #3876; created by #3850; a Simulator-only launch is refused on an approved host, so this run needs the combined setting there (`daemon/README.md:8432`, `:3498`); the writer class as clause 1 | agent | #3619 b2 |
| 3 | The Simulator device is gone before that run's export. | follows clause 2's run; `TestEveryEndingHoldsWhileADeviceRuns` shows the rule at each ending over fake devices and `TestLiveSimulatorRun` (opt-in) on a launch with no daemon, and the clause is about this run. | none | agent | #3619 b2 |
| 4 | A run views a web page it serves itself. | no test loads a page in a cordoned run with an agent CLI and a real browser; the cordon's own tests read a fetched page or none. | a browser the run account can start on the mini, created by #3876; created by #3850; the writer class as clause 1 | agent | #3619 b3 |
| 5 | A run clicks and types into an app on screen. | follows clause 1's host; `TestLiveDesktopRun` (opt-in) clicks and types in its own stand-in window with no agent, and the fixture pass and rehearsal have no desktop. | the approvals and console of clause 1, created by #3876 | agent | #3619 b4 |
| 6 | A run builds and tests with warm caches: a second run of the same project fetches no tool or dependency the first one fetched. | no merged test fetches through a real run account's caches; the `PATH` tests (`TestLaunchPathIsTheCLIThenTheManagersThenTheSystem`, `TestHostLaunchRunsNoDecoyOnTheManagerPath`) show only the order and that no decoy runs. | the mini's run account, created by #3876; created by #3850; the writer class as clause 1 | agent | #3619 b5 |
| 7 | A run fetches a dependency or a tool over the open network. | no test reaches the network from a cordoned run; the cordon's egress is the host's open network, which only a run on the mini has. | the mini's network, created by #3876; created by #3850; the writer class as clause 1 | agent | #3619 b6 |
| 8 | A run keeps a long-lived helper alive while it runs. | `TestHostLaunchEndsEverySurvivor` and `TestTheSeamsKeepOneContract` start ten-minute helpers under a fake agent, the second also through a launcher served in process, and neither holds one beside a real agent on the mini. | created by #3876 and #3850; the writer class as clause 1 | agent | #3619 b7 |
| 9 | That helper ends with its run. | follows clause 8's run; `TestHostLaunchEndsEverySurvivor` and `TestTheSeamsKeepOneContract` show the rule under a fake agent on another host, and the tracker's outcome is observed on the Mac mini. | none | agent | #3619 b7 |
| 10 | The owner watches a run live. | only the owner's eyes on a live run show this; `TestReadLiveTranscriptReadsTheRegisteredWriter` reads a warded writer over a fake runtime, and a cordoned run serves none today. | a live view of a running cordoned writer, created by #3709; created by #3850; the run is cordoned, so the project has neither setting on and the mini isn't approved, or #3602 has merged; the writer class as clause 1 | owner's device (Mac) | #3619 b8 |
| 11 | The owner steers that run, and the message shows in its transcript as operator input. | `TestSendWriterMessageRecordsOffersAndSettles` records and serves a message over a fake sender, and the launcher's client refuses every message today (`daemon/internal/cordonhost/protocol.go:31`); nothing delivers one to a run on another host. | a launcher that carries an operator's message, created by #3702; created by #3709 and #3850; an uncordoned run doesn't take one until #3773, so this run is cordoned; the writer class as clause 1 | owner's device (Mac) | #3619 b8 |
| 12 | At least one of those runs is checked on the Mac mini after import. | `TestUncordonedCandidateIsCheckedOnAnotherHost` shows the check of an uncordoned candidate on a fake host; nothing runs a check on the mini's launcher with a real project. A cordoned check is offered the daemon's host alone until #3863, so the checked run is uncordoned. | the mini as clause 1, created by #3876; created by #3850; the writer class as clause 1 | agent | none |
| 13 | That run reaches a ready pull request. | follows clause 12's run; the import and publication tests fake the forge and the room, and the fixture pass has no extra host. | none | agent | none |
| 14 | Its record names its class and its host. | follows clause 12's run; `TestRunTimelineVerifications` shows the record from seeded rows, and only the run shows what prod wrote for it. | none | agent | none |
| 15 | A tracking comment on #3619 records each run, its host, its class, and its outcome. | follows clauses 1 to 14, whose runs it records. | none | agent | follows |
| 16 | Each finding from the run is filed as an issue. | follows clauses 1 to 14, whose findings it files. | none | agent | follows |

## Evidence

All ran at `f8ccb474e` on macOS (arm64) with no live suite opted in.
`scripts/check.sh daemon test` ran all but E9 to E11, E19, and E20's second
test, which skip inside its sandbox and passed under a bare `go test`, as CI
runs them. E21 ran as its own script.

- **E1** `cmd/freesided/scenario_test.go:149` `TestScenarioTwoProjectsEachPublishTheirOwn`. Two projects run and publish in one daemon. Fakes: driver, forge, images.
- **E2** `internal/integration/production_publication_overlap_test.go:154` `TestOverlappingVerificationsSurviveARestart`. Two verifications in the room at once, on one project. Fakes: forge, transport, room, driver.
- **E3** `cmd/freesided/scenario_stall_test.go:30` `TestScenarioStalledProjectHoldsUpNoOther`. One project's calls are held in five rows; the widest holds GitHub, git, and research together, and the publication row stops at git's `FetchBase`. Fakes: as E1. Its header says what it can't see: the publisher's own calls and push, and waits that end on a timer. No row holds a provider call, because the scenario composes no judgment runtime (`internal/daemoncompose/scenario_compose.go`).
- **E4** `internal/daemoncompose/project_readiness_test.go:817` `TestProjectReadinessPerProject`. A broken project is refused alone, on a readiness set the test builds by hand. Fakes: tip reads, trust profile writes.
- **E5** `internal/daemoncompose/startup_wiring_test.go:242` `TestComposedDaemonAppliesTheReadinessGateWhereWorkStarts`. The gate sits at each place work starts. One project, a fake driver and store fixture. Its header lists four lines no test reaches, one of them the readiness set `composeClaudeDriver` builds, which is what makes the composed daemon per project.
- **E6** `internal/inference/call_wait_test.go:127` `TestBusySiteWaitsAtThePoolLimit`. A call past the limit waits and never falls back. Fakes: driver; one client, not the daemon's own sites.
- **E7** `cmd/freesided/onboard_control_test.go:1272` `TestOnboardInDaemonLetsOtherProjectsWorkAndHoldsNewProject`. In-daemon onboarding beside a served project. Fakes: driver, builder, GitHub, readiness gate.
- **E8** `internal/store/cordoned_launch_cap_internal_test.go:295`, `:348` `TestCordonedCountDefaultsToFour`, `TestCordonedCountOverrideChangesOneHost`. Four are admitted by default and a fifth waits; an override of one or two bounds its own host. Neither admits six. Fakes: admissions, no process.
- **E9** `internal/cordon/launch_darwin_test.go:557` `TestHostLaunchEndsEverySurvivor`. A finished, canceled, or stalled launch leaves no helper. Fakes: the agent.
- **E10** `internal/cordon/launch_darwin_test.go:245` `TestHostLaunchTakesAMessageWhileATurnRuns`. A cordoned run takes a message. Fakes: the agent; local, no launcher.
- **E11** `internal/cordon/standin_darwin_test.go:71` `TestDesktopFullProvesTheEffectsInARealLaunch`. Fakes: screen facts and window.
- **E12** `internal/cordon/simend_test.go:344` `TestEveryEndingHoldsWhileADeviceRuns`, with `:491` `TestRecoverEndsASimulatorRun`. At each ending (exited, canceled, stalled) nothing is exported while a device runs; the second covers recovery only. Fakes: devices and processes.
- **E13** `internal/engine/uncordoned_check_test.go:109` `TestUncordonedCandidateIsCheckedOnAnotherHost`. Fakes: hosts and the check port.
- **E14** `internal/signet/verification_facts_test.go:19` `TestRunTimelineVerifications`. Seeds the stored commands.
- **E15** `internal/signet/operator_message_test.go:179` `TestSendWriterMessageRecordsOffersAndSettles`. Fakes: the sender, the run.
- **E16** `internal/cordonhost/server_test.go:1002` `TestClientRefusesAMessageAsNotStreamed`, with `protocol.go:31`. A launcher's client refuses every message today.
- **E17** `cmd/freesided/prelaunch_window_test.go` `TestPrelaunchWindow*` (six tests). Seeded settings, store records, and executor findings; no network, no live read.
- **E19** `internal/cordon/host_contract_darwin_test.go:83` `TestTheSeamsKeepOneContract`. Each ending kills every helper, in process and through a served launcher. Fakes: the agent; the launcher runs in the test process.
- **E20** `internal/cordon/path_test.go:11` `TestLaunchPathIsTheCLIThenTheManagersThenTheSystem` and `path_darwin_test.go:81` `TestHostLaunchRunsNoDecoyOnTheManagerPath`. The order, and that no decoy runs. Fakes: the agent, the home; no tool is fetched.
- **E21** `scripts/test-token-report.sh`. The report's arithmetic on synthetic records, with `freesided` and `gh` faked.
- **E22** `internal/ward/live_transcript_test.go:63` `TestReadLiveTranscriptReadsTheRegisteredWriter`. A warded writer's transcript is read. Fakes: the runtime.
- **E23** `cmd/freesided/judgment_roles_test.go:602` `TestJudgmentRolesNameTheirPoolAndItsCallLimit`. A composed role carries its pool's limit at the call. Fakes: the driver, the credentials; no call waits.
- **E18** Live suites, named and not counted: `TestLiveDesktopRun`, `TestLiveSimulatorRun`, and `TestLiveForwardReachesTheHost`.

## Preconditions

- **Cordon gap, found.** `run_settings.go:161` fills neither `Cordon` nor `ExecutionHosts`; only the daemon's own flags do (`main.go:571`). #3850 is the unit, added to #3475 and #3634. #3216 and #3417 run warded writers (#3796, merged), which need no cordon.
- **No way to stall one project's calls.** No verb in `cmd/freesided` (`main.go:129-273`), route, or engine setting does it. Firewalling a host stalls both projects, since both use the same GitHub and, unless a task line or routing sends one elsewhere, the same provider. The research allowlist can't hold a call past the client's 30-second limit (`internal/specify/fetcher.go:262`). Filed as #3875, added to #3216.
- **No live view of a cordoned writer, and no message carried by the launcher.** #3709 and #3702, both open, added to #3634. #3773 (uncordoned messages) isn't needed while the steered run is cordoned.
- **A project stays warded.** Onboarding sets `writer_class` to warded (`daemon/README.md:3645`), #3850's non-goals keep it, and Simulator and desktop control move only a writer that resolves to the cordon's class (`:3504`). Someone must set the class to `cordoned_host_process` (`:3493`) after #3850. No unit does; it is an operator setting, so it stays in the Host fields of #3475 clause 1 and #3634 clause 1, and is asked of the owner.
- **The Mac mini isn't set up here.** No unit in this repository creates the launcher install, the approvals, or the daemon's key there. Filed as #3876 (`needs-human`), added to #3634. Its issue asks for the fleet side.
- **Host reads.** This machine is neither proof host: `read-host.py` says `"container": "not read: no container CLI on PATH"`, `"installed": "not read"`, `"present": false` for the exit-root file, and no health answer from `prod`. No fact about the Studio or the mini was read, so no field quotes one.
- **An executing `prod` serving the project.** All four need it, unless the owner picks the deputy for #3417. It is part of owner-run #3208, which isn't edited here. Whether each lists #3208 is asked of the owner.
- **#3216's Objective is stale.** Its Objective and #3201's procedure still describe the pause, daemon stop, and start that #3219 replaced with in-daemon onboarding and one pause and resume (`daemon/README.md:3787-3806`). The Acceptance doesn't repeat it. Objectives aren't edited here.

## Substitutions

No row of #3216 changes until the owner answers on the PR. **S1 to S4 leave
plan §11's Stage 2 exit sentence,** so each `Replaced by:` line also waits for
#3874 (the plan change). S5 touches no Exit bullet and no plan exit: §5.4's
commitment on contention isn't a Stage 2 exit clause, so S5 needs no plan
change.

Before any answer, each clause has no `Replaced by:` line, and the two
tracker Exit bullets read:

- **#3201 b4:** "Tasks from Freeside and gh-imgup, on different images, are in flight at once in one daemon, their verifications overlap, and breaking one project's readiness holds only that project. Evidence: #3213 and #3214, then #3216."
- **#3201 b5:** "With one project's GitHub, research, and provider calls stalled, the other still dispatches, verifies, and publishes, and the only waits observed are the four resource limits, a project's own state, and the bounds kept on purpose. Evidence: #3215, #3224, #3229, and #3230, then #3216."

### S1: Verifications Overlap (Clause 4)

- **Clause before:** "Their verifications overlap while slots are free."
- **Substitute:** #3871. Every test so far holds one project's two verifications (E2), or two projects at publication (E1).
- **Stops showing:** two real projects, on their own images, verifying at once on `prod`.
- **Clause after:** the same, with `- Replaced by: #3871 once merged`.
- **#3201 b4 after:** "Evidence: #3213, #3214, and #3871, then #3216", with the sentence that the live clause stands until #3871 merges.

### S2: Readiness Breaks One Project (Clause 5)

- **Clause before:** "Breaking one project's readiness holds only that project."
- **Substitute:** #3878, filed. E4 and E5 show the halves: two projects on a set the test builds, and the composed gates for one project. Neither shows the set the daemon composes for a served pair, so neither is enough. The first draft proposed them as merged evidence; the review refuted it.
- **Stops showing:** a real readiness failure on `prod` and the hold it puts on one project only.
- **Clause after:** the same, with `- Replaced by: #3878 once merged`.
- **#3201 b4 after:** add #3878 to the evidence before "then #3216".

### S3: GitHub and Research Calls Stalled (Clause 6)

- **Clause before:** "With one project's GitHub and research calls deliberately stalled, the other project still dispatches, verifies, and publishes."
- **Substitute:** E3 and #3873 (the publisher's own calls and push).
- **Stops showing:** a stall on `prod` against the real forge, and waits that end on a timer.
- **Clause after:** the same, with `- Replaced by: #3873 once merged`.
- **#3201 b5 after:** add #3873 to the evidence before "then #3216".

### S4: Provider Calls Stalled (Clause 7)

- **Clause before:** "With that project's provider calls deliberately stalled as well, the other project still dispatches, verifies, and publishes."
- **Substitute:** #3872. Its Acceptance has a row holding GitHub, git, research, and provider calls together, since step 3 stalls them at once. Answering S3 alone or S4 alone leaves the conjunction live in the other.
- **Stops showing:** a real provider stall, all of it at once, and the writers' own sessions behind a slow provider.
- **Clause after:** the same, with `- Replaced by: #3872 once merged`.
- **#3201 b5 after:** add #3872 to the evidence before "then #3216".

### S5: No Fallback From Contention (Clause 8)

- **Clause before:** "No judgment call falls back because another task was calling, with two calls per site."
- **Substitute:** #3872, with E6 and E23.
- **Stops showing:** real judgment calls on real pools, at the live rate.
- **Clause after:** the same, with `- Replaced by: #3872 once merged`.
- **Tracker Exit text:** unchanged. It is #3216's own Objective step 4.

## Considered and Not Proposed

- **#3634 "gone before its export," "helper ends," "record names its class
  and host":** E12, E9 with E19, E14 show each rule, but the tracker's outcome is on
  the Mac mini, and each rides on a run clause 1 to 14 already needs.
- **#3475, #3417:** no substitute shows six real agents on one machine or an
  unattended night.
- **An attended instance with `-cordon-agent-cli` for #3475:** cheaper, but
  not the installed daemon the clause names.
- **Live suites for #3634's rows:** they show the desktop and the Simulator
  on a host, with no agent and no daemon, so they prove less than the rows
  claim.

## Exit-Bullet Clauses No Row Exercises

None of the Exit bullets' own clauses is unexercised. Rows go the other way:

- **Rows with no bullet:** #3216 row 8 (no fallback) and #3634 rows 12 to 14
  (a check on the mini, a ready pull request, the record). They are the
  owner's contract for the proof; no Exit bullet names them.
- **#3201, #3462, #3418:** each clause of the bullets citing #3216, #3475, and
  #3417 is exercised by a row above. #3201 b5 says four resource limits and
  plan §11 says five; asked of the owner below.
- **Plan §11 Stage 2:** every clause of its exit sentence is exercised by
  #3216's rows 3 to 7 and 9.

## Questions for the Owner

- **Four limits or five?** Plan §11 and §5.4 list five (memory, pool,
  verification slots, builder, and the cordoned count per host); #3216's step 5
  and #3201 bullet 5 list four. The cordoned count arrived later.
- **#3418's fence.** Its condition is that #2382's live run shows writers
  reliably reaching verification. #2382 closed completed on 2026-11-25, and
  its 2026-11-24 rerun's one task reached verification, review, and a PR. One
  task isn't evidence of "reliably", so the condition isn't shown to hold. Is
  the fence lifted?
- **#3417's instance.** Does the overnight window run on the installed `prod`
  or the real-root deputy?
- **The proofs and #3208.** Should #3216, #3475, and #3634, and #3417 if it
  runs on `prod`, list owner-run #3208 as `starts-after`? Recommended: yes,
  since each needs an executing `prod` serving its project.
- **The writer class.** Who moves the project off the warded class for #3475
  and #3634, and on which project? Recommended: the owner sets it just before
  the run and restores it after, since #3850 leaves it alone.
- **#3876.** It asks for the fleet work on the Mac mini. Is the fleet
  repository the right home, and who does it?

## The Measure

Before, every clause had the owner as its runner, because each issue says
the owner runs it; that is my reading of `Owner-run`, not a per-line record.

| Proof | Live clauses | Owner share before | Owner share accepted so far | Owner share if all accepted |
| --- | --- | --- | --- | --- |
| #3216 | 13, then 8 | 13 of 13 | 7 of 13 | 3 of 8 |
| #3417 | 6 | 6 of 6 | 1 of 6 | 1 of 6 |
| #3475 | 3 | 3 of 3 | 1 of 3 | 1 of 3 |
| #3634 | 16 | 16 of 16 | 2 of 16 | 2 of 16 |

A clause counts once, as the check counts it, and every column uses the same
clause set.

## The Old Acceptance Lists

Kept so the new lists can be compared with them. #3216's Objective steps 1
to 5 became clauses 3 to 9 (the new list splits them); #3417's Objective bullets
became its clauses 1 to 4.

### #3216

```markdown
- [ ] gh-imgup is onboarded in `prod`'s database beside Freeside with the documented procedure, and both projects are enabled.
- [ ] Steps 1 through 5 each pass, with the evidence (timeline excerpts, `freesided inspect` output, the cards) recorded in a comment on #3201.
- [ ] Any wait observed outside step 5's list is filed as a defect against commitment 3.
- [ ] Every finding has an issue, and the owner has marked which ones block the tracker's exit.
```

### #3417

```markdown
- A run record on this issue with the numbers above.
- An issue for each finding that stopped a task.
```

### #3475

```markdown
- [ ] At least six cordoned writers run at once on the installed daemon.
- [ ] A tracking comment on #3462 records the count, peak memory, swap, wall time, and each run's outcome.
- [ ] Each finding from the run is filed as an issue.
```

### #3634

```markdown
Each is observed on the Mac mini, in a run the installed daemon on the Mac Studio started:

- [ ] A run takes a screenshot of a Mac app window.
- [ ] A run builds an app, boots an iOS Simulator device, and uses it, and the device is gone before its export.
- [ ] A run views a web page it serves itself.
- [ ] A run clicks and types into an app on screen.
- [ ] A run builds and tests with warm caches: a second run of the same project fetches no tool or dependency the first one fetched.
- [ ] A run fetches a dependency or a tool over the open network.
- [ ] A run keeps a long-lived helper alive while it runs, and the helper ends with it.
- [ ] The owner watches a run live and steers it, and the message shows in its transcript as operator input.
- [ ] At least one of those runs is checked on the Mac mini after import and reaches a ready pull request, and its record names its class and its host.
- [ ] A tracking comment on #3619 records each run, its host, its class, and its outcome.
- [ ] Each finding from the run is filed as an issue.
```

## Accepted by the Owner

None yet.

## Declined by the Owner

None yet.

## Revisit

- #3869 (the preparation split) merges, or #3602 changes what an approved
  host runs, since #3634's fields depend on both.
- A proof's Acceptance changes before its run, or #3850 changes shape.
