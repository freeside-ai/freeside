# Tier A Paths

These are the files that carry the full assurance bar. `AGENTS.md`
(Assurance Tiers) holds the rules: what each tier requires, and how to
classify a change.

`scripts/check-tier-a-paths.sh`, which the `required` check runs on every
pull request, fails when an entry matches nothing. An entry is a
backticked path in a bullet; a bare file name resolves against the
directory named before it in the same bullet, and that directory then
lists only the names resolved against it. Entries are relative to
`daemon/`, so one outside it starts with `../`:

- **Paired automation controls.** `internal/signet/automations.go`,
  `internal/signet/automation_wire.go`, `internal/signet/automation_history.go`,
  `internal/signet/automation_control.go`, `internal/domain/command_receipt.go`,
  `internal/store/command_receipt.go`,
  `../app/Sources/FreesideAPI/CommandResultTrust.swift`,
  `../app/Sources/FreesideModel/AutomationsModel.swift`, and the automation
  ledger and session checks in `../app/Sources/FreesideModel/SyncCoordinator.swift`,
  `../app/Sources/FreesideModel/CacheStore.swift`, and
  `../app/Sources/FreesideModel/AppSession.swift` bind operator
  requests and receipts and limit the evidence exposed to clients.
- **Landing refresh.** `internal/daemoncompose/landing_refresh.go`,
  `internal/daemoncompose/landing_checks.go`,
  `internal/daemoncompose/landing_update.go`,
  `internal/engine/landing_refresh.go`, `internal/publish/landing_refresh.go`,
  and `internal/store/landing_refresh.go` bind a replay, its checks, and
  the leased update to the selected approval and witnessed push history.
- **Landing merge.** `internal/daemoncompose/landing_merge.go` and
  `internal/publish/landing_merge.go` recheck the authority and live base
  rules before the one merge request, and decide from a separate read what
  GitHub merged.
- **Landing selection.** `internal/daemoncompose/landing_selection.go`,
  `internal/engine/landing_selection.go`, `internal/publish/landing.go`,
  `internal/publish/forge_automation.go`,
  `internal/publish/reconcile_automation.go`, and
  `internal/store/landing_selection.go` bind one repository choice to the
  witnessed approval, current forge reads, and effective work unit.
- **Landing readiness.** `internal/landreadiness/`,
  `internal/store/automation_readiness.go`, `../scripts/package-land-readiness.sh`,
  and `../scripts/test-land-readiness.sh` pin, confine, and validate the
  offline evaluator and bind its advice to the approved release.
- **Cleanup projection.** `internal/cleanupprojection/`,
  `internal/store/automation_cleanup_projection.go`, and
  `../scripts/package-cleanup-projection.py` bind offline code, interpreter,
  isolation, and tracker inputs to an admitted cleanup occurrence.
- **Repository cleanup.** `internal/repocleanup/`,
  `internal/daemoncompose/repository_cleanup.go`,
  `internal/daemoncompose/cleanup_trackers.go`,
  `internal/daemoncompose/cleanup_dispatch.go`,
  `internal/daemoncompose/cleanup_status.go`,
  `internal/publish/repository_cleanup.go`, and
  `internal/publish/branch_delete.go` bind the operator's cleanup policy and
  current GitHub facts to child retargets, tracker edits, and branch removal
  after a verified merge.
- **Automation guidance.** `internal/skillguidance/`,
  `internal/store/automation_guidance.go`, `cmd/freesided/main.go`, and
  `cmd/freesided/automation_guidance.go` bind source policy, admission,
  freshness, and independent recovery to the designated role.
- **Automation delegation.** `cmd/freesided/automation.go`,
  `cmd/freesided/main.go`, `cmd/freesided/control_routes.go`,
  `internal/daemoncompose/start.go`, `internal/daemoncompose/claude_driver.go`,
  `internal/daemoncompose/automation_authority.go`,
  `internal/daemoncompose/automation_control.go`,
  `internal/daemoncompose/automation_dispatch.go`,
  `internal/engine/automation_authority.go`,
  `internal/operations/automation.go`, and
  `internal/publish/automation_permissions.go` check independent consent,
  fencing, cutover evidence, and exact authority at each send.
- **Automation judgments.** `internal/domain/agent.go`,
  `internal/domain/role.go`, `internal/domain/finding.go`,
  `internal/daemoncompose/judgment_roles.go`,
  `internal/daemoncompose/automation_judgment.go`,
  `internal/inference/automation.go`, `internal/inference/client.go`,
  `internal/inference/role_prompt.go`, `internal/engine/automation_route.go`,
  `internal/engine/automation_judgment.go`, `internal/engine/automation_review.go`,
  `internal/exec/review.go`, `internal/store/restart_readiness.go`, and
  `internal/store/automation_judgment.go`
  bind subscription selection, prompts, answers, and independent review
  evidence to an occurrence without granting effect authority.
- **Automation authority and recovery.** `internal/domain/automation.go`,
  `internal/domain/automation_evidence.go`,
  `internal/domain/automation_effect.go`, `internal/domain/maintenance.go`,
  `internal/daemoncompose/maintenance.go`,
  `internal/daemoncompose/maintenance_backlog.go`,
  `internal/daemoncompose/maintenance_dispatch.go`,
  `internal/daemoncompose/maintenance_reconcile.go`, `internal/store/automation.go`,
  `internal/store/automation_occurrence.go`, and
  `internal/store/automation_attempt.go` bind role controls, evidence,
  grants, attempts, and receipts to the designated repository and target.
  `internal/checkoutmaintenance/` checks host ownership, worktree and ref
  identity, inactivity, and bundle contents before local maintenance.
  `internal/daemoncompose/automation_reconcile.go`,
  `internal/daemoncompose/active_resource.go`, and
  `internal/daemoncompose/startup.go` observe approvals and merges through
  the read-only GitHub reader in `internal/publish/` and commit coverage
  under the current project and role.
