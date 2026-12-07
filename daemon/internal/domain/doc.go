// Package domain holds the daemon's shared domain types and their validation:
// the vocabulary every lane depends on. It is spine-owned and changes only
// through kind:contract work units. It is types and validation only, with no
// storage, no I/O, and no identifier generation; the daemon assigns ids and
// sequences and the store persists these shapes.
//
// Layout, by concept:
//
//   - enums.go        named-string enumerations and their valid() checks
//   - ids.go          identifier newtypes and Digest
//   - errors.go       sentinel validation errors (wrapped with %w)
//   - clone.go        clonePtr, the detached copy of an optional field
//   - transitions.go  the legal-successor checks for stored runs,
//     conversations, attention items and deliveries, devices, pairing codes,
//     and decision surfaces
//   - attention_item.go, attention_delivery.go, attention_conclusion.go
//     the attention model and how a closed item concluded (§4)
//   - decision_surface.go the daemon-owned decision surface an item presents
//     and its synchronized reference (§4)
//   - attention_item_view.go the first open of an item's decision surface,
//     the source of its unviewed mark
//   - card_facts.go   the typed facts an item's card shows: display names,
//     cost, failures, questions, publish blocks, diff stats, health
//     diagnostics, review disputes, and specification revisions
//   - recommendation.go recommendations and their provenance: daemon policy,
//     agent judgment, or project policy
//   - command.go, command_receipt.go
//     accepted client decisions on an item and operator command receipts (§4)
//   - comprehension.go the client capability contract and comprehension events
//   - agent_decision.go the decisions an agent hands back and the blocked outcome (§4)
//   - question_answer.go the options an owner's answer picks for those
//     decisions, and the answer text rendered from them
//   - scope_conflict.go a candidate whose required work extends past its
//     approved paths
//   - artifact.go     artifacts, provenance, and the evidence gate (§5.15)
//   - evidence_metadata.go daemon-validated facts about an evidence or claim
//     reference (§5.15)
//   - export_rejection.go the write-once record of a gauntlet rejection
//   - finding.go      raw findings and versioned classification (§5.12)
//   - finding_adjudication.go, finding_adjudication_binding.go
//     the adjudication artifact, its synchronized binding, and the offered
//     routes
//   - external_finding_disposition.go the outcome for one admitted external
//     finding: fixed, declined, or deferred
//   - native_review.go forge-hosted review signals and their bounds
//   - review.go       ReviewRecord, the authority record of one review pass (§7)
//   - review_admission.go the admission snapshot of a routed or shadow review
//   - review_progress.go review request records and progress vocabulary
//   - review_recovery.go, review_config_recovery.go
//     the bindings that name one parked review failure or configuration
//     failure for recovery
//   - review_diminishing.go, drift_audit.go
//     the diminishing-returns card facts and the drift audit that parks a run (§7)
//   - review_dispute.go, blocking_label.go dispute routes, per-finding
//     adjudication blocks, and the one rule for which findings wait for a
//     person, including an external reviewer's blocking label
//   - review_guide.go a ready item's reading order: the agent's stops and the
//     daemon-read excerpts, bound to the item's head and claim (§7)
//   - review_yield.go per-round diff metrics and yield history (§7)
//   - shadow_review.go, shadow_review_configuration.go
//     shadow review sources and their owner-approved configuration
//   - conversation.go conversations, messages, invocations (§5.14)
//   - device.go, pairing_code.go
//     paired devices, their credential verifiers, and pairing codes (§5.14)
//   - device_notification_preference.go a device's notifications switch (§4)
//   - policy.go       resolved policy with per-key provenance (§5.12)
//   - routing_policy.go routing policy revisions and their source (§5.4)
//   - workflow_policy.go the Workflow pane's gate and cap layers, their
//     revisions, and the overlay a new task resolves (§3.2)
//   - instance_settings.go, project_settings.go
//     the run settings an instance and each project store as section
//     revisions, and the fold that names a missing section
//   - recipe_binding.go the recipe a project with no project image binds,
//     which an admission pins and every proof binds by digest
//   - writer_class.go the classes a writer may run on, a task's requirement
//     that its writers run warded, and the resolver that picks a writer's class
//   - task_slot_verification.go a task's setting that sends its cordoned
//     candidates to the slot executor (#3628)
//   - uncordoned.go   the uncordoned classes the Simulator and desktop-control
//     settings map a cordoned writer to, and each class's ceiling (#3629)
//   - project_readiness.go the per-project checks the daemon evaluates
//     before unattended work, keyed by the settings revisions it ran under
//   - unattended.go   the unattended-operation state an operator moves
//   - update_drain.go the update drain that holds new launches for a restart
//   - restart_readiness.go what a restart waits on, by blocker kind
//   - execution_host.go the hosts that run cordoned launches: name, run
//     account, reach, and the conditions that close one (§5.7)
//   - host_loss.go    the binding of a declaration that a host is lost (#2167)
//   - control_plane.go the control plane's id and mode, and the enrolled
//     hosts that may hold its seat (§5.9)
//   - control_plane_seat.go the portable remote head (§5.10) and the gate
//     that decides from it whether this host holds the control plane's
//     seat, at which epoch, and what is durable (Tier A)
//   - workflow.go     resolved workflow-definition initiators (§5.12)
//   - run.go          run/stage/attempt and invocation identities (§5.3)
//   - observation.go  run observations: milestones, holds, invocation
//     liveness, and outcomes
//   - run_clocks.go   a run's elapsed and active time, derived from its
//     milestones at each read
//   - work_hours.go   how runs' time divides into classes over the days of
//     a period, derived at each read
//   - invocation_intent.go, remediation_intent.go, operator_feedback_intent.go
//     durable dispatch intents and the retained remediation and operator
//     feedback contracts
//   - operator_feedback_identity.go operator feedback invocation and
//     execution-failure card identities
//   - invocation_admission_facts.go the admitted facts read back for an
//     invocation and judging-role independence (§7)
//   - interpretation_failure.go why a completed invocation's output could not
//     be carried forward
//   - specification_identity.go, specification_source.go
//     specification run identities, the feedback, discussion, and approval
//     IDs derived for a specification, and what a specification assembles
//     its subject from
//   - stage_input.go  stage input snapshots and vendor instruction bindings
//   - production_attempt.go production acceptance attempts and their lineage
//   - prospective_merge_identity.go the merge a base-advance re-entry evaluates
//   - work_unit_rebase_proof.go the verdict on a head someone else pushed
//   - capability.go   runner capabilities and their persisted snapshot (§5.7)
//   - capability_manifest.go content-addressed execution environments an
//     operator may select (§5.7)
//   - conformance.go  runner backend isolation classes and the persisted
//     backend conformance record, a ceiling and never a grant
//   - agent_conformance.go what one adapter build's stage contract suite proved
//   - execution.go    the durable admission and export records (§5.3, §5.7)
//   - agent.go, agent_fragment.go, harness_effort.go
//     admitted agents, credential route fragments, and effort translation (§5.4)
//   - agent_selection.go the enrollment, model, and effort an agent stands for,
//     its digest, and the adapter a launch shape picks (§5.4)
//   - role.go         a role's launch shape, stage, and judgment sites
//   - launch.go       digest-addressed stage launch specs
//   - machine_capacity.go launch memory reservations and capacity holds
//   - cordoned_launch_hold.go the hosts a cordoned_launch_cap hold waits on
//     and what closes each
//   - cordoned_check.go a verification's admission to run its commands as
//     cordoned checks, and where each recorded command ran (#3627)
//   - wardless_admission.go wardless admission and its interim launch audit
//   - failure.go      the failure cause and disposition axes, and the pure disposition rule (§4)
//   - handoff_check_failure.go the ward check that refused a run, its
//     screened evidence, and the redaction tokens failure facts show
//   - alternate_agent_retry.go the rule an agent must meet to stand in for a
//     failed one, the offers a failure card makes, and the operator's retry
//     record (§4)
//   - task.go, task_lifecycle.go, task_timeline.go
//     task identity, its lifecycle log and display projection, and its
//     recorded event timeline
//   - task_submission.go, manual_submission.go
//     who submitted a task and manual intake bookkeeping
//   - task_attachment.go the operator-supplied files a submission carries (§5.15)
//   - task_cancellation.go stop-task requests, targets, and receipts
//   - operator_message.go an operator's message to a running cordoned writer
//     and how it settles (#3632)
//   - task_triage.go  the specifier triager's outcome (§5.13)
//   - intake_occurrence.go intake subject bindings and atomic admission
//   - task_line.go, task_line_change.go
//     the per-task agent choice, its line versions, and an operator's change (§5.4)
//   - auth_identity.go provider identities and the mutation lease (§5.4)
//   - client_enrollment.go, generation_integrity.go, codex_reenrollment_recovery.go
//     client enrollments and store generations, integrity marks, and Codex
//     re-enrollment recovery (§5.4)
//   - antigravity_call_approval.go the kinds of Antigravity call no person
//     starts and the standing approval an enrollment's sign-in gives them
//   - usage_pool.go, usage_observation.go, pool_usage_observation.go
//     provider quota pools, usage measurements, and collected pool readings
//   - discovered_model_catalog.go the models and efforts an enrollment's
//     harness reported it can run
//   - schedule.go     the durable scheduler's kinds, aggregate, and events (§5.16)
//   - work_unit.go    the §5.18 capture records: declarations, bindings, observed facts
//   - follow_up_filing.go, follow_up_filing_ledger.go
//     follow-up issue filing: its policy and bounds, and the create-attempt
//     ledger
//   - duplicate_search.go the duplicate search a follow-up filing must cite
//   - issue_comment.go, issue_comment_ledger.go
//     the issue comment a duplicate search's match proposes, and its
//     create-attempt ledger
//   - project.go      the project authority binding one repository
//   - project_image.go, admitted_image.go
//     project image toolchains and the admitted-image pointer (§5.7)
//   - image_upkeep.go, image_policy_adoption.go, rebuild_refusal.go
//     image upkeep refusals, image policy adoption, and rebuild refusal
//     clauses (§5.7)
//   - admitted_agent_base.go, agent_base_bump.go
//     the admitted agent base and its pointer, and the bump task's fixed
//     text and submission identity (§5.7)
//   - registry_set.go project registry sets and the egress profile key
//   - effect_proposal.go effect proposals: task proposals and image policy
//     adoption, and their gates
//   - trust_profile.go automation trust profile and workflow audit (§5.5)
//   - workflow_audit_evidence.go the canonical workflow-audit evidence body
//   - authorization.go candidate authorization and finding classes (§5.6, §5.8)
//   - readiness.go    readiness requirements, check proofs, and waivers
//   - handoff_check.go a publication's sealed handoff tip and merge proof
//   - required_check.go a ready item's reading of its pull request's
//     required check and the class of a failure
//   - required_check_failure.go the record of a published head's failed
//     required check that a check_failure successor answers, and its
//     screened log excerpts
//   - publication_authoring.go, publication_continuation.go, publication_successor.go
//     authored publication prose, publication re-evaluation, and successor
//     re-entry shapes
//   - closure_approval.go, source_issue_closure.go, closure_outcome.go
//     the source-issue-closure approval binding, its re-gate, and the pure
//     outcome matrix mapping a proposal and its approval to reference/hold/item (§5.13)
//   - backup.go       encrypted backup checkpoints and backup health (§5.10)
//
// See docs/plan.md §4 (the attention model), §5.3 (execution identities),
// §5.12 (findings and policy resolution), §5.14 (conversations and sync), and
// §5.15 (evidence and provenance).
//
// # Conventions
//
// These patterns are set here for every later lane to copy (recorded for spine
// review in the Wave 0 domain devlog entry):
//
//   - Enums are named string types with a valid() predicate and an AllX slice;
//     the zero value ("") is invalid by design and rejected by Validate.
//   - Invariants are enforced at the validation boundary, not by hiding fields:
//     types keep exported, json-tagged fields so encoding/json serializes them
//     for free (stored-body compatibility tests, store/api round-trips), and constructors plus
//     Validate reject illegal states.
//   - Fields that must never come from a caller (an artifact's publish_eligible,
//     a message's sequence, an item's derived timing) are omitted from the
//     input/request struct, so no input path can set them; they are computed or
//     daemon-assigned and exported only on the output type.
//   - Immutability is value semantics plus the absence of mutators; a correction
//     is a new value with an incremented version, never an in-place edit.
//   - A validity switch uses default; a switch that dispatches behaviour on an
//     enum omits default so the exhaustive linter forces new members to be
//     handled (see artifact.go).
//   - Changing what the decision surface derives from an item (a new Subject
//     field, PresentedArtifactDigests, or a surface field canonicalized in
//     CanonicalizeStoredRow) makes every stored surface whose derived value
//     changes disagree with its item, and the store then refuses that item on
//     read and write. Such a change ships with a data migration in the same
//     release that re-derives attention_decision_surfaces.
//
// # Forge Facts
//
// GitHub limits a label name to 50 characters. MaxFollowUpFilingLabelBytes
// holds that limit in bytes, which is never looser than the forge's own.
//
// GitHub limits a pull request body to 65,536 characters.
// MaxPublicationAuthoringBodyBytes caps the authored prose at 32 KiB, which
// leaves room under that limit for the publisher's own sections.
//
// # Failure Model
//
// A failed attempt is described on three separate axes. The terminal
// outcome, ExecutionOutcomeStatus, says how the attempt ended. The cause,
// FailureCause, says what went wrong and nothing about what to do next. The
// disposition, FailureDisposition, says what policy allows next; it is
// computed by DecideFailureDisposition from the cause plus recorded facts,
// never stored with the cause, and never inferred by a diagnostic model.
//
// # Cordoned Count
//
// DefaultCordonedCount counts a host's cordoned writers and self-checks
// together. The count can't see what each run's builds use, so the memory
// pressure hold, which reads the host itself, withholds new launches while
// the host's memory pressure isn't normal.
//
// # Agent Fragments
//
// Route and adapter fragments (plan §5.4) are operator-authored,
// content-addressed configuration in the control-plane tree; they carry
// authority, while identities, enrollments, generations, and admissions are
// facts and records. A fragment's name lives only in the tree's name-to-digest
// map, never in its digest, so the same content under two names is one
// fragment and a rename leaves it unchanged.
//
// # Harness Effort Tables
//
// The native effort tables in harness_effort.go follow the harness builds the
// agent images pin: CLAUDE_CODE_VERSION in images/agent-claude/Containerfile
// and CODEX_VERSION in images/agent-codex/Containerfile. Moving a pin to a
// build with a different value set changes its table in the same change. The
// pinned Codex build passes the value to the service unchecked, so a level the
// service refuses for a model fails that launch, not the table.
//
// # Rebuild Refusals
//
// RebuildRefusal names the clause of the policy-gated rebuild (plan §5.7)
// that kept a dependency change on the fail-loud path. It lives in domain so
// the image-upkeep refusal record can name its clauses; projectimage aliases
// it. A decision that holds carries no refusal. The clauses:
//
//   - undeclared_authority: an added or changed package resolves from a host
//     outside the project policy's declared registry set.
//   - unpinned_source: an added or changed package is not a registry tarball
//     pinned by an https URL and a sha512 integrity value (a link, a
//     workspace member, a VCS or file source, a bundled package, a missing
//     pin), or the change declares a dependency by anything but a registry
//     version, range, or tag. For a Go image: a module version go.mod
//     requires has no go.mod hash in go.sum.
//   - recipe_changed: the candidate changes the verification recipe its tree
//     declares.
//   - lockfile_inconsistent: the lockfile is not a readable npm v2 or v3
//     lockfile whose root agrees with package.json and that holds an entry
//     npm accepts for every dependency the change reaches.
//   - unsupported_npm_input: the candidate holds an npm input no project
//     image supports, or changes one a rebuild cannot bound (package.json's
//     overrides, workspaces, or packageManager).
//   - go_dependency_changed: the candidate holds a Go input no project image
//     supports (a vendor directory, a go.work, a replace with a filesystem
//     path), or a go.mod or go.sum no build reads: absent, not a regular
//     file, a go or toolchain directive the baked Go refuses, or a line not
//     of Go's own shape. Records written before Go module changes were
//     bounded also hold it for any go.mod or go.sum change.
//   - swift_dependency_changed: the candidate changes its Package.swift or
//     Package.resolved, holds a Swift input no project image supports (a
//     .swiftpm/configuration/mirrors.json, or a Package.resolved of version 1
//     or holding a pin that is not a remote revision), or holds a
//     Package.swift or Package.resolved no build reads. No rule bounds a
//     Swift dependency change, so any change refuses.
//   - no_registry_set: the run's policy declares no registry set, or a
//     malformed one.
//   - rebuild_not_configured: the gate holds but this daemon has no builder
//     inputs to rebuild with.
//   - build_or_proof_failed: the gate holds but the rebuilt image failed its
//     build-time proof (the networkless positive run or the masked-cache
//     probe), the builder refused the derived request, or the build did not
//     finish within the caller's bound.
//
// # Recommendations
//
// FindingAdjudicatorRecommendationReason names the outcome of accepting the
// adjudicator's per-finding routes, one sentence per finding in artifact
// order. The engine writes it into the source record and the store re-derives
// it from the same artifact entries, so it stays a pure function of them; the
// rationales and confidences stay in the bound adjudication artifact.
//
// RecommendationAuthority resolves current authoritative state without
// letting the item or source record choose it. Production registers no
// daemon-policy rules; tests and future producers supply them through this
// seam.
//
// # Registry Sets
//
// RegistrySet is the project policy's declared set of package-registry
// authorities (plan §5.4): the hosts the provider_registry profile exposes to
// the writer, and the hosts the policy-gated image rebuild reads whatever the
// writer's profile (plan §5.15). The set is control-plane policy, carried in
// the canonical form its content address covers. The host check is syntactic:
// whether a name is a registry the project's dependency manifests resolve
// against is the operator's reviewed decision, and the daemon refuses only
// what could never be one. The reserved suffixes are the IANA special-use
// names and the labels ICANN withholds because private networks use them, not
// every private convention: a name such as "nexus.lan" passes here, and
// whether it resolves to a public address is the egress proxy's check at
// connection time.
//
// # Remediation Dispatch
//
// RemediationInvocationID and RemediationStageID are the workflow-owned
// identities of one round's remediator. The engine mints them and read
// boundaries re-derive them, so they live in domain rather than in either
// package. DecodeRemediationInvocationIntent proves a dispatch payload's
// shape only; AuthenticateInvocationDispatchIntent binds it to an invocation,
// run, and stage.
//
// # Required Checks
//
// A failed required check's class decides Freeside's reaction: an
// infrastructure failure is rerun, up to MaxRequiredCheckReruns times on one
// head, a code failure is reworked, and any other failure waits on a person.
// Job names come from the repository's workflow files, so they are untrusted
// and screened before a card shows them.
//
// # Restart Readiness
//
// RestartBlockerKind names a kind of running work a daemon restart would cut
// short: an execution or review admission that still holds its slot, a
// running verification job, project image build, model-discovery or
// credential probe, a ward proof pass from before its first container until
// its last is gone, a publication in progress, or a held auth-store mutation
// lease such as an enrollment or token refresh. The readiness read counts
// each kind and never names the run or task behind a count. Ready needs a
// drain in force: with no drain, a launch can start the moment after the
// read, so an empty blocker list alone proves nothing.
//
// # Review Records
//
// ReviewRecord is the immutable authority record for one completed review
// pass (plan §7). Readiness consumes its exact base, head, configuration, and
// instruction binding; a native forge review is deliberately not
// representable as a satisfying record. Admission stays a pointer so a record
// encodes to the bytes it was stored with.
//
// ReviewDispositionRecord is append-only: a later round writes another record
// and never rewrites the finding or an earlier disposition. Store
// reconstruction binds a disposition to its finding and the review pass that
// produced it. A FindingDispositionSupersession likewise never rewrites the
// fixed disposition it names; the finding's effective latest disposition
// reads as declined from ReversingRound on. Its RemediationInvocationID is
// copied from the superseded disposition and binds the reversal to the change
// that made the fix. The record is a claim: store reconstruction re-proves
// the disposition, the audit, and the authority before any caller acts on it.
// An automatic reversal carries no stored command because its gate re-derives
// the authority from the audit, the run's policy, and the stored
// dispositions. Identifiers must be valid UTF-8 because marshaling rewrites
// invalid bytes to U+FFFD, so two records differing only in such bytes would
// share a stored body.
//
// ReviewFailure is the durable routing account for a pass that produced no
// ReviewRecord; a contradiction is recorded before the engine returns it
// loudly, so restart and audit keep the failed invocation. ReviewRetry
// records a pending same-invocation transient retry (issue #498) so a restart
// during the backoff reconstructs the remaining delay. At most one is live
// per run; a new round or invocation overwrites it and any superseding
// outcome clears it. The row is a delay claim, never authority: the deadline
// is derived as ObservedAt plus delay(Round), and the engine re-binds to the
// current candidate at the gate, so a decoded row can postpone a retry but
// never skip backoff, change the invocation, or advance the round.
//
// # Review Admissions
//
// ReviewAdmission is the admission snapshot of one routed or shadow review
// invocation (plan §5.4 step 5, §7). The daemon writes it once, before it
// asks the review source for the review, and every later pass over the
// invocation reuses it; a restart, a retry, or a lineup change never replaces
// it. It records a past selection: nothing resolves it against the current
// lineup. Equal compares encoded forms, so a field added to the snapshot or
// its binding is covered without a change there.
// ValidateReviewAdmissionDerivations re-runs the closure joins a review
// snapshot rests on, as ValidateAdmissionSelectionDerivations does for an
// execution admission; only the resolver calls it, before a snapshot is
// stored. Two joins of the execution check are left out as recorded gaps, not
// relaxations: launch capability coverage, because no review adapter declares
// the control forbidding auxiliary inference (#1980), and egress against the
// route's authorities, because an API-key review credential reaches an
// authority its route does not name until it is admitted as an enrollment
// (#1677).
//
// # Review Configuration Recovery
//
// A recovery binding identifies exactly one persisted configuration-class
// review failure and the trust context it was parked under. It carries no
// superseding profile digest: the adoption target is resolved at decision
// time as the repository's latest profile, because the approved revision can
// advance while the item is parked. A recovery transition is single-use for
// that row; reconstruction re-derives authority from the accepted signet
// command rather than the decoded transition, and re-gates
// SupersedingProfileDigest on every read: it must remain the repository's
// latest profile, differ from the superseded revision only in its review
// configuration digest, and approve the daemon's current configuration, so a
// decoded row can never carry a broader trust change.
//
// # Review Drift
//
// The store re-checks that a review_diminishing_returns item's cause matches
// its Reason and that its drift facts match the stored audit, so a client
// never has to trust the copy. All three drift verdicts are representable;
// which of them can park is the route gate's decision.
// SimplificationOnContinue is true only when the reversal list passed the
// route gate, which only an over_hardened verdict can.
//
// # Review Guides
//
// ReviewGuideClaimLabel lives in domain, not only in export, because
// AttentionItem.Validate has to find the guide's claim and domain does not
// import export. The guide caps bound what the agent can put on a ready card,
// so the item blob stays small enough to resend on every list and bootstrap
// read (plan §9). String caps count Unicode code points, as the schema's
// maxLength does; MaxReviewExcerptTextBytes counts UTF-8 bytes because it
// bounds daemon-read file text rather than agent prose. An excerpt the daemon
// could not read names why: no file at the path on its side, a range past the
// file's end, a file that is not text, or text over the byte cap.
//
// A guide's stops, captions, questions, and notes are the agent's claim,
// parsed from the agent_claims entry ClaimDigest names; each excerpt's Text
// is a daemon fact read from HeadSHA or its bound base. The agent-written
// file is the same shape without HeadSHA, ClaimDigest, and each excerpt's
// Text and UnresolvedReason (api/openapi.yaml, ReviewGuide). Questions and a
// notice's Trims are never nil on the wire, so an empty list has one
// encoding; the sync projection normalizes them.
//
// The importer trims an agent-written guide that breaks a cap rather than
// failing the run, and records each trim in a ReviewGuideNotice it derives
// (never agent- or client-supplied): it keeps the first stops, excerpts,
// questions, or lines, and cuts an over-long string to fit, ending in an
// ellipsis. A trim's indexes are 0-based into the stored guide, Found is what
// the agent wrote, and Limit what was kept. A guide over the importer's read
// bound cannot be decoded at all, so the item carries an omission instead.
//
// # Review Progress
//
// ReviewRequestRecord preserves the first request instant and exact candidate
// binding across retries and restarts; it is a fact, not launch authority.
// ReviewSubjectKind is derived from the dispatch intent kind of the
// invocation whose export produced the reviewed head, never from its
// identifier. A recovery binding is rendered on the AttentionItem so the
// operator decision binds the failure that was displayed, then revalidated
// against that immutable failure before a recovery transition is accepted;
// digest binding makes a transition single-use for that row, and
// reconstruction re-derives authority from the accepted signet command rather
// than the decoded transition.
//
// ReviewRoundDiffMetrics are engine facts, never model output. Cumulative
// compares the round's bound base with its candidate head; Round compares the
// previous round's head with this one's, and on the first round equals
// Cumulative. Whether the named commits are the round's real base and heads
// is the store's re-check against the review records. Finding identity in a
// yield history is evaluated against prior rounds in the same segment, while
// dispositions stay attributed to the round that produced the finding. A
// round's DiffMetrics and DriftVerdict are omitted, not null, when absent,
// because the store compares each stored history with its re-encoding byte
// for byte and a null would stop every older item from loading. A round shows
// a verdict only when the history also holds a later round, so a history
// through round N never depends on round N's audit, which is written after
// the review record and after an item may have snapshotted the history.
//
// # Roles
//
// RoleName.Sites returns the judgment site ids a wardless role answers, as
// internal/inference registers them; domain cannot import that package, so
// inference's tests hold the two lists together. A lineage relation is a
// recorded fact about a judging role's lineage group against a writing role's
// (plan §7, revision 65), never a gate.
//
// # Routing Policy
//
// A routing policy revision (plan §5.4, revisions 99, 103, and 107) is the
// standing rule for which usage pool a new task runs on, and so which
// enrollment takes it when the operator chose none for the role. The router
// ranks each role's candidate pools by the drain-first account, then the
// soonest known weekly reset, then the order, and a router-sourced line runs
// the role's lineup model and effort on the chosen enrollment (#2593). A role
// absent from the policy keeps lineup behaviour. A change is a new revision
// and a revision is never edited, so the revision a task line cites stays the
// rule that chose its enrollment. Revisions before enrollments (#2736) held
// agent names; a stored revision is never rewritten, so a decoded role may
// still hold that form, but a new revision orders enrollments only. Whether
// each enrollment exists and serves the role's lineup model and effort is the
// setter's check against the store and its tree. A later tree may change the
// model and effort, and an identity's pool can move, so the router reads the
// lineup and resolves pools at admission. Routing errors name a role or entry
// by position and never repeat the refused text, so a pasted credential never
// comes back.
//
// # Runs
//
// A run's Base is recorded once by the transaction that records its first
// admission and never changed after; before then a held run follows the
// project's observed tip. A run stored before #3203 has none even when
// admitted, and its next admission adopts the base of its earliest recorded
// admission. Stage.Name stays string-typed because persisted Phase 1A runs
// carry engine-internal names; new workflows use the StageName vocabulary.
// sameAttempt compares the purpose by value and every other field with ==, so
// a field added later is covered without a change.
//
// # Run Clocks
//
// RunClocksOf is the one definition of a run's clocks (issue #3236); the
// daemon derives them at each read and never stores them, and the app's run
// time strip applies the same rules (#3233):
//
//   - The run starts at its run_submitted milestone, or at its earliest
//     milestone when it has none.
//   - The run ends at its newest milestone once it is finished, by the rule
//     that sets its lifecycle (LifecycleOf on the settled conclusion), so a
//     timeline and its run never disagree. An unfinished run counts to the
//     read's instant, and never to before its newest milestone.
//   - An invocation works from invocation_started to its first later
//     execution_export_recorded, execution_outcome_recorded, or
//     terminal_recorded; a verification from verification_started to its
//     first later verification_passed or verification_failed (#3446). A span
//     with no ending of its own works until the next start of either kind, or
//     the run's end.
//   - Active time is the part of elapsed time in which at least one span
//     works; overlapping spans count once.
//   - A hold doesn't reduce active time: it records that the daemon refused
//     or put off the next step, and doesn't stop an invocation already
//     started (devlog/2026-11-16-1845-run-clock-definition.md).
//   - Totals are whole seconds, rounded down from exact instants; interval
//     instants stay exact.
//
// Later and earlier mean record order, which pairs each start with its own
// ending even when instants tie; a clock stepped back yields a zero-length
// span, never a backwards one. The work-hours division reads the same run
// bounds, so the two can't disagree.
//
// # Schedules
//
// The durable scheduler (plan §5.16, issue #442) runs every durable deferred
// check, such as PR watches, deadlines, and subject-bound polls, as a
// Schedule of a closed kind, fired as occurrences identified by (schedule_id,
// generation, nominal_fire_at). Domain owns the closed unions, the
// aggregate's validation, and the trusted event constructor; the scheduler
// owns fire-time validation and transactional consumption; the store persists
// the synced aggregate beside its internal timer and occurrence bookkeeping,
// which are not part of the Schedule shape. Firing never extends or preserves
// authority. Adding a schedule kind is a kind:contract change.
//
// The kinds: pr_checks_deadline fires when a ready_for_final_review item is
// still open at its deadline; review_wait_threshold fires when no concluding
// decision arrived in time; installation_poll is a recurring poll bound to a
// pending installation-or-expansion intent (§5.5, §10), expiring with the
// envelope, whose handler observes readiness only, since promotion stays an
// operator act; doctor, janitor, image upkeep, and agent-base bump are
// permanent trusted-config jobs, armed from configuration, never proposable,
// with no expiry, running in every operating mode so the doctor and janitor
// keep their §10 obligations in attended_dev. Every workload consumer admits
// both modes today, so the dispatch, not the values, is the contract; a
// consumer that narrows a kind's modes changes the switch and its mode-eligibility
// test together.
//
// An occurrence is durably redeliverable until its consumption and outcome
// commit in one transaction, and occurrences are daemon-internal bookkeeping,
// never synchronized client state. A consumption outcome is handled (the
// handler's outcome committed), condition_no_longer_applies (recorded proof),
// re_armed (the event was stale and the schedule re-armed under a corrected
// binding), coalesced (a later occurrence superseded it and carries the gap),
// stale_generation (the schedule re-armed while it was pending), or
// observe_failed (a transient observation failure; a recurring schedule
// retries at its next fire).
//
// # Scope Conflicts
//
// A ScopeConflict accompanies a completed candidate whose required work
// extends beyond its approved paths; it grants no permission to change them,
// and its reason stays an agent claim. The importer uses the same path
// matcher, which lives in domain because domain cannot import the importer.
// ScopeDecisionFacts records an accepted narrower scope, reconstructed from
// the accepted command, without claiming the omitted obligation is satisfied.
//
// # Shadow Review
//
// A shadow review is recorded but never routed, never satisfies the review
// requirement, and never advances review rounds (plan §5.3, §7). Its separate
// source vocabulary, record type, and persistence surface make it
// structurally ineligible for routed-review readiness, round derivation,
// adjudication, and remediation. A ShadowReviewRecord names its reviewer
// through Admission as a ReviewRecord does, kept as a pointer for the same
// byte-stable encoding. A classifier accuracy sample's four identity fields
// are join keys the store re-runs on reconstruction rather than trusting the
// decoded row.
//
// # Source Issue Closure
//
// No field of a closure proposal is authority: the store re-derives the
// closable source from current rows and re-gates every stored value through
// GateSourceIssueClosure. ClosableSource is computed from live rows and never
// taken from a proposal body. A recommended determination leaves IssueNumber
// zero because the client chose the issue and the daemon cannot re-derive it
// (#1417); the approval pins the proposal digest, so a later change to that
// number voids the approval. The repository id, not the name, is the
// identity, so a proposal made before a rename keeps the old name (#1537),
// and a cross-repository target yields no proposal (plan §5.13).
//
// # Specification Identifiers
//
// The specification lane's identifiers derive from one another: the
// specification run from the implementation run it precedes, and the stage
// and every invocation from the run. A revision's feedback artifact, an
// answered discussion's artifact, and an approval card carry fixed prefixes
// with no legacy spelling. Outbox and inbox idempotency keys, attention item
// subjects, backup manifests, and the revision gates embed these bytes, so
// every site that mints or parses one goes through the helpers in
// specification_identity.go instead of spelling a prefix. A daemon-owned
// discussion invocation stays outside the client-generated inv- namespace,
// even when a client picks a command ID that resembles a discussion identity.
//
// # Specification Sources
//
// SpecificationSource names what a start specification assembles its subject
// from: a pre-registered work-item artifact (the submit path) or an
// occurrence-bound issue subject (label intake). The union lets label intake
// name its subject without minting a placeholder artifact and without
// admitting observed issue content as authority. IssueSubjectRef carries no
// issue content: the issue's title and body enter specification only as
// specifier-fetched research (plan §5.12), and the forge's numeric repository
// identity keeps a transferred or reused name from redirecting the subject.
//
// # Stage Inputs
//
// A StageInputSnapshot is the admitted map from roles to content addresses
// that restart recovery replays; the content bytes live in the artifact
// store. ComputeID hashes that map, not the referenced bytes, which are
// verified against their digests when the snapshot is materialized. A stage
// attachment carries no client-claimed media type: the client's display hint
// stays on the task and never reaches an agent.
//
// # Tasks
//
// A Task is the durable identity of requested work across specification runs,
// campaigns, and implementation attempts. Its name is stored, never inferred
// from the newest run, and its Source is absent only for legacy or demo work
// without a recoverable intake reference. Its lifecycle is a read projection,
// not authority. LifecycleFacts is the append-only lifecycle log that WIP
// admission counts from; the store keeps it in a side table and loads it with
// the task, so a decoded body carries none. SubmittedIssue is descriptive and
// grants nothing; a task submitted before it existed has none and is never
// backfilled.
//
// # Task Attachments
//
// Task attachments are operator-supplied input a submission carries: files a
// client uploaded first by digest, each bound to a relative-path name. They
// are never evidence (plan §5.15): they are not artifacts, so nothing that
// lists artifacts sees them, and they grant nothing. A name later becomes a
// file path when an attachment is delivered to an agent, so the daemon's name
// rules are the defense, whatever a client checked first. The whole-name
// limit keeps a name of many short segments from filling a command body with
// a path that could never be written and that costs time to check on every
// read. The media type is the daemon's own, sniffed from the leading bytes by
// mapping net/http's signature table onto a closed set, so a change in that
// table can only move a blob between an image type and octet-stream. The
// client's claimed media type is a display hint only; its shape rule keeps it
// from carrying arbitrary text.
//
// # Task Cancellation
//
// A Stop's observed version is the public task projection version, the
// pre-write server revision. The cancellation target lists every run the task
// owns, reserved work and older children included, and is not a newest-run
// selector; its episode is zero for a task with no recorded start, and its
// digest pins the ordered membership, not mutable run status or task display
// fields. The receipt freezes the cancellation seen at acceptance, and sync
// carries later acknowledgements; replay never rewrites it. Its expected
// version may be any revision the client could have observed, so the store
// re-gates it against the persisted accepting revision (devlog 2026-09-21
// task-stop-live-revision). An acknowledgement is daemon-only evidence: a
// confirmed one asserts every owned execution is quiescent and launches are
// fenced, which the runtime may assert only after reconciling ownership after
// a restart; a failed one leaves the fence in force.
//
// # Task Lines
//
// A task line is the operator's choice of agent for one role in one task
// (plan §5.4, Admitted Agents). A change is a new version that names the one
// it supersedes, and a version is never edited, so the line an admission
// cites stays the choice that authorized that attempt. A line selects an
// agent only: the role's prompt stays the one its lineup line names. Lines
// check shape only; whether the enrollment exists and serves the model at
// that effort is admission's question, asked at the admitting revision. The
// store assigns a line's version and predecessor inside its write
// transaction, and its identity is a content address, so no input path can
// set them.
//
// Every source but the router and the triager is an authenticated operator
// action: submit_task is a paired client's command, cli_submit is freesided
// submit on the daemon host, proposal_start is the operator's Start decision
// on a task_proposal card, and cli_line_change and client_line_change change
// an existing task's line and cite a TaskLineChange as SetBy. The router
// chooses only among agents the committed lineup approved, at a task's first
// admission; the triager only the escalated counterpart the lineup names for
// the specifier, with SetBy the task's own id; an alternate-agent move cites
// its AlternateAgentRetry. Intake from an issue, a label, or repository
// content never sets a line, because choosing an agent chooses which
// credential runs (§5.8), so there is no intake source.
//
// The shadow reviewer and every wardless role stay on the lineup, because
// their comparisons key on the lineup line (§5.13) and a per-task agent would
// split them. A cleared line is absent from the API's TaskLine, because the
// synced task carries only each role's current line and a cleared role has
// none.
//
// A TaskLineChange stores the choice and the version it replaced, so
// admission can hold a line-change line to both; a row in task_lines alone
// proves nothing, because its id is an unkeyed hash of its own columns.
//
// # Task Submissions
//
// A TaskSubmission is the durable, write-once record of one accepted
// submit_task command (plan §5.11, §5.14), keyed by its client-generated
// CommandID: a retry under the same id returns the original record, a changed
// body under it is a conflict, and the id is unique across command kinds. It
// binds to no attention item; it names the task the command created or
// fetched by the project-scoped intake key and that task's specification run.
// Its Name is the task's stored name when the command committed, so a fetch
// reports the name the first submission won. The committed result revision is
// the store's as_of_revision, not part of the body. A daemon-origin
// submission is project-image upkeep's maintenance task for a repair-class
// refusal or the agent-base bump task (plan §5.7); its command ID's namespace
// names which, and the store re-checks the source that kind names. Keying an
// upkeep submission on its refusal record makes a second submission for the
// same refusal converge on the first. TaskLines are the record admission
// holds a submit_task line to (plan §5.4).
//
// # Task Timeline
//
// A task event names a recorded daemon fact, never inferred task history. A
// task line event is task-scoped and names no run. Every event that names a
// pull request carries it twice: PRNumber, for clients built before the
// reference existed, and PRReference, whose repository lets a client link it.
// The timeline is a projection, never stored, so a task line event renders
// its provenance in the client wire form. A triage event's reason is advisory
// and for display only.
//
// # Specifier Triage
//
// A TaskTriage is a task's one triage record (plan §5.13). A failure or skip
// escalates, so it never quietly puts a complex specification on the smaller
// model. The record is Tier B state: it decodes with plain validation and
// grants nothing by itself. The Tier A gate is admission's anchor of a
// triage-sourced task line, which re-reads this record and the current lineup
// rather than trusting the line.
//
// # Transitions
//
// Transition validators answer a different question than the field-level
// Validate methods: not whether a value is well-formed but whether it is a
// legal successor to what is already stored. They hold the immutability and
// forward-only rules a persisted aggregate obeys between its stored version
// and an update (plan §5.3, §5.14, §4), so every writer reuses one
// definition. Each first refuses a change of identity, so a caller that does
// not fetch the old version by key cannot pass a different aggregate as a
// successor. Each failure wraps one of two classes, so a caller maps it onto
// its own boundary errors without string matching:
//
//   - ErrImmutableTransition: identity, another fixed field, recorded
//     history, or a terminal lifecycle outcome would change.
//   - ErrStaleTransition: an update fails to advance a version or lifecycle.
//
// A byte-identical replay is the caller's concern: a caller that converges
// identical writes short-circuits before calling a validator, because an
// unchanged update does not advance a version. An attention item's timing is
// delivery telemetry, not part of what the operator decides on, so it is the
// one body change that keeps item_version: engine, store, and signet records
// bind work to an item's exact version, and a notification delivered or
// opened in between must not unbind them.
//
// # Unattended Operation
//
// The unattended stop/resume log is append-only and its latest row wins, so a
// stop surviving a restart is structural rather than a recovery step. Each
// row is bound to the accepted command that carried the decision, because the
// immutable command is the independently trusted authority a reconstruction
// re-derives the state from; no non-command writer exists, and an unbacked
// row is a forgery surface. The gate's verdict is data: what closes it, not
// only whether it is closed, so a client words an operator's stop differently
// from a finding the daemon raised. A blocking item whose supersession
// condition cannot be evaluated at all still blocks, without claiming the
// diagnostic stands.
//
// An update drain holds new launches so an update can wait for running work
// instead of canceling it. It is not an unattended-operation state: that log
// is latest-row-wins and command-backed, so a drain row there would lift an
// operator stop, and a new build lifts a drain with no command at all. A
// drain row records the digest of the daemon executable that wrote it,
// because the installer stamps no version into the binary.
//
// # Usage Observations
//
// Usage observations are append-only, numbers-only telemetry: they describe
// what a route reported after an invocation and never authorize admission,
// quota, or budget decisions. Measurement kinds keep plan §8's deliberately
// distinct resource measures apart. A partial-transcript observation is a
// lower bound read from a transcript with no terminal result, because the
// invocation was killed or lost: a message still streaming when the
// transcript stops is missing, and it carries reported_usage tokens only,
// since assistant messages report no cost. The source value, not the metric
// name, marks it partial (devlog/2026-11-20-1017-partial-usage-source.md).
// Coverage is derived at read time and never stored.
//
// # Usage Pools
//
// A usage pool is the provider quota pool execution limits count against
// (plan §5.4). The provider enforces quota and rate limits on the pool, not
// on one credential, so two identities on one pool share one limit. Each
// daemon instance counts only its own slots, so instances that draw on one
// pool split its limit between them. A judgment call past MaxCallsPerSite
// waits its turn instead of falling back, and calls hold no execution slot.
//
// # Work Hours
//
// Work hours divide each run's elapsed time (RunClocksOf's: from start to
// end, or to the read instant while unfinished) over the calendar days of a
// period, at most a quarter so the response stays small. Every instant goes
// to the first class that applies, and the run time strips (#3237) apply the
// same classes in the same order, so a day's bar and a run's strip agree:
//
//   - Agent working: inside one of the run's active intervals. Verification
//     is working time once its run records verification_started.
//   - Waiting on you: an attention item naming the run is open, from its
//     created_at to its conclusion's concluded_at, or its decided_at with no
//     conclusion, or the run's end while open. An item with no created_at, or
//     closed with neither instant, adds nothing.
//   - Held: inside one of the run's hold spans, keeping the hold's reason;
//     where two holds overlap, the one first observed later wins, and of two
//     observed at once the later span.
//   - Other: what remains, such as queueing before admission and publication.
//
// Every span is cut to the elapsed time. A day runs from the start of its
// date in the period's time zone to the next, so it is 23 or 25 hours across
// a clock change; the daemon's own zone never applies. Held time before the
// daemon began recording hold history reads as other, and a nonzero
// skipped-run count means a run's record failed the read's integrity check
// and the figures are incomplete.
//
// # Work Units
//
// Work-unit capture records (plan §5.18) are the explicit declarations and
// first-party observations the frontier projection will derive from. Nothing
// computes over them yet, but they are the authority later derivation stands
// on, so every shape validates like a contract type and the store re-gates it
// at reconstruction. Every field is an explicit declaration or a daemon or
// forge fact; no inferred parallelism, guessed scope, or heuristic completion
// is representable. A declaration with no paths declared no scope, which the
// projection treats as unknown, never as unrestricted. CanonicalDeclaredPaths
// is the one definition intake and the store's re-gate share, so the recorded
// scope never drifts from the boundary the runner enforces.
//
// A ReadyItemPRBinding exists for every published ready item, so
// active-resource reconciliation resumes from durable state after a restart
// without deriving coordinates from presentation text. A cycle that re-earns
// readiness in place published nothing of its own: its binding names the
// re-entry authority as its publication and inherits every other coordinate
// from the last ancestor that published, so its producing invocation may not
// have produced its head. A HeldItemPRBinding covers a publish_blocked item
// whose run already published, so a held pull request cannot merge or close
// unobserved; it is a distinct type with its own table because a ready
// binding means "this ready item published", and a hold and the ready item
// that replaces it belong to one publication.
//
// A WorkUnitRebaseProof is the write-once verdict on whether a head someone
// else pushed is the reviewed candidate rebased onto the reviewed base: the
// head descends from the reviewed base, every reviewed commit reappears in
// order with the same patch, contents, and message, no merge commit is added,
// and the tree is the prospective merge the review covered. A proven row only
// moves the head the completion evaluator compares to; it re-earns no
// readiness and admits no remediation, and the store honors it only while its
// reviewed pair is the latest review's and its reviewed head is still the
// published head. A refused row records why, so a merge of that head
// forecloses the unit. Its detail can quote a commit subject anyone with push
// access can write, so it is cut before it is stored.
//
// # Workflow Audit Evidence
//
// A workflow audit's evidence body is bounded, and the live audit fails
// closed rather than persisting an unbounded repository body. The body can
// hold complete workflow and local action files, so ordinary formatting
// redacts it and JSON reveals it only in the deliberate review projection.
// The audit's persisted facts body leaves the evidence out, so retention can
// delete evidence independently of the append-only audit ledger.
//
// # Workflow Policy
//
// A workflow policy key is a resolved-policy key the Workflow settings pane
// exposes (plan §3.2). The operator sets each at two layers, general and per
// project, and a task resolves it project over general over the key's
// default, never from the manual submission config file. Its readers (the
// closure gate in engine and publish, the caps in publish) keep their own
// copies of the names and read the run's stored policy. A gate defaults to
// off, so the autonomous path is the unmarked state, and the caps' defaults
// match the follow-up filer's own. Revisions number every layer's changes
// from 1 and are never edited, so a resolved key's provenance digest names
// the change it came from, and a client's expected revision names the whole
// state it saw.
package domain
