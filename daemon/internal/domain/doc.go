// Package domain holds the daemon's shared domain types and their validation.
// It is a shared contract package that changes only through kind:contract work
// units (AGENTS.md, Contract Changes). It owns types and validation only, with
// no storage, I/O, or identifier generation; the daemon assigns IDs and
// sequences, and the store persists these shapes.
//
// Layout, by concept:
//
//   - enums.go named-string enumerations and their valid() checks
//   - ids.go identifier newtypes and Digest
//   - errors.go sentinel validation errors (wrapped with %w)
//   - clone.go clonePtr, the detached copy of an optional field
//   - transitions.go the legal-successor checks for stored runs,
//     conversations, attention items and deliveries, devices, pairing codes,
//     and decision surfaces
//   - attention_item.go, attention_delivery.go, attention_conclusion.go
//     the attention model and how a closed item concluded (§4)
//   - decision_surface.go the daemon-owned decision surface an item presents
//     and its synchronized reference (§4)
//   - attention_item_view.go the first open of an item's decision surface,
//     the source of its unviewed mark
//   - card_facts.go the typed facts an item's card shows: display names,
//     cost, failures, questions, publish blocks, diff stats, health
//     diagnostics, review disputes, and specification revisions
//   - recommendation.go recommendations and their provenance: daemon policy,
//     agent judgment, or project policy
//   - command.go, command_receipt.go accepted client decisions on an item and
//     operator command receipts (§4)
//   - comprehension.go the client capability contract and comprehension events
//   - agent_decision.go the decisions an agent hands back and the blocked
//     outcome (§4)
//   - question_answer.go the options an owner's answer picks for those
//     decisions, and the answer text rendered from them
//   - scope_conflict.go a candidate whose required work extends past its
//     approved paths
//   - artifact.go artifacts, provenance, and the evidence gate (§5.15)
//   - evidence_metadata.go daemon-validated facts about an evidence or claim
//     reference (§5.15)
//   - export_rejection.go the write-once record of a gauntlet rejection
//   - finding.go raw findings and versioned classification (§5.12)
//   - finding_adjudication.go, finding_adjudication_binding.go the
//     adjudication artifact, its synchronized binding, and the offered routes
//   - external_finding_disposition.go the outcome for one admitted external
//     finding: fixed, declined, or deferred
//   - native_review.go forge-hosted review signals and their bounds
//   - review.go ReviewRecord, the authority record of one review pass (§7)
//   - review_admission.go the admission snapshot of a routed or shadow review
//   - review_progress.go review request records and progress vocabulary
//   - review_recovery.go, review_config_recovery.go the bindings that name
//     one parked review failure or configuration failure for recovery
//   - review_diminishing.go, drift_audit.go the diminishing-returns card
//     facts and the drift audit that parks a run (§7)
//   - review_dispute.go, blocking_label.go dispute routes, per-finding
//     adjudication blocks, and the one rule for which findings wait for a
//     person, including an external reviewer's blocking label
//   - review_guide.go a ready item's reading order: the agent's stops and the
//     daemon-read excerpts, bound to the item's head and claim (§7)
//   - review_yield.go per-round diff metrics and yield history (§7)
//   - shadow_review.go, shadow_review_configuration.go shadow review sources
//     and their owner-approved configuration
//   - conversation.go conversations, messages, and invocations (§5.14)
//   - device.go, pairing_code.go paired devices, their credential verifiers,
//     and pairing codes (§5.14)
//   - device_notification_preference.go a device's notifications switch (§4)
//   - policy.go resolved policy with per-key provenance (§5.12)
//   - routing_policy.go routing policy revisions and their source (§5.4)
//   - workflow_policy.go the Workflow pane's gate and cap layers, their
//     revisions, and the overlay a new task resolves (§3.2)
//   - instance_settings.go, project_settings.go the run settings an instance
//     and each project store as section revisions, and the fold that names a
//     missing section
//   - recipe_binding.go the onboarding recipe binding a project with no
//     project image records and its admission pins
//   - default_branch_recipe.go the recorded default-branch recipe observation
//     that anchors cordoned verification and store recipe gates
//   - execution_mode.go a project's execution mode (cordoned or ward), a
//     task's setting that puts it in ward mode, the resolver from the two
//     settings to a mode, and the class a mode gives a writer
//   - cordoned_mode.go a project's move to cordoned mode: when the daemon
//     moved it, or what the move still waits on
//   - task_slot_verification.go a task's setting that sends its cordoned
//     candidates to the slot executor
//   - uncordoned.go the uncordoned classes the Simulator and desktop-control
//     settings map a cordoned writer to, and each class's ceiling
//   - project_readiness.go the per-project checks the daemon evaluates before
//     unattended work, keyed by the settings revisions it ran under
//   - unattended.go the unattended-operation state an operator moves
//   - crash_loop.go the start threshold and clean-stop rule for a crash loop
//   - update_drain.go the update drain that holds new launches for a restart
//   - restart_readiness.go what a restart waits on, by blocker kind
//   - execution_host.go the hosts that run cordoned launches: name, run
//     account, reach, and the conditions that close one (§5.7)
//   - host_loss.go the binding of a declaration that a host is lost
//   - control_plane.go the control plane's id and mode, and the enrolled
//     hosts that may hold its seat (§5.9)
//   - control_plane_seat.go the portable remote head (§5.10) and the Tier A
//     gate that decides seat ownership, epoch, and what is durable
//   - workflow.go resolved workflow-definition initiators (§5.12)
//   - run.go run/stage/attempt and invocation identities (§5.3)
//   - observation.go run observations: milestones, holds, invocation
//     liveness, and outcomes
//   - prerequisite_hold.go the issues a held task waits for (§5.18)
//   - run_clocks.go a run's elapsed and active time, derived from its
//     milestones at each read
//   - work_hours.go how runs' time divides into classes over the days of a
//     period, derived at each read
//   - invocation_intent.go, remediation_intent.go, operator_feedback_intent.go
//     durable dispatch intents and the retained remediation and operator
//     feedback contracts
//   - operator_feedback_identity.go operator feedback invocation and
//     execution-failure card identities
//   - invocation_admission_facts.go the admitted facts read back for an
//     invocation and judging-role independence (§7)
//   - interpretation_failure.go why a completed invocation's output could not
//     be carried forward
//   - specification_identity.go, specification_source.go derived
//     specification run, feedback, discussion, and approval IDs, and what a
//     specification assembles its subject from
//   - stage_input.go stage input snapshots and vendor instruction bindings
//   - production_attempt.go production acceptance attempts and their lineage
//   - prospective_merge_identity.go the merge a base-advance re-entry
//     evaluates
//   - work_unit_rebase_proof.go the verdict on a head someone else pushed
//   - work_unit_landing_proof.go reviewed integration steps and merge evidence
//   - capability.go runner capabilities and their persisted snapshot (§5.7)
//   - capability_manifest.go content-addressed execution environments an
//     operator may select (§5.7)
//   - conformance.go runner backend isolation classes and the persisted
//     backend conformance record, a ceiling and never a grant
//   - agent_conformance.go what one adapter build's stage contract suite
//     proved, under which runner class, and for a cordoned proof which
//     stage's launch
//   - execution.go the durable admission and export records (§5.3, §5.7)
//   - agent.go, agent_fragment.go, harness_effort.go admitted agents,
//     credential route fragments, and effort translation (§5.4)
//   - agent_selection.go the enrollment, model, and effort an agent stands
//     for, its digest, and the adapter a launch shape picks (§5.4)
//   - role.go a role's launch shape, stage, and judgment sites
//   - launch.go digest-addressed stage launch specs
//   - session_compatibility.go whether a successor may resume a predecessor's
//     saved session, and the evidence an invocation keeps of it (§5.8)
//   - machine_capacity.go launch memory reservations and capacity holds
//   - cordon_adoption.go a vendor CLI update's adoption: the candidate, its
//     states and reasons, and the owner policy read from the cordon settings
//   - cordoned_launch_hold.go the hosts a cordoned_launch_cap hold waits on
//     and what closes each
//   - cordoned_check.go a verification's admission to run its commands as
//     cordoned checks, the places it holds, and where each recorded command
//     ran
//   - wardless_admission.go wardless admission and its interim launch audit
//   - failure.go the failure cause and disposition axes, and the pure
//     disposition rule (§4)
//   - handoff_check_failure.go the ward check that refused a run, its
//     screened evidence, and the redaction tokens failure facts show
//   - alternate_agent_retry.go the eligibility rule for a stand-in agent, the
//     offers a failure card makes, and the operator's retry record (§4)
//   - task.go, task_lifecycle.go, task_timeline.go task identity, its
//     lifecycle log and display projection, and its recorded event timeline
//   - task_submission.go, manual_submission.go who submitted a task and
//     manual intake bookkeeping
//   - task_attachment.go the operator-supplied files a submission carries
//     (§5.15)
//   - task_cancellation.go stop-task requests, targets, and receipts
//   - task_completion.go complete-task requests and receipts, and the source
//     ID of the operator_completed fact a completion records
//   - task_deletion.go delete-task requests, receipts, and the deletion
//     record
//   - operator_message.go an operator's message to a running cordoned writer
//     and how it settles
//   - task_triage.go the specifier triager's outcome (§5.13)
//   - intake_occurrence.go intake subject bindings and atomic admission
//   - task_line.go, task_line_change.go the per-task agent choice, its line
//     versions, and an operator's change (§5.4)
//   - auth_identity.go provider identities and the mutation lease (§5.4)
//   - client_enrollment.go, generation_integrity.go,
//     codex_reenrollment_recovery.go client enrollments and store generations,
//     integrity marks, and Codex re-enrollment recovery (§5.4)
//   - antigravity_call_approval.go the kinds of Antigravity call no person
//     starts and the standing approval one host's sign-in gives them
//   - cli_held_home.go one host's CLI-held home: its sign-in lease, its
//     readers' holds, and the recorded lapse of a sign-in (§5.4)
//   - usage_pool.go, usage_observation.go, pool_usage_observation.go provider
//     quota pools, usage measurements, and collected pool readings
//   - discovered_model_catalog.go the models and efforts an enrollment's
//     harness reported it can run
//   - schedule.go the durable scheduler's kinds, aggregate, and events (§5.16)
//   - work_unit.go the §5.18 capture records: declarations, bindings, and
//     observed facts
//   - follow_up_filing.go, follow_up_filing_ledger.go follow-up issue filing:
//     its policy and bounds, and the create-attempt ledger
//   - duplicate_search.go the duplicate search a follow-up filing must cite
//   - issue_comment.go, issue_comment_ledger.go the issue comment a duplicate
//     search's match proposes, and its create-attempt ledger
//   - project.go the project authority binding one repository
//   - project_image.go, admitted_image.go project image toolchains and the
//     admitted-image pointer (§5.7)
//   - image_upkeep.go, image_policy_adoption.go, rebuild_refusal.go image
//     upkeep refusals, image policy adoption, and rebuild refusal clauses
//     (§5.7)
//   - admitted_agent_base.go, agent_base_bump.go the admitted agent base and
//     its pointer, and the bump task's fixed text and submission identity
//     (§5.7)
//   - registry_set.go project registry sets and the egress profile key
//   - effect_proposal.go effect proposals: task proposals and image policy
//     adoption, and their gates
//   - automation.go, automation_evidence.go, automation_effect.go role
//     controls, grants, observation and occurrence evidence, and replay (§5.20)
//   - landing_hand_back.go repair decisions and label confirmation (§5.20)
//   - maintenance.go registered host maintenance and cleanup receipts (§5.20)
//   - trust_profile.go automation trust profile and workflow audit (§5.5)
//   - workflow_audit_evidence.go the canonical workflow-audit evidence body
//   - authorization.go candidate authorization and finding classes (§5.6,
//     §5.8)
//   - readiness.go readiness requirements, check proofs, and waivers
//   - handoff_check.go a publication's sealed handoff tip and merge proof
//   - required_check.go a ready item's reading of its pull request's required
//     check and the class of a failure
//   - required_check_failure.go the failed required check a check_failure
//     successor answers, and its screened log excerpts
//   - publication_authoring.go, publication_continuation.go,
//     publication_successor.go authored publication prose, publication
//     re-evaluation, and successor re-entry shapes
//   - closure_approval.go, source_issue_closure.go, closure_outcome.go the
//     source-issue-closure approval binding, its re-gate, and the pure outcome
//     matrix mapping a proposal and its approval to a reference, hold, or item
//     (§5.13)
//   - backup.go encrypted backup checkpoints and backup health (§5.10)
//
// See docs/plan.md §4 (the attention model), §5.3 (execution identities),
// §5.12 (findings and policy resolution), §5.14 (conversations and sync), and
// §5.15 (evidence and provenance).
//
// # Conventions
//
//   - Enums are named string types with a valid() predicate and an AllX slice;
//     the zero value ("") is invalid by design and rejected by Validate.
//   - Invariants are enforced at the validation boundary rather than by hiding
//     fields: types keep exported, json-tagged fields so encoding/json
//     serializes them directly, while constructors and Validate reject illegal
//     states.
//   - Fields that must never come from a caller (an artifact's
//     publish_eligible, a message's sequence, an item's derived timing) are
//     omitted from the input or request struct so no input path can set them.
//     They are computed or daemon-assigned and exported only on the output
//     type.
//   - Immutability relies on value semantics and the absence of mutators: a
//     correction is a new value with an incremented version, never an in-place
//     edit.
//   - A validity switch uses default; a switch that dispatches behaviour on an
//     enum omits default so the exhaustive linter forces new members to be
//     handled (see artifact.go).
//   - Changing what the decision surface derives from an item (a new Subject
//     field, PresentedArtifactDigests, or a field canonicalized in
//     CanonicalizeStoredRow) makes stored surfaces disagree with their items.
//     The store then refuses those items on read and write. Any such change
//     must ship with a data migration in the same release that re-derives
//     attention_decision_surfaces.
//
// # External Facts
//
// GitHub limits a label name to 50 characters and a pull request body to
// 65,536 characters. MaxFollowUpFilingLabelBytes enforces the label limit in
// bytes (never looser than GitHub's own), and MaxPublicationAuthoringBodyBytes
// caps authored prose at 32 KiB so the publisher's own sections fit under the
// body limit.
//
// The native effort tables in harness_effort.go follow the harness builds
// pinned by ClaudeCodeHarnessBuild, CodexHarnessBuild, and
// AntigravityHarnessBuild in internal/agentbaseline. Moving a pin to a build with a different
// value set updates its table in the same change. The pinned Codex build
// forwards the effort value to the service unchecked, so an unsupported level
// for a model fails that launch rather than the table.
//
// SniffTaskAttachmentMediaType maps net/http's content-sniffing signature
// table onto a closed set, so a future change in Go's table can only move a
// blob between an image type and application/octet-stream.
//
// The installer stamps no version into the daemon binary, so an update-drain
// row records the digest of the daemon executable that wrote it.
//
// # Runs, Clocks, and Operating State
//
// A failed attempt separates three axes:
//
//   - ExecutionOutcomeStatus records how the attempt ended.
//   - FailureCause records what went wrong without prescribing next steps.
//   - FailureDisposition states what policy allows next.
//     DecideFailureDisposition computes it from cause and recorded facts; it is
//     never stored with the cause and never inferred by a diagnostic model.
//
// A run's Base is recorded once on its first admission and never changes
// afterward; until then, a held run follows the project's observed tip. A run
// stored before runs recorded a base has none even when admitted, and its next
// admission adopts the base of its earliest recorded admission. Stage.Name
// stays string-typed because persisted Phase 1A runs carry engine-internal
// names; new workflows use StageName.
//
// Transition validators check legal succession against a stored aggregate
// (plan §4, §5.3, and §5.14) rather than field shape. They wrap
// ErrImmutableTransition when identity, fixed fields, history, or terminal
// lifecycle would change, or ErrStaleTransition when version or lifecycle
// fails to advance, so callers map errors without string matching. Callers
// handle byte-identical replay convergence before calling them. An attention
// item's delivery timing is telemetry rather than operator-decision state. It
// is therefore the one body change that keeps item_version, keeping engine,
// store, and signet bindings intact across notifications and views.
//
// StageInputSnapshot is the admitted role-to-digest map replayed on restart
// recovery; content bytes live in the artifact store, and ComputeID hashes the
// map rather than the referenced bytes (which are verified on
// materialization). StageInputAttachment omits the client's claimed media type
// so that display hint stays on the task and never reaches an agent.
//
// RunClocksOf, RunTimeSegmentsOf, and WorkHoursOf derive clocks, per-run time
// segments, and per-day work-hour breakdowns on each read and never store them.
// All three read the same run bounds. The app's run time strips apply the same
// rules and class precedence (agent working, waiting on you, held, other) so a
// day's bar and a run's strip agree. Holds do not reduce active time because a
// hold defers the next step without stopping an already-started invocation
// (devlog/2026-11-16-1845-run-clock-definition.md). When two active working
// intervals overlap, the one that started latest owns the instant; if both
// started at once, the later milestone wins. When two holds overlap, the one
// first observed later wins; if both were observed at once, the later span
// wins. WorkHoursOf caps periods at MaxWorkHoursDays to bound response size and
// buckets days in the period's time zone rather than the daemon's. It reads
// held time predating hold history as other, and uses a nonzero SkippedRunCount
// to signal incomplete figures after a read integrity failure.
//
// DefaultCordonedCount counts a host's cordoned writers and self-checks
// together. Because a count cannot see build memory use, the host-level memory
// pressure hold withholds new launches whenever memory pressure is not normal.
//
// UnattendedOperationGate exposes what closed the gate, not only whether it is
// closed, so clients distinguish an operator stop from a daemon health
// finding. UpdateDrainTransition is separate from the unattended stop/resume
// log because a latest-row-wins drain entry there would lift an operator stop,
// and a new build lifts a drain without a command.
//
// RestartBlockerKind counts running work a restart would interrupt without
// naming the run or task behind each count:
//
//   - Slot-holding execution or review admissions.
//   - Verification jobs and image builds.
//   - Discovery or credential probes.
//   - Ward proof passes, from before the first container until the last is
//     gone.
//   - Publications in progress.
//   - Held auth-store mutation leases, and sign-ins in progress on a host.
//
// Ready requires an active drain. Without one, a launch can start immediately
// after the read, so an empty blocker list proves nothing.
//
// # Agents and Routing
//
// Route and adapter fragments (plan §5.4) are operator-authored,
// content-addressed configuration in the control-plane tree that carry
// authority, whereas identities, enrollments, generations, and admissions are
// facts and records. A fragment's name lives only in the tree's name-to-digest
// map, never in its digest, so identical content under two names is one
// fragment and renames leave the digest unchanged.
//
// RoleName.Sites lists the judgment site IDs a wardless role answers, matching
// internal/inference's registrations; domain cannot import inference, so
// inference's tests keep the two lists in sync. LineageRelation records a
// judging role's lineage group against a writing role's (plan §7) as a fact,
// never a gate.
//
// CompareSessions compares two admitted sides over the facts the adapter says
// its session format binds (plan §5.8). SessionComparison.Decide then needs the
// state of the exact predecessor session. SessionContinuation is the evidence
// of that decision and grants nothing: compatibility holds across invocations
// and selections, while a resume is limited to one of each. A side's CLI
// version (AdapterFragment.HarnessBuild) isn't compared. The adapter names the
// format for each side's build instead, and the resume proof is the successor
// build's own.
//
// A RoutingPolicy revision (plan §5.4) selects a usage pool and enrollment for
// a new task when the operator chose none for the role. It ranks pools by
// drain-first account, soonest known weekly reset, and policy order, then runs
// the lineup's model and effort on that enrollment. Roles absent from the
// policy keep lineup behaviour. Revisions are immutable: revisions written
// before enrollments existed may still decode in agent-name form, while new
// revisions order enrollments only. The setter validates enrollments against
// the store and agent tree, and the router re-reads lineup and pools at
// admission because either can move afterward. Routing errors name a role or
// entry by position and never echo refused text so pasted credentials cannot
// leak back.
//
// A TaskLine records a per-task agent choice for one role (plan §5.4). A
// change appends a new version naming the one it supersedes; versions are
// never edited, so the line an admission cites stays the choice that
// authorized that attempt. A line picks only the agent while keeping the
// lineup's prompt. Domain validates shape only; enrollment, model, and effort
// validity are checked at admission. The store assigns version, predecessor,
// and the content-addressed ID inside its write transaction so no input path
// can set them.
//
// TaskLine sources:
//
//   - submit_task (paired client command), cli_submit (freesided submit on the
//     daemon host), and proposal_start (operator Start decision on a
//     task_proposal card): authenticated operator actions at intake.
//   - cli_line_change and client_line_change: authenticated operator changes
//     to an existing task's line, citing a TaskLineChange as SetBy.
//   - alternate_agent_move: an authenticated operator retry on a stand-in
//     agent, citing its AlternateAgentRetry.
//   - router: chooses only among lineup-approved agents at a task's first
//     admission.
//   - triage: chooses only the specifier's escalated lineup counterpart, with
//     SetBy set to the task ID.
//
// Intake from an issue, a label, or repository content never sets a line
// because choosing an agent picks which credential runs (plan §5.8). The
// shadow reviewer and wardless roles stay on the lineup because their
// comparisons key on it (plan §5.13). A cleared line is omitted from the API's
// TaskLine. TaskLineChange records both the new choice and the replaced
// version so admission can verify a line-change line against both.
//
// A UsagePool represents the provider quota pool execution limits count
// against (plan §5.4). Providers enforce limits on the pool rather than one
// credential, so identities on one pool share an optional launch cap. Separate
// daemon instances split finite caps because each counts only its own slots.
// Judgment calls hold no execution slot. A judgment call past MaxCallsPerSite
// waits its turn instead of falling back.
//
// UsageObservation rows are append-only, numbers-only telemetry separating
// plan §8's resource measures; they never authorize admission, quota, or
// budget decisions. A partial_transcript observation is a lower bound from a
// killed or lost invocation without a terminal result. Streaming messages are
// missing, and it carries reported_usage tokens only because assistant
// messages report no cost. UsageSource, not the metric name, marks it partial
// (devlog/2026-11-20-1017-partial-usage-source.md). Coverage is derived at
// read time and never stored.
//
// # Review
//
// ReviewRecord is the immutable authority record for one completed review pass
// (plan §7). Readiness consumes its exact base, head, configuration, and
// instruction binding, and a native forge review is deliberately
// unrepresentable as one. Both ReviewRecord and ShadowReviewRecord keep
// Admission as a pointer so records re-encode to the exact bytes stored.
//
// ReviewDispositionRecord is append-only; later rounds write new records
// rather than rewriting findings or earlier dispositions, and store
// reconstruction binds each disposition to its finding and review pass.
// FindingDispositionSupersession likewise leaves the fixed disposition intact
// so the finding reads as declined from ReversingRound onward, copying
// RemediationInvocationID to bind the reversal to the fix. The row is a claim
// whose disposition, audit, and authority store reconstruction re-proves
// (automatic reversals carry no command because the gate re-derives authority
// from the audit, policy, and stored dispositions). Its identifiers must be
// valid UTF-8 because encoding/json rewrites invalid bytes to U+FFFD, which
// would let two distinct invalid-byte records share a stored body.
//
// ReviewFailure records a pass that produced no ReviewRecord, persisting
// contradictions before the engine returns them loudly so restart and audit
// keep the failed invocation.
//
// ReviewRetry records a pending transient retry so a restart during the
// backoff reconstructs the remaining delay. At most one row is live per run: a
// new round or invocation overwrites it, and any superseding outcome clears
// it. The row is a delay claim, never authority. Its deadline is ObservedAt
// plus delay(Round), and the engine re-binds to the current candidate at the
// gate. A decoded row can postpone a retry, but it can never skip backoff,
// change the invocation, or advance the round.
//
// ReviewAdmission is the write-once admission snapshot of a routed or shadow
// review invocation (plan §5.4 step 5, §7). The daemon writes it once, before
// asking the review source for the review, and reuses it across retries,
// restarts, and lineup changes without re-resolving against the current
// lineup. ValidateReviewAdmissionDerivations re-runs the snapshot's closure
// joins (called only by the resolver before storage). It omits two checks from
// ValidateAdmissionSelectionDerivations as recorded gaps rather than
// relaxations:
//
//   - Launch capability coverage: no review adapter declares the control
//     forbidding auxiliary inference.
//   - Egress against the route's authorities: an API-key review credential can
//     reach an authority its route omits until admitted as an enrollment.
//
// ReviewRequestRecord preserves the first request instant and exact candidate
// binding across retries and restarts as a fact, not launch authority.
// ReviewSubjectKind derives from the dispatch intent kind of the invocation
// whose export produced the reviewed head, never from its identifier.
//
// Review recovery bindings (ReviewRecoveryBinding and
// ReviewConfigurationRecoveryBinding) render on the AttentionItem so the
// operator's decision binds the exact parked failure displayed. Each
// transition revalidates against that immutable failure before acceptance,
// digest binding makes it single-use per failure row, and reconstruction
// re-derives authority from the accepted signet command rather than the
// decoded transition.
//
// ReviewConfigurationRecoveryBinding also records the trust context the
// failure was parked under and omits the superseding profile digest because
// the approved profile can advance while parked. The adoption target resolves
// at decision time as the repository's latest profile. Reconstruction re-gates
// SupersedingProfileDigest on every read so it remains latest, differs only in
// its review configuration digest, and approves the daemon's current
// configuration; a decoded row can never carry a broader trust change.
//
// ReviewRoundDiffMetrics are engine facts, never model output. Cumulative
// compares the bound base to the candidate head, while Round compares the
// prior round's head to this one's (matching Cumulative on round 1). The store
// re-checks commit bindings against review records. In ReviewYieldHistory,
// finding identity evaluates against prior rounds in the same segment while
// dispositions stay on the finding's round. Absent DiffMetrics and
// DriftVerdict omit rather than serialize as null because the store compares
// histories byte for byte against their re-encoding. The last round omits
// DriftVerdict so a history through round N never depends on round N's later
// audit.
//
// For review_diminishing_returns items, the store re-checks that Cause matches
// Reason and that drift facts match the stored audit. All three DriftVerdict
// values are representable; the route gate decides which may park, and
// SimplificationOnContinue is true only when the reversal list passed that
// gate (possible only for over_hardened).
//
// ReviewGuide caps bound what an agent can put on a ready card so item blobs
// stay small enough to resend on every list and bootstrap read (plan §9).
// String caps count Unicode code points (matching OpenAPI maxLength), whereas
// MaxReviewExcerptTextBytes counts UTF-8 bytes because it bounds daemon-read
// file text. Stops, captions, questions, and notes are agent claims from
// ClaimDigest, while each excerpt's Text is a daemon fact read from HeadSHA or
// its bound base (or carries an UnresolvedReason). The agent-written file uses
// the same shape without HeadSHA, ClaimDigest, Text, or UnresolvedReason
// (api/openapi.yaml, ReviewGuide). Questions and a notice's Trims normalize to
// non-nil empty arrays on the wire. When an agent-written guide exceeds a cap,
// the importer trims it and records 0-based indexes, Found, and Limit in a
// daemon-derived ReviewGuideNotice. A guide over the importer's read bound
// produces an omission instead.
//
// Shadow reviews are observation-only: never routed, never satisfying review
// readiness, and never advancing rounds (plan §5.3, §7). Separate source
// vocabulary, record types, and tables make them structurally ineligible for
// routed-review readiness, round derivation, adjudication, and remediation. A
// classifier accuracy sample's four identity fields are join keys the store
// re-runs on reconstruction rather than trusting the decoded row.
//
// FindingAdjudicatorRecommendationReason summarizes accepting the
// adjudicator's per-finding routes (one sentence per finding in artifact
// order). It is kept pure so the store can re-derive what the engine wrote
// while rationales and confidences stay in the bound artifact.
// RecommendationAuthority resolves live state without letting the item or
// source record choose it; production registers no daemon-policy rules.
//
// RemediationInvocationID and RemediationStageID are the workflow-owned
// identities shared by the engine that mints them and the read boundaries that
// re-derive them. DecodeRemediationInvocationIntent checks payload shape only;
// AuthenticateInvocationDispatchIntent binds it to an invocation, run, and
// stage.
//
// # Tasks, Specification, and Schedules
//
// Task is the durable identity of requested work across specification runs,
// campaigns, and implementation attempts. Its Name is stored rather than
// inferred from the newest run, and Source is absent only for legacy or demo
// work lacking a recoverable intake reference. Its display lifecycle is a read
// projection, not authority. LifecycleFacts is the append-only lifecycle log
// that WIP admission counts from; the store keeps it in a side table and loads
// it with the task, so decoded bodies carry none. SubmittedIssue is
// descriptive only and is never backfilled for older tasks.
//
// TaskSubmission is the write-once record of one accepted submit_task command
// (plan §5.11, §5.14). It is keyed by client-generated CommandID, which is
// unique across command kinds: retries return the original record, and changed
// bodies conflict. A submission binds no attention item. It names the task
// created or fetched by the project-scoped intake key, its specification run,
// and its stored Name at commit; the committed result revision is the store's
// as_of_revision, not part of the body. Daemon-origin submissions cover
// image-upkeep repair tasks (keyed on the refusal record so repeats converge)
// and agent-base bump tasks (plan §5.7). Both are identified by command ID
// namespace and re-checked by the store. TaskLines holds the choices admission
// holds a submit_task line to (plan §5.4).
//
// Task attachments are operator-supplied files uploaded by digest and bound to
// relative-path names. They are never evidence (plan §5.15), are invisible to
// artifact listings, and grant nothing. Because names become file paths on
// agent delivery, the daemon's name rules and whole-name cap are the defense
// regardless of client checks. ClaimedMediaType is a syntax-checked display
// hint only; MediaType is daemon-sniffed (see External Facts).
//
// A StopTaskRequest's observed version is the pre-write public task projection
// revision, re-gated by the store against the persisted accepting revision
// (devlog/2026-09-21-0123-task-stop-live-revision.md). TaskCancellationTarget
// lists every run the task owns (reserved work and older children included,
// not just the newest). Its episode is 0 before any recorded start, and its
// digest pins ordered membership rather than mutable status. StopTaskReceipt
// freezes the cancellation seen at acceptance while sync carries later
// acknowledgements. TaskCancellationAcknowledgement is daemon-only evidence. A
// confirmed acknowledgement asserts that every owned execution is quiescent
// and launches are fenced (assertable after restart only once ownership
// reconciles). A failed acknowledgement leaves the fence in force.
//
// A DeleteTaskRequest binds the same observed version as a Stop
// (plan §5.11). Its DeleteTaskReceipt names the cancellation the delete waits
// on, or null when the task held no WIP and the delete committed at
// acceptance; it keeps the cancellation's ID, not a copy, so its table stores
// each fact once. TaskDeletion is the one record that a task is deleted. No
// pending flag is stored: a delete is pending while its command's
// cancellation is unconfirmed, the task has no TaskDeletion, and the task
// still holds WIP. A released intake occurrence is one whose task was deleted
// while its label was present; it is terminal, reached only from present, and
// carries a task_deleted supersession only when the delete superseded the
// occurrence's still-open admitted proposal.
//
// Task timeline events record daemon facts only. Task-line events are
// task-scoped with no run. Pull-request events carry both PRNumber (for older
// clients) and PRReference (adding repository identity for links). The
// timeline is an unstored projection that renders task-line provenance in
// client wire form. A triage event's reason is advisory display text.
//
// TaskTriage is a task's one specifier triage record (plan §5.13). A failure
// or skip escalates so a complex specification never silently falls back to
// the smaller model. The record is Tier B state that decodes with plain
// validation and grants nothing by itself. The Tier A gate is admission's
// anchor of a triage-sourced task line, which re-reads the triage record and
// the current lineup rather than trusting the line.
//
// Specification-lane IDs derive from one another (specification run from
// implementation run, stage and invocations from the run), and feedback
// artifacts, discussion artifacts, and approval cards use fixed prefixes with
// no legacy spelling. Because idempotency keys, attention subjects, backup
// manifests, and revision gates embed these bytes, callers must use
// specification_identity.go rather than spelling prefixes. Daemon-owned
// discussion invocations stay outside the client-generated inv- namespace even
// when a client picks a command ID resembling one.
//
// SpecificationSource selects between a pre-registered work-item artifact
// (submit path) and an occurrence-bound IssueSubjectRef (label intake),
// letting label intake name its subject without minting a placeholder artifact
// or admitting issue content as authority. IssueSubjectRef carries no title or
// body (those enter only as specifier-fetched research, plan §5.12), and the
// forge's numeric repository ID prevents a renamed or transferred repository
// from redirecting the subject.
//
// For the durable scheduler (plan §5.16), domain owns the closed unions,
// Schedule validation, and trusted event constructor. internal/scheduler owns
// fire-time validation and consumption, while internal/store persists the
// synced aggregate beside non-synced timer and occurrence bookkeeping. Adding
// a ScheduleKind is a kind:contract change, and firing never extends or
// preserves authority.
//
// pr_checks_deadline fires when a ready_for_final_review item is still open at
// its deadline. review_wait_threshold fires when no concluding decision
// arrived in time. installation_poll is a recurring poll bound to a pending
// installation-or-expansion intent (plan §5.5, §10) that expires with the
// envelope; its handler observes readiness only because promotion stays an
// operator act. The permanent trusted-config jobs (doctor, janitor,
// image_upkeep, and agent_base_bump) are armed from configuration, are never
// proposable, and have no expiry. They run in every operating mode so doctor
// and janitor keep their §10 obligations in attended_dev.
//
// A ScheduleOccurrenceOutcome says how an occurrence was consumed:
//
//   - handled: the handler's outcome committed.
//   - condition_no_longer_applies: the condition no longer holds, with
//     recorded proof.
//   - re_armed: the event was stale, and the schedule re-armed under a
//     corrected binding.
//   - coalesced: a later occurrence superseded it and carries the gap.
//   - stale_generation: the schedule re-armed while the occurrence was
//     pending.
//   - observe_failed: a transient observation failure; a recurring schedule
//     retries at its next fire.
//
// # Publication, Images, and Work Units
//
// RebuildRefusal names the policy-gated rebuild clause (plan §5.7) that kept a
// dependency change on the fail-loud path. Domain owns the enum so
// image-upkeep refusal records can name clauses, and projectimage aliases it.
// A passing decision carries no refusal. The clauses:
//
//   - undeclared_authority: an added or changed package resolves from a host
//     outside the project policy's declared registry set.
//   - unpinned_source: an added or changed package is not a registry tarball
//     pinned by an https URL and sha512 integrity (such as a link, workspace
//     member, VCS or file source, bundled package, or missing pin). It also
//     triggers when the change declares a dependency by anything other than a
//     registry version, range, or tag, or (for a Go image) when a required
//     go.mod module version has no go.mod hash in go.sum.
//   - recipe_changed: the candidate changes the verification recipe its tree
//     declares.
//   - lockfile_inconsistent: the lockfile is not a readable npm v2 or v3
//     lockfile whose root agrees with package.json and that holds an
//     npm-accepted entry for every dependency the change reaches.
//   - unsupported_npm_input: the candidate holds an npm input no project image
//     supports, or changes one a rebuild cannot bound (package.json's
//     overrides, workspaces, or packageManager).
//   - go_dependency_changed: the candidate holds a Go input no project image
//     supports (a vendor directory, go.work, or a filesystem replace). It also
//     triggers for a go.mod or go.sum no build reads (absent, non-regular
//     file, a go or toolchain directive the baked Go refuses, or a non-Go line
//     shape). Records written before Go module changes were bounded also hold
//     it for any go.mod or go.sum change.
//   - swift_dependency_changed: the candidate changes Package.swift or
//     Package.resolved, holds an unsupported Swift input
//     (.swiftpm/configuration/mirrors.json, or a Package.resolved of version 1
//     or holding a non-remote pin), or holds a Package.swift or
//     Package.resolved no build reads. No rule bounds a Swift dependency
//     change, so any change refuses.
//   - no_registry_set: the run's policy declares no registry set, or a
//     malformed one.
//   - rebuild_not_configured: the gate holds, but this daemon has no builder
//     inputs to rebuild with.
//   - build_or_proof_failed: the gate holds, but the rebuilt image failed its
//     build-time proof (the networkless positive run or masked-cache probe),
//     the builder refused the derived request, or the build missed the
//     caller's deadline.
//
// RegistrySet is the project policy's declared set of package-registry
// authorities (plan §5.4): the hosts provider_registry exposes to writers and
// the hosts policy-gated rebuilds read regardless of the writer's profile
// (plan §5.15). Host validation is syntactic: whether a host is a real
// registry for the project is the operator's reviewed decision, and the daemon
// refuses only impossible names. Reserved suffixes cover IANA special-use
// names and ICANN-withheld labels, not every private convention. A name like
// "nexus.lan" passes here, and the egress proxy checks at connection time
// whether it resolves to a public address.
//
// A failed required check's class decides Freeside's reaction: infrastructure
// failures rerun up to MaxRequiredCheckReruns times on one head, code failures
// rework, and all other failures wait on a person. Because job names come from
// repository workflow files, they are untrusted and screened before display.
//
// ScopeConflict accompanies a completed candidate whose required work extends
// past its approved paths; it grants no permission to change them, and its
// reason stays an agent claim. Domain and importer share pathfold.MatchAny for
// path matching. ScopeDecisionFacts records an accepted narrower scope
// reconstructed from the accepted command without claiming the omitted
// obligation is satisfied.
//
// No field of a source-issue closure proposal is authority: the store
// re-derives ClosableSource from live rows and re-gates every stored proposal
// through GateSourceIssueClosure. A recommended determination leaves
// IssueNumber zero because the client chose the issue and the daemon cannot
// re-derive it; approval pins the proposal digest so changing that number
// voids the approval. The numeric repository ID, not the name, is the
// identity, so a pre-rename proposal keeps its old name and cross-repository
// targets yield no proposal (plan §5.13).
//
// Work-unit capture records (plan §5.18) hold explicit declarations and
// first-party daemon or forge observations for frontier projections. Because
// they are the authority later derivation stands on, every shape validates
// like a contract type and the store re-gates it at reconstruction. No
// inferred parallelism, guessed scope, or heuristic completion is
// representable. A declaration with no paths declares no scope, which
// projections treat as unknown rather than unrestricted.
// CanonicalDeclaredPaths is shared by intake and the store's re-gate so
// recorded scope cannot drift from runner enforcement.
//
// ReadyItemPRBinding exists for every published ready item so reconciliation
// resumes from durable state without parsing presentation text. A cycle that
// re-earns readiness in place publishes nothing new. Its binding names the
// re-entry authority as its publication and inherits all other coordinates
// from the last publishing ancestor, so its producing invocation may not have
// produced its head.
//
// HeldItemPRBinding tracks a publish_blocked item whose run already published
// so a held PR cannot merge or close unobserved. It has its own type and table
// because a ready binding means "this ready item published", while a hold and
// its replacement ready item share one publication.
//
// WorkUnitRebaseProof is the write-once verdict on whether an externally
// pushed head is the reviewed candidate rebased onto the reviewed base or onto
// a newer commit of the target branch. A proven head reproduces every reviewed
// commit in order with identical patch, contents, and message, adds no merge
// commit, and matches, at every commit, the tree the reviewed commits make on
// its base.
//
// ReviewedTreeSHA is always the reviewed pair's own prospective merge. The
// landing pair is set only when the head sits on a newer base: LandingBaseSHA
// is a commit on the first-parent line of the target branch the daemon fetched
// itself, above the reviewed base, and LandingTreeSHA is the reviewed head
// merged onto it. A row without the pair was judged on the reviewed base. The
// pair is evidence about the head and never replaces the reviewed base.
//
// A proven row only moves the head the completion evaluator compares against.
// It re-earns no readiness, admits no remediation, and applies only while the
// latest review is clean, its reviewed pair is that review's, and its reviewed
// head is still the published head. A refused row records why so merging that
// head forecloses the unit. Because its detail can quote commit subjects from
// anyone with push access, it is truncated before storage.
//
// WorkflowAuditEvidence is bounded so live audits fail closed rather than
// persisting an unbounded repository body. Because it can hold complete
// workflow and local action files, ordinary formatting redacts it and JSON
// reveals it only in the deliberate review projection. Persisted audit facts
// omit the evidence body so retention can delete evidence independently of the
// append-only audit ledger.
//
// WorkflowPolicyKey names the resolved-policy keys exposed by the Workflow
// settings pane (plan §3.2). Operators set keys at general and project layers,
// and a new task resolves project over general over default, never from the
// manual submission config file. Readers (the closure gate in engine and
// publish, and the caps in publish) keep their own copies of the names and
// read the run's stored policy. Gates default to off so the autonomous path is
// unmarked, and cap defaults match the follow-up filer's own. Immutable
// revisions numbered from 1 let a provenance digest name the originating
// change and a client's expected revision identify the full state it saw.
package domain
