import Foundation

/// Deterministic, schema-valid attention items: one per Phase 1 attention
/// type, with `requested_decision` transcribed from plan §4's per-type
/// action table. Built in Swift from the generated schema types (no JSON
/// resources or decode step), so a schema change breaks these at compile
/// time.
public enum AttentionFixtures {
    /// A daemon-authored stop with the recovery guidance supplied on its card.
    public static func durableStop() -> Components.Schemas.AttentionItem {
        var item = fixture(type: .system_health).item
        item.id = "system-health-daemon-stop-1"
        item.reason =
            "The daemon stopped unattended operation after a health failure requiring a durable stop: janitor failed. "
            + "Acknowledge and Run Doctor leave unattended admission closed. "
            + "Restart the daemon, then choose Resume Unattended on each durable-stop item to reopen admission. "
            + "A restart alone does not reopen it."
        item.requested_decision = [.acknowledge, .run_doctor]
        item.health_diagnostic = .init(
            value1: .init(code: "daemon_durable_stop", impairs: .unattended_admission))
        item.posture = .init(value1: .blocking)
        return item
    }

    /// The recipe digest every fixture's evidence is produced under;
    /// MockServer's default approved set contains exactly this digest.
    public static let approvedRecipeDigest = "sha256:recipe-approved"

    /// A fixed creation instant shared by the seeded inbox so screenshots and
    /// cache tests never depend on the host clock.
    public static let createdInstant = Date(timeIntervalSince1970: 1_767_323_045)

    /// The Phase 1 attention types an item can be open as, in the schema's
    /// enum order. `blocked` is retired (plan revision 84) and is not one:
    /// the daemon raises none and refuses an open one.
    public static let phase1Types: [Components.Schemas.AttentionType] = [
        .spec_approval,
        .execution_failure,
        .agent_question,
        .review_diminishing_returns,
        .review_dispute,
        .review_contradiction,
        .review_configuration,
        .finding_adjudication,
        .ready_for_final_review,
        .publish_blocked,
        .task_proposal,
        .effect_proposal,
        .system_health,
    ]

    /// Every attention type the daemon can send, `blocked` included, in the
    /// schema's enum order: the generated cases without `unknown`, the member
    /// the app decodes a type it doesn't know as. A fixture exists for each.
    public static let fixtureTypes = Components.Schemas.AttentionType.allCases.filter { $0 != .unknown }

