# Which #3208 and #3111 Proof Steps Need the Production Install

Work unit: #3755, assigned by the owner on 2026-11-28 from the exit-run
load analysis. Scope: this note, and plan revision 140 in `docs/plan.md`
and `docs/history/decisions.md`. The substitutions below are proposals until
the owner accepts them by merging #3755's pull request; Accepted by the
Owner records which.

## Bottom Line

If the owner accepts every substitution, each proof keeps one live run on
the installed `prod`:

- **#3208 (Stage 1):** onboard Freeside in `prod`'s database, take one real
  Freeside issue to a ready pull request, `kill -9` the daemon once during
  that run's first implementation, and approve the run's closure card
  afterwards from the phone already paired. Steps 3 (moving tip) and 4
  (readiness) leave the run once #3797 merges, and step 5 (memory) once #3797
  and #3785 do. Step 6 (handover) leaves it once #3790 merges: the first
  deputy exit run after #3208 to pause an executing `prod`, complete, and
  show it executing again shows it, and #3790 puts both on its tracker.
- **#3111 (updates):** one update under load (step 1), and step 8's week of
  measurement. Step 4 (crash) is served by #3208's kill. Steps 5 and 7
  leave the run. Step 2 (app-only update) leaves it once #3798 merges, step
  3 (forced update) once #3792 merges, and step 6 (version skew) once #3793
  merges.