- **Delegated hand-back and repair.** `internal/domain/landing_hand_back.go`,
  `internal/store/landing_hand_back.go`, `internal/store/repair_slot.go`,
  `internal/daemoncompose/landing_hand_back.go`, and
  `internal/daemoncompose/repair_transfer.go` bind a decision to its sends,
  admit one repair, and exclude competing repair writers across projects.
- **Work-unit merge credit.** `internal/domain/work_unit_landing_proof.go`,
  `internal/store/work_unit_landing_proof.go`, `internal/store/work_unit.go`,
  `internal/daemoncompose/active_resource.go`, and
  `internal/daemoncompose/completion_reconcile.go` check the approved
  publication, integrated changes, merge, and completion evidence before
  credit, recovery, or teardown.
- **Runner containment, egress, and credential volumes:**
  `internal/daemonshell/tailscale_cli.go` (chooses the only Tailscale CLI
  the daemon starts, and refuses one a cordoned run on its host could
  replace), `internal/daemonshell/tailscaled_socket.go` and
  `internal/daemonshell/peer_uid.go`, `internal/daemonshell/peer_uid_darwin.go`,
  and `internal/daemonshell/peer_uid_linux.go` (ask tailscaled for the
  listen addresses only when its socket's peer and file are both root, so
  a cordoned run can't answer in its place),
  `internal/cordon/` (the cordoned writer's rule file, its launch, the
  setup token it hands the CLI on its own descriptor, the Codex launch's
  rule file that keeps the access snapshot from every process, the relay
  that adds its token to the CLI's model requests, the tool closure and
  stand-in probes that gate it, the run-end proof
  that kills every process in the launch's sandbox, the export that reads
  the worktree once that proof has passed, the conformance suite whose
  recorded pass declares the class, the supervisor and restart
  recovery that decide which process is signaled, which run is exported
  or ended lost, and which run's directory is removed, and the
  configuration builder and flags the configuration comes from),
  `internal/daemoncompose/cordon_backend.go` (composes the daemon host's
  cordon backend and chooses which proof it declares from),
  `internal/daemoncompose/cordon_proofs.go` (runs each host's suite, binds
  each record to the host whose suite wrote it, and sets the host's proof
  condition),
  `internal/domain/cordon_adoption.go` and
  `internal/store/cordon_adoption.go` (an automatic CLI update's record and
  its allowed moves, the accepted version floor, and the owner policy
  resolved from the settings revisions on every read),
  `internal/daemoncompose/cordon_adoption.go` (decides when a vendor's
  newer CLI build replaces a pin with no person behind it, re-checks the
  policy, build, and proof as it saves the pin, and goes back to the earlier
  one), `internal/daemoncompose/cordon_candidate.go` (proves such a build
  apart from the live proofs, and confirms the saved one after a restart),
  `internal/daemoncompose/cordon_gate.go` (reads the setup token or Codex
  access-only snapshot a cordoned launch runs with for the admission's own
  generation, refuses Codex writers on non-daemon hosts, decides when a
  launch requires the class's proof, keeps a shutdown from canceling a
  run, and screens a failed run's transcript before it is kept), `internal/cordonhost/` (the host launcher and its client: the
  protocol that carries a launch's token and its end report, the install
  check that refuses to serve from an install the run account could
  change, the seed it stages, the conformance records that cross back
  to the daemon, and the probe, stand-in, disclaim, supervise, serve, and
  holds verbs the launcher runs),
  `internal/daemoncompose/execution_hosts.go` (makes the daemon's SSH key,
  writes each named host's known-hosts file from its pinned key, and
  builds the forward and the gate that carry a launch's token to that
  host), `internal/daemoncompose/host_lost.go` (refuses a lost host's
  launches, and decides from the host's report when it may have launches
  again), `cmd/freesided/execution_host.go` (scans and pins the host key
  that forward trusts, and prints the daemon's public key), and
  `cmd/freeside-launcher-build/` (computes the launcher build hash that
  decides which host launchers the daemon treats as its own build).
- **Credential injection, admission, and runner capabilities:**
  `internal/runnerio/` (the setup token type and the instruction composer),
  `internal/acp/` (decides which of an Antigravity session's or writer's
  calls run, and which turns its result reports as completed),
  `internal/engine/agent_admission.go` (choosing an agent chooses which
  credential runs), `internal/engine/codex_writer_admission.go` (admits a
  Codex writer only as the implementer, on the daemon host, the pinned
  adapter, a ChatGPT subscription login, and the cordon),
  `internal/agentbaseline/codex_writer_pin.go` (the adapter and route that
  join compares against), `internal/engine/antigravity_writer_admission.go`
  (admits an Antigravity writer only as the implementer, on the cordon, the
  pinned adapter, a Google model, and a sign-in the CLI holds),
  `internal/agentbaseline/antigravity_writer_pin.go` (the adapter that join
  compares against), `internal/engine/admission.go` (the
  runner capability floor), `internal/engine/specification_egress.go`
  (decides which egress a recorded specification or discussion admission
  may start under, for its runner class), `internal/engine/ward_retirement.go`
  (refuses a launch that resolves to a retired class, a stored admission
  that never started among them, and a verification bound to a project
  image), `internal/domain/capability.go`,
  `internal/domain/execution.go` (`RequiredCapabilities`, the per-class
  unattended minimum), `internal/domain/conformance.go`
  (`ProvableCapabilities`, the class ceiling the store refuses over-claims
  against), `internal/store/conformance.go` (whether a backend's durable
  proof lets it run unattended), `internal/store/execution.go` (the
  admission write, which re-checks an admission's agent binding against
  the enrollment generation whose credential it runs on),
  `internal/engine/candidate_writers.go` (the rule that picks, from the
  runs that wrote a candidate, which room verifies each of its commands),
  `internal/engine/cordoned_check_admission.go` (admits a verification to
  run its commands as cordoned checks, on the class's floor and its
  host's proof), `internal/engine/uncordoned_check_admission.go` (admits an
  uncordoned candidate's verification to run its commands as checks of that
  class, on a host that isn't the daemon's, while the project's settings
  allow it), `internal/engine/cordoned_check_room.go` (maps a check's
  end to its step's result and releases a check's place only on a proven
  end), `internal/engine/host_check.go` (admits an operator's host check, on
  the same floor and proof, and releases its place only on a proven end),
  `internal/daemoncompose/host_check.go` (decides which project's
  default-branch recipe a host check may run, and deletes the trees it
  wrote), `cmd/freesided/check_host.go` (the operator command that asks for
  one over the running daemon's control socket),
  `internal/store/cordoned_check.go` (re-checks the host's durable
  proof before an unattended check is admitted),
  `internal/domain/review_admission.go` and
  `internal/store/review_admissions.go` (the review admission record and
  the runner class and host it binds a review to),
  `internal/engine/review_admission.go` (admits a reviewer's agent under
  the class its task resolves to, and refuses a cordoned review whose
  adapter has no covering row for the review launch),
  `internal/engine/cordoned_review_admission.go` (resolves a review's class
  from the project and the task, and checks the daemon host's cordon
  against the class's floor before a cordoned review is admitted),
  `internal/store/cordoned_review.go` (re-checks the host's durable proof
  and the cordoned place count before a cordoned review is admitted),
  `internal/daemoncompose/cordoned_mode_move.go` (decides when a project's
  cordoned launches and default-branch tip recipe are proved and records its
  move to cordoned mode, after which no role or check of its cordoned-mode
  tasks runs in a ward), `internal/domain/cordoned_mode.go` and
  `internal/store/cordoned_mode.go` (the move's record, which a later
  write never undoes),
  `internal/daemoncompose/cordon_review.go` (sends each review to the
  source its admitted class names, hands a cordoned review the setup token
  of its admission's generation on the daemon host's cordon, and reads its
  transcript and outcome),
  `internal/daemoncompose/cordon_antigravity_writer.go` (holds an
  Antigravity writer's launch, export, and recovery to the admission it
  names on this host, checks its approval and repository, and holds its
  sign-in's home until its end is proved),
  `internal/daemoncompose/cordon_codex_review.go` (hands a cordoned Codex
  review the access-only credential of the reviewer line's identity on the
  daemon host's cordon, and reads its transcript and outcome),
  `internal/daemoncompose/native_codex_review.go` (decides when the Codex
  reviewer is the cordoned launch and nothing else, computes the
  configuration digest its approval names, and holds an automatic CLI
  update until that approval covers the new build),
  `internal/exec/claude/review_conformance.go` (judges, from a proof run's
  transcript, which capabilities the cordoned review launch proved),
  `internal/exec/codex/` (cordoned Codex review and writer arguments, the
  Codex writer stage provider and transcript completion gate, their proof
  launches and judges whose verdicts decide which capabilities their rows
  prove, and the pinned usage reader's sandbox and provider relay),
  `internal/daemoncompose/cordon_desktop.go` (decides whether a conformance
  pass may capture and type on a host's desktop, or a desktop-control run
  may be using it),
  `internal/daemoncompose/cordon_check.go` (copies the tree a check runs
  on without following a symlink, and runs an unattended check under the
  class's proof),
  `internal/domain/wardless_admission.go`,
  `internal/domain/agent_selection.go` (the served-tuple rule admission
  enforces when it resolves a selection),
  `internal/domain/execution_mode.go` (the execution modes, the writer
  class each one runs on, and the resolver that picks a task's mode from
  the project's setting and the task's), `internal/domain/uncordoned.go` (the uncordoned
  class the Simulator and desktop-control settings map a cordoned writer
  to, and each class's capability ceiling and unattended floor),
  `internal/engine/uncordoned_admission.go` (chooses the host an
  uncordoned writer runs on, never one on the daemon owner's account, and
  the proof its admission binds there),
  `internal/store/simulator_launch.go` (refuses, in the admitting write, a
  Simulator run on a host another one holds),
  `internal/store/desktop_control.go` (refuses, in the admitting write, a
  desktop-control run on a host another one holds),
  `internal/store/task_execution_mode.go` (stores a
  task's setting and refuses a stored row naming any mode but
  ward), `cmd/freesided/task_execution_mode.go` (the operator command
  that sets or clears it), `internal/domain/task_slot_verification.go` and
  `internal/store/task_slot_verification.go` (a task's setting that sends
  its cordoned candidates to the retired slot executor, where they are
  refused, validated on every read; no command sets it any more),
  `internal/admissionauth/`
  (the admission and import authority, which re-checks a recorded
  admission, its path policy, its specification or production marker, and
  its commit author before the driver starts or imports, and its trust
  profile at import), `internal/daemoncompose/claude_driver.go` (the
  daemon's GitHub wiring: the keystore, minter, janitor, and the publish,
  follow-up-filing, and issue-read token sources),
  `internal/daemoncompose/agent_selection.go` (writes the adapter
  conformance record that admission's launch-coverage step reads),
  `internal/domain/agent_conformance.go` (the rule for which runner class
  and launch a conformance row covers, which that step enforces),
  `internal/store/agent_conformance.go` (reads the newest row for a
  launch's class, so one class's proof never answers for another's),
  `internal/domain/session_compatibility.go` (decides whether a successor
  may resume a predecessor's saved session, from admitted facts and the
  adapter's proof), `internal/exec/stage/session_compatibility.go` (asks the
  adapter for those, refuses a resume across invocations or selections, and
  keeps recovery from launching on a saved decision),
  `internal/daemoncompose/cordon_adapter_proof.go` (proves each cordoned
  launch, the Claude and Codex writers', the specifier's, and the
  reviewers', on a host's cordon without letting one vendor's broken line
  withdraw another's coverage, and ends, releases, and deletes what an
  interrupted proof left),
  `internal/daemoncompose/agent_cutover.go` (`ReviewAdmission` re-checks a
  cordoned admission's launch coverage before it starts),
  `internal/daemoncompose/auth_adopt.go` (`ValidReviewLaunchModel`, the
  model shape a review admission accepts),
  `internal/daemoncompose/model_discovery.go` (reads setup tokens from the
  host store and Codex access snapshots, and hands them to the host CLIs
  that discover each enrollment's models),
  `internal/daemoncompose/retired_ward_gate.go` (authenticates a finished
  ward run's export against its journal record, and refuses to cancel or
  recover a ward run),
  `internal/exec/claude/spec.go` (the credential mount and a cordoned
  launch's arguments), `internal/exec/claude/conformance.go` (the proof
  launch for each cordoned launch and the judge whose verdict decides
  which capabilities its row proves),
  `internal/exec/claude/driver.go` (`AuthStoreVolumes`),
  `internal/claudeinference/driver.go`,
  `internal/claudeinference/launch.go`, and
  `internal/claudeinference/probe.go` (hand the setup token to the host
  Claude CLI on its own pipe, never its environment),
  `internal/exec/capability.go`, and the `CredentialMode`,
  `EgressProfile`, `BackendClass`, and `ExecutionHostID` fields in
  `internal/exec/driver.go` (`BackendClass` decides which runner class's
  stage port handles a start, and `ExecutionHostID` which host it runs on).
  The alternate-agent
  retry, which lets an operator choose another agent's credential after a
  failure, joins them: `internal/domain/alternate_agent_retry.go`
  (the rule an alternate must meet), `internal/engine/alternate_agent.go`
  (the offers and the admission re-gate of a card's agent),
  `internal/engine/alternate_agent_retry.go` (records the choice and
  re-pins a moved task's lines), `internal/store/alternate_agent_retry.go`,
  and `internal/store/production_attempt.go` (authenticates the record an
  attempt cites). Retry admission joins them:
  `internal/engine/production_attempt.go` (admits a retry only over a
  final parent run and writes the retry choice an attempt cites) and
  `internal/engine/production_workflow.go` (re-checks that final parent
  and the specification grant at submission, and authenticates a run's
  terminal). The plain Retry on a failure card joins them:
  `internal/engine/failure_retry.go` (starts one attempt or iteration for
  an accepted Retry only while its card still offers one) and
  `internal/engine/specification_retry.go` (authenticates the Retry
  command a specification iteration cites).
- **GitHub publish, app keys, tokens, and janitor deletes:**
  `internal/publish/`.
- **GitHub tokens outside `publish`:** files that reveal or send an
  installation token, decide where a token-bearing request may go, open
  the keystore, or choose which token source a component gets.
  `internal/specify/fetcher.go` (sends an issue-read token on in-scope
  research fetches) and `internal/gitrun/runner.go` (`TransportBaseline`,
  which keeps the token-bearing clone and publish git off redirects and
  credential helpers). The commands that open the keystore and build the minter,
  janitor, or token source a component gets join them:
  `cmd/freesided/onboard.go`, `cmd/freesided/onboard_control.go` (validates
  in-daemon onboarding requests and serves the onboarding control route over
  the running daemon's App authority, keystore, and janitor), and
  `cmd/freesided/setup.go` (also hands the registration code to the exchange
  for the App key).
  The App authority's single-writer gate joins them:
  `internal/daemoncompose/app_authority_gate.go` (`prod`'s start order,
  which takes the writer lock before it opens the keystore and runs
  without a driver when it can't), `internal/daemoncompose/onboard_host.go`
  (lends an executing `prod`'s live App authority store, keystore, janitor,
  and scheduler to the onboarding control route, and cancels and joins running
  onboarding commands before releasing the writer lock), `internal/daemoncompose/execution_pause.go`
  (releases a pause, after which `prod` never takes the lock),
  `cmd/freesided/app_authority.go` (takes the writer lock for a deputy and
  refuses while another daemon holds it), `cmd/freesided/prod_execution.go`
  (reads whether `prod` runs a driver, which a deputy must refuse), and
  `cmd/freesided/execution_pause.go` (the operator commands and the
  control route that request and clear the pause). The project readiness
  evaluator joins them: `internal/daemoncompose/project_readiness.go`
  (reads the base ref, fetches the base, and resolves the App bot on the
  publication token).
- **The operator's independent alerts:**
  `../scripts/daemon-liveness-probe.sh` (reads the ntfy topic and token,
  chooses the `freesided` it runs, and unloads its jobs and removes their
  files on uninstall).
- **Publication decisions in the engine:**
  `internal/engine/production_publication.go` (replays the import and
  re-gates trust before publishing),
  `internal/engine/production_publication_task.go` (the restart
  reconstruction gate on a decoded publication task),
  `internal/engine/production_publication_progress.go` (decides whether
  a task verifies, skips verification, or recovers a committed outcome),
  `internal/engine/production_publication_completion.go` (authenticates
  terminal and ready records),
  `internal/engine/production_export_record.go` (commits the trusted
  export and the task that replays it),
  `internal/engine/publication_successor.go` (prepares and authenticates
  publication successors and pre-PR operator-feedback producers on read),
  `internal/engine/production_publication_outcome.go` (authorizes a
  committed publication outcome),
  `internal/engine/production_verification.go` (resolves the cycle's
  default-branch recipe for cordoned checks, records a candidate bound to a
  project image or routed to the slot executor as refused, runs verification,
  and stores its verdict),
  `internal/engine/production_remediation_source.go` (authenticates the
  remediation source tree),
  `internal/engine/production_review_gate.go` (decides whether a reviewed
  candidate may reach publication),
  `internal/engine/review_workspace_staging.go` (authenticates an abandoned
  review-workspace staging directory to its invocation before deleting it),
  `internal/engine/production_reentry*.go` (re-earn readiness against a
  new base), `internal/engine/hand_back_reentry.go` (seals the authority
  that adopts a handed-back head Freeside did not push),
  `internal/engine/check_failure_reentry.go` (seals the authority a failed
  required check starts on Freeside's own head, and starts the remediation
  that hands the failed jobs' log excerpts to a remediator),
  `internal/engine/production_handoff.go` (verifies
  the merge into a moved tip and decides whether the handoff may publish),
  `internal/engine/production_rebuild_record.go` (resolves the rebuilt image
  a stored record binds a candidate to),
  `internal/engine/publication_closure*.go` (the
  source-issue closure gate), `internal/engine/publication_render_v2.go`
  (screens agent prose before it reaches GitHub),
  `internal/engine/commit_message.go` (derives and screens the fallback
  commit message published to GitHub, and the recipes replay accepts),
  `internal/engine/follow_up_filing.go` (frames untrusted finding text and
  authored drafts into the follow-up issue a person approves for filing),
  `internal/engine/follow_up_filing_author.go` (asks a model to draft that
  issue and the work kind that picks its one non-policy label),
  `internal/inference/follow_up_filing_author.go` (the draft's schema, which
  refuses a kind outside the enum), `internal/domain/follow_up_filing.go`
  (`GateFollowUpFiling`, which re-derives a filing's repository, labels, and
  milestone from policy and the stored kind),
  `internal/engine/follow_up_duplicate_search.go` (decides from untrusted
  issue text and a model answer whether a finding is filed, and which open
  issue a duplicate verdict names),
  `internal/engine/issue_comment_proposal.go` (frames untrusted finding text
  and a model's reason into the issue comment a person approves, and checks
  the trust profile accepts the workflows the comment starts), and
  `internal/engine/verification_report.go` (reads the verifier's bytes),
  `internal/engine/publication_core.go` (the git publish transport, the
  publication lock, and candidate identity),
  `internal/engine/remediation.go` (authenticates a remediation against
  its adjudication, or a sealed handoff conflict, before it runs or its
  head publishes), and
  `internal/store/publication_authoring.go` (the evidence gate on
  authored prose).
- **Import and handoff:** `internal/importer/`,
  `internal/store/handoff_journal.go`,
  `internal/store/execution_launch_prompt.go` (records and reads the
  launch-time rendered-prompt digest that authenticates a started
  cordoned writer's stored prompt across build updates), `internal/exportscan/` (the export
  credential scan that refuses a handoff), `internal/credentialpattern/`
  (the credential rules both the export scan and the importer apply),
  `internal/domain/handoff_check_failure.go` (screens a handoff check's
  evidence and a rejected export's paths with those rules before either
  reaches a card),
  `internal/exec/stage/state.go`
  (the restart reconstruction gate on a decoded intent),
  `internal/exec/stage/pipeline.go` (released-export authentication and
  what restart recovery holds, quarantines, or adopts),
  `internal/exec/stage/driver.go` (decides when recovery may follow the
  current-authority re-check, and runs that re-check off the driver's
  lock), `internal/exec/stage/runner_port.go` (routes a start by its
  runner class, and reads an omitted class as the cordon's on a new start
  and the ward's on a stored intent), `internal/exec/stage/cordon.go`
  (holds a cordoned launch to its intent, and decides what a cordoned
  run's end or recovery commits),
  `internal/exec/stage/acp_writer.go` (derives the one launch an
  Antigravity writer's result may answer for, and refuses a result that
  doesn't prove it),
  `internal/exec/stage/lost_host.go` and `internal/engine/lost_host.go` (end
  an attempt on a host declared lost without asking the host, and keep it
  from being placed again), `internal/engine/closed_workflow_launch.go`
  (ends a closed workflow's attempt that never launched, on any host, and
  decides from the driver's answer that it never did),
  `internal/engine/task_abandonment.go` (decides that only the engine's
  pass ends a closed workflow's unstarted launch),
  `internal/daemoncompose/task_stop.go` (decides by runner class whether a
  never-launched proof may confirm a task Stop),
  `internal/inference/task_judgments.go` (the journal under a task's
  inference calls, whose record that each one ended a Stop needs),
  `internal/daemoncompose/cancellation_coverage.go` (the tasks from before
  that journaling, whose Stop can't be proved), and
  `internal/gitrun/workspace_clean.go` (refuses a seed checkout whose
  content differs from its commit).
- **Live writer and reviewer transcript:** the display-only read of a
  running writer's transcript (#1926) or a running routed reviewer's
  events file (#4398). `internal/liveread/` opens the transcript without
  following links (`openat2` with `RESOLVE_NO_SYMLINKS`) for the static
  reader binary, `internal/cordon/` reads a writer's from a cordoned run's
  control directory (#3709), and `internal/cordonhost/` carries that read
  from a named host; `internal/exec/stage/live_transcript.go`
  scans it as it grows and withholds it on a match,
  `internal/engine/production_review_gate.go` opens and ends a reviewer's
  tail from its observations, `internal/daemoncompose/live_transcript.go`
  carries what that scan passed to the API, and
  `internal/signet/invocation_transcript.go` decides which invocations it
  serves live (a writer, or a reviewer admitted for the run) and that a
  kept claim wins.
- **Review results:** `internal/reviewjournal/` (turns a reviewer's
  untrusted output into findings, binds each outcome to its request by
  evidence it recomputes on read, and composes the review prompt) and
  `internal/reviewstore/` (the store-backed journal, which re-checks that
  binding on every read).
- **Kept reviewer output:** `internal/signet/review_evidence.go`, which
  serves a routed reviewer's kept output only when the credential screen
  in `internal/reviewjournal/review_evidence.go` passes, and otherwise
  withholds it whole, and `internal/signet/reviewer_text.go`, which runs
  that screen over a card's reason and the finding and adjudication text it
  carries.
- **Batch object reads:** `internal/gitrun/objects.go` (carries untrusted
  object bytes into agent-tree admission and the import and verification
  gates).
- **Fenced-code rules:** `internal/publicationtext/fence.go` (decides
  where GitHub renders code, so the prose renderer keeps the publisher's
  sections out of an author's fence and the publisher keeps its close
  keyword out of one).
- **Strict JSON decoding:** `internal/strictjson/` (the decoder for
  importer, export, stage, and publish input, so what it accepts decides
  what reaches those gates).
- **Verification verdicts, recipe approval, and trusted export:**
  `internal/verify/`, `internal/export/`, `cmd/freeside-export/`,
  `internal/domain/default_branch_recipe.go` (validates the recorded
  default-branch recipe observation that anchors cordoned verification),
  `internal/store/default_branch_recipe.go` (records daemon-observed
  default-branch recipes once and supplies their union to store recipe gates
  while a stored project, enabled or disabled, or a flag-composed daemon's
  served project names that repository and branch),
  `internal/store/entities.go`, `internal/store/readiness.go` (re-runs
  the check-proof recipe gate on write and read, and holds the decode-only
  read the pre-update database check walks proofs with),
  `internal/domain/artifact.go`, and `internal/procbound/killgroup*.go`
  (decides whether a canceled step's group reads as done).
- **Approvals, decision binding, and trust records:**
  `internal/store/decision_surface.go`, `internal/store/trust.go`,
  `internal/domain/publication_successor.go` and
  `internal/store/publication_successor.go` (the successor authorities
  that decide which head a cycle publishes and the base its writer starts
  at, sealed and re-gated on read),
  `internal/domain/publication_continuation.go` and
  `internal/store/publication_continuation.go` (the stored intent and the
  re-check of its approval that decide whether a remediation continuation
  may publish),
  `internal/domain/work_unit_rebase_proof.go` (the verdict that lets a merge
  of a rebased head complete its unit, validated on every read),
  `internal/domain/required_check_failure.go`
  and `internal/store/required_check_failure.go` (the failure record a
  `check_failure` authority names, and the screening of the untrusted log
  excerpts it carries), `internal/daemoncompose/check_failure.go` (reads
  and screens the failed jobs' logs and starts the cycle),
  `internal/daemoncompose/required_check.go` (decides when a failed check
  is rerun on GitHub), `internal/store/handoff_check.go`
  (binds a sealed handoff tip to the audit that observed it, re-checked
  before a remediation starts at that tip),
  `internal/store/shadow_review_configuration.go`,
  `internal/domain/duplicate_search.go` and
  `internal/store/duplicate_search.go` (the duplicate-search record whose
  handle rule decides which issue a verdict names, and the filing gate
  reads before admitting or approving a filing),
  `internal/domain/issue_comment.go`, `internal/domain/issue_comment_ledger.go`,
  `internal/store/issue_comment_ledger.go`, and
  `internal/store/issue_comment_policy_approval.go` (the comment's target
  gate against its search record, the post ledger the dispatcher re-gates
  against its approved instance on read, and the policy approval that
  stands in for a card when `gates.issue_comment` is off),
  `internal/store/follow_up_filing_ledger.go` and
  `internal/store/follow_up_filing_policy_approval.go` (the filing ledger
  the filer re-gates against its approved instance on read, and the policy
  approval that stands in for a card when `gates.follow_up_filing` is off
  and the trust profile accepts the audited `issues` workflow set),
  `internal/domain/decision_surface.go`,
  `internal/domain/closure_approval.go`,
  `internal/domain/agent_decision.go`, `internal/domain/authorization.go`,
  `internal/signet/alternate_agent_retry.go` (binds the decision to an
  offered agent), `internal/signet/publication_reevaluation.go` (binds a
  rerun-trust-evaluation decision to the latest trust profile and decides
  whether a blocked run's conclusion is final),
  `internal/domain/trust_profile.go`,
  `internal/domain/shadow_review_configuration.go`,
  `cmd/freesided/approve_shadow_review.go`,
  `internal/operations/onboard.go` (binds the owner's approval digest to
  the profile it activates),
  `internal/store/effect_proposal.go`,
  `internal/store/image_policy_adoption.go`,
  `internal/signet/proposal.go` (refuses to approve an image-policy card,
  since nothing builds project images any more),
  `internal/domain/host_loss.go` and `internal/signet/host_loss.go` (what
  declaring a host lost covers, and the accepting write that compares it
  with the launches the host holds), and
  `internal/domain/image_policy_adoption.go` (`GateImagePolicyAdoption`,
  which decides which refusal a card may answer and what its approval
  records).
  The Antigravity call approval joins them, since it decides which calls
  the daemon starts on the owner's Google plan with no person behind them:
  `internal/domain/antigravity_call_approval.go` (the call kinds and the
  approval's rules) and `internal/store/antigravity_call_approval.go`
  (records the approval with its sign-in, ends it, the gate that
  re-checks it against the current sign-in on its own host before each
  call, and the choice of the open host whose sign-in a call uses).
  `internal/domain/cli_held_home.go` and
  `internal/store/cli_held_home.go` join them (one host's home lease and
  reader holds, which keep a sign-in and a run out of the same home, and
  the recorded lapse that closes a host to Antigravity launches), as does
  `internal/store/cordoned_launch_cap.go` (passes over a host whose sign-in
  ended when it places a launch, and re-checks that sign-in before an
  admitted launch takes a place there) and `internal/engine/readmission.go`
  (re-checks the sign-in of an admitted attempt the driver never started,
  and refuses it or admits it again when that sign-in ended).
  The calls themselves join them:
  `internal/daemoncompose/antigravity_sign_in.go` (records a sign-in with its
  approval under the home's lease, and deletes the new home of one it
  couldn't record), `internal/daemoncompose/antigravity_call.go` (checks the
  approval and holds the home around each model list and usage reading),
  `internal/daemoncompose/cordon_antigravity_review.go` (does the same for a
  review, until its end is proved),
  `internal/daemoncompose/antigravity_content.go` (refuses to send Google a
  repository that GitHub doesn't show an anonymous reader), and
  `internal/exec/antigravity/` (the judges whose verdicts decide which
  capabilities the cordoned Antigravity review's and writer's rows prove, the
  measurement that opens the writer's proof, and the writer's prompt).
  The review dispute joins them, since it decides which findings Freeside
  routes and replies to on GitHub without a person:
  `internal/domain/review_dispute.go` and
  `internal/domain/blocking_label.go` (the one rule for which findings wait
  for a person, which reads an external reviewer's blocking label),
  `internal/engine/per_finding_acceptance.go` (splits a round into findings
  that wait and findings already settled, and records neither until the
  card is answered), `internal/engine/review_dispute.go` (derives each
  row's settled route), `internal/signet/review_dispute.go` (checks that a
  decision answers every row without a settled route), and
  `internal/store/review_dispute.go` (re-derives a stored settled route
  from the adjudication and keeps an omitted row's route).
- **Stored run settings:** the instance and project settings records,
  which hold the approved recipe, the allowed paths, and the publication
  repository a run uses: `internal/domain/instance_settings.go` and
  `internal/domain/project_settings.go` (each section's rules and the
  fold that names a missing section), `internal/domain/recipe_binding.go`
  (the onboarding recipe binding a no-image project's admission pins, while
  cordoned verification resolves its recipe from the cycle's default-branch
  commit), and
  `internal/store/instance_settings.go` and
  `internal/store/project_settings.go` (the append-only revisions and the
  check of a project's repository against its `projects` binding), and
  `internal/daemoncompose/settings_gate.go` and
  `internal/daemoncompose/run_settings.go` (the settings gate and the
  loader that re-checks stored settings against current policy before a
  run composes from them), `internal/daemoncompose/project_authority.go`
  (the stored per-task project authority, which folds a task's project
  record and re-checks it against current policy and the project's
  binding before a gate trusts it), `internal/engine/project_authority.go`
  (the authority type the path, repository, recipe, and execution-mode
  gates read, the fixed authority a file composition serves, and the
  repository comparison), `cmd/freesided/settings.go` (the operator
  commands that write the records, each set through that gate),
  `internal/daemoncompose/stored_execution.go` (decides from the stored
  switches whether the installed daemon composes a driver, and which
  recipes and admission floor its store opens under),
  `internal/daemoncompose/served_projects.go` (chooses each served
  project's repository, branch, and recipe source, leaves out a project that
  runs on a project image or whose own checks fail),
  `internal/daemoncompose/containers_off.go` (refuses to compose a driver
  while the database or the state directory shows ward work that hasn't
  ended), and
  `internal/daemoncompose/host_checks.go` (the start checks that stop that
  composition, including the review instructions kept apart from the
  credential snapshots).
- **Agent bases and daemon-opened tasks:** the stored admitted agent base
  says what an earlier project image was built FROM, and a daemon-origin
  submission opens a task with no device behind it.
  `internal/domain/admitted_agent_base.go` and
  `internal/store/admitted_agent_base.go` (the write-once base record,
  whose content address is re-derived on read, and the pointer that
  advances only to a recorded base of its harness),
  `internal/domain/agent_base_bump.go` (the fixed bump task text and its
  submission identity), and `internal/store/task_submission.go` (the
  daemon-origin gate, which accepts a submission only against a recorded
  repair refusal, or a recorded bump occurrence and, on write, the fixed
  text).
- **Control-plane seat:** `internal/domain/control_plane_seat.go`
  (validates the untrusted remote head and decides whether this host holds
  the control plane's one seat, at which epoch, and what is durable:
  implicitly in `standalone`, and only against a freshly observed remote
  head in `portable`).
- **Client authority:** `internal/signet/device.go` (the paired-device
  bearer check and the scope gates each write calls),
  `internal/signet/http.go` (where requests meet it, and which routes and
  command kinds a `submit_only` device reaches),
  `internal/signet/delivery_dispatch.go` (decides which devices are sent
  card content), `internal/signet/pairing.go`, `internal/signet/secret.go`,
  `internal/store/pairing.go`, `internal/store/client_enrollment.go`,
  `internal/domain/device.go`, `internal/domain/pairing_code.go`,
  `internal/domain/client_enrollment.go`, `cmd/freesided/pairing_*.go`.
- **Provider credentials and mint records:**
  `internal/claudetoken/` (the daemon-owned host store for enrolled Claude
  setup tokens and its cordon probe file),
  `internal/credential/` (enrolls a Claude setup token on the host, reads
  enrolled tokens for every launch and probe, decides which stored
  credentials are marked damaged, enrolls, refreshes, and renews a Codex
  subscription store under its lease, and reads the admission-bound
  access-only snapshot a cordoned Codex launch runs on),
  `internal/store/auth_identity.go`,
  `internal/store/codex_reenrollment*.go`, `internal/store/mint_audit.go`,
  `internal/store/installation_mint_audit.go`,
  `internal/store/installation_mint_strikes.go`,
  `internal/domain/auth_identity.go`,
  `internal/domain/codex_reenrollment_recovery.go`,
  `internal/domain/generation_integrity.go`,
  `internal/signet/codex_reenrollment_recovery.go`,
  `internal/operations/credential_integrity.go`,
  `internal/daemoncompose/claude_token_store.go` (opens the host Claude
  token store under the daemon's state directory),
  `internal/daemoncompose/claude_usage_sink.go` (selects the host Codex
  usage reader and binds its CLI pin and credential root),
  `internal/daemoncompose/codex_usage_scratch.go` (names the directory Codex
  access snapshots are staged under and clears leftovers there at start),
  `internal/daemoncompose/start.go` (retains the configured Codex usage
  reader when execution is gated),
  `internal/daemoncompose/credential_integrity.go` (the live probe that
  reads host Claude token entries and Codex stores),
  `internal/daemoncompose/judgment_credential.go`, and in
  `cmd/freesided/` the files `auth*.go`, `credential_*.go`,
  `enroll_codex.go`, and `renew_codex.go`.
- **Backups that carry credentials and restores that replace data:**
  `internal/store/backup.go`, `internal/store/local_backup*.go`,
  `internal/store/encrypted_checkpoint.go`, `internal/store/restore.go`.
  The pre-update database check joins them: `internal/store/database_copy.go`
  (copies the live database, credentials and all, without reading its
  schema) and `cmd/freesided/check_database.go` (makes, guards, and removes
  that copy, and decides what of its failures may print). The undo of a
  failed update joins them: `internal/store/update_checkpoint.go` (detects
  pending update recovery, validates v2 checkpoint metadata, and seals the
  pre-migration database once before the new build opens it),
  `internal/store/update_undo.go` (the drain-log
  gate that refuses once the new build lifted the drain, the unresolved
  mint-hold preservation, and the file swap
  that replaces the live database), and `cmd/freesided/undo_update.go`
  (takes the daemon lock and maps the gate's refusals to exit codes).
- **Signed Mac releases and updates:** the release tools use signing and
  notarization credentials, and the update path decides which downloaded
  code runs and replaces the app and database.
  `../app/scripts/mac-release-build.sh` (signs the app, its daemon, and the
  host launcher), `../scripts/mac-release.py` (notarizes and staples them
  and signs the feed and archives),
  `../app/Apps/macOS/SparkleReleaseFeed.swift` (reads the signed feed and
  refuses every Sparkle install step),
  `../app/Sources/FreesideCore/ReleaseUpdate.swift` (decides which feed
  entry may be offered), `../app/Sources/FreesideCore/ReleaseArchive.swift`
  (verifies and unpacks the untrusted download),
  `../app/Sources/FreesideCore/ReleaseOperation.swift` (stages it and
  starts the update helper),
  `../app/Sources/FreesideCore/ReleaseDaemonLaunch.swift` (the daemon
  command a sealed release runs and the exclusive rename),
  `../app/scripts/freeside-update.sh` (verifies the staged app before any of
  it runs), and `../app/scripts/mac-update-transaction.sh` (the drain,
  checkpoint, swap, and undo that the helper and the source installer
  share).
- **Migrations that rewrite data:** `internal/store/migrate.go`,
  `migrations/squashed_history.txt` (the applied history a database
  created before the baseline may carry), and any `migrations/*.sql` file
  that updates, moves, or drops existing rows or rebuilds a table. A
  migration that only adds a table, column, or index is Tier B.