    /// An open item of a type a newer daemon added, as this build decodes it:
    /// its type reads `unknown`, and it keeps the daemon's reason and the
    /// action the daemon offers.
    public static func newerTypeFixture() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .review_contradiction)
        snapshot.item._type = .unknown
        snapshot.item.id = "item-newer-type"
        snapshot.item.reason = "The release window closes before this change can land."
        return snapshot
    }

    /// Plan §4's per-type action sets (docs/plan.md §4 "Actions"; approve
    /// is not universal), matching signet's authoritative
    /// allowedActionsByType policy. The retired `blocked` type keeps its
    /// entry for the closed items stored before its retirement: the policy
    /// pins it to no actions, and the schema permits the empty set (#96).
    public static let phase1ActionSets: [Components.Schemas.AttentionType: [Components.Schemas.Action]] = [
        .spec_approval: [.approve, .request_changes, .discuss, .stop],
        .execution_failure: [.retry, .retry_with_capabilities, .retry_with_alternate_agent, .discuss, .stop],
        .agent_question: [.answer_and_retry, .answer_without_retry, .stop],
        .review_diminishing_returns: [
            .finish_now, .apply_then_finish, .continue_under_policy, .convert_to_policy,
        ],
        .review_dispute: [.approve, .discuss, .stop, .adjudicate_findings],
        .review_contradiction: [.recover_review],
        .review_configuration: [.adopt_review_configuration, .discuss, .stop],
        .finding_adjudication: [
            .accept_recommended_route, .choose_alternative_route, .discuss, .stop,
        ],
        .ready_for_final_review: [.open_pr, .return_to_agent, .mark_seen, .dismiss, .stop],
        // open_pr is conditional: signet accepts it on a hold only when the
        // item carries its pull request reference.
        .publish_blocked: [
            .rerun_trust_evaluation, .inspect_trust_failure, .open_pr, .stop,
        ],
        .task_proposal: [.start, .start_with_changes, .decline, .snooze],
        .effect_proposal: [.approve, .approve_with_changes, .decline, .snooze],
        // declare_host_lost is conditional: signet accepts it only on an item
        // that carries its host_loss_binding.
        .system_health: [
            .acknowledge, .run_doctor, .stop_unattended, .resume_unattended,
            .resolve_reenrollment, .declare_host_lost,
        ],
        .blocked: [],
    ]

    /// Every Phase 1 action, in the schema's enum order: the Swift analogue of
    /// Go's `domain.AllActions`, hand-authored like `phase1Types` rather than
    /// derived. The cross-language policy-parity suite enumerates each type's
    /// *disallowed* complement against this list, so a daemon that reassigned an
    /// action would surface; `FixtureTests` guards it against the union of
    /// `phase1ActionSets` so it cannot silently omit a member.
    public static let phase1Actions: [Components.Schemas.Action] = [
        .approve, .request_changes, .discuss, .stop,
        .finish_now, .apply_then_finish, .continue_under_policy, .convert_to_policy,
        .retry, .retry_with_capabilities, .retry_with_alternate_agent,
        .answer_and_retry, .answer_without_retry,
        .rerun_trust_evaluation, .inspect_trust_failure,
        .open_pr, .return_to_agent, .mark_seen, .dismiss,
        .start, .start_with_changes, .approve_with_changes, .decline, .snooze,
        .acknowledge, .run_doctor, .stop_unattended,
        .resume_unattended, .recover_review, .adopt_review_configuration,
        .resolve_reenrollment, .declare_host_lost,
        .accept_recommended_route, .choose_alternative_route, .adjudicate_findings,
    ]

    /// The default mock inbox: one open item per Phase 1 type, an open
    /// blocking system health finding beside that type's advisory one, then
    /// the closed cards (`closedInbox()`). The blocking finding stops the
    /// mock's unattended admission, as the seeded development daemon's
    /// does, so the System Health pane and the stopped indicator both have
    /// something to show.
    public static func defaultInbox() -> [Components.Schemas.AttentionItemSnapshot] {
        phase1Types.map { type in
            var snapshot = fixture(type: type)
            // A mixed inbox (#2930): these open items' cards were already
            // opened on some device, so they render without the unviewed mark.
            if viewedTypes.contains(type) {
                snapshot.item.surface_first_opened_at = createdInstant.addingTimeInterval(600)
            }
            return snapshot
        } + [blockingSystemHealth()] + closedInbox()
    }

    /// The open default-inbox types served as already viewed.
    public static let viewedTypes: Set<Components.Schemas.AttentionType> = [
        .execution_failure, .publish_blocked,
    ]

    /// The durable stop as an open blocking finding, created before the
    /// advisory one, so the System Health pane's posture-first order is the
    /// one that puts it first.
    public static func blockingSystemHealth() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .system_health)
        snapshot.item = durableStop()
        snapshot.item.id = "item-system_health-blocking"
        snapshot.item.created_at = createdInstant.addingTimeInterval(-1800)
        // The default finding is a Codex re-enrollment; a durable stop
        // binds no enrollment.
        snapshot.item.codex_reenrollment_recovery_binding = nil
        return snapshot
    }

    /// Held work (#3026): the advisory notice the daemon raises when a run
    /// has waited 15 minutes on a task line admission refused. Its subject
    /// is the run's task, here the demo specification task, and its reason
    /// is `HeldWorkNoticeItem`'s wording with an unserved-model refusal.
    public static func heldWorkSystemHealth() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .system_health)
        let taskID = "task-run-freeside-specification"
        snapshot.item.id = "held-work-run-freeside-specification-1767321245"
        snapshot.item.project_id = "freeside"
        snapshot.item.subject = .task(
            .init(subject_type: .task, subject_id: taskID, run_id: nil, task_id: taskID))
        snapshot.item.display_names = .init(
            value1: .init(
                project: .init(text: "freeside", source: .name), task: RunFixtures.specificationTaskName))
        snapshot.item.reason =
            "Run run-freeside-specification has been held since 2026-01-02T02:34:05Z "
            + "with hold reason admission_policy_refused. "
            + "When this notice was raised, admission check agent_resolution refused agent claude-a/claude_code "
            + "because enrollment claude-a/claude_code does not serve its model. "
            + "Freeside keeps retrying it. "
            + "This notice resolves itself when the hold clears, its cause changes, or the task is stopped."
        snapshot.item.requested_decision = [.acknowledge]
        snapshot.item.health_diagnostic = .init(
            value1: .init(code: "work_held", impairs: .unattended_admission))
        snapshot.item.posture = .init(value1: .advisory)
        snapshot.item.codex_reenrollment_recovery_binding = nil
        snapshot.item.created_at = createdInstant.addingTimeInterval(-900)
        return snapshot
    }

    /// One closed card per way an item concludes (#2097): an operator's
    /// decision with routes, an expiry, a supersession with its successor,
    /// and the daemon's own resolution.
    public static func closedInbox() -> [Components.Schemas.AttentionItemSnapshot] {
        [decidedReviewDispute(), expiredPublishBlocked(), supersededEffectProposal(), resolvedSystemHealth()]
    }

    /// The routed dispute decided from the other paired device: one finding
    /// remediated, one deferred.
    public static func decidedReviewDispute() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = routedReviewDispute()
        // The previous round's dispute: a routed dispute's id names its
        // run and round.
        snapshot.item.review_dispute?.value1.round = 1
        // A closed card leads with what happened, so its reason reads as
        // the history it is rather than the open card's instruction.
        snapshot.item.reason =
            "The reviewer's findings were disputed; the run was held until the dispute was adjudicated."
        return closedByDecision(
            snapshot, id: "production-review-run-review_dispute-1", status: .resolved, after: 1800,
            commandID: "cmd-adjudicate-decided", action: .adjudicate_findings,
            deviceID: DeviceFixtures.otherDeviceID, deviceName: "Ben's iPhone",
            routes: [
                .init(finding_id: "finding-1", route: .remediate),
                .init(finding_id: "finding-2", route: ._defer),
            ])
    }

    /// A publication hold that expired when its task's workflow closed.
    public static func expiredPublishBlocked() -> Components.Schemas.AttentionItemSnapshot {
        closedByDaemon(
            fixture(type: .publish_blocked), id: "item-publish_blocked-expired", cause: .expired, after: 5400,
            reason: "Expired when the task's workflow was closed. The operator stopped the task.")
    }

    /// An effect proposal the daemon replaced with the default open one.
    public static func supersededEffectProposal() -> Components.Schemas.AttentionItemSnapshot {
        closedByDaemon(
            fixture(type: .effect_proposal), id: "item-effect_proposal-superseded", cause: .superseded,
            after: 2400, reason: "Superseded by a proposal for the newer prospective merge.",
            successor: fixture(type: .effect_proposal).item.id)
    }

    /// A health notice the daemon resolved when its condition cleared.
    public static func resolvedSystemHealth() -> Components.Schemas.AttentionItemSnapshot {
        closedByDaemon(
            fixture(type: .system_health), id: "item-system_health-resolved", cause: .resolved_by_daemon,
            after: 3600, reason: "Resolved when an execution driver was configured.")
    }

    /// The strip run's two cards (#3233): the agent's question, answered
    /// 59 minutes after it stopped, and the final review, open since the
    /// second attempt exported.
    public static func timeStripItems() -> [Components.Schemas.AttentionItemSnapshot] {
        let runID = RunFixtures.timeStripRunID
        let subject = Components.Schemas.Subject.run(
            .init(subject_type: .run, subject_id: runID, run_id: runID, task_id: "task-\(runID)"))
        var question = fixture(type: .agent_question)
        question.item.id = "item-time-strip-question"
        question.item.subject = subject
        question.item.created_at = RunFixtures.timeStripInstant(minute: 41)
        let answeredAt = RunFixtures.timeStripInstant(minute: 100)
        question.item.status = .resolved
        question.item.item_version += 1
        question.item.decided_at = answeredAt
        question.item.conclusion = .init(
            value1: .init(
                cause: .decision, concluded_at: answeredAt, reason: "", successor_item_id: nil,
                decision: .init(
                    value1: .init(
                        command_id: "cmd-time-strip-answer", action: .answer_and_retry,
                        device_id: DeviceFixtures.otherDeviceID, device_display_name: "Ben's iPhone",
                        finding_routes: nil, answer_route: nil))))
        var review = fixture(type: .ready_for_final_review)
        review.item.id = "item-time-strip-review"
        review.item.subject = subject
        review.item.created_at = RunFixtures.timeStripInstant(minute: 175)
        return [question, review]
    }

    /// The task strip's two cards (#3234): the first attempt's question,
    /// answered 31 minutes after it stopped, and the retry's final review,
    /// open since two minutes after its export.
    public static func taskStripItems() -> [Components.Schemas.AttentionItemSnapshot] {
        func subject(_ runID: String) -> Components.Schemas.Subject {
            .run(
                .init(
                    subject_type: .run, subject_id: runID, run_id: runID,
                    task_id: "task-\(RunFixtures.taskStripCampaignID)"))
        }
        var question = fixture(type: .agent_question)
        question.item.id = "item-task-strip-question"
        question.item.subject = subject(RunFixtures.taskStripFirstRunID)
        question.item.created_at = RunFixtures.taskStripInstant(minute: 70)
        let answeredAt = RunFixtures.taskStripInstant(minute: 101)
        question.item.status = .resolved
        question.item.item_version += 1
        question.item.decided_at = answeredAt
        question.item.conclusion = .init(
            value1: .init(
                cause: .decision, concluded_at: answeredAt, reason: "", successor_item_id: nil,
                decision: .init(
                    value1: .init(
                        command_id: "cmd-task-strip-answer", action: .answer_and_retry,
                        device_id: DeviceFixtures.otherDeviceID, device_display_name: "Ben's iPhone",
                        finding_routes: nil, answer_route: nil))))
        var review = fixture(type: .ready_for_final_review)
        review.item.id = "item-task-strip-review"
        review.item.subject = subject(RunFixtures.taskStripRetryRunID)
        review.item.created_at = RunFixtures.taskStripInstant(minute: 264)
        return [question, review]
    }

    /// `snapshot` as the daemon closes it for `cause`, `offset` seconds
    /// after the fixtures' creation instant: the status the cause names,
    /// the next item version, and a conclusion with `reason` and the
    /// successor. A decision is not a daemon cause (`closedByDecision`).
    public static func closedByDaemon(
        _ snapshot: Components.Schemas.AttentionItemSnapshot, id: String,
        cause: Components.Schemas.ConclusionCause, after offset: TimeInterval, reason: String,
        successor: String? = nil
    ) -> Components.Schemas.AttentionItemSnapshot {
        var closed = snapshot
        switch cause {
        case .expired: closed.item.status = .expired
        case .superseded: closed.item.status = .superseded
        case .resolved_by_daemon: closed.item.status = .resolved
        case .decision: preconditionFailure("a decision closes through closedByDecision")
        case .unknown: preconditionFailure("the daemon never closes an item with an unknown cause")
        }
        closed.item.id = id
        closed.item.item_version += 1
        closed.item.conclusion = MockServer.daemonConclusion(
            cause, at: createdInstant.addingTimeInterval(offset), reason: reason, successor: successor)
        return closed
    }

    /// `snapshot` closed to `status` by an accepted command `offset`
    /// seconds after the fixtures' creation instant: decided_at and the
    /// decision conclusion carry the same instant, as the daemon stamps them.
    public static func closedByDecision(
        _ snapshot: Components.Schemas.AttentionItemSnapshot, id: String,
        status: Components.Schemas.ItemStatus, after offset: TimeInterval, commandID: String,
        action: Components.Schemas.Action, deviceID: String, deviceName: String,
        routes: [Components.Schemas.AlternativeChoice]? = nil
    ) -> Components.Schemas.AttentionItemSnapshot {
        var closed = snapshot
        let decidedAt = createdInstant.addingTimeInterval(offset)
        closed.item.id = id
        closed.item.status = status
        closed.item.item_version += 1
        closed.item.decided_at = decidedAt
        closed.item.conclusion = .init(
            value1: .init(
                cause: .decision, concluded_at: decidedAt, reason: "", successor_item_id: nil,
                decision: .init(
                    value1: .init(
                        command_id: commandID, action: action, device_id: deviceID,
                        device_display_name: deviceName, finding_routes: routes, answer_route: nil))))
        return closed
    }

    public static func routedReviewDispute() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .review_dispute)
        snapshot.item.id = "production-review-run-review_dispute-2"
        snapshot.item.reason = "Choose a route for each disputed finding to continue the review."
        snapshot.item.agent_claims = []
        snapshot.item.artifact_digests = Array(Set(snapshot.item.evidence_snapshot.map(\.digest))).sorted()
        snapshot.item.requested_decision = [.adjudicate_findings, .discuss, .stop]
        snapshot.item.review_dispute?.value1.findings = [
            .init(
                finding_id: "finding-1", message: "A retry can apply the same update twice.",
                location: .init(value1: .init(path: "daemon/update.go", start_line: 42, end_line: 45)),
                severity: .P1, external: .init(reviewer_login: "reviewer", thread_id: "review-thread-1"),
                offered_routes: [.remediate, .decline, ._defer],
                adjudication: .init(
                    lean: .init(value1: .remediate), confidence: .medium,
                    rationale: "The retry path re-sends the update without the idempotency key the first attempt used.",
                    below_threshold: true)),
            .init(
                finding_id: "finding-2", message: "Document how operators recover interrupted updates.",
                location: nil, severity: .P2, external: nil, offered_routes: [.decline, ._defer],
                adjudication: .init(
                    lean: nil, confidence: .low,
                    rationale: "The spec does not say whether recovery steps belong in this change.",
                    below_threshold: true)),
        ]
        return snapshot
    }

    /// The routed dispute with one finding whose message carries Markdown
    /// as a reviewer writes it: a short first sentence, a code span, and a
    /// list (#2060).
    public static func markdownReviewDispute() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = routedReviewDispute()
        snapshot.item.review_dispute?.value1.findings?.removeLast()
        snapshot.item.review_dispute?.value1.findings?[0].message =
            "A retry can apply the same update twice. `applyUpdate` checks the version before "
            + "the write commits, so a resend passes the check:\n\n"
            + "- the first attempt commits and its response is lost\n"
            + "- the resend still sees the old version and commits again"
        return snapshot
    }

    /// The routed dispute as the per-finding path raises it (#3436): every
    /// finding of the round, with one external finding the adjudicator
    /// already declined. That row carries its settled route, which Apply
    /// keeps unless the operator picks another.
    public static func settledReviewDispute() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = routedReviewDispute()
        snapshot.item.reason =
            "Adjudication requires a second decision. Choose a route for each finding that waits for you (2). "
            + "The other findings (1) already have a route; keep it or change it. Nothing is recorded or "
            + "replied on GitHub until you apply, and remediation waits until then."
        snapshot.item.review_dispute?.value1.finding_ids.append("finding-3")
        snapshot.item.review_dispute?.value1.findings?.append(
            .init(
                finding_id: "finding-3", message: "Rename `applyUpdate` to `commitUpdate`.",
                location: .init(value1: .init(path: "daemon/update.go", start_line: 30, end_line: 30)),
                severity: .P3, external: .init(reviewer_login: "reviewer", thread_id: "review-thread-3"),
                offered_routes: [.remediate, .decline, ._defer],
                adjudication: .init(
                    lean: .init(value1: .decline), confidence: .high,
                    rationale: "The name matches the package's other update helpers; the rename is a style preference.",
                    below_threshold: false),
                settled_route: .init(value1: .decline)))
        return snapshot
    }

    public static func subsetReviewDispute() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = routedReviewDispute()
        snapshot.item.review_dispute?.value1.findings?.removeLast()
        return snapshot
    }

    /// A published handoff deliberately joined to the sample task's current
    /// run. The general inbox fixtures have independent subject identities.
    public static func publishedTaskReady(degraded: Bool = false) -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = degraded ? degradedReady() : fixture(type: .ready_for_final_review)
        snapshot.item.project_id = "freeside"
        snapshot.item.subject = .run(
            .init(
                subject_type: .run, subject_id: RunFixtures.readyRunID,
                run_id: RunFixtures.readyRunID, task_id: "task-campaign-freeside-ready"))
        return snapshot
    }

    /// A ready item carrying a two-stop review guide: one excerpt the daemon
    /// read on head and one it could not read on base. The guide's reserved
    /// claim is head-bound application/json without inline text, as import
    /// leaves it. Mirrors the daemon's attention_item_ready_review_guide
    /// golden; the default ready fixture keeps review_guide null.
    public static func readyWithReviewGuide() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .ready_for_final_review)
        snapshot.item.id = "item-ready-review-guide"
        let head = snapshot.item.pr_head_sha
        let digest = "sha256:review-guide"
        var claim = agentClaim(
            label: "freeside.review-guide",
            artifactID: "art-review-guide",
            digest: digest,
            provenance: .head_bound(
                .init(
                    producer_class: .agent,
                    producer_invocation_id: "inv-agent-ready_for_final_review",
                    head_binding: .head_bound,
                    source_head_sha: head,
                    verification_recipe_digest: nil,
                    sensitivity_class: .normal
                )))
        claim.metadata.media_type = .application_sol_json
        snapshot.item.agent_claims.append(claim)
        snapshot.item.artifact_digests = Array(Set(snapshot.item.artifact_digests + [digest])).sorted()
        snapshot.item.review_guide = .init(
            value1: .init(
                head_sha: head,
                claim_digest: digest,
                stops: [
                    .init(
                        title: "Start with the guide's validation",
                        // Backticks pin verbatim drawing: Markdown would set a code span.
                        summary: "`Validate` enforces every cap the schema cannot express.",
                        attention: .contract,
                        excerpts: [
                            .init(
                                path: "daemon/internal/domain/review_guide.go", side: .head,
                                start_line: 10, end_line: 11, caption: "The head check comes first.",
                                text: "func (g ReviewGuide) Validate() error {\n\tif g.HeadSHA == \"\" {\n",
                                unresolved_reason: nil)
                        ]),
                    .init(
                        title: "The removed helper",
                        summary: "The old helper is gone; nothing else called it.",
                        attention: .risk,
                        excerpts: [
                            .init(
                                path: "daemon/internal/domain/old_helper.go", side: .base,
                                start_line: 1, end_line: 20, caption: "The helper before its removal.",
                                text: nil, unresolved_reason: .init(value1: .path_missing))
                        ]),
                ],
                questions: ["Should the span cap be per stop instead of per excerpt?"],
                notes: "The schema change is the contract; the rest follows it."))
        return snapshot
    }

    /// The guide fixture as the daemon stores it after trimming the agent's
    /// guide to its caps: 13 stops cut to 12 and the first stop's first
    /// excerpt cut from 116 lines to 80. Mirrors the daemon's
    /// attention_item_ready_review_guide_trimmed golden notice.
    public static func readyWithTrimmedReviewGuide() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = readyWithReviewGuide()
        snapshot.item.id = "item-ready-review-guide-trimmed"
        snapshot.item.review_guide_notice = .init(
            value1: .init(
                omission: nil,
                trims: [
                    .init(cap: .stops, limit: 12, found: 13),
                    .init(cap: .excerpt_lines, stop: 0, excerpt: 0, limit: 80, found: 116),
                ]))
        return snapshot
    }

    /// A ready item whose agent wrote a guide over the 64 KiB read bound:
    /// the daemon left it out, so the item carries no guide and no guide
    /// claim, only the notice. Mirrors the daemon's
    /// attention_item_ready_review_guide_omitted golden.
    public static func readyWithOmittedReviewGuide() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .ready_for_final_review)
        snapshot.item.id = "item-ready-review-guide-omitted"
        snapshot.item.review_guide_notice = .init(
            value1: .init(omission: .init(value1: .file_too_large), trims: []))
        return snapshot
    }

    public static func scopeConflictQuestion() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .agent_question)
        snapshot.item.id = "item-scope-conflict"
        snapshot.item.pr_head_sha = "cafebabe"
        snapshot.item.requested_decision = [.answer_without_retry, .stop]
        snapshot.item.reason = "Required documentation falls outside the approved paths."
        snapshot.item.agent_question = .init(
            value1: .init(
                scope_conflict: .init(
                    value1: .init(
                        paths: ["AGENTS.md"], declared_paths: ["devlog/*.md", "src/*.ts"], head_sha: "cafebabe")),
                stage: .implementation, invocation_id: "inv-scope-conflict", kind: .init(value1: .scope_expansion),
                decisions: [
                    .init(
                        question: "Keep the approved scope?",
                        why_blocking:
                            "The refactor renamed the security helper. AGENTS.md still names the old helper and will mislead future work.",
                        options: [
                            .init(
                                label: "Keep scope",
                                tradeoffs: "Publish the in-scope change and record the documentation as unmet."),
                            .init(label: "Stop", tradeoffs: "Start a new run with a wider approved path policy."),
                        ], recommendation: "Stop")
                ]))
        return snapshot
    }

    /// A dispute whose disputed-finding claim arrived as an attachment with
    /// no inline text, so the card has to lead with the attachment's own
    /// state rather than with prose.
    public static func disputeWithoutInlineText() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .review_dispute)
        snapshot.item.id = "item-dispute-no-inline-text"
        snapshot.item.agent_claims = snapshot.item.agent_claims.map { claim in
            guard claim.label != "freeside.summary" else { return claim }
            var claim = claim
            claim.text = nil
            return claim
        }
        return snapshot
    }

    /// A question that stopped on two decisions, each with a long question,
    /// a long blocker, and tradeoffs that run to several lines, so the card's
    /// wrapping and the order of repeated decisions have something to show.
    public static func longQuestion() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .agent_question)
        snapshot.item.id = "item-long-question"
        snapshot.item.agent_question = .init(
            value1: .init(
                stage: .implementation, invocation_id: "inv-long-question",
                kind: .init(value1: .owner_decision),
                decisions: [
                    .init(
                        question:
                            "Should the importer rewrite existing rows in place during the migration, or write the new shape beside the old one and switch readers over once every row has been copied?",
                        why_blocking:
                            "The two approaches need different schemas, so the implementer cannot start the store change until one is chosen, and the choice decides whether a failed migration can be resumed.",
                        options: [
                            .init(
                                label: "Rewrite rows in place",
                                tradeoffs:
                                    "One table and no second copy of the data, so the migration is short and the store stays small. A crash partway through leaves rows in both shapes, and every reader has to understand both until the migration is rerun to completion."
                            ),
                            .init(
                                label: "Copy to a new table, then switch readers",
                                tradeoffs:
                                    "Readers only ever see one shape, and an interrupted copy can restart from the last copied row. The store briefly holds two copies of every row, and the switch needs a second release to drop the old table."
                            ),
                        ],
                        recommendation: "Copy to a new table, then switch readers"),
                    .init(
                        question:
                            "Should clients that still send the old request shape be rejected, or accepted and translated for one release?",
                        why_blocking:
                            "The API handler and its tests differ for each answer, and the implementer will not pick a compatibility policy on its own.",
                        options: [
                            .init(
                                label: "Reject the old shape",
                                tradeoffs:
                                    "The handler stays small and the contract has one shape. Any client that has not updated fails until it does."
                            ),
                            .init(
                                label: "Translate for one release",
                                tradeoffs:
                                    "Older clients keep working while they update. The translation is extra code that has to be removed again, with its own tests."
                            ),
                            .init(
                                label: "Translate indefinitely",
                                tradeoffs:
                                    "No client ever breaks. The daemon carries both shapes and their tests for as long as the old one is accepted."
                            ),
                        ],
                        recommendation: "Translate for one release"),
                ]))
        return snapshot
    }

    /// The long question asked again at the specification stage, where the
    /// owner answered both decisions before (#3443): the first with an
    /// option the agent didn't recommend, the second with typed text.
    public static let previousTypedAnswer =
        "Translate for clients older than 2.4 only, and log each translated request so we can chase them."

    public static func previouslyAnsweredQuestion() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = longQuestion()
        snapshot.item.id = "item-previously-answered-question"
        guard var facts = snapshot.item.agent_question?.value1 else { return snapshot }
        facts.stage = .specification
        facts.kind = nil
        facts.invocation_id = "inv-previously-answered-question"
        facts.previous_answers = [
            .init(
                decision_index: 0, option_label: "Rewrite rows in place", note: nil,
                item_id: "item-long-question-earlier"),
            .init(
                decision_index: 1, option_label: nil, note: previousTypedAnswer,
                item_id: "item-long-question-earlier"),
        ]
        snapshot.item.agent_question = .init(value1: facts)
        return snapshot
    }

    /// A review_diminishing_returns item that parked on `cause`. The base
    /// fixture carries low_value_streak; this names any other cause.
    /// `verdict` shapes the drift facts and matters only under drift_audit,
    /// the one cause that carries them. `simplificationOnContinue` and
    /// `longReversalList` matter only under the over_hardened verdict, the
    /// one verdict that carries reversals; each variant has its own item id.
    public static func reviewDiminishing(
        cause: Components.Schemas.ReviewDiminishingCause,
        verdict: Components.Schemas.DriftVerdict = .over_hardened,
        simplificationOnContinue: Bool = false,
        longReversalList: Bool = false
    ) -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .review_diminishing_returns)
        guard cause == .drift_audit else {
            snapshot.item.id = "item-review-diminishing-\(cause.rawValue)"
            snapshot.item.review_diminishing = .init(value1: .init(cause: cause))
            return snapshot
        }
        let overHardened = verdict == .over_hardened
        snapshot.item.id =
            "item-review-diminishing-drift-\(verdict.rawValue)"
            + (overHardened && simplificationOnContinue ? "-simplify" : "")
            + (overHardened && longReversalList ? "-long" : "")
        let explanation: String
        var reversals: [Components.Schemas.DriftReversal] = []
        switch verdict {
        case .converged:
            explanation = "The change implements the approved specification without excess hardening."
        case .over_hardened:
            explanation =
                longReversalList
                ? "Eight review fixes add defenses the approved specification does not need."
                : "Two review fixes add defenses the approved specification does not need."
            reversals = [
                .init(
                    finding_id: "finding-1", undo: "Remove the retry wrapper around the config load.",
                    rationale: "The specification treats a missing config as fatal."),
                .init(
                    finding_id: "finding-2", undo: "Drop the nil guard on the injected clock.",
                    rationale: "Every caller constructs the clock; the guard is unreachable."),
            ]
            if longReversalList {
                // Single-digit ids keep the list ascending in string order,
                // which validation requires: finding-10 sorts before finding-2.
                reversals += [
                    .init(
                        finding_id: "finding-3", undo: "Remove the fallback to a default region.",
                        rationale: "The specification requires an explicit region."),
                    .init(
                        finding_id: "finding-4", undo: "Drop the second checksum pass after the write.",
                        rationale: "The store already verifies the digest on write."),
                    .init(
                        finding_id: "finding-5", undo: "Remove the lock around the read-only cache.",
                        rationale: "The cache is built once before any reader starts."),
                    .init(
                        finding_id: "finding-6", undo: "Delete the legacy header parser.",
                        rationale: "No supported client sends the legacy header."),
                    .init(
                        finding_id: "finding-7", undo: "Drop the timeout on the in-process call.",
                        rationale: "The call cannot block; it reads a value already in memory."),
                    .init(
                        finding_id: "finding-8", undo: "Remove the empty-list guard before the sort.",
                        rationale: "Sorting an empty list is already a no-op."),
                ]
            }
        case .stuck:
            explanation = "Three rounds of fixes have not moved the change toward the approved specification."
        case .unknown:
            preconditionFailure("the daemon never sends an unknown drift verdict")
        }
        snapshot.item.review_diminishing = .init(
            value1: .init(
                cause: .drift_audit,
                drift_audit: .init(
                    value1: .init(
                        audit_digest: "sha256:drift-audit-\(verdict.rawValue)", verdict: verdict,
                        confidence: .high, explanation: explanation, reversals: reversals,
                        simplification_on_continue: overHardened && simplificationOnContinue))))
        return snapshot
    }

    public static func scopeKeptReady() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .ready_for_final_review)
        snapshot.item.id = "item-scope-kept-ready"
        snapshot.item.scope_decision = .init(
            value1: .init(
                paths: ["AGENTS.md"], declared_paths: ["devlog/*.md", "src/*.ts"], head_sha: snapshot.item.pr_head_sha,
                command_id: "scope-decision-1", answer: "Keep scope; update AGENTS.md in a follow-up.",
                decided_at: createdInstant))
        return snapshot
    }

    /// A revised approval card beside the initial `spec_revision: null`
    /// fixture. Tests and screenshot surfaces use this to exercise the typed
    /// revision projection without changing the default inbox's stable ids.
    public static func revisedSpecification() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .spec_approval)
        let priorSpecification = """
            # Authentication Migration

            ## Intent
            Migrate session tokens without interrupting active clients.

            ## Order
            1. Add the new token columns.
            2. Backfill active sessions.
            3. Switch reads to the new columns.

            ## Rollback
            Implicit rollback after a failed deploy.

            ## Verification
            - Run the migration suite against a production-shaped snapshot.

            Reads go through *the new reader* with `TokenStore.read` per [the token RFC](https://example.invalid/rfc) and keep <b>every</b> **active session**.
            """
        let revisedSpecification = """
            # Authentication Migration

            ## Intent
            Migrate session tokens without interrupting active clients.

            ## Order
            1. Add the new token columns.
            2. Backfill active sessions.
            3. Switch reads to the new columns.

            ## Rollback
            Restore the prior schema before retrying the deploy.

            ## Verification
            - Run the migration suite against a production-shaped snapshot.
            - Confirm restored sessions authenticate through the prior reader.

            Reads go through *the new reader* with `TokenStore.read` per [the token RFC](https://example.invalid/rfc) and keep <b>every</b> **active session**.
            """
        let commentID = "fixture-request-changes"
        let comment = "Keep the migration order and make rollback explicit."
        let addressals = [
            Components.Schemas.SpecAddressalClaim(
                comment_id: commentID,
                response: "Kept the migration order and added an explicit rollback step.")
        ]
        let addressalsDigest = MockContractValidation.addressalsDigest(addressals)
        snapshot.item.id = "spec-approval-run-spec_approval-2"
        // `reason` stays the summary-claim text inherited from the base
        // fixture: the daemon sets it from the agent summary on every
        // specification iteration, revisions included (#1098).
        snapshot.item.item_version = 2
        if let specificationIndex = snapshot.item.agent_claims.firstIndex(where: {
            $0.label == "Specification"
        }) {
            let provenance = snapshot.item.agent_claims[specificationIndex].provenance
            snapshot.item.agent_claims[specificationIndex] = agentClaim(
                label: "Specification",
                artifactID: "spec-run-spec_approval-2",
                digest: MockContractValidation.sha256Digest(of: revisedSpecification),
                provenance: provenance,
                text: .init(media_type: .text_sol_markdown, content: revisedSpecification))
        }
        snapshot.item.spec_revision = .init(
            value1: .init(
                iteration: 2,
                prior_item_id: "spec-approval-run-spec_approval-1",
                prior_spec_artifact_id: "spec-run-spec_approval-1",
                prior_spec_digest: MockContractValidation.sha256Digest(of: priorSpecification),
                diff: .init(
                    lines_added: 2,
                    lines_removed: 1,
                    unified:
                        "@@ -10,3 +10,3 @@\n \n ## Rollback\n-Implicit rollback after a failed deploy.\n+Restore the prior schema before retrying the deploy.\n \n@@ -14,2 +14,3 @@\n ## Verification\n - Run the migration suite against a production-shaped snapshot.\n+- Confirm restored sessions authenticate through the prior reader.",
                    truncated: false),
                prior_comments: [
                    .init(
                        comment_id: commentID,
                        artifact_id: "spec-feedback-\(commentID)",
                        digest: MockContractValidation.sha256Digest(of: comment),
                        raised_on_item_id: "spec-approval-run-spec_approval-1",
                        iteration: 1,
                        body: comment)
                ],
                claimed_addressals: addressals,
                addressals_digest: addressalsDigest))
        snapshot.item.agent_claims.append(
            agentClaim(
                label: "Addressals",
                artifactID: "spec-addressals-fixture-2",
                digest: addressalsDigest,
                provenance: claimHeadIndependent(key: "spec_approval")))
        snapshot.item.artifact_digests = Array(
            Set(
                snapshot.item.evidence_snapshot.map(\.digest)
                    + snapshot.item.agent_claims.map(\.digest))
        ).sorted()
        return snapshot
    }

    /// The deterministic thread carried by the default spec-approval card.
    /// Other discuss-capable cards acquire a conversation on first submit.
    public static func defaultConversations() -> [Components.Schemas.ConversationSnapshot] {
        let id = "conv-item-spec_approval"
        return [
            .init(
                as_of_revision: 1,
                entity_version: 1,
                conversation: .init(
                    id: id,
                    status: .idle,
                    messages: [
                        .init(
                            id: "msg-user-fixture",
                            conversation_id: id,
                            sequence: 1,
                            author: .user,
                            body: "Can the revised spec preserve the existing migration order?",
                            attachments: [],
                            created_at: createdInstant.addingTimeInterval(60)
                        ),
                        .init(
                            id: "msg-agent-fixture",
                            conversation_id: id,
                            sequence: 2,
                            author: .agent,
                            body: "Yes. The revision keeps the order and narrows the rollback step.",
                            attachments: [],
                            created_at: createdInstant.addingTimeInterval(120)
                        ),
                    ]
                ))
        ]
    }

    /// The message ids of `longConversation()`, for the views and tests
    /// that expand one by id.
    public static let longPlainMessageID = "msg-agent-long-plain"
    public static let longCodeMessageID = "msg-agent-long-code"
    public static let longAttachmentMessageID = "msg-user-long-attachment"

    /// A thread whose bodies exercise bounded messages: a short one, long
    /// prose in paragraphs, many short code-like lines, and a long message
    /// carrying an attachment. Kept apart from `defaultConversations()`,
    /// which MockServer serves and the sync and cache tests compare
    /// against, so the default mock data does not change.
    public static func longConversation() -> Components.Schemas.ConversationSnapshot {
        let id = "conv-long-fixture"
        let prose = [
            "Yes. The revision keeps the order and narrows the rollback step. First, migrate the stored rows "
                + "while the old API shape remains available. Then enable the updated reader after the migration "
                + "has completed. This keeps older clients working during the transition.",
            "The rollback path keeps the original rows until the compatibility checks pass. If the new reader "
                + "fails, disable it and restore the prior read path before changing stored data again. The "
                + "specification now names that checkpoint explicitly.",
            "Two details still need your review: whether the compatibility window should last one release, and "
                + "whether the migration should pause between projects. These are choices in the specification, "
                + "not changes I have executed. The existing validation steps and rollback evidence remain part "
                + "of the proposed work.",
        ].joined(separator: "\n\n")
        let code = [
            "$ freeside migrate --plan", "step 1  copy rows to tasks_v2", "step 2  verify row counts",
            "step 3  enable the v2 reader", "step 4  run compatibility checks", "step 5  pause between projects",
            "step 6  drop the v1 reader", "step 7  keep tasks_v1 for one release", "rollback: disable the v2 reader",
        ].joined(separator: "\n")
        let request =
            "The attached log is from the last dry run. Please check the three places where the row counts "
            + "disagree before the reader is enabled: the first is in the oldest project, where archived tasks "
            + "were never backfilled; the second is the project that was renamed mid-migration; and the third "
            + "looks like a duplicate import rather than a real difference. If any of them is a real loss, the "
            + "plan should stop at step 2 and say so in the specification instead of continuing to the reader. "
            + "I would rather approve a slower plan than discover a missing row after the old reader is gone, "
            + "so say plainly which of the three you could not explain and what evidence would settle it."
        func message(
            _ messageID: String, _ sequence: Int, _ author: Components.Schemas.Author, _ body: String,
            attachments: [String] = []
        ) -> Components.Schemas.Message {
            .init(
                id: messageID, conversation_id: id, sequence: sequence, author: author, body: body,
                attachments: attachments, created_at: createdInstant.addingTimeInterval(Double(sequence) * 60))
        }
        return .init(
            as_of_revision: 1,
            entity_version: 1,
            conversation: .init(
                id: id,
                status: .idle,
                messages: [
                    message(
                        "msg-user-long-fixture", 1, .user,
                        "Can the revised spec preserve the existing migration order?"),
                    message(longPlainMessageID, 2, .agent, prose),
                    message(longCodeMessageID, 3, .agent, code),
                    message(
                        longAttachmentMessageID, 4, .user, request,
                        attachments: ["sha256:" + String(repeating: "c", count: 64)]),
                ]
            ))
    }

    /// The evaluation behind the ready fixture's clean verdict, matching the
    /// daemon's golden: the production set's two required checks passed
    /// against the published head and the admitted base, and the handoff
    /// found the target tip still at that base.
    static func cleanReadinessDetail(head: String) -> Components.Schemas.ReadinessDetail {
        .init(
            evaluation_set_digest: "sha256:evaluation-clean",
            candidate_head: head,
            base: .init(base_ref: "main", base_sha: "deadbeef"),
            handoff_tip: "deadbeef",
            requirements: [
                .init(
                    requirement_key: "clean-verification",
                    check_class: .clean_verification,
                    kind: .required,
                    state: .passed,
                    proof_recipe_digest: .init(value1: "sha256:recipe"),
                    waiver: nil),
                .init(
                    requirement_key: "independent-review",
                    check_class: .independent_review,
                    kind: .required,
                    state: .passed,
                    proof_recipe_digest: .init(value1: "sha256:review-config"),
                    waiver: nil),
            ])
    }

    /// The clean evaluation whose handoff found the target tip moved past
    /// the admitted base and verified the head's merge into it.
    public static func movedTipReadinessDetail(head: String) -> Components.Schemas.ReadinessDetail {
        var detail = cleanReadinessDetail(head: head)
        detail.handoff_tip = "facefeed"
        detail.handoff_merge = .init(base_sha: "facefeed", head_sha: head, merge_sha: "0ddba11")
        return detail
    }

    /// A ready fixture carrying the other valid readiness class. The default
    /// inbox remains clean; tests and screenshots can opt into this one to
    /// prove degraded readiness survives sync and renders distinctly. Its
    /// detail carries the waived required policy failure, with the waiver's
    /// identity and granting authority, beside an optional check that never
    /// ran, so the card can list why the verdict is degraded.
    public static func degradedReady() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .ready_for_final_review)
        snapshot.item.id = "item-ready_for_final_review-degraded"
        snapshot.item.readiness = .init(
            value1: .init(
                _class: .ready_degraded,
                evaluation_set_digest: "sha256:evaluation-degraded"
            ))
        var detail = cleanReadinessDetail(head: snapshot.item.pr_head_sha)
        detail.evaluation_set_digest = "sha256:evaluation-degraded"
        detail.requirements.append(
            .init(
                requirement_key: "license-headers",
                check_class: .repo_change_policy,
                kind: .optional,
                state: .not_run,
                proof_recipe_digest: nil,
                waiver: nil))
        detail.requirements.append(
            .init(
                requirement_key: "repo-change-policy",
                check_class: .repo_change_policy,
                kind: .required,
                state: .failed,
                proof_recipe_digest: nil,
                waiver: .init(
                    value1: .init(
                        id: "waiver-1",
                        dimension: "repo_change_policy",
                        authority: .explicit_human_approval,
                        granted_at: createdInstant.addingTimeInterval(-3600)))))
        snapshot.item.readiness_detail = .init(value1: detail)
        return snapshot
    }

    /// A second effect-proposal fixture serving `recommended` provenance
    /// facts. It stays out of `defaultInbox()`: that list is one open item per
    /// type and the inbox screenshots pin it, so tests and screenshot surfaces
    /// opt into this one to exercise the recommended trust level beside the
    /// default `verified` item.
    public static func recommendedEffectProposal() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .effect_proposal)
        snapshot.item.id = "item-effect_proposal-recommended"
        return snapshot
    }

    /// An effect-proposal fixture whose effect is a follow-up issue filing
    /// (plan §5.17). It offers approve, decline, and snooze: the daemon
    /// refuses `approve_with_changes` for a filing, which admits no
    /// revision. It names no pull request head, because a filing binds no
    /// merge. Like the recommended closure it stays out of `defaultInbox()`.
    public static func followUpFilingEffectProposal() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .effect_proposal)
        snapshot.item.id = followUpFilingItemID
        snapshot.item.reason = "a deferred review finding proposes a follow-up issue"
        snapshot.item.requested_decision = [.approve, .decline, .snooze]
        snapshot.item.pr_head_sha = ""
        return snapshot
    }

    static let followUpFilingItemID = "item-effect_proposal-filing"

    /// The issue body the filing fixture proposes. Several paragraphs and
    /// two lines Markdown would format, so a card that renders it shows
    /// both wrapping and that the text is drawn as it would be sent.
    static let followUpFilingBody = """
        Review of the delivery scheduler found that a failed delivery is retried \
        with no upper bound while the receiver keeps answering 503.

        The finding was deferred: bounding the budget changes the delivery \
        contract, which the reviewed change doesn't own.

        Proposed work:

        - Add a per-delivery retry budget with a **hard** cap.
        - Record an exhausted budget as a typed failure cause.
        """

    /// An effect-proposal fixture whose effect adopts an image policy
    /// (plan §5.7, Project-image upkeep): the recipe digest and registry host
    /// one policy-class upkeep refusal needs. Like the daemon's card, its
    /// subject is the card's proposal batch, it offers approve, decline, and
    /// snooze, and it names no pull request head, because an adoption binds
    /// no merge. Like the filing it stays out of `defaultInbox()`.
    public static func imagePolicyAdoptionEffectProposal() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .effect_proposal)
        snapshot.item.id = imagePolicyAdoptionItemID
        snapshot.item.subject = .proposal_batch(
            .init(subject_type: .proposal_batch, subject_id: "batch-image-policy-adoption", run_id: nil))
        snapshot.item.reason = "Decide whether to adopt the image policy this repository's tip needs"
        snapshot.item.requested_decision = [.approve, .decline, .snooze]
        snapshot.item.pr_head_sha = ""
        return snapshot
    }

    static let imagePolicyAdoptionItemID = "item-effect_proposal-adoption"

    /// An effect-proposal fixture whose effect comments on the open issue a
    /// deferred finding's duplicate search matched (plan §7). Like the
    /// daemon's card, its subject is the card's proposal batch, it offers
    /// approve, decline, and snooze, since a comment admits no revision, and
    /// it names no pull request head. It stays out of `defaultInbox()`.
    public static func issueCommentEffectProposal() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .effect_proposal)
        snapshot.item.id = issueCommentItemID
        snapshot.item.subject = .proposal_batch(
            .init(subject_type: .proposal_batch, subject_id: "batch-follow-up-filing", run_id: nil))
        snapshot.item.reason = "Decide whether to comment on the matching issue"
        snapshot.item.requested_decision = [.approve, .decline, .snooze]
        snapshot.item.pr_head_sha = ""
        return snapshot
    }

    static let issueCommentItemID = "item-effect_proposal-comment"

    /// The comment body the comment fixture proposes: the daemon's fixed
    /// lead, the search's reason, and the finding's draft.
    static let issueCommentBody = """
        A review finding on a Freeside work unit matches this issue.

        Why it matches: #412 already tracks bounding the delivery retry budget.

        Review of the delivery scheduler found that a failed delivery is retried \
        with no upper bound while the receiver keeps answering 503.
        """

    /// The bounded effect facts a client reads for one effect-proposal
    /// item, built from the served snapshot's version tuple and evidence
    /// digest. The default `item-effect_proposal` carries a source-issue
    /// closure with `verified` provenance from `propose_site`; the named
    /// `item-effect_proposal-recommended` carries `recommended`; the named
    /// `item-effect_proposal-filing` carries a follow-up filing instead of
    /// a closure, the named `item-effect_proposal-adoption` an image
    /// policy adoption, and the named `item-effect_proposal-comment` an
    /// issue comment. The opaque subject handle and policy identity stay
    /// server-side, as they do for task_proposal. Returns nil for any
    /// non-effect_proposal item.
    public static func effectProposalFacts(
        for snapshot: Components.Schemas.AttentionItemSnapshot
    ) -> Components.Schemas.EffectProposalFactsSnapshot? {
        guard snapshot.item._type == .effect_proposal,
            let digest = snapshot.item.evidence_snapshot.first?.digest
        else { return nil }
        if snapshot.item.id == imagePolicyAdoptionItemID {
            return .init(
                as_of_revision: snapshot.as_of_revision,
                entity_version: snapshot.entity_version,
                item_version: snapshot.item.item_version,
                proposal_digest: digest,
                effect_kind: .image_policy_adoption,
                supersedes: nil,
                source_issue_closure: nil,
                follow_up_filing: nil,
                image_policy_adoption: .init(
                    value1: .init(
                        repository: .init(repo: "owner/repo", repository_id: 84_958_515),
                        refusal_record_id: "sha256:" + String(repeating: "e", count: 64),
                        recipe_digest: .init(value1: "sha256:" + String(repeating: "d", count: 64)),
                        registry_authorities: ["proxy.golang.org"])))
        }
        if snapshot.item.id == issueCommentItemID {
            return .init(
                as_of_revision: snapshot.as_of_revision,
                entity_version: snapshot.entity_version,
                item_version: snapshot.item.item_version,
                proposal_digest: digest,
                effect_kind: .issue_comment,
                supersedes: nil,
                source_issue_closure: nil,
                follow_up_filing: nil,
                image_policy_adoption: nil,
                issue_comment: .init(
                    value1: .init(
                        repository: .init(repo: "owner/repo", repository_id: 84_958_515),
                        issue_number: 412,
                        body: .init(
                            text: issueCommentBody,
                            ruleset: .github_hyphen_issue_sol_1, verdict: .passed),
                        source: .init(
                            finding_id: "finding-3",
                            adjudication_digest: "sha256:" + String(repeating: "c", count: 64),
                            search_digest: "sha256:" + String(repeating: "f", count: 64)))))
        }
        if snapshot.item.id == followUpFilingItemID {
            return .init(
                as_of_revision: snapshot.as_of_revision,
                entity_version: snapshot.entity_version,
                item_version: snapshot.item.item_version,
                proposal_digest: digest,
                effect_kind: .follow_up_filing,
                supersedes: nil,
                source_issue_closure: nil,
                follow_up_filing: .init(
                    value1: .init(
                        repository: .init(repo: "owner/repo", repository_id: 84_958_515),
                        labels: ["deferred-finding", "reliability"],
                        milestone: "Backlog",
                        title: .init(
                            text: "Bound the delivery retry budget",
                            ruleset: .github_hyphen_issue_sol_1, verdict: .passed),
                        body: .init(
                            text: followUpFilingBody,
                            ruleset: .github_hyphen_issue_sol_1, verdict: .passed),
                        source: .init(
                            finding_id: "finding-3",
                            adjudication_digest: "sha256:" + String(repeating: "c", count: 64),
                            kind: .deferred_disposition))))
        }
        let provenance: Components.Schemas.ClosureProvenance =
            snapshot.item.id == "item-effect_proposal-recommended" ? .recommended : .verified
        return .init(
            as_of_revision: snapshot.as_of_revision,
            entity_version: snapshot.entity_version,
            item_version: snapshot.item.item_version,
            proposal_digest: digest,
            effect_kind: .source_issue_closure,
            supersedes: nil,
            source_issue_closure: .init(
                value1: .init(
                    target: .init(repo: "owner/repo", repository_id: 84_958_515, issue_number: 724),
                    resolves: true,
                    provenance: provenance,
                    origin: .propose_site,
                    merge: .init(
                        publication_identity: "sha256:publication-effect_proposal",
                        candidate_head_sha: snapshot.item.pr_head_sha,
                        base_ref: "main",
                        base_sha: "deadbeef"))))
    }

    /// A ready fixture whose verdict the daemon has invalidated: the item is
    /// superseded because the pull request's head moved past the head the
    /// detail was bound to (`readiness_invalidation.bound`), so the card must
    /// render the bound verdict as stale beside the observed head, never as
    /// the current verdict.
    public static func staleReady() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .ready_for_final_review)
        snapshot.item.id = "item-ready_for_final_review-stale"
        snapshot.item.status = .superseded
        snapshot.item.item_version = 2
        snapshot.item.readiness_invalidation = .init(
            value1: .init(
                reason: .head_changed,
                bound: snapshot.item.pr_head_sha,
                observed: "feedface",
                observed_at: createdInstant.addingTimeInterval(3000)))
        snapshot.item.conclusion = MockServer.daemonConclusion(
            .superseded, at: createdInstant.addingTimeInterval(3000),
            reason: "Superseded because the pull request head changed after the review passed.")
        return snapshot
    }

    /// The open ready item after its pull request's checks deadline elapsed
    /// (issue #2752): the daemon appended the elapse at the next item
    /// version, nine minutes before the screenshot clock. The default inbox
    /// keeps the ready item with no elapsed deadline; tests and screenshots
    /// opt into this one.
    public static func readyWithElapsedChecksDeadline() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .ready_for_final_review)
        snapshot.item.id = "item-ready_for_final_review-deadline"
        snapshot.item.item_version = 2
        let armedAt = createdInstant.addingTimeInterval(17 * 3_600 + 20 * 60)
        snapshot.item.elapsed_deadlines = [
            .init(
                kind: .pr_checks_deadline, armed_at: armedAt, deadline_seconds: 1_800,
                elapsed_at: armedAt.addingTimeInterval(31 * 60))
        ]
        return snapshot
    }

    /// The open ready item after its required check failed on a runner that
    /// never started and the daemon spent both reruns (issue #3598): the
    /// card stays failed and names the job, so a person decides. The
    /// default inbox keeps the ready item with no reading; tests and
    /// screenshots opt into this one.
    public static func readyWithFailedRequiredCheck() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .ready_for_final_review)
        snapshot.item.id = "item-ready_for_final_review-required-check"
        snapshot.item.item_version = 4
        snapshot.item.required_check = .init(
            value1: .init(
                state: .failed, failure_class: .init(value1: .infrastructure),
                head_sha: snapshot.item.pr_head_sha,
                failed_jobs: ["daemon / macos (test, darwin 1/1)"], reruns: 2,
                observed_at: createdInstant.addingTimeInterval(17 * 3_600 + 50 * 60)))
        return snapshot
    }

    /// The implementation failure as a quota exhaustion, whose card offers
    /// the routing policy's second agent on another pool (issue #869) in
    /// place of capability profiles, which no quota failure offers. The
    /// default inbox keeps the invalid-configuration failure; tests and
    /// screenshots opt into this one.
    public static func quotaFailure() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .execution_failure)
        snapshot.item.execution_failure?.value1.cause = .quota
        snapshot.item.reason = "the implementation stage hit its account's quota window"
        snapshot.item.execution_failure?.value1.offered_manifests = nil
        snapshot.item.requested_decision = [.retry, .retry_with_alternate_agent, .discuss, .stop]
        snapshot.item.alternate_agents = [
            .init(
                enrollment: UsageFixtures.readingSecondEnrollmentID, pool: "claude-team-pool", harness: .claude_code,
                model: "claude-opus-5-5", qualification: .different_pool)
        ]
        return snapshot
    }

    /// The implementation failure as an import refusal of what the run wrote
    /// to its evidence channel (#3180): the cause names invalid evidence,
    /// and the card offers no other agent or capabilities, since neither
    /// escapes a fault in the run's own output.
    public static func invalidEvidenceFailure() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .execution_failure)
        snapshot.item.id = "item-execution_failure-invalid_evidence"
        snapshot.item.execution_failure?.value1.cause = .invalid_evidence
        snapshot.item.reason =
            "evidence entry freeside.review-guide: evidence manifest failed validation: review guide stop 1: excerpt 0: line range 0-12 starts before line 1"
        snapshot.item.execution_failure?.value1.offered_manifests = nil
        snapshot.item.requested_decision = [.retry, .discuss, .stop]
        return snapshot
    }

    /// F42 (#3440): export verification refused the handoff over the entry
    /// cap, which lost the run. The loss names the check and its screened
    /// evidence, and since the content itself decided the refusal, a retry
    /// would repeat it: the card offers no Retry and says so.
    public static func handoffCheckLossFailure() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .execution_failure)
        snapshot.item.id = "item-execution_failure-handoff_check"
        snapshot.item.reason = "the implementation run was lost after a handoff check refused its export"
        snapshot.item.execution_failure?.value1.outcome = .lost
        snapshot.item.execution_failure?.value1.cause = nil
        snapshot.item.execution_failure?.value1.offered_manifests = nil
        snapshot.item.execution_failure?.value1.handoff_check = .init(
            check: .export_verification, evidence: "handoff output exceeds the entry cap",
            content_evidence: true)
        snapshot.item.execution_failure?.value1.retry_outlook = .init(value1: .would_repeat)
        snapshot.item.requested_decision = [.discuss, .stop]
        return snapshot
    }

    /// F60 (#3440): the gauntlet rejected the export. The card lists the
    /// first five findings of twelve, and a credential-shaped path shows
    /// only as its `path:` token.
    public static func exportRejectedFailure() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .execution_failure)
        snapshot.item.id = "item-execution_failure-export_rejected"
        snapshot.item.reason = "the gauntlet rejected the implementation export"
        snapshot.item.execution_failure?.value1.cause = .export_rejected
        snapshot.item.execution_failure?.value1.offered_manifests = nil
        snapshot.item.execution_failure?.value1.export_rejection = .init(
            value1: .init(
                findings: [
                    .init(kind: "secret", path: "path:3f9a27c41be0d865"),
                    .init(kind: "allowlist_violation", path: ".github/workflows/release.yml"),
                    .init(kind: "size_violation", path: "fixtures/recording.bin"),
                    .init(kind: "path_collision", path: "Sources/Model/Item.swift"),
                    .init(kind: "non_regular_change"),
                ],
                total: 12))
        snapshot.item.execution_failure?.value1.retry_outlook = .init(value1: .would_repeat)
        snapshot.item.requested_decision = [.discuss, .stop]
        return snapshot
    }

    /// The default inbox with the invalid-configuration failure replaced by
    /// the quota failure, offering `UsageFixtures.alternateAgentOffers()`,
    /// for `-FreesideAlternates` (#1722). The item keeps its id, so
    /// `-FreesideSelect item-execution_failure` opens it.
    public static func alternatesInbox() -> [Components.Schemas.AttentionItemSnapshot] {
        var failure = quotaFailure()
        failure.item.alternate_agents = UsageFixtures.alternateAgentOffers()
        return defaultInbox().map { $0.item.id == failure.item.id ? failure : $0 }
    }

    /// A hold raised after the run's pull request already existed: the item
    /// carries that pull request's reference and offers viewing it beside
    /// inspecting the trust failure. The default inbox keeps the hold opened
    /// before publication; tests and screenshots opt into this one.
    public static func publishBlockedAfterPublication() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = fixture(type: .publish_blocked)
        snapshot.item.id = "item-publish_blocked-after-publication"
        snapshot.item.pr_reference = .init(value1: .init(repo: "owner/repo", number: 123))
        snapshot.item.requested_decision = [.inspect_trust_failure, .open_pr]
        return snapshot
    }

    /// The bytes behind the default inbox's attachment digests, for the
    /// mock's digest-addressed read path (plan §4: cards render image
    /// attachments directly from the artifact store by digest). Every
    /// `log-` evidence digest resolves to text (a non-image attachment
    /// keeps its plain digest row) and every `img-` claim digest to the
    /// fixture PNG. The closed `blocked` fixture's digests are never seeded,
    /// so that item exercises the missing-attachment placeholder.
    public static func defaultAttachments() -> [String: Data] {
        var bytes: [String: Data] = [:]
        for type in phase1Types {
            let key = type.rawValue
            bytes["sha256:log-\(key)"] = Data("verify log for \(key)\n".utf8)
            bytes["sha256:img-\(key)"] = fixtureImagePNG
        }
        return bytes
    }

    /// A small deterministic PNG (320×200 gradient, metadata stripped),
    /// embedded so the platform-portable FreesideAPI target needs no
    /// bundle resources or image frameworks to serve fixture bytes.
    // swift-format-ignore: NeverForceUnwrap
    public static let fixtureImagePNG = Data(
        base64Encoded:
            "iVBORw0KGgoAAAANSUhEUgAAAUAAAADIEAIAAABG9nO/AAAEfUlEQVR42u3dsa0dOQwFUBogsI24DFfgcBbYuoz/+hrF7sCxG+AG0wNvMOdUoEwgRV59+/nz16/fvwsAWNR16qv+TR8DAN6l58zXuIABYFXXqY8LGAB2dZ3RggaAZV2ntKABYFmXN2AAWNdz10cLGgB2aUEDQIAWNAAEPEEcV/oYAPAuKmAACOgRxAEA6wRxAECAKWgACHABA0BA1xlBHACwTAUMAAH+AwaAgCeIwwUMAKu67rEHDADLvAEDQIALGAACeiRhAcA6FTAABHQdQ1gAsM0aEgAE+A8YAAJ6Tn3NlT4GALxL1ymfMQDAMi1oAAiwhgQAAV2COABg3TOE5QIGgFV+QwKAAEEcABBgCAsAAqwhAUCAIA4ACOhRAQPAOm/AABAgiAMAAlTAABDQdUoQBwAs69GCBoB1WtAAEPAEcVzpYwDAu3TdgjgAYJsoSgAI8B8wAAT4jhAAArrO2AMGgGXWkAAgQBY0AAQYwgKAAGtIABDgMwYACLCGBAABWtAAEGAICwACuu7xGQMALBPEAQAB3oABIMAUNAAEPC3oK30MAHiXHr8hAcA6LWgACDCEBQAB1pAAIKDrCOIAgG2iKAEgQAsaAAK6zpiCBoBlXXfZAwaAZdaQACCgRxAHAKxTAQNAgCloAAjoOiWIAwCWaUEDQIAkLAAIEMQBAAFdpz5zpY8BAO/iDRgAAroEcQDAOkNYABCgBQ0AAV23IA4A2KYCBoAAWdAAECCIAwACek59VMAAsEsLGgACDGEBQIAkLAAIUAEDQIAhLAAIsIYEAAGmoAEgwAUMAAFd93zqSh8DAN7Ff8AAEGANCQACBHEAQEDXGXvAALDMFDQABPRoQQPAOkNYABCgBQ0AAV1nPlrQALBLBQwAAd6AASDAFDQABHTdJYgDAJZpQQNAgCxoAAhQAQNAgP+AASDgCeK40scAgHcRxAEAAS5gAAjoOmMKGgCW9RxBHACwzRoSAAQI4gCAABUwAASYggaAgB6/IQHAOmtIABCgBQ0AAYawACCg69RHCxoAdvWogAFgnTdgAAiQhAUAAV1n7AEDwLKnBX2ljwEA7yKIAwACegxhAcA6QRwAENB1C+IAgG32gAEgQAsaAAJ6BHEAwDpBHAAQ4A0YAAIEcQBAgAoYAAIkYQFAQNcZQRwAsEwLGgACBHEAQECXIA4AWNdzC+IAgG3PG/CVPgYAvIsWNAAEGMICgICuU96AAWCZLGgACBBFCQAB3oABIMAUNAAEGMICgAAtaAAIMIQFAAHWkAAgoOv2BgwA27wBA0CANSQACDCEBQABWtAAENB16qMFDQC7ngr4Sh8DAN6lyxswAKzrEcQBAOt8xgAAAVrQABAgCxoAAlTAABDQI4gDANZ13YI4AGCbKEoACPAGDAABviMEgICuM4I4AGCZ/4ABIEAQBwAEGMICgABvwAAQYAoaAAKeIawrfQwAeBdJWAAQoAUNAAFdtyEsANhmDQkAAr59//Pj73//pI8BAO+iAgaAgK5T3oABYJksaAAI0IIGgID/AXOWWIKW1YGjAAAAAElFTkSuQmCC"
    )!

    /// The default inbox's item ids, in inbox order: the canonical value
    /// list for the `-FreesideSelect` launch argument. The "Running"
    /// section of app/README.md mirrors this list for capture workflows;
    /// keep them in sync.
    public static func defaultInboxItemIDs() -> [String] {
        defaultInbox().map(\.item.id)
    }

    /// One valid open item of the given type. The artifact_digests set is
    /// the sorted, deduplicated union of the evidence and claim digests,
    /// as the daemon derives it. The retired `blocked` type is the one
    /// exception: its fixture is superseded, the only state the daemon
    /// still stores one in.
    public static func fixture(
        type: Components.Schemas.AttentionType
    ) -> Components.Schemas.AttentionItemSnapshot {
        let key = type.rawValue
        let evidenceDigest = "sha256:log-\(key)"
        let claimDigest = "sha256:img-\(key)"

        let subject: Components.Schemas.Subject
        let prHeadSHA: String
        let provenance: Components.Schemas.EvidenceProvenance
        let claimProvenance: Components.Schemas.ClaimProvenance
        switch type {
        case .task_proposal:
            subject = .proposal_batch(
                .init(subject_type: .proposal_batch, subject_id: "batch-\(key)", run_id: nil))
            prHeadSHA = ""
            provenance = headIndependent(key: key)
            claimProvenance = claimHeadIndependent(key: key)
        case .system_health:
            subject = .system(.init(subject_type: .system, subject_id: "system", run_id: nil))
            prHeadSHA = ""
            provenance = headIndependent(key: key)
            claimProvenance = claimHeadIndependent(key: key)
        default:
            subject = .run(
                .init(subject_type: .run, subject_id: "run-\(key)", run_id: "run-\(key)", task_id: "task-run-\(key)"))
            prHeadSHA = "cafebabe"
            provenance = .head_bound(
                .init(
                    producer_class: .verifier,
                    producer_invocation_id: "inv-\(key)",
                    head_binding: .head_bound,
                    source_head_sha: "cafebabe",
                    verification_recipe_digest: AttentionFixtures.approvedRecipeDigest,
                    sensitivity_class: .normal
                ))
            claimProvenance = .head_bound(
                .init(
                    producer_class: .agent,
                    producer_invocation_id: "inv-agent-\(key)",
                    head_binding: .head_bound,
                    source_head_sha: "cafebabe",
                    verification_recipe_digest: nil,
                    sensitivity_class: .normal
                ))
        }

        let priority: Components.Schemas.Priority
        let interruption: Components.Schemas.InterruptionClass
        switch type {
        // An effect proposal opens at its planned gate; only the closure
        // notice is exceptional (daemon/internal/signet/effect_proposal.go).
        case .spec_approval, .ready_for_final_review, .task_proposal, .effect_proposal,
            .review_diminishing_returns, .finding_adjudication:
            priority = type == .spec_approval ? .high : .normal
            interruption = .planned_gate
        case .review_contradiction:
            priority = .high
            interruption = .exceptional
        case .review_configuration:
            priority = .high
            interruption = .planned_gate
        default:
            priority = type == .execution_failure ? .urgent : .normal
            interruption = .exceptional
        }

        guard let allowed = phase1ActionSets[type] else {
            preconditionFailure("phase1ActionSets is total over phase1Types")
        }
        // The default hold was opened before publication, so it carries no
        // pull request reference and cannot offer open_pr.
        // The default failure's cause, an invalid configuration, is one no
        // other agent escapes, so it offers none (quotaFailure does).
        // The default finding names no host, so it offers no declaration.
        let actions =
            type == .publish_blocked
            ? allowed.filter { $0 != .open_pr }
            : type == .review_dispute
                ? allowed.filter { $0 != .adjudicate_findings }
                : type == .execution_failure
                    ? allowed.filter { $0 != .retry_with_alternate_agent }
                    : type == .system_health ? allowed.filter { $0 != .declare_host_lost } : allowed

        // Every card keeps its referenced screenshot claim; cards whose type
        // carries §9's summary layer also get an inline text claim, whose
        // digest is computed over the content so the mock's binding check and
        // the fixture can never disagree. The purely mechanical types
        // (system_health, and the retired blocked) carry daemon facts alone
        // (§9), so they stay text-free.
        var agentClaims: [Components.Schemas.AgentClaim] = [
            agentClaim(
                label: "screenshot",
                artifactID: "art-img-\(key)",
                digest: claimDigest,
                provenance: claimProvenance
            )
        ]
        if type == .spec_approval {
            let specification = """
                # Authentication Migration

                ## Intent
                Migrate session tokens without interrupting active clients.

                ## Order
                1. Add the new token columns.
                2. Backfill active sessions.
                3. Switch reads to the new columns.

                ## Rollback
                Implicit rollback after a failed deploy.

                ## Verification
                - Run the migration suite against a production-shaped snapshot.

                Reads go through *the new reader* with `TokenStore.read` per [the token RFC](https://example.invalid/rfc) and keep <b>every</b> **active session**.
                """
            agentClaims[0] = agentClaim(
                label: "Specification",
                artifactID: "spec-run-spec_approval-1",
                digest: MockContractValidation.sha256Digest(of: specification),
                provenance: claimProvenance,
                text: .init(media_type: .text_sol_markdown, content: specification))
        }
        // Section 9's agent_question card is self-contained: the typed
        // decisions on the item say what is blocked and enumerate the
        // options, and the item's Question claim carries the same decisions
        // as the content-addressed artifact the asking invocation wrote
        // (the daemon's agent_question producers, #990).
        if type == .agent_question {
            agentClaims.insert(
                jsonClaim(
                    label: agentQuestionClaimLabel,
                    artifactID: "decisions-inv-\(key)",
                    body: agentQuestionDecisionsJSON,
                    provenance: claimProvenance),
                at: 0)
        }
        if type != .system_health, type != .blocked {
            let summary =
                switch type {
                case .review_dispute:
                    "**P1 shadow finding** at `daemon/main.go:42`: the sampled reviewer found a blocking defect."
                case .execution_failure:
                    "The **build** attempt likely failed because the fixture's generated client is stale."
                case .spec_approval:
                    specApprovalSummary
                case .agent_question, .review_diminishing_returns,
                    .review_contradiction, .review_configuration, .finding_adjudication,
                    .ready_for_final_review, .publish_blocked, .task_proposal,
                    .effect_proposal:
                    "Work on **\(key)** is ready; one decision is open."
                case .system_health, .blocked:
                    preconditionFailure("Mechanical cards never carry agent claims")
                case .unknown:
                    preconditionFailure("no fixture for an unknown attention type")
                }
            let label =
                switch type {
                case .review_dispute: "Shadow finding review-fixture"
                case .execution_failure: "Likely cause (unverified)"
                case .spec_approval, .agent_question, .review_diminishing_returns,
                    .review_contradiction, .review_configuration, .finding_adjudication,
                    .ready_for_final_review, .publish_blocked, .task_proposal,
                    .effect_proposal:
                    "freeside.summary"
                case .system_health, .blocked:
                    preconditionFailure("Mechanical cards never carry agent claims")
                case .unknown:
                    preconditionFailure("no fixture for an unknown attention type")
                }
            agentClaims.append(
                agentClaim(
                    label: label,
                    artifactID: "art-sum-\(key)",
                    digest: MockContractValidation.sha256Digest(of: summary),
                    provenance: claimProvenance,
                    text: .init(media_type: .text_sol_markdown, content: summary)
                ))
            if type == .review_dispute || type == .execution_failure {
                let summary = "Work on **\(key)** stopped; the diagnostic claim above needs a decision."
                agentClaims.append(
                    agentClaim(
                        label: "freeside.summary",
                        artifactID: "art-summary-\(key)",
                        digest: MockContractValidation.sha256Digest(of: summary),
                        provenance: claimProvenance,
                        text: .init(media_type: .text_sol_markdown, content: summary)
                    ))
            }
        }
        // A task-proposal or effect-proposal item is the exact store-derived
        // carrier for one proposal digest. Unlike ordinary attention cards it
        // has no agent claims, so its single artifact digest equals the proposal
        // digest: the daemon's facts reads require exactly that
        // (GetTaskProposalFacts, GetEffectProposalFacts), so the fixture must
        // match or it would serve a snapshot the daemon rejects.
        if type == .task_proposal || type == .effect_proposal {
            agentClaims = []
        }

        // The daemon-derived commit-plan notice (plan §5.6) rides the review
        // card in the seeded inbox, matching the daemon's golden fixture: a
        // present plan a single_commit repository consumed but did not
        // honor. Every other card keeps the null render.
        let commitPlanNotice: Components.Schemas.AttentionItem.commit_plan_noticePayload? =
            type == .ready_for_final_review ? .init(value1: .present_but_not_honored) : nil
        let prReference: Components.Schemas.AttentionItem.pr_referencePayload? =
            type == .ready_for_final_review
            ? .init(value1: .init(repo: "owner/repo", number: 123)) : nil
        let readiness: Components.Schemas.AttentionItem.readinessPayload? =
            type == .ready_for_final_review
            ? .init(
                value1: .init(
                    _class: .ready_clean,
                    evaluation_set_digest: "sha256:evaluation-clean"
                ))
            : nil
        let readinessDetail: Components.Schemas.AttentionItem.readiness_detailPayload? =
            type == .ready_for_final_review
            ? .init(value1: cleanReadinessDetail(head: prHeadSHA)) : nil
        let yieldHistory: Components.Schemas.AttentionItem.yield_historyPayload?
        switch type {
        case .ready_for_final_review:
            yieldHistory = .init(
                value1: .init(
                    rounds: [
                        .init(
                            round: 1, findings_ingested: 2, new_findings: 2,
                            recurring_findings: 0, fixed: 1, declined: 0, deferred: 1,
                            outcome: .findings),
                        // Round 1 was not audited. The last round never
                        // carries a verdict.
                        .init(
                            round: 2, findings_ingested: 2, new_findings: 1,
                            recurring_findings: 1, fixed: 1, declined: 1, deferred: 0,
                            outcome: .findings, drift_verdict: .converged),
                        .init(
                            round: 3, findings_ingested: 0, new_findings: 0,
                            recurring_findings: 0, fixed: 0, declined: 0, deferred: 0,
                            outcome: .clean),
                    ],
                    terminal_outcome: .clean
                ))
        case .review_diminishing_returns:
            yieldHistory = .init(
                value1: .init(
                    rounds: [
                        // Round 1 has no predecessor, so its two pairs are
                        // the same comparison. Round 2 carries no metrics:
                        // an omitted diff_metrics is how a gap shows. Rounds
                        // 1 and 2 were audited; round 3 is the last round, so
                        // it carries no drift_verdict.
                        .init(
                            round: 1, findings_ingested: 4, new_findings: 4,
                            recurring_findings: 0, fixed: 2, declined: 1, deferred: 1,
                            outcome: .findings,
                            diff_metrics: .init(
                                cumulative: .init(
                                    files_changed: 4, additions: 120, deletions: 8,
                                    base_sha: "deadbeef", head_sha: "0a1b2c3d"),
                                round: .init(
                                    files_changed: 4, additions: 120, deletions: 8,
                                    base_sha: "deadbeef", head_sha: "0a1b2c3d")),
                            drift_verdict: .over_hardened),
                        .init(
                            round: 2, findings_ingested: 3, new_findings: 1,
                            recurring_findings: 2, fixed: 1, declined: 1, deferred: 1,
                            outcome: .findings, drift_verdict: .stuck),
                        .init(
                            round: 3, findings_ingested: 3, new_findings: 0,
                            recurring_findings: 3, fixed: 0, declined: 2, deferred: 1,
                            outcome: .findings,
                            diff_metrics: .init(
                                cumulative: .init(
                                    files_changed: 6, additions: 210, deletions: 14,
                                    base_sha: "deadbeef", head_sha: prHeadSHA),
                                round: .init(
                                    files_changed: 2, additions: 35, deletions: 3,
                                    base_sha: "4e5f6a7b", head_sha: prHeadSHA))),
                    ],
                    terminal_outcome: .findings
                ))
        case .spec_approval, .execution_failure, .agent_question, .review_dispute,
            .review_contradiction, .review_configuration, .finding_adjudication,
            .publish_blocked, .task_proposal, .effect_proposal, .system_health, .blocked, .unknown:
            yieldHistory = nil
        }
        let reviewRecoveryBinding: Components.Schemas.AttentionItem.review_recovery_bindingPayload? =
            type == .review_contradiction
            ? .init(
                value1: .init(
                    run_id: "run-\(key)",
                    invocation_id: "review-run-\(key)-1",
                    round: 1,
                    base_sha: "beefcafe",
                    head_sha: "cafebabe",
                    failure_digest: "sha256:failure-\(key)"
                ))
            : nil
        let reviewConfigurationRecovery: Components.Schemas.AttentionItem.review_configuration_recoveryPayload? =
            type == .review_configuration
            ? .init(
                value1: .init(
                    run_id: "run-\(key)",
                    invocation_id: "review-run-\(key)-2",
                    round: 2,
                    base_sha: "beefcafe",
                    head_sha: "cafebabe",
                    failure_digest: "sha256:failure-\(key)",
                    repo: "owner/repo",
                    repository_id: 84_958_515,
                    superseded_profile_digest: "sha256:profile-\(key)"
                ))
            : nil
        let codexReenrollmentRecovery: Components.Schemas.AttentionItem.codex_reenrollment_recovery_bindingPayload? =
            type == .system_health
            ? .init(
                value1: .init(
                    auth_identity_id: "codex-primary",
                    lease_fence: 4,
                    auth_store_digest: "sha256:replacement-store",
                    access_token_expires_at: Date(timeIntervalSince1970: 1_786_502_645)
                ))
            : nil
        let findingAdjudication: Components.Schemas.AttentionItem.finding_adjudicationPayload? =
            type == .finding_adjudication
            ? .init(
                value1: .init(
                    run_id: "run-\(key)",
                    round: 3,
                    adjudication_digest: "sha256:adjudication-\(key)",
                    proposals: [
                        .init(
                            finding_id: "review-finding-17",
                            finding_message:
                                "Command handler retries without preserving the write-once command identity.",
                            finding_location: .init(
                                value1: .init(
                                    path: "daemon/internal/signet/service.go",
                                    start_line: 214, end_line: 227)),
                            producer: .model,
                            goal_relationship: .contradictory,
                            route: .decline,
                            rationale:
                                "The finding assumes a retry guarantee the approved work-unit contract explicitly rejects.",
                            evidence: [
                                "service.go:214 re-derives the command id on each retry",
                                "the contract requires a stable command identity",
                            ],
                            cited_rules: [
                                "AGENTS.md: fail correctly",
                                "Issue contract: preserve write-once command identity",
                            ],
                            assumptions: [
                                "The caller can retry after losing the first response."
                            ],
                            open_questions: [
                                "Should the follow-up also add a durability metric?"
                            ],
                            confidence: .init(value1: .high),
                            offered_alternatives: [
                                .init(
                                    route: .dispute,
                                    consequence:
                                        "Park the run: nothing is declined, fixed, or published.")
                            ]
                        ),
                        .init(
                            finding_id: "review-finding-18",
                            finding_message:
                                "Review-level observation: the change lacks a regression test.",
                            finding_location: nil,
                            producer: .engine_model,
                            goal_relationship: .required,
                            compatibility: .init(value1: .allowed),
                            route: .remediate,
                            rationale:
                                "The model judged this finding required, and the daemon verified that remediation stays inside the declared paths.",
                            evidence: [
                                "no test file accompanies the changed handler"
                            ],
                            cited_rules: [
                                "Issue contract: preserve declared-path authority"
                            ],
                            assumptions: [],
                            open_questions: [],
                            confidence: .init(value1: .high),
                            offered_alternatives: []
                        ),
                    ]
                ))
            : nil

        let recommendation: Components.Schemas.AttentionItem.recommendationPayload? =
            findingAdjudication.map { binding in
                .init(
                    value1: .init(
                        action: .accept_recommended_route,
                        reason: "Decline review-finding-17. Fix review-finding-18 in this PR.",
                        source: .agent_judgment,
                        provenance: .init(
                            agent_judgment: .init(
                                value1: .init(
                                    judgment_site: .finding_adjudicator,
                                    invocation_id: "adjudicator-run-\(key)-3",
                                    artifact_digest: binding.value1.adjudication_digest
                                ))),
                        confidence: .init(value1: .high)
                    ))
            }
        let decisionSurface = Components.Schemas.DecisionSurfaceRef(
            epoch: 1,
            digest: MockContractValidation.sha256Digest(of: "decision-surface-\(key)-1")
        )

        let displayNames = Components.Schemas.AttentionItem.display_namesPayload(
            value1: .init(
                project: .init(text: "owner/repo", source: .name),
                task: .init(text: "#724", source: .name)
            ))
        let billableCost: Components.Schemas.AttentionItem.billable_cost_so_farPayload? =
            type == .review_diminishing_returns
            ? .init(value1: .init(currency: "USD", amount: "42.75", invocations: 6, complete: false))
            : nil
        let executionFailure: Components.Schemas.AttentionItem.execution_failurePayload? =
            type == .execution_failure
            ? .init(
                value1: .init(
                    outcome: .failed, cause: .invalid_configuration, stage: .implementation,
                    invocation_id: "inv-\(key)",
                    offered_manifests: [
                        .init(
                            name: "No network verification",
                            egress_profile: .clean_verification,
                            digest: MockContractValidation.capabilityManifestDigest(
                                name: "No network verification",
                                egressProfile: "clean_verification")),
                        .init(
                            name: "Provider web read",
                            egress_profile: .provider_web_read,
                            digest: MockContractValidation.capabilityManifestDigest(
                                name: "Provider web read",
                                egressProfile: "provider_web_read")),
                    ],
                    admitted: .init(
                        value1: RunFixtures.writerAdmission(
                            "inv-\(key)", at: createdInstant.addingTimeInterval(-600)))))
            : nil
        let publishBlock: Components.Schemas.AttentionItem.publish_blockPayload? =
            type == .publish_blocked
            ? .init(
                value1: .init(
                    trust_rule: .init(value1: .trust_profile_drift)
                ))
            : nil
        let diffStats: Components.Schemas.AttentionItem.diff_statsPayload? =
            type == .ready_for_final_review
            ? .init(
                value1: .init(
                    files_changed: 12, additions: 240, deletions: 31,
                    base_sha: "deadbeef", head_sha: "cafebabe"
                ))
            : nil
        let blockedOn: Components.Schemas.AttentionItem.blocked_onPayload? =
            type == .blocked
            ? .init(
                value1: .init(
                    kind: .spec_approval, since: createdInstant,
                    item_id: "item-spec_approval"
                ))
            : nil
        let healthDiagnostic: Components.Schemas.AttentionItem.health_diagnosticPayload? =
            type == .system_health
            ? .init(
                value1: .init(
                    code: "run_projection.unavailable", impairs: .run_visibility
                ))
            : nil
        let agentQuestion: Components.Schemas.AttentionItem.agent_questionPayload? =
            type == .agent_question
            ? .init(
                value1: .init(
                    stage: .implementation, invocation_id: "inv-\(key)",
                    kind: .init(value1: .owner_decision),
                    decisions: agentQuestionDecisions))
            : nil
        let reviewDiminishing: Components.Schemas.AttentionItem.review_diminishingPayload? =
            type == .review_diminishing_returns
            ? .init(value1: .init(cause: .low_value_streak))
            : nil
        let reviewDispute: Components.Schemas.AttentionItem.review_disputePayload? =
            type == .review_dispute
            ? .init(
                value1: .init(
                    run_id: "run-\(key)", round: 2,
                    finding_ids: ["finding-1", "finding-2"],
                    completion_evidence: "sha256:review-completion"
                ))
            : nil

        let item = Components.Schemas.AttentionItem(
            id: "item-\(key)",
            project_id: "proj-1",
            subject: subject,
            _type: type,
            priority: priority,
            reason: reason(type: type),
            requested_decision: actions,
            recommendation: recommendation,
            decision_surface: decisionSurface,
            evidence_snapshot: [
                .init(
                    id: "art-log-\(key)",
                    _type: .verify_log,
                    digest: evidenceDigest,
                    provenance: provenance,
                    publish_eligible: true,
                    metadata: evidenceMetadata(
                        mediaType: .text_sol_plain,
                        sizeBytes: Data("verify log for \(key)\n".utf8).count)
                )
            ],
            agent_claims: agentClaims,
            artifact_digests: (agentClaims.map(\.digest) + [evidenceDigest]
                + (findingAdjudication.map { [$0.value1.adjudication_digest] } ?? [])).sorted(),
            pr_head_sha: prHeadSHA,
            pr_reference: prReference,
            readiness: readiness,
            readiness_detail: readinessDetail,
            yield_history: yieldHistory,
            commit_plan_notice: commitPlanNotice,
            review_recovery_binding: reviewRecoveryBinding,
            codex_reenrollment_recovery_binding: codexReenrollmentRecovery,
            review_configuration_recovery: reviewConfigurationRecovery,
            finding_adjudication: findingAdjudication,
            display_names: displayNames,
            billable_cost_so_far: billableCost,
            execution_failure: executionFailure,
            publish_block: publishBlock,
            diff_stats: diffStats,
            blocked_on: blockedOn,
            health_diagnostic: healthDiagnostic,
            review_dispute: reviewDispute,
            spec_revision: nil,
            agent_question: agentQuestion,
            review_diminishing: reviewDiminishing,
            item_version: 1,
            interruption_class: interruption,
            conversation_id: type == .spec_approval ? "conv-item-spec_approval" : nil,
            timing: .init(
                delivery_count: 0,
                first_submitted_at: nil,
                first_accepted_at: nil,
                first_opened_at: nil,
                submit_to_first_open: nil
            ),
            created_at: createdInstant,
            expires_when: nil,
            decided_at: nil,
            posture: type == .system_health ? .init(value1: .advisory) : nil,
            status: type == .blocked ? .superseded : .open
        )
        return .init(as_of_revision: 1, entity_version: 1, item: item)
    }

    /// A single-finding `finding_adjudication` card whose recommended route is
    /// `route`, with the consequence-led `reason` and recommendation text the
    /// daemon writes for it (#1551). Supported for the routes a single-finding
    /// card shows in practice: `remediate` (a post-Discuss revision),
    /// `park_revision`, and `park_separate_work`.
    public static func findingAdjudicationFixture(
        route: Components.Schemas.AdjudicationRoute
    ) -> Components.Schemas.AttentionItemSnapshot {
        let findingID = "review-finding-17"
        let reason: String
        let recommendation: String
        let goal: Components.Schemas.GoalRelationship = .required
        let compatibility: Components.Schemas.WorkUnitCompatibility
        let producer: Components.Schemas.AdjudicationProducer
        let rationale: String
        let located = "\(findingID) (reported at daemon/internal/signet/service.go:214-227)"
        switch route {
        case .remediate:
            compatibility = .allowed
            producer = .engine_model
            rationale =
                "The retry must keep the command identity the contract requires, and the fix stays inside the declared paths."
            reason =
                "Changed after Discuss: \(findingID) moved from \"Park: needs separate work\" to \"Fix in this PR\".\n"
                + "Accepting starts a remediator that edits this PR. It may change only the run's allowed paths "
                + "(daemon/internal/signet/**, docs/signet.md), not just where a finding was reported. "
                + "The updated PR is then reviewed again.\n"
                + "\(located): Fix in this PR."
            recommendation = "Fix \(findingID) in this PR."
        case .park_revision:
            compatibility = .work_unit_revision_required
            producer = .model
            rationale =
                "Keeping the command identity stable changes the retry contract the work unit approved."
            reason =
                "Accepting parks the run: nothing is fixed or published.\n"
                + "\(located): Park: revise the work unit. It isn't fixed in this run. "
                + "Use Discuss to argue for fixing it in this PR."
            recommendation = "Park the run: \(findingID) needs a revised work unit."
        case .park_separate_work:
            compatibility = .separate_work_required
            producer = .model
            rationale =
                "The retry path belongs to the command service, which this work unit doesn't own."
            reason =
                "Accepting parks the run: nothing is fixed or published.\n"
                + "\(located): Park: needs separate work. It isn't fixed in this run. "
                + "Use Discuss to argue for fixing it in this PR."
            recommendation = "Park the run: \(findingID) needs separate work."
        case .attention_human_decision, .park_unknown, ._defer, .decline, .dispute,
            .attention_unclear, .unknown:
            preconditionFailure("no single-finding fixture for route \(route.rawValue)")
        }

        var snapshot = fixture(type: .finding_adjudication)
        let key = "finding_adjudication-\(route.rawValue)"
        let digest = "sha256:adjudication-\(key)"
        guard var binding = snapshot.item.finding_adjudication?.value1,
            var proposal = binding.proposals.first
        else {
            preconditionFailure("finding_adjudication fixture has no proposal")
        }
        proposal.producer = producer
        proposal.goal_relationship = goal
        proposal.compatibility = .init(value1: compatibility)
        proposal.route = route
        proposal.rationale = rationale
        proposal.confidence = .init(value1: .high)
        proposal.offered_alternatives = []
        binding.proposals = [proposal]
        binding.adjudication_digest = digest

        snapshot.item.id = "item-\(key)"
        snapshot.item.reason = reason
        snapshot.item.requested_decision = [.accept_recommended_route, .discuss, .stop]
        snapshot.item.finding_adjudication = .init(value1: binding)
        snapshot.item.recommendation?.value1.reason = recommendation
        snapshot.item.recommendation?.value1.provenance.agent_judgment?.value1.artifact_digest = digest
        snapshot.item.decision_surface = .init(
            epoch: 1,
            digest: MockContractValidation.sha256Digest(of: "decision-surface-\(key)-1"))
        snapshot.item.artifact_digests =
            (snapshot.item.artifact_digests.filter {
                $0.hasPrefix("sha256:adjudication-") == false
            } + [digest]).sorted()
        return snapshot
    }

    /// The two-finding `finding_adjudication` card with finding messages of
    /// the length a reviewer writes: an explanation of a sentence or two,
    /// where the default fixture carries one line each. The layout budget is
    /// measured against this card, so it cannot pass on fixture brevity
    /// (#1033, #1141).
    public static func findingAdjudicationRealisticMessages()
        -> Components.Schemas.AttentionItemSnapshot
    {
        var snapshot = fixture(type: .finding_adjudication)
        snapshot.item.id = "item-finding-realistic-messages"
        guard var binding = snapshot.item.finding_adjudication?.value1,
            binding.proposals.count == 2
        else {
            preconditionFailure("finding_adjudication fixture does not bind two proposals")
        }
        binding.proposals[0].finding_message =
            "The command handler re-derives the command id on every retry, so a client that "
            + "resends after losing the first response records a second command instead of "
            + "resolving to the one already written."
        binding.proposals[1].finding_message =
            "The change adds a retry path to the command handler, but no regression test covers "
            + "a resend after a lost response, so the write-once identity can break again "
            + "without any check failing."
        // Reasons of the length an adjudicator writes, so the budget and the
        // screenshots draw them clamped (#2608).
        binding.proposals[0].rationale =
            "The finding assumes the handler should retry with a fresh command identity. The "
            + "approved specification makes command identity write-once at the daemon boundary: a "
            + "retry re-sends the same identity, and the store rejects a second write. The path "
            + "the reviewer cites is the client's resend, which already keeps the identity."
        binding.proposals[1].rationale =
            "The finding is inside the goal: the change adds the retry path, so the test that "
            + "pins it belongs to the same work unit. The daemon checked that a fix touches only "
            + "the handler and its tests, which are inside the declared paths, so the remediator "
            + "can add the case without widening the run's authority."
        snapshot.item.finding_adjudication = .init(value1: binding)
        return snapshot
    }

    /// The realistic card binding six findings, each with a distinct id,
    /// for the layout budget at a count where every reason clamps to one
    /// line (#2608).
    public static func findingAdjudicationSixFindings()
        -> Components.Schemas.AttentionItemSnapshot
    {
        var snapshot = findingAdjudicationRealisticMessages()
        snapshot.item.id = "item-finding-six-findings"
        guard let binding = snapshot.item.finding_adjudication?.value1 else {
            preconditionFailure("finding_adjudication fixture does not bind a proposal")
        }
        let pair = binding.proposals
        var proposals: [Components.Schemas.FindingAdjudicationProposal] = []
        for index in 0..<6 {
            var proposal = pair[index % pair.count]
            proposal.finding_id = "review-finding-\(17 + index)"
            proposals.append(proposal)
        }
        snapshot.item.finding_adjudication?.value1.proposals = proposals
        return snapshot
    }

    /// The routed dispute with messages of the length a reviewer writes,
    /// for the layout budget: both run to 180 characters or more, as the
    /// finding-adjudication card's realistic messages do (#1141).
    public static func routedReviewDisputeRealisticMessages()
        -> Components.Schemas.AttentionItemSnapshot
    {
        var snapshot = routedReviewDispute()
        snapshot.item.id = "production-review-run-review_dispute-realistic"
        guard var findings = snapshot.item.review_dispute?.value1.findings, findings.count == 2 else {
            preconditionFailure("routed review_dispute fixture does not carry two findings")
        }
        findings[0].message =
            "A retry can apply the same update twice. The retry path re-sends the update after a "
            + "lost response without the idempotency key the first attempt used, so the store "
            + "records a second write."
        findings[1].message =
            "Document how operators recover interrupted updates. The change adds a resumable update, "
            + "but nothing says what an operator checks or runs when one stops halfway through "
            + "its batch of records."
        snapshot.item.review_dispute?.value1.findings = findings
        return snapshot
    }

    /// The realistic card with one message a reviewer split into a short
    /// first sentence and a second one with a code span, so the head runs
    /// in the title and the rest draws under it (#2060).
    public static func findingAdjudicationMarkdownMessages()
        -> Components.Schemas.AttentionItemSnapshot
    {
        var snapshot = findingAdjudicationRealisticMessages()
        snapshot.item.id = "item-finding-markdown-messages"
        guard var binding = snapshot.item.finding_adjudication?.value1 else {
            preconditionFailure("finding_adjudication fixture does not bind a proposal")
        }
        binding.proposals[0].finding_message =
            "The command handler re-derives the command id on every retry. A client that resends "
            + "after losing the first response records a second `command_id` instead of resolving "
            + "to the one already written."
        snapshot.item.finding_adjudication = .init(value1: binding)
        return snapshot
    }

    private static func headIndependent(
        key: String
    ) -> Components.Schemas.EvidenceProvenance {
        .head_independent(
            .init(
                producer_class: .daemon,
                producer_invocation_id: "inv-\(key)",
                head_binding: .head_independent,
                verification_recipe_digest: AttentionFixtures.approvedRecipeDigest,
                sensitivity_class: .normal
            ))
    }

    private static func claimHeadIndependent(
        key: String
    ) -> Components.Schemas.ClaimProvenance {
        .head_independent(
            .init(
                producer_class: .agent,
                producer_invocation_id: "inv-agent-\(key)",
                head_binding: .head_independent,
                verification_recipe_digest: nil,
                sensitivity_class: .normal
            ))
    }

    /// Valid claim metadata (plan §5.15): the claim channel, a fixed
    /// creation instant, and a media type that agrees with any inline text
    /// (the daemon rejects a text claim whose media type disagrees). A
    /// no-text claim carries the fixture screenshot's image/png. The stored
    /// availability is arbitrary because the mock recomputes it from its byte
    /// store on every read; `.available` matches the daemon's producer stamp.
    static func claimMetadata(
        text: Components.Schemas.ClaimText?
    ) -> Components.Schemas.EvidenceMetadata {
        let mediaType: Components.Schemas.EvidenceMediaType
        let sizeBytes: Int
        if let text {
            mediaType = text.media_type == .text_sol_markdown ? .text_sol_markdown : .text_sol_plain
            sizeBytes = text.content.utf8.count
        } else {
            mediaType = .image_sol_png
            sizeBytes = fixtureImagePNG.count
        }
        return .init(
            media_type: mediaType,
            size_bytes: Int64(sizeBytes),
            created_at: createdInstant,
            source: .claim,
            availability: .available)
    }

    /// The label the daemon's agent_question producers give the decisions
    /// claim. Keep in sync with domain.AgentQuestionClaimLabel.
    public static let agentQuestionClaimLabel = "Question"

    /// The decisions the fixture's agent_question card carries: one blocked
    /// implementer question with two labeled options and a recommendation
    /// that names one label exactly (domain.ValidateDecisions).
    public static let agentQuestionDecisions: [Components.Schemas.Decision] = [
        .init(
            question: "Which order should the migration run in?",
            why_blocking:
                "Implementation is blocked until this is answered; the implementer will not choose an order on its own.",
            options: [
                .init(
                    label: "Store first, then API",
                    tradeoffs:
                        "Existing rows migrate before any client can read them, and the API keeps the old shape for one release."
                ),
                .init(
                    label: "API first, then store",
                    tradeoffs:
                        "Clients move immediately, and the daemon reads both shapes until the store migration lands."
                ),
            ],
            recommendation: "Store first, then API")
    ]

    /// The canonical bytes of the decisions artifact the Question claim
    /// names: sorted keys, no whitespace, the daemon's encoding of the same
    /// array.
    static var agentQuestionDecisionsJSON: Data {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        // The fixture decisions are static literals, so encoding cannot fail.
        return (try? encoder.encode(agentQuestionDecisions)) ?? Data()
    }

    /// A labeled agent claim over a JSON artifact with valid claim-channel
    /// metadata for its bytes.
    static func jsonClaim(
        label: String,
        artifactID: String,
        body: Data,
        provenance: Components.Schemas.ClaimProvenance
    ) -> Components.Schemas.AgentClaim {
        .init(
            label: label,
            artifact_id: artifactID,
            digest: MockContractValidation.sha256Digest(of: String(decoding: body, as: UTF8.self)),
            provenance: provenance,
            text: nil,
            metadata: .init(
                media_type: .application_sol_json,
                size_bytes: Int64(body.count),
                created_at: createdInstant,
                source: .claim,
                availability: .available))
    }

    /// A labeled agent claim carrying valid claim-channel metadata derived
    /// from its inline text (or the fixture image when it has none).
    static func agentClaim(
        label: String,
        artifactID: String,
        digest: Components.Schemas.Digest,
        provenance: Components.Schemas.ClaimProvenance,
        text: Components.Schemas.ClaimText? = nil
    ) -> Components.Schemas.AgentClaim {
        .init(
            label: label,
            artifact_id: artifactID,
            digest: digest,
            provenance: provenance,
            text: text,
            metadata: claimMetadata(text: text))
    }

    /// Valid run-channel evidence metadata (plan §5.15) for the fixture's
    /// verify-log artifact. Availability is recomputed by the mock on read.
    static func evidenceMetadata(
        mediaType: Components.Schemas.EvidenceMediaType,
        sizeBytes: Int
    ) -> Components.Schemas.EvidenceMetadata {
        .init(
            media_type: mediaType,
            size_bytes: Int64(sizeBytes),
            created_at: createdInstant,
            source: .run,
            availability: .available)
    }

    /// The `spec_approval` fixture's `freeside.summary` claim text, which is
    /// also its `reason`: the daemon's `acceptSpecification` writes both from
    /// the agent's summary, so a fixture that gave them different sentences
    /// hid the duplication the card used to render (#1098).
    static let specApprovalSummary = "Work on **spec_approval** is ready; one decision is open."

    private static func reason(type: Components.Schemas.AttentionType) -> String {
        switch type {
        case .spec_approval:
            return specApprovalSummary
        case .execution_failure:
            return "the build stage failed twice on the same test"
        case .agent_question:
            return "the agent needs a decision on the migration order"
        case .review_diminishing_returns:
            return "review rounds are surfacing only marginal nits"
        case .review_dispute:
            return "the agent disputes a review finding as contrived"
        case .review_contradiction:
            return "review contradicted its execution contract"
        case .review_configuration:
            return "the trust profile no longer approves the reviewer configuration"
        case .finding_adjudication:
            return "a review finding needs an operator-selected disposition"
        case .ready_for_final_review:
            return "checks are green and the diff is ready"
        case .publish_blocked:
            return "trust evaluation failed for the candidate branch"
        case .task_proposal:
            return "a scan proposes a dependency-update run"
        case .effect_proposal:
            return "a scan proposes an effect run"
        case .system_health:
            return "active-resource observation is temporarily unavailable"
        case .blocked:
            // Consistent with the typed blocked_on wait the card leads with.
            return "the run is waiting on specification approval"
        case .unknown:
            preconditionFailure("no fixture for an unknown attention type")
        }
    }
}