**A precondition nothing lists: the writer must be warded.** A writer takes
the cordon when its project and task name no class, and the installed daemon
composes none (its launch agent and stored settings configure no agent CLI),
so admission holds that writer under `backend_not_conformant`
(`daemon/README.md`, "A missing or unproven cordon holds, never falls
back"). Both proofs need a writer on `prod`, so first the project's
`writer_class` or the task's requirement must be the ward, which onboarding
doesn't set (#3796). The rows below assume it. This is read from the code;
`prod`'s own settings and launch agent were not inspected.

Who has to be present:

- **The owner's phone, always.** The approval must come from the pairing
  that existed before the kill (Constraints, below).
- **The owner, for the `kill -9` and the onboarding.** Since #3778
  (#3754), the owner can delegate the install, `daemon stop` and `start`,
  and `execution pause` and `resume` to a proof session for one run. Plan
  §10 lets that cover killing the daemon for launchd to restart, but the
  exit-run skill's only kill is `pkill -TERM`, a graceful stop, so the
  `kill -9` stays the operator's. `freesided onboard` and its approval
  are never delegated; #3776 (#3711) cut the onboarding to one resumable
  script that stops at each lifecycle command.
- **The owner, before and during the run.** They set the warded
  `writer_class` and, from a paired client before submitting,
  `gates.source_issue_closure` (a `-policy` file can't), and choose an issue
  in the managed repository, or no closure card opens. They also decide the
  specification card when `gates.spec_approval` is on for the run.
- **Nobody at the keyboard** for the rest: the issue runs unattended, an
  agent can read the leftover-object check after the kill, and step 8
  accumulates over a week.

The Stage 1 exit in plan §11 changes (revision 140) only if the owner
accepts S3, S4, or S5: its sentence then says which clauses live runs show
and leaves the rest to automated tests, naming none.

## Constraints

- **Closure tests the stated outcome, not the checklist**
  (`.claude/skills/exit-run/SKILL.md`, Propose Exit Dispositions). #3201's
  outcome is real work on the installed daemon; #3113's is an update that
  loses no work. The rows that are those outcomes stay live.
- **#3208's phone step stays with the crash run.** It proves no new pairing
  on the same recovered install, so a later phone pass can't prove it.
- **A substitution takes effect only when the owner accepts it.**

## Reading the Table

**Classes.** Each clause has one or more:

- **Prod:** only a run on the installed `prod` shows it. The cell says what
  `prod` adds.
- **Test:** a named test asserts it. The cell names the test by its key in
  Evidence below, which gives the path, the kind, and what it fakes.
- **Device:** a physical iPhone or the Mac app in a person's hands.

**Exit keys.** The last column names what a row is evidence for:

- **Stage 1 exit** (plan §11, One Daemon for Every Project, in Three
  Stages), split into its clauses:
  - **S1a:** a real Freeside issue goes from submission to a ready pull
    request on the installed daemon.
  - **S1b:** which recovers the run after `kill -9`.
  - **S1c:** with a card approved from the phone and no new pairing.
  - **S1d:** a deputy run completes after `execution pause`.
  - **S1e:** `prod` executes again after `execution resume`.
  - **S1f:** neither process opens the App authority beside the other.
  - **S1g:** with the memory budget full, image upkeep and a scheduled proof
    pass wait for memory.
- **#3201 Exit bullets** citing #3208: **T1** (S1a to S1c), **T2** (S1d to
  S1f), **T3** (S1g).
- **#3113 Exit bullets:** **U1** (an update with runs in flight loses no
  run, raises no card, and starts queued work on the new build without the
  operator), **U2a** (a forced update
  re-runs without a card), **U2b** (a crash re-runs without a card),
  **U2c** (repeated crashes hold every launch behind one item), **U3a** (a
  build that can't open the database is rejected before the drain), **U3b**
  (a daemon that fails to start is replaced by the previous bundle and
  data), **U4a** (an app behind by additive changes works), **U4b** (an app
  below the floor refuses and prompts), **U5** (the current build resumes
  what earlier builds stored), **U6** (the Mac app's update action).

**Proposal column.** A substitution ID (S1 to S11, under Substitutions), or
**live** when the row stays in the run.

## The Table

| Row | Clause | Class | Evidence, or what `prod` adds and the gap | Exit | Proposal |
| --- | --- | --- | --- | --- | --- |
| #3208 prelude | `daemon stop`, `freesided onboard` in `prod`'s database, `daemon start` | Prod | `prod`'s own database and credentials, and lifecycle commands only the operator runs. Nothing takes over: the step writes `prod`'s state. `scripts/prod-onboard.sh` (#3776) runs the rest and stops at each lifecycle command, which the owner may delegate to the proof session for one run (#3778). | Precondition | live |
| #3208 prelude | The active trust profile matches `daemon/README.md` (Onboard Freeside) | Prod | `prod`'s stored profile row. E1 tests the README profile's import behavior, not `prod`'s row. Nothing takes over: the agent's read-only report (exit-run, Inputs) reads health, the execution report, and `auth list`, not the profile. | Precondition | live |
| #3208 outcome | A real Freeside issue reaches a ready pull request on the installed `prod` | Prod | Launchd-supervised `prod` executing from stored settings with the real App authority, credentials, images, GitHub, and issue. E2, E3, and E4 cover parts with fakes. Nothing takes over: this is #3201's stated outcome. | S1a, T1 | live |
| #3208 step 1a | launchd restarts the daemon after `kill -9` | Prod | launchd honoring `KeepAlive` in the installed plist. No test asserts the real plist's `KeepAlive` (`app/Apps/macOS/LaunchAgents/ai.freeside.daemon.plist:26`), and none can show launchd honoring it: the installer suite checks other keys of the real plist (`scripts/test-install-mac-app.sh:1858`) and bundles a stand-in to install (`:595`). Nothing takes over: outside a delegation plan §10 gives agents only `ephemeral`, which has no launchd registration, `dev` is the operator's too, and a delegated session's only kill is `pkill -TERM`, a graceful stop, not this kill. | S1b, T1 | live |
| #3208 step 1b | The run recovers | Test, Prod | E5, E6, E7, E8. `prod` adds a real writer in a real ward, killed by the OS under launchd. A rehearsal root or a live suite could show the recovery without launchd, but the clause would not leave: S1b is about the installed daemon, and step 1a's kill already produces it. | S1b, T1 | live; S6 |
| #3208 step 1c | No ward container or volume is left unaccounted for | Test, Prod | E8, E9 on a fake runtime. `prod` adds the real container runtime and `prod`'s own start; #3208's notes list as unverified whether that start reclaims every container class without the rig's name registry. What could take it over: a live suite that kills a daemon holding real containers on a root with no rig; none does (#3795). It stays live anyway, because step 1a's kill produces it at no cost and an opt-in suite runs once, not on every change. An agent can list the runtime's containers and volumes after the owner's kill. | None | live |
| #3208 step 2a | The phone approves a card | Device, Prod | Nothing takes over: it needs the paired iPhone, its Keychain, and its path to `prod`, on the install that just recovered. Untested daemon side: no test sends a command with a token issued before a restart (E10 reads only). With the kill during the writer, the specification card is already decided and the closure gate is off by default, so nothing may be left to approve unless the run opens a card (S6). | S1c, T1 | live; S6 |
| #3208 step 2b | It does so with no new pairing | Device, Prod | E10 shows a token issued before a kill still reads after the restart; E11, E12, and E13 cover its parts. All fake the phone. Nothing takes over, as in row 2a: the pairing is the one the same install had before the kill. | S1c, T1 | live; S6 |
| #3208 step 3 | A second task, after the tip passes an image-input change, selects an image for its own base with no settings edit | Test, gap | E14, E15, E16, E17, each a separate link with the next one faked. `prod` adds a real image build, a real GitHub tip, and the links joined. Gap: no test joins the tip watch to upkeep as the daemon composes them; #3797. | None | S1, after #3797 |
| #3208 step 4a | Breaking the trust profile holds new work with a card | Test, gap | E18 (card and gate), E19, E20, E21, E22 (each entry's response to a refusing gate, stubbed). `prod` adds breaking `prod`'s real stored profile mid-proof, and the gate joined to the entries. Gap: nothing tests that the composed entries get the gate; #3797. | None | S2, after #3797 |
| #3208 step 4b | Repairing it releases the hold | Test, gap | E18, E21, E22; the same gap as 4a. | None | S2, after #3797 |
| #3208 step 5a | A push that changes image inputs during a long writer run triggers image upkeep | Test, gap | E16, E17. E17 hands the tip to a stub, and E16 calls the tip trigger directly. `prod` adds a real push reaching a real upkeep. Gap: the same composed link; #3797. | None | S3, after #3785 and #3797 |
| #3208 step 5b | With the budget full, image upkeep waits for memory | Test, gap | E23, E25. E23 starts upkeep through its start trigger; the tip trigger reaches the same build. Gap: no test reads the memory `newProjectImageRebuild` gives upkeep (`daemon/internal/daemoncompose/project_image_rebuild.go:74`), and without it a build doesn't wait; #3785. `prod` adds a real writer's reservation as the holder. | S1g, T3 | S3, after #3785 |
| #3208 step 5c | A scheduled proof pass comes due | Test | E26: the scheduled round proves the images in use, called directly. `prod` adds the real schedule firing. | None | S3 |
| #3208 step 5d | With the budget full, a scheduled proof pass waits for memory | Test, gap | E24, E25. Gap: the follower's `wait: true` (`daemon/internal/daemoncompose/claude_driver.go:1340`) is read by no test; #3785. | S1g, T3 | S3, after #3785 |
| #3208 step 6a | A deputy exit run completes after `execution pause` | Prod | E27 shows the pause release and a paused start serve driverless, and runs no deputy. Takes over: a deputy exit run that finds `prod` executing pauses it first (exit-run, Hand Over From `prod`). Gap: the tracking comment has no field for an operator-run pause; #3790. | S1d, T2 | S4, after #3790 |
| #3208 step 6b | `prod` executes again after `execution resume` | Prod | E27 stops at the restart request; no daemon in it executes. Takes over: that run's Close Out resumes `prod` and checks `"executes":true`. Gap: a delegated resume's result goes on the tracker comment's Delegation line (#3778), but an operator-run one is recorded only in the report to the user; #3790. | S1e, T2 | S4, after #3790 |
| #3208 A1 (onboard) | Onboarded | Prod | Same claim as the prelude rows. | Precondition | live |
| #3208 A1 (profile) | The profile matches the README | Prod | Same claim as the prelude rows. | Precondition | live |
| #3208 A2 (issue) | A real issue reaches a ready PR | Prod | Same claim as the outcome row. | S1a, T1 | live |
| #3208 A2 (record) | Task ID and PR link recorded on #3201 | Follows the run | Depends on the outcome row. | S1a, T1 | live |
| #3208 A3 | Steps 1 to 6 pass, evidence recorded on #3201 | Follows the run | Depends on rows 1a to 6b. | S1b to S1g, T1 to T3 | live, fewer steps |
| #3208 A4 | Every finding has an issue, and the owner marks Stage 2 blockers | Follows the run | Depends on every #3208 row. | None | live |
| #3111 step 1a | With two runs in flight and work queued, the drain waits | Test, Prod | E28, E29, E30, E31, E32 (installer stub). `prod` adds real runs and the real installer. Nothing takes over: these are parts of U1's outcome on real work (row 1d), and the agent's real-configuration rehearsal (#3753) runs on an `ephemeral` root with no installer, bundle, or launchd registration. | U1 | live |
| #3111 step 1b (swap) | The bundle swaps | Test, Prod | E32, E33. `prod` adds the real bundle swap under launchd. Nothing takes over, as in row 1a. | U1 | live |
| #3111 step 1b (reopen) | The new build reopens | Test, Prod | E32, E33. `prod` adds the real bundle swap under launchd. Nothing takes over, as in row 1a. | U1 | live |
| #3111 step 1c | The queued work starts | Test, Prod | E28. `prod` adds real queued tasks starting on a really new build. Nothing takes over, as in row 1a. | U1 | live |
| #3111 step 1d (run) | No run is lost | Prod | The outcome on real work. Nothing takes over: this is #3113's stated outcome. | U1 | live |
| #3111 step 1d (card) | No card is raised | Prod | The outcome on real work. Nothing takes over: this is #3113's stated outcome. | U1 | live |
| #3111 step 2 | An app-only update leaves the daemon's `started_at` unchanged | Test, gap | E34 (installer stub: no drain, no new daemon start, the installed bytes and registration kept). `prod` adds a real install that leaves the real process alone. No test can read a real process's `started_at`. #3106's Acceptance has the operator check it on a real `dev` install, which frees `prod` but not the operator. Gap: no assertion fails if the installer stops the daemon here; #3798. | None (#3106's scope, under U1) | S7, after #3798 |
| #3111 step 3a | `--force` cancels the run in flight | Test | E35, E36, E37 (installer). `prod` adds a real writer canceled in a real ward. | U2a | S8 |
| #3111 step 3b | It re-runs on the new build with no card | Test, gap | E35, E38 (the re-run is held, and starts when the same build cancels the drain, with no card), E31 (a different build lifts a drain that holds no work and isn't forced). Gap: no test lifts a forced drain on a different build and starts the re-run; #3792. | U2a | S8, after #3792 |
| #3111 step 4a | Kill the daemon during a writer; launchd restarts it | Prod | Same as #3208 step 1a. | U2b | S6 |
| #3111 step 4b | The run re-runs with no card | Test, Prod | E6, E39, true of a run's root implementation invocation only, and #3208 step 1b's evidence. What `prod` adds, and why the clause stays with a live kill, is #3208 step 1b's. | U2b | S6 |
| #3111 step 5a | A build made to fail against the database is rejected before the drain | Test | E40, E41, E42 (installer). `prod` adds a deliberately broken build installed over `prod`'s real database. No test joins the installer to the real `check-database`. | U3a | S9 |
| #3111 step 5b | A build made to fail later in startup is replaced by the previous bundle and data | Test | E43, E44, E45 (installer). `prod` adds the real undo over the real database and the real bundle swap. No test joins the installer to the real `undo-update`. | U3b | S9 |
| #3111 step 6a | An app one or more additive changes behind the daemon works | Test | E46, E47, E48, E49. `prod` adds an older shipped app against `prod`'s daemon. | U4a | S10, after #3793 |
| #3111 step 6b | An app below the floor refuses | Test | E50, E51. `prod` adds an older shipped app against `prod`'s daemon. | U4b | S10, after #3793 |
| #3111 step 6c | It shows the update prompt | Test, Device, gap | E52 draws the prompt from a fixed value. Gap: no test shows the root view drawing it when sync finds the app below the floor; #3793. The Mac app in hands only for the screenshot the Acceptance line asks for, which E52's recorded surfaces stand in for. | U4b | S10, after #3793 |
| #3111 step 7a | History from before the updates is viewable | Test, Device | E53, E54 read every stored task, run, and attention item in their fixtures through the daemon's attention service in process, not over HTTP and not in the app. The Mac app in hands to see `prod`'s own history; nothing else can show `prod`'s own records drawn, and #3113's bullet 5 doesn't ask for it, so S11 drops that part. | U5 | S11 |
| #3111 step 7b | A task mid-way before an update finishes after it | Test, Prod | E53. On `prod` it is step 1's in-flight runs finishing, which stays live as step 1's outcome. | U5, U1 | S11 |
| #3111 step 8 | Drain waits and re-run counts across the updates and a week of use | Prod | A week of `prod`'s real updates. No test applies, and nothing computes the numbers: the raw data is `update_drain_transitions`, `freesided cause-counts -db`, and the re-run reasons in `daemon/internal/engine/daemon_rerun.go`. Nothing takes over. Nobody needs to be at the keyboard until the readout. | None (decides the runner process) | live |
| #3111 A1 | Steps 1 to 7 pass, evidence recorded on the tracker | Follows the run | Depends on rows 1a to 7b. Refusal-screen screenshots come from E52 under S10. | U1 to U5 | live, fewer steps |
| #3111 A2 | Step 8's numbers and a recommendation on the separate runner process | Follows the run | Depends on row 8. | None | live |
| #3111 A3 | Every finding has an issue, and the owner marks blockers | Follows the run | Depends on every #3111 row. | None | live |

## Clauses No Row Exercises

- **S1f and T2's "neither process opens the App authority beside the
  other."** No step of #3208 says it. Tests cover it: E55, E56, E57, E58,
  E59. S5 proposes they carry it.
- **U2c, "repeated crashes hold every launch behind one item."** No step of
  #3111 exercises it, and nothing implements it: a search of `daemon/`
  found no crash-loop hold, and E39 only limits re-runs per chain (the third
  loss on a chain raises that chain's card). #3105 split it out as a
  `kind:contract` unit for the planner to file, and no
  open issue covers it (#3788, filed for it in error, is closed as not
  planned). This unit doesn't file it, because #3105 leaves
  that to the planner. The bullet can't be ticked until the unit lands.
- **U1's "without the operator."** No step of #3111 says it. Row 1c's live
  run shows it when the operator does nothing between the install and the
  queued work starting; no test covers it as a clause.
- **U6, the Mac app's update action.** #2939; #3111 lists it as a non-goal.
- **#3201's bullets 4 to 6** cite #3216 and #3129, not #3208, and are out of
  this note's scope.

## Evidence

Every test below exists at `fffe2e771`, and its body was read and run on this
branch (the PR's Verification section lists the runs). "Fakes" names what
the test replaces that the live step would use for real. Kinds: one package;
composed daemon (its real start path in the test process); real subprocess;
script suite; Swift test. No test here is in an opt-in live suite: none
(`FREESIDE_WARD_LIVE_TEST` and the others in `daemon/README.md`) kills a
daemon or recovers a writer. The nearest, `TestLiveForwardReachesTheHost`
(`daemon/internal/cordonhost/forward_live_test.go`), restarts an execution
host's launcher and recovers a check, and the cordon's CI tests recover
cordoned runs, which the installed daemon can't launch.

- **E1** `daemon/internal/importer/policy_test.go:407`
  `TestImportFreesideProtectedPaths`. One package. The README's Freeside
  profile widens no protected class at import. Fakes the stored profile row
  and the writer's export (a fixture workspace).
- **E2** `daemon/internal/integration/production_publication_test.go:1232`
  `TestProductionExecutionPublishesOnlyAfterCleanVerification`. Composed
  engine in process. Fakes the forge, the stage driver, the verification
  room, and the reviewer.
- **E3** `daemon/cmd/freesided/stored_corpus_resume_test.go:28`
  `TestStoredCorpusResumes`. Composed daemon in process; carries in-flight
  work from earlier builds' fixtures to its case's end. Fakes the driver,
  the forge, and `prod`'s database (committed fixtures).
- **E4** `daemon/cmd/freesided/stored_execution_test.go:181`
  `TestInstalledDaemonRunsTheGatedOrderOnItsSettings`. Composed daemon in
  process. Stored settings reach the gated start order; a start that passes
  it fails its first host check and serves driverless with a card. No daemon
  in it executes or runs an issue. Fakes the container tool (a missing path)
  and the deputy (a lock or lease the test holds).
- **E5** `daemon/cmd/freesided/kill_recovery_test.go:70`
  `TestDaemonRecoversAcrossSIGKILL`. Real subprocess: the real `freesided`
  main is SIGKILLed at three checkpoints of a discuss command and restarted
  on the same SQLite database; asserts the recovered command state and one
  dispatched intent. Fakes the stage driver (a file-backed permanent fake),
  ntfy, and launchd, and kills during a discuss command, not a writer.
- **E6** `daemon/internal/engine/daemon_rerun_test.go:134`
  `TestDaemonRerunAfterARestartLoss` and `:417`
  `TestDaemonRerunSurvivesACrashOnEitherSide`. One package. A restart during
  the writer records a lost outcome, raises no card, and allocates exactly
  one re-run, also across a crash on either side of that write. Fakes the
  stage driver; "restart" is a new engine and driver over the same store.
- **E7** `daemon/internal/exec/stage/recovery_test.go:808`
  `TestPreHandoffCrashRerunsInsteadOfRecovering`. One package. A crash
  before the handoff re-runs instead of recovering. Fakes the ward gate,
  whose handoff then refuses, and the exports.
- **E8** `daemon/internal/ward/recover_kill_test.go:104`
  `TestRecoverKillBoundaries`. One package. At twelve kill points of a
  leased, seeded handoff it snapshots the runtime and journal, replays them
  into a fresh backend, asserts the documented outcome, and asserts no
  container, volume, or network survives recovery. Fakes the container
  runtime, the journal, the leaser, and the kill (a snapshot).
- **E9** `daemon/internal/ward/state_test.go:213`
  `TestRecoverReapsJournalBoundClaudeStateVolumes`. One package. Journal-bound
  Claude state volumes are reaped on recovery. Fakes the runtime and the
  journal; volumes are matched by name and fingerprint.
- **E10** `daemon/cmd/freesided/kill_recovery_test.go:368`
  `pairProcessDevice`, as E5 uses it. Real subprocess. The token issued
  before the kill still reads after the restart, in two of E5's three cases;
  the durable-stop case reads nothing. Every command is sent before the
  kill. Fakes the phone (a Go HTTP client).
- **E11** `daemon/internal/signet/device_test.go:221`
  `TestRequestAuthorizerVerifiesCredential`. One package. A granted token
  authenticates as its device until revoked. Fakes the phone and the HTTP
  path (a header passed to the authorizer) and restarts nothing.
- **E12** `daemon/internal/store/pairing_test.go:264`
  `TestDeviceCredentialWriteOnce`. One package. A device's credential is
  fixed at pairing. Fakes the pairing exchange (rows written to the store).
- **E13** `app/Tests/FreesideCoreTests/AppSessionTests.swift:431`
  `PairingModelTests/pairingStoresTheCredentialAndReturnsIt`. Swift test.
  Fakes the Keychain (`InMemoryCredentialStore`) and the daemon
  (`MockServer`).
- **E14** `daemon/internal/daemoncompose/claude_image_selection_test.go:1469`
  `TestClaudeImageSelectorSelectsAtEachRunsBase`. One package. Fakes the
  ward, the proof, and the base inputs; the two images are seeded records.
- **E15** `daemon/internal/engine/run_base_test.go:63`
  `TestLaterAdmissionsStartAtTheRunBase`. One package. Fakes the tip and
  stops at admission, so no writer starts.
- **E16** `daemon/internal/engine/image_upkeep_test.go:401`
  `TestImageUpkeepAdvancesForAWithinPolicyDependencyChange`. One package.
  The tip trigger, called directly, rebuilds at a changed tip. A real git
  repository supplies the tip; fakes the builder and the call from the tip
  watch.
- **E17** `daemon/internal/daemoncompose/active_resource_tip_test.go:100`
  `TestActiveResourceTipWatchHandsEachNewTipToUpkeepOnce`. One package.
  Fakes GitHub's tip and upkeep (a stub that records each tip handed to it).
- **E18** `daemon/internal/daemoncompose/project_readiness_test.go:259`
  `TestProjectReadinessBreakAndRepair`. One package. A broken profile opens
  one Advisory card and closes the readiness gate; repair concludes it.
  Fakes the break (the profile is written to the store) and the evaluator's
  other inputs. (The plan comment cited line 191; it moved.)
- **E19** `daemon/internal/engine/project_readiness_submission_test.go:42`
  `TestSubmitTaskRefusedWhileProjectNotReady`. One package. A refused submit
  records nothing. Fakes the gate (a switch) and calls the service directly.
- **E20** `daemon/cmd/freesided/submission_readiness_test.go:19`
  `TestSubmitApplyRefusedWhileProjectNotReady`. One package, no daemon. Calls
  the apply function on a temporary store; a refused apply records nothing.
  Fakes the gate (an injected refusal) and the control socket.
- **E21** `daemon/internal/daemoncompose/intake_reconcile_test.go:1372`
  `TestIntakeDefersOccurrenceWhileProjectNotReady`. One package. Fakes
  GitHub's issue listing and replaces the readiness gate with a refusal, so
  it shows intake's response to a refusal, not the gate (E18 does that).
- **E22** `daemon/internal/integration/project_readiness_reentry_test.go:27`
  `TestReentryWaitsWhileProjectNotReady`. Composed engine in process.
  Fakes the forge and the driver, and replaces the re-entry readiness gate
  with a refusal, as E21 does.
- **E23** `daemon/internal/engine/daemon_memory_build_test.go:64`
  `TestImageUpkeepWaitsForMemoryThenBuilds`. One package, in a `synctest`
  bubble. With the budget full, upkeep builds nothing and records nothing,
  holds no build gate, and builds under its own reservation once the holder
  releases. It starts upkeep through `RunAll`, the start trigger. Fakes the
  builder; the holder is a proof-pass reservation, not a writer's container.
- **E24** `daemon/internal/daemoncompose/daemon_memory_test.go:137`
  `TestDaemonWorkRunnerWaitsBeforeThePassRuns`. One package, in a
  `synctest` bubble. A pass told to wait runs nothing until granted. Fakes
  the pass (a closure) and the follower (it sets `wait` by hand, the gap
  #3785 closes); the holder is another pass's reservation.
- **E25** `daemon/internal/store/daemon_reservation_internal_test.go:50`
  `TestMachineCapacityGrantsADaemonWaitBeforeEarlierTasks`. One package. A
  verification launch's reservation fills the budget; a proof pass's daemon
  reservation that asks later is granted ahead of a waiting task once
  memory frees. Fakes the launches (reservations written directly); the
  holder is a verification launch, not a writer.
- **E26** `daemon/internal/daemoncompose/claude_image_selection_test.go:1140`
  `TestConformanceFollowerScheduledRoundProvesOneImageAtATime`. One package.
  The scheduled round proves each image in use, one at a time. Fakes the
  ward, the proof, and the schedule (it calls the round directly).
- **E27** `daemon/cmd/freesided/execution_pause_test.go:137`
  `TestExecutionPauseHandsTheAuthorityToADeputy`. Composed daemon in
  process, restarted by the test. With a rig lease present, pause releases
  and asks for a restart; the paused start serves driverless with the lock
  free; resume asks for a restart; the next start is driverless while the
  test holds the lock, and asks for a restart once it lets go. No start in
  it executes. Fakes the deputy (a lock the test holds) and launchd.
- **E28** `daemon/internal/engine/update_drain_dispatch_test.go:72`
  `TestUpdateDrainHoldsANewWriterLaunch` and `:128`
  `TestUpdateDrainStartsAnAttemptRecordedBeforeIt`. One package. A drain
  holds a new launch, and a lift by `Cancel` on the same build starts it.
  Fakes the stage driver; the unattended case stops at the lift.
- **E29** `daemon/internal/signet/update_drain_test.go:59`
  `TestRestartReadinessCountsRunningWork`. One package. Fakes the running
  work (a count the test supplies).
- **E30** `daemon/internal/store/restart_readiness_test.go:62`
  `TestRestartReadinessCountsHeldExecutionAndLeases`. One package. Fakes
  the launch (an admission and lease written to the store).
- **E31** `daemon/cmd/freesided/drain_test.go:25`
  `TestDrainUsesRunningDaemonAndLiftsOnNewBuild`. Composed daemon in
  process; a different build's first start lifts a drain. Fakes the driver
  and the build (a digest seam), and has no work in flight and no forced
  drain across that start.
- **E32** `scripts/test-install-mac-app.sh:2107` case `drain-changed`.
  Script suite. Fakes `freesided`, the build, signing, and `launchctl`.
- **E33** E31 for the reopen on a new build.
- **E34** `scripts/test-install-mac-app.sh:1981` case `daemon-unchanged`.
  Script suite, same fakes as E32.
- **E35** `daemon/internal/engine/update_drain_test.go:404`
  `TestForcedDrainCancelsAndHoldsTheRerun`. One package. The cancel runs the
  real engine path; the held re-run starts once the same build cancels the
  drain. Fakes the stage driver and the installer.
- **E36** `daemon/internal/engine/update_drain_test.go:364`
  `TestUpdateDrainForceWritesOneForcedRow`. One package. Fakes the cancel
  (a counter).
- **E37** `scripts/test-install-mac-app.sh:2314` case `drain-force`.
  Script suite, same fakes as E32.
- **E38** `daemon/internal/engine/update_drain_test.go:438`
  `TestForcedDrainSurvivesACrashOnEitherSide`. One package. The same build's
  restart keeps the forced drain, which still holds the one re-run. Fakes
  the stage driver and the crash (an injected error), and starts no re-run.
- **E39** `daemon/internal/engine/daemon_rerun_test.go:228`
  `TestDaemonRerunLimitsLossesPerChain`. One package. Two losses on a chain
  re-run, the third raises that chain's card. Fakes the stage driver, as E6.
- **E40** `daemon/cmd/freesided/check_database_test.go:68`, `:104`,
  `:131`, `:154`, `:195` (`TestCheckDatabaseStoppedOlderSchema`,
  `ThroughRunningDaemon`, `RepresentativeFixture`, `NamesFailedMigration`,
  `NamesFailedKindsOnly`). `:104` and `:131` run a composed daemon in
  process, the rest are one package. Real SQLite copies; fakes a failing
  build with a row that won't decode (`:195`) or an open seam that returns a
  migration error (`:154`).
- **E41** `daemon/internal/store/database_copy_test.go:16`
  `TestCopyDatabaseFileIgnoresSchema`. One package, real SQLite files.
  Fakes `prod`'s database (a template one migration back).
- **E42** `scripts/test-install-mac-app.sh:1909` case
  `check-database-fails`. Script suite, same fakes as E32; the check's
  failure is a stub's exit code.
- **E43** `daemon/internal/store/update_undo_test.go:228`, `:253`, `:333`,
  `:372` (`TestUndoUpdateRestoresMigratedDatabase`, `TestUndoUpdateRefuses`,
  `TestCheckUpdateUndo`, `TestUndoUpdateResumes`). One package. Real SQLite
  files and `-wal`. Fakes the newer build (SQL statements) and, in `:372`,
  the interruption (renames).
- **E44** `daemon/cmd/freesided/undo_update_test.go:79`
  `TestUndoUpdateCommandRestores` and `:98`
  `TestUndoUpdateCommandExitCodes`. One package. Fakes the newer build (SQL
  statements) and the running daemon (a lock the test holds).
- **E45** `scripts/test-install-mac-app.sh:2492` case `undo-timeout` and
  the `undo-lifted` case after it. Script suite, same fakes as E32; the new
  daemon is a stub that never lifts, or lifts and fails, and `undo-update`
  is a stub too.
- **E46** `app/Tests/FreesideAPITests/ResponseToleranceTests.swift:48`
  `bootstrapDecodesUnchangedWhenEveryObjectGainsAField`. Swift test. Fakes a
  newer daemon with a transport that adds a field to every object.
- **E47** `app/Tests/FreesideAPITests/TolerantEnumTests.swift:10`
  `everyListedEnumDecodesAnUndeclaredStringAsUnknown`. Swift test. Fakes
  the newer daemon (an undeclared string decoded directly).
- **E48** `app/Tests/FreesideCoreTests/SyncCoordinatorTests.swift:1037`
  `aCompatibleDaemonSyncsWhateverItsDigest`. Swift test. Fakes the daemon
  (`MockServer`).
- **E49** `scripts/test-check.sh`, the `api compat` cases (from `:168`).
  Script suite. Fakes the spec history (a fixture repository) and `oasdiff`.
- **E50** `app/Tests/FreesideCoreTests/SyncCoordinatorTests.swift:922`
  `aDaemonWhoseFloorIsAboveThisAppStopsEveryReadButHealth`. Swift test.
  Sync publishes the refusal and sends nothing else. Fakes the daemon
  (`MockServer`); no view is drawn.
- **E51** `app/Tests/FreesideModelTests/DaemonIncompatibilityTests.swift:6`
  `DaemonIncompatibilityTests` (six cases). Swift test. A pure decision on
  given levels; fakes the app and the daemon (the numbers).
- **E52** `app/Tests/FreesideCoreTests/ScreenshotRegressionTests.swift:4683`
  to `:4715`, the `freshness-banner-incompatible`,
  `compatibility-refusal-app-below-floor`, and
  `compatibility-refusal-app-below-floor-phone` surfaces of
  `surfacesMatchRecordedPixels`. Swift screenshot test. Fakes the sync
  result (each view is built from a fixed refusal, outside the root view).
- **E53** E3, for data earlier builds stored: it also reads each fixture's
  tasks, runs, and attention items through the attention service in process,
  with no HTTP route, authentication, or encoding.
- **E54** `daemon/cmd/freesided/stored_corpus_profile_bump_test.go:24`
  `TestStoredCorpusResumesAfterProfileEncodingBump`. Composed daemon in
  process. The same read as E53 on its `publication-pending` fixtures, then
  the resume after an encoding change. Same fakes as E3.
- **E55** `daemon/internal/publish/authority_lock_test.go:112`
  `TestAuthorityWriterLockIsSharedAcrossProcessesAndDroppedOnKill`. Real
  subprocess: another process's lock refuses this one, and a killed holder
  leaves no stale lock. Fakes both daemons (the test binary holds the lock).
- **E56** `daemon/internal/daemoncompose/app_authority_gate_test.go:163`
  `TestGateProdAppAuthorityDeclinesBesideADeputy`. One package. `prod`'s gate
  declines beside a held lock or lease and never disturbs the deputy's lock.
  Fakes the deputy (a lock or lease the test process holds) and `prod` (the
  gate, called directly).
- **E57** `daemon/internal/daemoncompose/app_authority_gate_test.go:212`
  `TestGateProdAppAuthorityAfterACrash`. Real subprocess holder killed
  between each step of each order. Fakes the deputy (that holder) and `prod`
  (the gate, called directly).
- **E58** `daemon/cmd/freesided/prod_authority_gate_test.go:21`
  `TestProdServesDriverlessBesideADeputy`, composed daemon in process, and
  `:113` `TestDeputyRefusesBesideAnExecutingProd`, one package, with `HOME`
  a temporary directory. The first fakes the deputy (a lock or lease the
  test process holds). The second calls the deputy's lease and authority
  functions and fakes the executing `prod` (a lock the test process holds).
- **E59** `scripts/test-move-app-authority-to-prod.sh`. Script suite;
  refuses while a process holds the App authority writer lock. Synthetic
  roots only. Fakes the deputy (a `perl` process holding the lock).

## Substitutions

Each says what it changes, quoted before and after, and what the live run
stops showing. Texts it does not list stay as they are. The combined
"after" texts, if every substitution is accepted, follow the list.

### Step Numbers

A removed step leaves a gap: the remaining steps keep their numbers, so
"step 8" still means the measurement and #3111 Acceptance line 2 ("Step
8's numbers ...") never changes. Two Acceptance lines count steps. Every
substitution that removes a step makes the same change to its line, so the
line reads right whichever substitutions are accepted:

- **#3208 Acceptance line 3, before:** "Steps 1 through 6 each pass, with
  the evidence (timeline excerpts, `freesided inspect` output, the cards)
  recorded in a comment on #3201."
  **After:** "Each of steps 1 through 6 that remains passes, with the
  evidence (timeline excerpts, `freesided inspect` output, the cards)
  recorded in a comment on #3201."
- **#3111 Acceptance line 1, before:** "Steps 1 through 7 each pass, with
  the evidence (timeline excerpts, `freesided inspect` output, screenshots
  of the refusal screen) recorded in a comment on the tracker."
  **After:** "Each of steps 1 through 7 that remains passes, with the
  evidence (timeline excerpts, `freesided inspect` output, screenshots of
  the refusal screen) recorded in a comment on the tracker." S10 also
  removes the screenshots (see S10).

### #3208's Objective

When S3 or S4 takes effect, other evidence carries part of the exit, so:

- **Before:** "This is Stage 1's exit proof for tracker #3201"
  **After:** "This is Stage 1's live exit proof for tracker #3201, for the
  clauses its remaining steps show; #3201's Exit bullets name the evidence
  for the rest"

### #3111's Title, Objective, and Dependencies

These texts name what the removed steps did. Each after text is true
whichever substitutions are accepted, and changes when the first of S6 to
S11 that it names takes effect:

- **#3111 title (S6 or S10), before:** "Run the live update proof: update
  under load, crash recovery, and version skew"
  **After:** "Run the live update proof"
- **#3111 Objective, first sentence (S6), before:** "Show on the production
  install, with real work running, that Freeside can be updated and can
  crash without losing work or interrupting the operator."
  **After:** "Show on the production install, with real work running, that
  Freeside can be updated without losing work or interrupting the operator.
  #3208's crash step shows the same of a crash."
- **#3111 Dependencies, first line's reason (S9, S10, or S11), before:**
  "the proof exercises the drain, the pre-check, the restore, the
  compatibility floor, and the stored-state corpus together"
  **After:** "the proof runs on a build that carries the drain, the
  pre-check, the restore, the compatibility floor, and the stored-state
  corpus"
- **#3111 Dependency Notes, "Added 2026-11-16" (S6, S8, or S11), before:**
  "so steps 1, 3, 4, and 7 have nothing in flight to test"
  **After:** "so the steps that need work in flight have nothing to test"

### #3113 Exit Bullet 2

S6 and S8 both change this bullet's evidence line. Its repeated-crash
clause has no unit and no code, so none of these lines is evidence for it.

- **Before:** "Evidence: #3105, then #3111."
- **After S6 alone, or S6 and S8 before #3792 merges:** "Evidence: #3105,
  then #3208's crash step and #3111."
- **After S8 alone, once #3792 merges:** "Evidence: #3105 and #3792 (the
  forced update, by test), then #3111."
- **After both, once #3792 merges:** "Evidence: #3105 and #3792 (the forced
  update, by test), then #3208's crash step."

### S1: Drop #3208's moving-tip step, once #3797 merges

Chose E14 to E17 over a live step because the clause is in neither the
Stage 1 exit nor #3201's Exit, and each link has a package test. No test
joins the tip watch to upkeep, so it takes effect when #3797 merges.

- **#3208 step 3, before:** "**Moving tip.** A second task starts after the
  tip advanced past a change to image inputs, with no settings edit, and
  selects an image for its own base."
  **After:** removed once #3797 merges.
- **#3208 Acceptance line 3:** reworded as in Step Numbers, above.
- **Stops showing:** a real push, the image `prod` rebuilds for it, and a
  real second task choosing that image, joined.

### S2: Drop #3208's readiness step, once #3797 merges

Chose E18 to E22 over a live step because the clause is in neither the
Stage 1 exit nor #3201's Exit (per-project readiness is Stage 2's, on
#3216), and the live step breaks `prod`'s real stored profile in the middle
of the proof. No test joins the gate to the entries that should refuse, so
it takes effect when #3797 merges.

- **#3208 step 4, before:** "**Readiness.** Breaking the trust profile holds
  new work with a card, and repairing it releases the hold."
  **After:** removed once #3797 merges.
- **#3208 Acceptance line 3:** reworded as in Step Numbers, above.
- **Stops showing:** `prod`'s own profile broken and repaired, and the real
  gate refusing each way work starts.

### S3: Show the memory clause by tests, once #3785 and #3797 merge

Chose tests over a live step because the live step needs a long writer, a
push that changes image inputs, and a scheduled pass coming due to coincide
on a full budget, and the budget is an accounting the tests exercise
directly (E23, E25). Neither wait is tested where the daemon composes it:
setting upkeep's memory to nil there changed no test's result in
`internal/daemoncompose`, `cmd/freesided`, or `internal/integration`. So
this takes effect when #3785 and #3797 merge (#3797 also covers step 5's push
reaching upkeep); until then #3208 keeps step 5.

- **#3208 step 5, before:** "**Memory.** With the memory budget full, a push
  that changes image inputs during a long writer run triggers image upkeep,
  and a scheduled proof pass comes due. Both wait for memory."
  **After:** removed once #3785 and #3797 merge.
- **#3208 Acceptance line 3:** reworded as in Step Numbers, above, once
  #3785 and #3797 merge.
- **#3201 Exit bullet 3, before:** "With the memory budget full, image
  upkeep and a scheduled proof pass wait for memory. Evidence: #3206, then
  #3208."
  **After, once #3785 and #3797 merge:** "With the memory budget full, image
  upkeep and a scheduled proof pass wait for memory, shown by automated
  tests. Evidence: #3206, then #3785." Until then the bullet stands, as
  the plan sentence keeps both waits with a live run.
- **Stage 1 exit:** see Plan Change below.
- **Stops showing:** a real push and the real schedule setting off the work,
  and a real writer's reservation holding it back on `prod`.

### S4: Take the handover from the next deputy exit run, once #3790 merges

Chose this over a step of #3208's own because, once `prod` executes, a
deputy exit run on any tracker pauses it first unless it finds `prod` not
executing, ends by resuming it, and checks both (exit-run, Hand Over From
`prod` and Close Out). A run that found `prod` not executing doesn't count.
Running it inside #3208 adds a deputy run to the owner's hour for evidence
the next one produces anyway. That run records both on its tracker only when
the owner delegated them (the Delegation line, #3778); when the operator
runs them, Close Out names only the report to the user as the resume
result's destination. So this takes effect when #3790 merges; until then
#3208 keeps step 6.

- **#3208 step 6, before:** "**Handover.** A deputy exit run completes after
  `execution pause`, and `prod` executes again after `execution resume`."
  **After:** removed once #3790 merges; the evidence is the hand-over
  record #3790 adds to the tracking comment of the first deputy exit run
  after #3208 that paused an executing `prod`, completed, and recorded a
  successful resume, on that run's own tracker.
- **#3208 Acceptance line 3:** reworded as in Step Numbers, above, once
  #3790 merges.
- **#3201 Exit bullet 2, evidence line, before:** "Evidence: #3204, then
  #3208."
  **After, once #3790 merges:** "Evidence: #3204, then the tracking comment
  of the first deputy exit run after #3208 that paused an executing `prod`,
  completed, and recorded a successful resume."
- **#3208 Objective:** as in #3208's Objective, above.
- **Stage 1 exit:** see Plan Change below.
- **Stops showing:** nothing, once #3790 records it; the same evidence
  comes later and from another run. The cost is timing: #3201's bullet 2
  can then close only after a deputy exit run on some tracker has run.

### S5: Show "neither process opens the App authority beside the other" by tests

Chose tests (E55 to E59) over the live run because a live run can show this
only as an absence, and no step of #3208 checks it today. What the tests
show is the lock and the order around it: another process's lock refuses
this one, a killed holder leaves none (E55, E57), and each side's start
declines while the other side's lock is held (E56, E58). No test runs a
real executing `prod` beside a real deputy; in E56 and E58 the test holds
the other side's lock or lease itself. No test runs `runDeputy` as far as
its own call for the lock (`daemon/cmd/freesided/deputy.go:179`): E58 calls
that function directly, and the one test that runs `runDeputy` stops before
the lease. That run's check of the production daemon
(`checkProdAppAuthority`, `daemon/cmd/freesided/environment.go:413`) is also
called by no test as `runDeputy` calls it. A skipped lock still fails closed:
`AuthorityLock.Covers` (`daemon/internal/daemoncompose/claude_driver.go:963`)
refuses a missing lock before the driver opens the App authority. Accepting
S5 accepts the rest.

- **#3201 Exit bullet 2, before:** "A deputy exit run completes after
  `execution pause`, `prod` executes again after `execution resume`, and
  neither process opens the App authority beside the other."
  **After:** "A deputy exit run completes after `execution pause` and `prod`
  executes again after `execution resume`, and automated tests show that
  neither process opens the App authority beside the other."
- **Stage 1 exit:** see Plan Change below.
- **Stops showing:** nothing it showed before; no step checked the clause.
  The tests also leave out two real daemons side by side.

### S6: One kill during a writer serves both proofs

Chose one kill over two because #3111 starts after #3208 on the same
install, and #3111 step 4's claim is #3208 step 1's, timed during a writer.
The text names a warded first implementation because only a warded writer
runs on `prod` today and only that invocation re-runs: a remediation round
or a specification lost to a restart raises a card (`daemonRerunCandidate`,
`daemon/internal/engine/daemon_rerun.go:53`), and a cordoned writer would be
adopted.

Pinning the kill to the writer removes the card the phone could approve:
the specification card is decided before the writer starts, and the ready
card offers no Approve. So the phone step names the source-issue closure
card, which `gates.source_issue_closure` opens when it is on before the
issue is submitted. Rejected: leaving the kill unpinned, which would leave
#3111's crash step unserved.

- **#3208 step 1, before:** "**Crash.** `kill -9` the daemon. launchd brings
  it back, the run recovers, and no ward container or volume is left
  unaccounted for."
  **After:** "**Crash.** `kill -9` the daemon during the run's first
  implementation invocation, warded. launchd brings it back, the run re-runs
  with no card, and no ward container or volume is left unaccounted for.
  This is also #3111's crash step."
- **#3208 step 2, before:** "**Phone.** The phone approves a card with no
  new pairing."
  **After:** "**Phone.** The phone approves the run's source-issue closure
  card with no new pairing. `gates.source_issue_closure` is on before the
  issue is submitted."
- **#3111 step 4, before:** "**Crash.** Kill the daemon during a writer.
  After launchd restarts it, the run re-runs with no card."
  **After:** removed; #3208's crash step is the evidence.
- **#3111 Acceptance line 1:** reworded as in Step Numbers, above.
- **#3111 title, Objective, and Dependency Notes:** as above.
- **#3113 Exit bullet 2, evidence line:** as in #3113 Exit Bullet 2, above.
- **Stops showing:** a crash after an update, on a build the installer just
  swapped in.

### S7: Drop #3111's app-only update, once #3798 merges

Chose E34 over a live install because the claim is that the installer
leaves an unchanged daemon alone, and the live step needs a purpose-built
release that changes no daemon input. The case asserts that no drain is
asked for, no daemon is started, and the installed bytes are kept, but a
`daemon stop` added to that branch left the suite passing, so this takes
effect when #3798 merges. No suite reads a real process's `started_at`;
#3106's Acceptance had the operator check it on a `dev` install. Accepting
S7 accepts that gap.

- **#3111 step 2, before:** "**App-only update.** Install a build that
  changes no daemon input. The daemon's `started_at` doesn't change."
  **After:** removed once #3798 merges.
- **#3111 Acceptance line 1:** reworded as in Step Numbers, above.
- **Stops showing:** a real install leaving the real `prod` process running.

### S8: Drop #3111's forced update, once #3792 merges

Chose E35 to E38 over a live step because they pin the cancel, the cause
on the re-run, the hold under the drain, and a crash at either seam, and
the crash half of U2 stays live under S6. They start the held re-run only
by canceling the drain on the same build, so the clause "on the new build"
waits for #3792; until it merges #3111 keeps step 3.

- **#3111 step 3, before:** "**Forced update.** With a run in flight,
  install with `--force`. The run is canceled and re-runs on the new build
  with no card."
  **After:** removed once #3792 merges.
- **#3111 Acceptance line 1:** reworded as in Step Numbers, above, once
  #3792 merges.
- **#3111 Dependency Notes:** as above, once #3792 merges.
- **#3113 Exit bullet 2, evidence line:** as in #3113 Exit Bullet 2, above.
- **Stops showing:** a real writer canceled in a real ward and re-run on a
  build the installer swapped in.

### S9: Drop #3111's bad builds

Chose E40 to E45 over a live step because the live step installs two
deliberately broken builds over `prod`'s real database to prove the paths
that protect it, and U3 already cites #3107 and #3108, not #3111. The
installer cases stub `freesided check-database` and `undo-update` and assert
the exact arguments they are called with; E40, E41, E43, and E44 run the
commands with the flags the installer passes. No test runs the installer
against the real commands. Accepting S9 accepts that gap.

- **#3111 step 5, before:** "**Bad build.** Install a build made to fail
  against the database, then one made to fail later in startup. The first
  is rejected before the drain. The second is replaced by the previous
  bundle and data."
  **After:** removed.
- **#3111 Acceptance line 1:** reworded as in Step Numbers, above.
- **#3111 Dependencies:** as above.
- **#3113 Exit bullet 3:** unchanged.
- **Stops showing:** the check and the undo running on the real bundle,
  under launchd, over `prod`'s database.

### S10: Drop #3111's version skew, once #3793 merges

Chose E46 to E52 over a live step because the additive case is a decoding
property the tests exercise on every object, the floor case is a pure
decision plus a recorded screen, and U4 already cites #1266 and #3109. No
test joins the decision to the screen, so #3111 keeps step 6 until #3793
merges.

- **#3111 step 6, before:** "**Version skew.** An app one or more additive
  changes behind the daemon works. An app below the floor refuses and shows
  the update prompt."
  **After:** removed once #3793 merges.
- **#3111 Acceptance line 1, before:** as quoted in Step Numbers, above.
  **After, once #3793 merges:** the Step Numbers rewording, without
  "screenshots of the refusal screen": "Each of steps 1 through 7 that
  remains passes, with the evidence (timeline excerpts, `freesided inspect`
  output) recorded in a comment on the tracker." E52's recorded surfaces
  are those screenshots.
- **#3111 title and Dependencies:** as above, once #3793 merges.
- **#3113 Exit bullet 4:** unchanged.
- **Stops showing:** an older shipped app against `prod`'s daemon.

### S11: Drop #3111's old-data step

Chose E53 and E54 over a live step because they read every stored task,
run, and attention item in the earlier builds' fixtures through the service
the API calls, and the second half of the step is step 1's in-flight runs
finishing on the new build. They don't cover the HTTP routes, the encoding,
other stored records, or the app's own views.

- **#3111 step 7, before:** "**Old data.** History from before the updates
  is viewable, and a task that was mid-way before an update finishes after
  it."
  **After:** removed.
- **#3111 Acceptance line 1:** reworded as in Step Numbers, above.
- **#3111 Dependencies and Dependency Notes:** as above.
- **#3113 Exit bullet 5:** unchanged; it cites #3110.
- **Stops showing:** the Mac app displaying `prod`'s own pre-update history,
  and `prod`'s API serving it.

### If Every Substitution Is Accepted

**#3208 Objective, the steps after the run starts:**

1. **Crash.** `kill -9` the daemon during the run's first implementation
   invocation, warded. launchd brings it back, the run re-runs with no card,
   and no ward container or volume is left unaccounted for. This is also
   #3111's crash step.
2. **Phone.** The phone approves the run's source-issue closure card with no
   new pairing. `gates.source_issue_closure` is on before the issue is
   submitted.

Steps 3 and 4 also stay until #3797 merges, step 5 (Memory) until #3785 and
#3797 merge, and step 6 (Handover) until #3790 merges, each under its own
number.

**#3208 Objective, first sentence:** the after text in #3208's Objective,
above, once S3 or S4 takes effect.

**#3208 Acceptance line 3:** the Step Numbers rewording, under which steps 1
and 2 remain (and steps 3 to 6 until their gaps' issues merge).

**#3111 Objective, the steps:**

1. **Update under load.** (unchanged)
8. **Measure.** (unchanged, and still numbered 8)

Step 2 (App-only update) also stays until #3798 merges, step 3 (Forced
update) until #3792 merges, and step 6 (Version skew) until #3793 merges,
each under its own number.

**#3111 Acceptance line 1:** S10's after text, under which step 1 remains
(and steps 2, 3, and 6 until their gaps' issues merge; the screenshots stay
in the line until #3793 merges). **Acceptance line 2:** unchanged.

**#3111 title, Objective, Dependencies, and Dependency Notes:** the after
texts above.

**#3201 Exit bullet 2, after:** "A deputy exit run completes after
`execution pause` and `prod` executes again after `execution resume`, and
automated tests show that neither process opens the App authority beside
the other. Evidence: #3204, then the tracking comment of the first deputy
exit run after #3208 that paused an executing `prod`, completed, and
recorded a successful resume." Until #3790 merges the evidence line stays
"Evidence: #3204, then #3208."

**#3201 Exit bullet 3, after:** S3's after text, once #3785 and #3797 merge.

**#3113 Exit bullet 2, after:** the "both" line in #3113 Exit Bullet 2,
above, once #3792 merges, and the S6 line until then.

## Plan Change

S3, S4, and S5 change the Stage 1 exit in plan §11, recorded as revision
140. It takes effect when the owner accepts it by merging this PR. S4 owns
"live runs" and the words that bind the phone approval to the recovered
install ("and, on that recovered install,"), which are needed only if other
live evidence may come from another run.

**Before:** "Exit: a real Freeside issue goes from submission to a ready
pull request on the installed daemon, which recovers the run after
`kill -9`, with a card approved from the phone and no new pairing; a deputy
run completes after `execution pause`, `prod` executes again after
`execution resume`, and neither process opens the App authority beside the
other; and with the memory budget full, image upkeep and a scheduled proof
pass wait for memory."

**After, with S3, S4, and S5 (in this PR):** "Exit: live runs show a real
Freeside issue going from submission to a ready pull request on the
installed daemon, the daemon recovering the run after `kill -9` and, on
that recovered install, a card approved from the phone with no new
pairing; and a deputy run completing after `execution pause` and `prod`
executing again after `execution resume`. Automated tests show that
neither process opens the App authority beside the other. Image upkeep and a
scheduled proof pass waiting for memory on a full budget are shown by a live
run until automated tests show both waits as the daemon composes them
(revision 140)."

The sentence says "live runs" so the deputy evidence may come from a later
exit run (S4) or from #3208's own, and ties the phone approval to the
recovered install so it can't (Constraints). It holds both
memory waits in the live run until tests exist, so it stays true before and
after #3785 merges and needs no further edit when it does.

**Without S4:** "live runs show" becomes "one live run shows", and "and, on
that recovered install," becomes "and". **Without S3:** the memory
sentence's two clauses move back into the live list. **Without S5:** the App
authority clause moves back into it. **With none of the three:** the exit
stands and `docs/plan.md` is unchanged. Each also applies in combination. A
partial acceptance rewrites revision 140's items in §13 and
`docs/history/decisions.md` to match before merge.

## Gaps

- **The composed readiness gate and tip watch (S1, S2, S3):** #3797.
- **Image upkeep's and the scheduled proof pass's composed waits (S3):**
  #3785.
- **Leftover ward objects after a kill, with no rig (row 1c):** #3795. The
  clause stays live whether or not it lands.
- **The exit run's record of the hand-back to `prod` (S4):** #3790.
- **An unchanged daemon never stopped (S7):** #3798.
- **The forced update's re-run on a different build (S8):** #3792.
- **The root view showing the refusal screen (S10):** #3793.
- **Not filed, because nothing else could take the clause over:**
  - **Step 1a (launchd):** only `prod` or the operator's `dev` install is
    under launchd.
  - **Step 2 (phone):** the contract keeps it with the crash run. A daemon
    test that sends a command with a pre-restart token would cheaply check
    the daemon side before the owner's hour, but would not move the step.
  - **#3111 step 8 (measure):** only a week of `prod` produces the numbers.
    A command that computes them per update would spare the owner a
    database read, but would not move the step.
- **The writer class onboarding leaves unset:** #3796, not a test gap.
- **Issues that reduce who must be present:** none open. #3711 merged in
  #3776 and #3754 in #3778.
- **U2c's crash-loop hold** has no open issue; #3105 left filing it to the
  planner.

## Accepted by the Owner

Every substitution not listed under Rejected by the Owner, by the owner
merging #3755's pull request with that list in its body for review. A
rejection is recorded below and its plan change removed before merge.

## Rejected by the Owner

None yet.

## Revisit When

#3797, #3785, #3790, #3792, #3793, or #3798 merges (S1 and S2, S3, S4, S8,
S10, or S7 takes effect), a delegated `prod` command list gains a `kill -9`
(step 1's kill moves to a proof session), the installed daemon composes a
cordon (row 1b, S3, and S6 assume it doesn't), or the planner files the
crash-loop hold's unit (U2c gains a step to classify).
