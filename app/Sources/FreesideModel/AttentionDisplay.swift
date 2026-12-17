import Foundation
import FreesideAPI

package enum AttentionDisplay {
    package struct BindingRow: Equatable {
        package let label: String
        package let value: String

        package init(label: String, value: String) {
            self.label = label
            self.value = value
        }
    }

    package struct FactRow: Equatable, Identifiable {
        package enum Form: Equatable {
            case plain
            case diffs([DiffCounts])
            case posture(Components.Schemas.HealthPosture)
            case item(id: String)
            case task(id: String)
            case link(URL)
            case instant(Date)
            case prose
            case offers([Offer])
        }

        package struct Offer: Equatable {
            package let enrollment: String
            package let reading: String
        }

        package let label: String
        package let value: String
        package let monospaced: Bool
        package let form: Form

        package var id: String { label }

        package init(_ label: String, _ value: String, monospaced: Bool = false) {
            self.label = label
            self.value = value
            self.monospaced = monospaced
            self.form = .plain
        }

        init(_ label: String, prose: String) {
            self.label = label
            self.value = prose
            self.monospaced = false
            self.form = .prose
        }

        init(_ label: String, posture: Components.Schemas.HealthPosture) {
            self.label = label
            self.value = AttentionDisplay.label(posture)
            self.monospaced = false
            self.form = .posture(posture)
        }

        init(_ label: String, _ value: String, linkingItem id: String) {
            self.label = label
            self.value = value
            self.monospaced = false
            self.form = .item(id: id)
        }

        init(_ label: String, _ value: String, linkingTask id: String) {
            self.label = label
            self.value = value
            self.monospaced = false
            self.form = .task(id: id)
        }

        init(_ label: String, _ value: String, linking url: URL?) {
            self.label = label
            self.value = value
            self.monospaced = url == nil
            self.form = url.map(Form.link) ?? .plain
        }

        init(_ label: String, instant: Date, now: Date, locale: Locale, timeZone: TimeZone) {
            self.label = label
            self.value = FreesideFormat.shortTime(instant, now: now, locale: locale, timeZone: timeZone)
            self.monospaced = false
            self.form = .instant(instant)
        }

        init(_ label: String, diffs: [DiffCounts]) {
            self.label = label
            self.value = DiffCounts.plain(diffs)
            self.monospaced = true
            self.form = .diffs(diffs)
        }

        init(_ label: String, offers: [Offer]) {
            self.label = label
            self.value = offers.map { "\($0.enrollment) · \($0.reading)" }.joined(separator: "\n")
            self.monospaced = false
            self.form = .offers(offers)
        }
    }

    struct SubjectLine: Equatable {
        let lead: String
        let identifier: String?
    }

    package struct RowContext: Equatable {
        package struct Segment: Equatable {
            package let value: String
            let isIdentifier: Bool
            package var isAgentClaim = false
        }

        package let project: Segment
        package let workUnit: Segment?
    }

    package struct CopyableSubjectReference: Equatable {
        package let label: String
        package let value: String
    }

    package static func title(_ type: Components.Schemas.AttentionType) -> String {
        switch type {
        case .spec_approval: return "Spec Approval"
        case .execution_failure: return "Execution Failure"
        case .agent_question: return "Agent Question"
        case .review_diminishing_returns: return "Diminishing Returns"
        case .review_dispute: return "Review Dispute"
        case .review_contradiction: return "Review Contradiction"
        case .review_configuration: return "Review Configuration"
        case .finding_adjudication: return "Finding Adjudication"
        case .ready_for_final_review: return "Ready for Final Review"
        case .publish_blocked: return "Publish Blocked"
        case .task_proposal: return "Task Proposal"
        case .effect_proposal: return "Effect Proposal"
        case .system_health: return "System Health"
        case .blocked: return "Blocked"
        case .unknown: return "Unrecognized Item"
        }
    }

    package static func title(_ item: Components.Schemas.AttentionItem) -> String {
        guard item._type == .ready_for_final_review,
            item.readiness?.value1._class == .ready_degraded
        else { return title(item._type) }
        return "Ready for Final Review (Degraded)"
    }

    static func hasExternalDisputedFindings(_ item: Components.Schemas.AttentionItem) -> Bool {
        item.requested_decision.contains(.adjudicate_findings)
            && item.review_dispute?.value1.findings?.contains(where: { $0.external != nil }) == true
    }

    package static func disputeRouteLabel(
        _ route: Components.Schemas.AdjudicationRoute, external: Bool
    ) -> String {
        guard external else { return label(route) }
        switch route {
        case .remediate: return "Fix in This Pull Request"
        case .decline: return "Decline and Reply"
        case ._defer: return "Defer and Reply"
        default: return label(route)
        }
    }

    package static func disputeRouteConsequence(
        _ route: Components.Schemas.AdjudicationRoute, external: Bool
    ) -> String? {
        guard external else { return nil }
        switch route {
        case .remediate: return "Starts remediation in this pull request."
        case .decline: return "Records the outcome and replies in the finding's thread."
        case ._defer: return "Records the outcome and replies in the finding's thread; files no follow-up issue."
        default: return nil
        }
    }

    package static func disputeSettledRoute(
        _ route: Components.Schemas.AdjudicationRoute, external: Bool
    ) -> String {
        switch route {
        case .remediate: return "Freeside chose to fix this in this pull request. Keep it or pick another route."
        case .decline:
            return external
                ? "Freeside chose to decline this finding and reply with its reason. Keep it or pick another route."
                : "Freeside chose to decline this finding. Keep it or pick another route."
        case ._defer:
            return external
                ? "Freeside chose to defer this finding and reply with its reason. Keep it or pick another route."
                : "Freeside chose to defer this finding. Keep it or pick another route."
        default: return "Freeside chose \(label(route).lowercased()). Keep it or pick another route."
        }
    }

    package static func disputeRouteRepliesExternally(
        _ route: Components.Schemas.AdjudicationRoute, external: Bool
    ) -> Bool {
        external && (route == .decline || route == ._defer)
    }

    package static let disputeReplyReasonPlaceholder = "Reason for the reply"

    package static func disputeReplyReasonHint(_ draft: String) -> String {
        let bytes = draft.trimmingCharacters(in: .whitespacesAndNewlines).utf8.count
        if bytes == 0 { return "Required. Posted with the reply in the reviewer's thread." }
        return bytes > Components.Schemas.FindingRouteChoice.maxReasonBytes
            ? "Too long to post. Shorten it to send the reply."
            : "Posted with the reply in the reviewer's thread."
    }

    package static let disputedFindingFavoredMark = "Favored"

    package static func disputedFindingReasonSummary(_ finding: Components.Schemas.DisputedFinding) -> String {
        var parts: [String] = []
        if let adjudication = finding.adjudication {
            if adjudication.lean == nil { parts.append("no favored route") }
            parts.append("\(label(adjudication.confidence).lowercased()) confidence")
        } else {
            parts.append("no adjudication")
        }
        if let external = finding.external { parts.append(external.thread_id) }
        return parts.joined(separator: " · ")
    }

    package static func disputedFindingThreshold(
        _ adjudication: Components.Schemas.DisputedFinding.adjudicationPayload
    ) -> String? {
        guard adjudication.below_threshold else { return nil }
        let confidence = label(adjudication.confidence)
        return adjudication.lean == nil
            ? "\(confidence) confidence is below the dispatch threshold, so the model favors no route."
            : "\(confidence) confidence is below the dispatch threshold, so this is a favored route, not a recommendation."
    }

    package static func disputedFindingUnofferedFavorite(_ finding: Components.Schemas.DisputedFinding) -> String? {
        guard let lean = finding.adjudication?.lean?.value1, !finding.offered_routes.contains(lean) else {
            return nil
        }
        let route = disputeRouteLabel(lean, external: finding.external != nil)
        return "The model favors \(route), which this finding does not offer."
    }

    package static func disputedFindingSource(_ finding: Components.Schemas.DisputedFinding) -> String? {
        let parts = [finding.location.map { findingLocation($0.value1) }, finding.external?.reviewer_login]
            .compactMap { $0 }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    package static let disputedFindingNoAdjudication = "No adjudicator view was recorded for this finding."

    package static func applyFindingRoutesLabel(selected: Int, of total: Int) -> String {
        guard selected > 0 else { return label(.adjudicate_findings) }
        guard selected == total else { return "Apply \(selected) of \(total) Routes" }
        return total == 1 ? "Apply 1 Route" : "Apply \(total) Routes"
    }

    package static func ask(_ item: Components.Schemas.AttentionItem) -> String {
        switch item._type {
        case .spec_approval:
            return "Approve this specification for implementation?"
        case .execution_failure:
            return "How should this failed execution continue?"
        case .agent_question:
            return "How should the agent proceed with this question?"
        case .review_diminishing_returns:
            return "How should review conclude after diminishing returns?"
        case .review_dispute:
            if hasExternalDisputedFindings(item) {
                return "How should these external review findings be handled?"
            }
            return "How should this review dispute be resolved?"
        case .review_contradiction:
            return "Recover review under the approved execution contract?"
        case .review_configuration:
            return "Adopt this reviewer configuration and resume review?"
        case .finding_adjudication:
            return "Which disposition should apply to these review findings?"
        case .ready_for_final_review:
            return "Is this change ready for final GitHub review?"
        case .publish_blocked:
            return publishBlockSentence(item)
        case .task_proposal:
            return proposedTaskName(item).map { "Start \u{201C}\($0)\u{201D}?" } ?? "Start this proposed task?"
        case .effect_proposal:
            return "Approve this proposed effect?"
        case .system_health:
            return findingName(item)
        case .blocked:
            return blockedWaitSentence(item) ?? "What is keeping this run blocked?"
        case .unknown:
            return "Update this app to decide this item."
        }
    }

    package static func ask(
        _ item: Components.Schemas.AttentionItem,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?
    ) -> String {
        guard let ask = currentEffectFacts(item, effectProposalFacts).flatMap(effectApprovalAsk)
        else { return ask(item) }
        return ask
    }

    private static func publishBlockSentence(_ item: Components.Schemas.AttentionItem) -> String {
        let block = item.publish_block?.value1
        let isHeld = block?.hold_reason != nil
        if let pull = item.pr_reference?.value1 {
            let published = "PR #\(pull.number) is open, but"
            if isHeld { return "\(published) publication is on hold." }
            return block?.trust_rule?.value1 == .verification_failed
                ? "\(published) verification failed." : "\(published) a trust check failed."
        }
        if isHeld { return "Publication is on hold." }
        switch block?.trust_rule?.value1 {
        case .recipe_unapproved: return "The verification recipe isn't approved."
        case .verification_failed: return "The candidate branch failed verification."
        case .trust_profile_drift: return "The trust profile changed before publication."
        case .target_base_advanced: return "The target branch moved before publication."
        case .unknown: return "A trust check blocked publication."
        case nil: return "Publication is blocked."
        }
    }

    package static func publishBlockNote(_ item: Components.Schemas.AttentionItem) -> String? {
        guard item._type == .publish_blocked, item.status == .open else { return nil }
        let isPublished = item.pr_reference != nil
        guard item.requested_decision.contains(.rerun_trust_evaluation) else {
            return isPublished ? "The PR is already open. No action here publishes it again." : nil
        }
        return "\(label(.rerun_trust_evaluation, for: item)) checks this candidate against current policy."
            + (isPublished ? " The PR is already open." : " If it passes, Freeside can publish it.")
    }

    package static let acknowledgmentNote =
        "Acknowledging records that you saw this notice. It doesn't fix the condition, and the notice stays open."

    package static func taskStartNote(_ item: Components.Schemas.AttentionItem) -> String? {
        guard item._type == .task_proposal, item.status == .open, item.requested_decision.contains(.start)
        else { return nil }
        return "Starting begins this task's workflow from the exact proposal on this card."
    }

    package static func proposedProject(_ item: Components.Schemas.AttentionItem) -> FactRow {
        let project = rowContext(item).project
        return .init("Project", project.value, monospaced: project.isIdentifier)
    }

    package static func label(_ intent: Components.Schemas.TaskProposalIntent) -> String {
        switch intent {
        case .implement_subject: "Implement the subject"
        }
    }

    private static func proposedTaskName(_ item: Components.Schemas.AttentionItem) -> String? {
        rowContext(item).workUnit.flatMap { $0.isIdentifier ? nil : $0.value }
    }

    package static func proposedTaskNameIsAgentWritten(_ item: Components.Schemas.AttentionItem) -> Bool {
        item._type == .task_proposal && proposedTaskName(item) != nil
            && rowContext(item).workUnit?.isAgentClaim == true
    }

    private static func currentEffectFacts(
        _ item: Components.Schemas.AttentionItem?,
        _ facts: Components.Schemas.EffectProposalFactsSnapshot?
    ) -> Components.Schemas.EffectProposalFactsSnapshot? {
        guard let item, item._type == .effect_proposal, let facts, facts.item_version == item.item_version
        else { return nil }
        return facts
    }

    static func blockedWaitSentence(_ item: Components.Schemas.AttentionItem) -> String? {
        item.blocked_on.map { "Waiting on \(phrase($0.value1.kind))." }
    }

    package static func findingName(_ item: Components.Schemas.AttentionItem) -> String {
        item.health_diagnostic.map { diagnosticLabel($0.value1.code) } ?? "System health finding"
    }

    package static func finishedRowTitle(_ item: Components.Schemas.AttentionItem) -> String {
        "\(title(item)) · \(daemonReason(item) ?? rowSummary(item))"
    }

    package static func spokenRowContext(_ item: Components.Schemas.AttentionItem) -> String {
        let context = rowContext(item)
        guard let workUnit = context.workUnit else { return context.project.value }
        let names = "\(context.project.value) · \(workUnit.value)"
        return workUnit.isAgentClaim ? "\(names), Agent" : names
    }

    private static func daemonReason(_ item: Components.Schemas.AttentionItem) -> String? {
        guard let conclusion = item.conclusion?.value1, conclusion.cause != .decision else { return nil }
        return nonempty(conclusion.reason)
    }

    package static func rowSummary(_ item: Components.Schemas.AttentionItem) -> String {
        if let lead = ConclusionDisplay.leadSentence(item) { return lead }
        switch item._type {
        case .spec_approval:
            return "A specification is ready for approval."
        case .execution_failure:
            return "An execution failed and needs a recovery choice."
        case .agent_question:
            return "The agent needs an answer before it can continue."
        case .review_diminishing_returns:
            return "Review has reached diminishing returns."
        case .review_dispute:
            if hasExternalDisputedFindings(item) {
                return "Choose how to answer each external review finding."
            }
            return "A review finding needs a disposition."
        case .review_contradiction:
            return "Review contradicted the approved execution contract."
        case .review_configuration:
            return "Reviewer configuration no longer matches approved policy."
        case .finding_adjudication:
            if let round = item.finding_adjudication?.value1.round {
                return "Review round \(round) has findings to adjudicate."
            }
            return "Review findings need adjudication."
        case .ready_for_final_review:
            guard let readiness = item.readiness?.value1 else {
                return "Verification status is unavailable; final review is requested."
            }
            if readiness._class == .ready_degraded {
                return "Verification is degraded and needs final review."
            }
            return "Verification is clean and ready for final review."
        case .publish_blocked:
            return "Publication is blocked by a trust-policy check."
        case .task_proposal:
            return "A proposed run is ready to start."
        case .effect_proposal:
            return "A proposed effect is ready to review."
        case .system_health:
            return findingName(item)
        case .blocked:
            return blockedWaitSentence(item) ?? "A run is waiting on a blocker."
        case .unknown:
            return "This app doesn't recognize this kind of item; update it to decide."
        }
    }

    package struct ExecutionFailureFacts: Equatable {
        package let failure: [FactRow]
        package let run: [FactRow]
        package let otherAgents: FactRow?
    }

    package static func executionFailureFacts(
        _ item: Components.Schemas.AttentionItem,
        now: Date,
        pools: [Components.Schemas.UsagePoolSnapshot],
        hosts: ExecutionHostNames = .init(),
        locale: Locale,
        timeZone: TimeZone
    ) -> ExecutionFailureFacts? {
        guard let failure = item.execution_failure?.value1 else { return nil }
        let failureRows: [FactRow] = [
            .init("Outcome", label(failure.outcome)),
            failure.cause.map { .init("Cause", label($0)) },
            .init("Stage", label(failure.stage)),
            failure.handoff_check.map { .init("Check", label($0.check)) },
            failure.handoff_check.map { .init("Evidence", prose: $0.evidence) },
            failure.export_rejection.map { .init("Findings", prose: exportFindings($0.value1)) },
            failure.retry_outlook?.value1 == .would_repeat
                ? .init("Retry", "Would repeat this failure") : nil,
        ].compactMap { $0 }
        let offers = (item.alternate_agents ?? []).map { offer in
            FactRow.Offer(
                enrollment: offer.enrollment,
                reading: AgentChoiceDisplay.reading(
                    for: offer.enrollment, pools: pools, now: now, locale: locale, timeZone: timeZone)
                    ?? "no usage reading")
        }
        return ExecutionFailureFacts(
            failure: failureRows,
            run: [.init("Invocation", failure.invocation_id, monospaced: true)]
                + admittedFailureRows(failure.admitted?.value1, hosts: hosts),
            otherAgents: offers.isEmpty ? nil : .init("Other Agents", offers: offers))
    }

    static func exportFindings(_ rejection: Components.Schemas.ExportRejectionFacts) -> String {
        let lines = rejection.findings.map { finding in
            let kind = finding.kind.replacingOccurrences(of: "_", with: " ")
            return finding.path.map { "\(kind): \($0)" } ?? kind
        }
        let more = rejection.total - rejection.findings.count
        return (lines + (more > 0 ? ["and \(more) more"] : [])).joined(separator: "\n")
    }

    package static func cardFacts(
        _ item: Components.Schemas.AttentionItem,
        now: Date,
        pools: [Components.Schemas.UsagePoolSnapshot] = [],
        hosts: ExecutionHostNames = .init(),
        locale: Locale = .current,
        timeZone: TimeZone = .current
    ) -> [FactRow] {
        switch item._type {
        case .execution_failure:
            guard
                let facts = executionFailureFacts(
                    item, now: now, pools: pools, hosts: hosts, locale: locale, timeZone: timeZone)
            else { return [] }
            return facts.failure + facts.run + [facts.otherAgents].compactMap(\.self)
        case .review_diminishing_returns:
            return [
                item.billable_cost_so_far.map { .init("Cost so Far", costSoFar($0.value1)) },
                diffGrowth(item),
            ].compactMap { $0 }
        case .review_dispute:
            guard let dispute = item.review_dispute?.value1 else { return [] }
            let listed = dispute.findings?.map(\.finding_id) ?? []
            let disputed = listed.isEmpty ? dispute.finding_ids : listed
            let routed = dispute.finding_ids.filter { !disputed.contains($0) }
            var rows: [FactRow] = [
                .init("Run", dispute.run_id, monospaced: true),
                .init("Round", "\(dispute.round)"),
                .init(
                    "Disputed findings",
                    disputed.joined(separator: ", "), monospaced: true),
            ]
            if !routed.isEmpty {
                rows.append(.init("Already routed", routed.joined(separator: ", "), monospaced: true))
            }
            rows.append(.init("Completion evidence", dispute.completion_evidence, monospaced: true))
            return rows
        case .ready_for_final_review:
            var rows: [FactRow] = []
            if let diff = item.diff_stats?.value1 {
                rows.append(.init(diffFactLabel, diffStats(diff)))
            }
            if let check = item.required_check?.value1 {
                rows.append(requiredCheckFact(check))
            }
            rows.append(contentsOf: (item.elapsed_deadlines ?? []).compactMap { elapsedDeadlineFact($0, now: now) })
            return rows
        case .publish_blocked:
            let block = item.publish_block?.value1
            return [
                block?.trust_rule.map {
                    .init($0.value1 == .verification_failed ? "Failed Check" : "Failed Trust Rule", label($0.value1))
                },
                block?.hold_reason.map { .init("Hold Reason", label($0.value1)) },
                item.pr_reference.map {
                    .init(
                        "Published PR", "\($0.value1.repo)#\($0.value1.number)",
                        linking: DecisionModel.pullRequestURL(for: $0.value1))
                },
            ].compactMap(\.self)
        case .system_health:
            var rows: [FactRow] = []
            if let diagnostic = item.health_diagnostic?.value1 {
                rows.append(.init("Diagnostic", diagnosticLabel(diagnostic.code)))
                rows.append(.init("Impairs", label(diagnostic.impairs)))
            }
            if let posture = item.posture?.value1 {
                rows.append(.init("Posture", posture: posture))
            }
            if let taskID = subjectTaskID(item) {
                let name = nonempty(item.display_names?.value1.task.text) ?? taskID
                rows.append(.init("Task", name, linkingTask: taskID))
            }
            return rows + hostLossRows(item, hosts: hosts)
        case .blocked:
            guard let wait = item.blocked_on?.value1 else { return [] }
            var rows: [FactRow] = [
                .init("Waiting", relativeRowTime(wait.since, now: now))
            ]
            if let blockingItem = wait.item_id {
                rows.append(.init("Blocked on", label(wait.kind), linkingItem: blockingItem))
            } else {
                rows.append(.init("Blocked on", label(wait.kind)))
            }
            if let pull = wait.pr_reference?.value1 {
                rows.append(
                    .init("Pull Request", "\(pull.repo)#\(pull.number)", monospaced: true))
            }
            return rows
        case .agent_question:
            guard let facts = item.agent_question?.value1 else { return [] }
            var rows: [FactRow] = [.init("Stage", label(facts.stage))]
            if let kind = facts.kind?.value1 {
                rows.append(.init("Blocked on", AgentQuestionPresentation.kindLabel(kind)))
            }
            return rows
        case .spec_approval, .finding_adjudication, .task_proposal, .effect_proposal,
            .review_contradiction, .review_configuration:
            return []
        case .unknown:
            return []
        }
    }

    static func effectProposalRows(
        _ facts: Components.Schemas.EffectProposalFactsSnapshot
    ) -> [FactRow] {
        switch facts.effect_kind {
        case .source_issue_closure:
            guard let closure = facts.source_issue_closure?.value1 else { return [] }
            return sourceIssueClosureRows(closure, supersedes: facts.supersedes?.value1)
        case .follow_up_filing:
            guard let filing = facts.follow_up_filing?.value1 else { return [] }
            return followUpFilingRows(filing)
        case .image_policy_adoption:
            guard let adoption = facts.image_policy_adoption?.value1 else { return [] }
            return imagePolicyAdoptionRows(adoption)
        case .issue_comment:
            guard let comment = facts.issue_comment?.value1 else { return [] }
            return issueCommentRows(comment)
        case .run_proposal:
            return []
        case .unknown:
            return []
        }
    }

    private static func imagePolicyAdoptionRows(
        _ adoption: Components.Schemas.ImagePolicyAdoptionFacts
    ) -> [FactRow] {
        var rows: [FactRow] = [
            .init(effectFactLabel, effectKindLabel(.image_policy_adoption)),
            .init("Repository", adoption.repository.repo, monospaced: true),
            .init("Source", "Image upkeep refusal"),
            .init(
                "Recipe",
                adoption.recipe_digest.map { shortDigest($0.value1) } ?? "Unchanged",
                monospaced: adoption.recipe_digest != nil),
            .init(
                "Registry Hosts",
                adoption.registry_authorities.isEmpty ? "None" : adoption.registry_authorities.joined(separator: ", "),
                monospaced: !adoption.registry_authorities.isEmpty),
        ]
        if let swift = adoption.swift_manifests?.value1 {
            rows.append(
                .init(
                    "Swift Manifests",
                    swift.changed_manifests.isEmpty ? "Unchanged" : swift.changed_manifests.joined(separator: ", "),
                    monospaced: !swift.changed_manifests.isEmpty))
        }
        return rows
    }

    static func shortDigest(_ digest: String) -> String {
        let algorithm = "sha256:"
        guard digest.hasPrefix(algorithm) else { return digest }
        return algorithm + shortRevision(String(digest.dropFirst(algorithm.count)))
    }

    package static let effectFactLabel = "Effect"
    package static let referenceFactLabel = "Reference"
    static let onMergeFactLabel = "On Merge"

    static func issueName(_ issue: Components.Schemas.IssueSubjectRef) -> String {
        "\(issue.repo)#\(issue.issue_number)"
    }

    package struct EffectBinding: Equatable {
        package let lead: String
        package let head: String
        package let outcome: String

        package var plain: String { lead + head + outcome }
    }

    package static func effectBinding(
        _ facts: Components.Schemas.EffectProposalFactsSnapshot
    ) -> EffectBinding? {
        if facts.effect_kind == .image_policy_adoption {
            return facts.image_policy_adoption.flatMap { adoptionBinding($0.value1) }
        }
        guard facts.effect_kind == .source_issue_closure,
            let closure = facts.source_issue_closure?.value1
        else { return nil }
        let issue = issueName(closure.target)
        return .init(
            lead: "Merging head ",
            head: shortRevision(closure.merge.candidate_head_sha),
            outcome: closure.resolves
                ? " into \(closure.merge.base_ref) would close \(issue)."
                : " into \(closure.merge.base_ref) would leave \(issue) open.")
    }

    package static func effectApprovalAsk(
        _ facts: Components.Schemas.EffectProposalFactsSnapshot
    ) -> String? {
        switch facts.effect_kind {
        case .issue_comment:
            return facts.issue_comment.map {
                "Approve this comment on \($0.value1.repository.repo)#\($0.value1.issue_number)?"
            }
        case .follow_up_filing:
            return facts.follow_up_filing.map {
                "Approve filing a new follow-up issue in \($0.value1.repository.repo)?"
            }
        case .image_policy_adoption:
            return facts.image_policy_adoption.map {
                "Approve this image policy change for \($0.value1.repository.repo)?"
            }
        case .source_issue_closure:
            return facts.source_issue_closure.map {
                let closure = $0.value1
                let issue = issueName(closure.target)
                let choice = closure.resolves ? "closing \(issue)" : "leaving \(issue) open"
                return "Approve \(choice) when this merges into \(closure.merge.base_ref)?"
            }
        case .run_proposal:
            return nil
        case .unknown:
            return nil
        }
    }

    package static func effectApprovalLabel(
        _ facts: Components.Schemas.EffectProposalFactsSnapshot
    ) -> String? {
        switch facts.effect_kind {
        case .issue_comment:
            return facts.issue_comment.map { _ in "Approve Comment" }
        case .follow_up_filing:
            return facts.follow_up_filing.map { _ in "Approve Follow-Up Issue" }
        case .image_policy_adoption:
            return facts.image_policy_adoption.map { _ in "Approve Policy Change" }
        case .source_issue_closure:
            return facts.source_issue_closure.map {
                $0.value1.resolves ? "Approve Closing Issue" : "Approve Leaving Issue Open"
            }
        case .run_proposal:
            return nil
        case .unknown:
            return nil
        }
    }

    private static func adoptionBinding(_ adoption: Components.Schemas.ImagePolicyAdoptionFacts) -> EffectBinding? {
        let hosts = adoption.registry_authorities
        var additions: [String] = []
        if adoption.recipe_digest != nil { additions.append("the tip's recipe") }
        if adoption.swift_manifests != nil { additions.append("the tip's Swift manifests") }
        if !hosts.isEmpty { additions.append(hosts.count == 1 ? "registry host" : "registry hosts") }
        guard !additions.isEmpty else { return nil }
        return .init(
            lead: "Approving adds " + listedInProse(additions) + (hosts.isEmpty ? "" : " "),
            head: hosts.joined(separator: ", "),
            outcome: " to the repository's image policy, so upkeep can rebuild the image.")
    }

    private static func listedInProse(_ items: [String]) -> String {
        switch items.count {
        case 0, 1: return items.joined()
        case 2: return items.joined(separator: " and ")
        default: return items.dropLast().joined(separator: ", ") + ", and " + items[items.count - 1]
        }
    }

    package static func effectProposalCardRows(
        _ facts: Components.Schemas.EffectProposalFactsSnapshot
    ) -> [FactRow] {
        let rows = effectProposalRows(facts)
        guard effectBinding(facts) != nil else { return rows }
        return rows.filter { $0.label != effectFactLabel && $0.label != onMergeFactLabel }
    }

    private static func sourceIssueClosureRows(
        _ closure: Components.Schemas.SourceIssueClosureFacts,
        supersedes: Components.Schemas.EffectProposalRevisionFacts?
    ) -> [FactRow] {
        var rows: [FactRow] = [
            .init(effectFactLabel, effectKindLabel(.source_issue_closure)),
            .init(
                "Target Issue", issueName(closure.target),
                linking: DecisionModel.issueURL(for: closure.target)),
            .init(
                onMergeFactLabel,
                closure.resolves ? "Closes the issue" : "Doesn't close the issue"),
            .init(referenceFactLabel, closureProvenanceExplanation(closure.provenance)),
            .init("Closure Flag", closureOriginLabel(closure.origin)),
            .init(
                "Bound to",
                "Head \(shortRevision(closure.merge.candidate_head_sha)) · "
                    + "Base \(closure.merge.base_ref)@\(shortRevision(closure.merge.base_sha))",
                monospaced: true),
        ]
        if let prior = supersedes {
            let priorPhrase =
                switch prior.source_issue_closure?.resolves {
                case .some(true): "was closing the issue"
                case .some(false): "was leaving the issue open"
                case nil: "differed"
                }
            rows.append(
                .init(
                    "Superseded Proposal",
                    "Previously \(priorPhrase) (\(prior.proposal_digest))"))
        }
        return rows
    }

    private static func followUpFilingRows(
        _ filing: Components.Schemas.FollowUpFilingFacts
    ) -> [FactRow] {
        [
            .init(effectFactLabel, effectKindLabel(.follow_up_filing)),
            .init("Repository", filing.repository.repo, monospaced: true),
            .init("Labels", filing.labels.isEmpty ? "None" : filing.labels.joined(separator: ", ")),
            .init("Milestone", filing.milestone ?? "None"),
            .init(
                "Source",
                "Finding \(filing.source.finding_id) · \(followUpSourceKindLabel(filing.source.kind))"),
            .init("Text Screening", textScreening(title: filing.title, body: filing.body)),
        ]
    }

    private static func issueCommentRows(
        _ comment: Components.Schemas.IssueCommentFacts
    ) -> [FactRow] {
        [
            .init(effectFactLabel, effectKindLabel(.issue_comment)),
            .init("Repository", comment.repository.repo, monospaced: true),
            .init("Issue", "#\(comment.issue_number)", monospaced: true),
            .init("Source", "Finding \(comment.source.finding_id) · Duplicate search match"),
            .init(
                "Text Screening",
                "Body: \(screeningVerdictLabel(comment.body.verdict)) under "
                    + issueTextRulesetLabel(comment.body.ruleset)),
        ]
    }

    private static func textScreening(
        title: Components.Schemas.ScreenedIssueText,
        body: Components.Schemas.ScreenedIssueText
    ) -> String {
        func screened(_ text: Components.Schemas.ScreenedIssueText) -> String {
            "\(screeningVerdictLabel(text.verdict)) under \(issueTextRulesetLabel(text.ruleset))"
        }
        if title.ruleset == body.ruleset, title.verdict == body.verdict {
            return "Title and body: \(screened(title))"
        }
        return "Title: \(screened(title)) · Body: \(screened(body))"
    }

    static func followUpSourceKindLabel(_ kind: Components.Schemas.FollowUpSourceKind) -> String {
        switch kind {
        case .deferred_disposition: return "Deferred disposition"
        case .separate_work_verdict: return "Separate-work verdict"
        case .unknown: return "Unrecognized source"
        }
    }

    static func issueTextRulesetLabel(_ ruleset: Components.Schemas.IssueTextRuleset) -> String {
        switch ruleset {
        case .github_hyphen_issue_sol_1: return "github-issue/1"
        }
    }

    static func screeningVerdictLabel(_ verdict: Components.Schemas.ScreeningVerdict) -> String {
        switch verdict {
        case .passed: return "passed"
        case .rejected: return "rejected"
        case .unknown: return "unrecognized verdict"
        }
    }

    package struct ProposedIssueText: Equatable {
        package let title: String?
        package let body: String
    }

    package static func proposedIssueText(
        _ facts: Components.Schemas.EffectProposalFactsSnapshot
    ) -> ProposedIssueText? {
        switch facts.effect_kind {
        case .follow_up_filing:
            guard let filing = facts.follow_up_filing?.value1 else { return nil }
            return .init(title: filing.title.text, body: filing.body.text)
        case .issue_comment:
            guard let comment = facts.issue_comment?.value1 else { return nil }
            return .init(title: nil, body: comment.body.text)
        case .source_issue_closure, .image_policy_adoption, .run_proposal:
            return nil
        case .unknown:
            return nil
        }
    }

    package static let screenedIssueTextExplanation =
        "Written by the agent. The daemon screened this text; it did not check that it is true."

    package static func imagePolicyAdoptionDetailRows(
        _ facts: Components.Schemas.EffectProposalFactsSnapshot
    ) -> [BindingRow] {
        guard facts.effect_kind == .image_policy_adoption,
            let adoption = facts.image_policy_adoption?.value1
        else { return [] }
        var rows: [BindingRow] = [
            .init(label: "Repository ID", value: String(adoption.repository.repository_id))
        ]
        if let digest = adoption.recipe_digest?.value1 {
            rows.append(.init(label: "Recipe Digest", value: digest))
        }
        if let swift = adoption.swift_manifests?.value1 {
            rows.append(contentsOf: [
                .init(label: "Swift Package", value: swift.package_dir.isEmpty ? "Repository root" : swift.package_dir),
                .init(label: "Package.swift SHA-256", value: swift.package_swift_sha256),
                .init(label: "Package.resolved SHA-256", value: swift.package_resolved_sha256),
            ])
        }
        rows.append(.init(label: "Upkeep Refusal", value: adoption.refusal_record_id))
        return rows
    }

    package static func followUpFilingDetailRows(
        _ facts: Components.Schemas.EffectProposalFactsSnapshot
    ) -> [BindingRow] {
        guard facts.effect_kind == .follow_up_filing,
            let filing = facts.follow_up_filing?.value1
        else { return [] }
        return [
            .init(label: "Repository ID", value: String(filing.repository.repository_id)),
            .init(label: "Finding", value: filing.source.finding_id),
            .init(label: "Adjudication Digest", value: filing.source.adjudication_digest),
        ]
    }

    package static func issueCommentDetailRows(
        _ facts: Components.Schemas.EffectProposalFactsSnapshot
    ) -> [BindingRow] {
        guard facts.effect_kind == .issue_comment,
            let comment = facts.issue_comment?.value1
        else { return [] }
        return [
            .init(label: "Repository ID", value: String(comment.repository.repository_id)),
            .init(label: "Finding", value: comment.source.finding_id),
            .init(label: "Adjudication Digest", value: comment.source.adjudication_digest),
            .init(label: "Search Digest", value: comment.source.search_digest),
        ]
    }

    package static func effectKindLabel(_ kind: Components.Schemas.EffectKind) -> String {
        switch kind {
        case .run_proposal: return "Run proposal"
        case .source_issue_closure: return "Source issue closure"
        case .follow_up_filing: return "Follow-up issue filing"
        case .image_policy_adoption: return "Image policy adoption"
        case .issue_comment: return "Issue comment"
        case .unknown: return "Unrecognized effect"
        }
    }

    static func closureProvenanceExplanation(
        _ provenance: Components.Schemas.ClosureProvenance
    ) -> String {
        switch provenance {
        case .verified: return "The daemon bound this issue reference at intake."
        case .recommended:
            return "From the submission's source URL; approving confirms this reference."
        case .unknown:
            return "The daemon reports this reference's source in a way this app doesn't "
                + "recognize; treat it as unconfirmed."
        }
    }

    package struct ClosureReference: Equatable {
        package let title: String
        package let explanation: String
    }

    package static func closureReference(
        _ facts: Components.Schemas.EffectProposalFactsSnapshot
    ) -> ClosureReference? {
        guard facts.effect_kind == .source_issue_closure, let closure = facts.source_issue_closure?.value1 else {
            return nil
        }
        return .init(
            title: closure.provenance == .verified ? "Verified Reference" : "Unconfirmed Reference",
            explanation: closureProvenanceExplanation(closure.provenance))
    }

    static func closureOriginLabel(_ origin: Components.Schemas.ClosureFlagOrigin) -> String {
        switch origin {
        case .propose_site: return "Emitted by the inference site"
        case .daemon_fallback: return "Daemon resolve-false fallback"
        case .policy_default: return "Set by project policy"
        case .unknown: return "Unrecognized origin"
        }
    }

    private static func admittedFailureRows(
        _ admitted: Components.Schemas.InvocationAdmissionFacts?, hosts: ExecutionHostNames
    ) -> [FactRow] {
        guard let admitted else { return [] }
        let identifiers: Set = ["Enrollment", "Selection"]
        return RunDisplay.profileRows(admitted, hosts: hosts).map {
            .init($0.label, $0.value, monospaced: identifiers.contains($0.label))
        }
    }

    static func costSoFar(_ cost: Components.Schemas.CostSoFar) -> String {
        let invocations =
            cost.invocations == 1 ? "1 invocation" : "\(cost.invocations) invocations"
        return "\(cost.currency) \(moneyAmount(cost.amount)) across \(invocations)"
            + (cost.complete ? "" : ", still accruing")
    }

    static func moneyAmount(_ amount: String) -> String {
        guard let match = amount.wholeMatch(of: /(0|[1-9][0-9]*)(?:\.([0-9]+))?/) else { return amount }
        let fraction = String(match.2 ?? "")
        return "\(match.1).\(fraction + String(repeating: "0", count: max(0, 2 - fraction.count)))"
    }

    private static func diffGrowth(_ item: Components.Schemas.AttentionItem) -> FactRow? {
        let rounds = item.yield_history?.value1.rounds ?? []
        guard let latest = rounds.last(where: { $0.diff_metrics != nil }),
            let latestMetrics = latest.diff_metrics
        else { return nil }
        let latestSize = diffCounts(latestMetrics.cumulative)
        guard latest.round != 1,
            let first = rounds.first(where: { $0.round == 1 })?.diff_metrics
        else {
            return .init("Diff Size at Round \(latest.round)", diffs: [latestSize])
        }
        return .init(
            latest.round == rounds.last?.round
                ? "Diff Growth" : "Diff Growth to Round \(latest.round)",
            diffs: [diffCounts(first.cumulative), latestSize])
    }

    package static let diffFactLabel = "Diff"

    package static func fileCount(_ count: Int) -> String {
        count == 1 ? "1 file" : "\(count) files"
    }

    package static func diffCounts(_ diff: Components.Schemas.DiffStats) -> DiffCounts {
        .init(added: diff.additions, removed: diff.deletions)
    }

    private static func diffStats(_ diff: Components.Schemas.DiffStats) -> String {
        "\(diffCounts(diff).plain) · \(fileCount(diff.files_changed))"
    }

    package static func label(_ action: Components.Schemas.Action) -> String {
        switch action {
        case .approve: return "Approve"
        case .request_changes: return "Request Changes"
        case .discuss: return "Discuss"
        case .stop: return "Stop"
        case .finish_now: return "Finish Now"
        case .apply_then_finish: return "Apply Then Finish"
        case .continue_under_policy: return "Continue Under Policy"
        case .convert_to_policy: return "Convert to Policy"
        case .retry: return "Retry"
        case .retry_with_capabilities: return "Retry With Profile"
        case .retry_with_alternate_agent: return "Retry With Another Agent"
        case .answer_and_retry: return "Answer and Retry"
        case .answer_without_retry: return "Answer Without Retry"
        case .rerun_trust_evaluation: return "Rerun Trust Evaluation"
        case .inspect_trust_failure: return "Inspect Trust Failure"
        case .open_pr: return "View PR"
        case .return_to_agent: return "Return to Agent"
        case .mark_seen: return "Mark Seen"
        case .dismiss: return "Dismiss"
        case .start: return "Start"
        case .start_with_changes: return "Start With Changes"
        case .approve_with_changes: return "Approve With Changes"
        case .decline: return "Decline"
        case .snooze: return "Snooze"
        case .acknowledge: return "Acknowledge"
        case .run_doctor: return "Run Doctor"
        case .stop_unattended: return "Stop Unattended"
        case .resume_unattended: return "Resume Unattended"
        case .recover_review: return "Recover Review"
        case .adopt_review_configuration: return "Adopt Review Configuration"
        case .resolve_reenrollment: return "Resolve Re-enrollment"
        case .declare_host_lost: return "Declare Host Lost"
        case .accept_recommended_route: return "Accept Recommended Route"
        case .choose_alternative_route: return "Choose Another Route"
        case .adjudicate_findings: return "Apply Finding Routes"
        case .unknown: return "Unrecognized Action"
        }
    }

    package static func label(
        _ action: Components.Schemas.Action,
        for item: Components.Schemas.AttentionItem?
    ) -> String {
        if action == .rerun_trust_evaluation,
            item?.publish_block?.value1.trust_rule?.value1 == .verification_failed
        {
            return "Verify Again"
        }
        guard action == .accept_recommended_route,
            let findingCount = item?.finding_adjudication?.value1.proposals.count, findingCount > 1
        else { return label(action) }
        return findingCount > 2
            ? "Accept All \(findingCount) Dispositions" : "Accept All Dispositions"
    }

    package static func label(
        _ action: Components.Schemas.Action,
        for item: Components.Schemas.AttentionItem?,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?
    ) -> String {
        guard action == .approve,
            let label = currentEffectFacts(item, effectProposalFacts).flatMap(effectApprovalLabel)
        else { return label(action, for: item) }
        return label
    }

    package static func systemImage(_ action: Components.Schemas.Action) -> String? {
        switch action {
        case .open_pr: return "arrow.up.right.square"
        case .retry: return "arrow.clockwise"
        case .snooze: return "clock"
        case .stop, .stop_unattended: return "stop.fill"
        case .return_to_agent, .approve, .request_changes, .discuss, .finish_now, .apply_then_finish,
            .continue_under_policy, .convert_to_policy,
            .retry_with_capabilities, .retry_with_alternate_agent, .answer_and_retry, .answer_without_retry,
            .rerun_trust_evaluation,
            .inspect_trust_failure, .mark_seen, .dismiss, .start,
            .start_with_changes, .approve_with_changes, .decline, .acknowledge, .run_doctor,
            .resume_unattended, .recover_review, .adopt_review_configuration,
            .resolve_reenrollment, .declare_host_lost, .accept_recommended_route,
            .choose_alternative_route, .adjudicate_findings:
            return nil
        case .unknown: return nil
        }
    }

    package static func confirmationConsequence(
        _ action: Components.Schemas.Action,
        for item: Components.Schemas.AttentionItem
    ) -> String? {
        switch action {
        case .stop:
            switch item._type {
            case .finding_adjudication:
                return "The run stays parked without accepting or choosing an adjudication route."
            case .review_configuration:
                return "The run concludes as a configuration failure; no replacement review configuration is adopted."
            case .spec_approval, .review_diminishing_returns, .review_dispute,
                .review_contradiction, .execution_failure, .agent_question,
                .publish_blocked, .ready_for_final_review, .task_proposal,
                .effect_proposal, .system_health, .blocked, .unknown:
                break
            }
            return "The current invocation is discarded. Work already exported stays; the round in flight does not."
        case .stop_unattended:
            return "New unattended work will not start until unattended operation is resumed."
        case .decline:
            switch item._type {
            case .effect_proposal:
                return "The proposal is dismissed and the effect is not applied."
            case .spec_approval, .execution_failure, .agent_question,
                .review_diminishing_returns, .review_dispute, .review_contradiction,
                .review_configuration, .finding_adjudication, .ready_for_final_review,
                .publish_blocked, .task_proposal, .system_health, .blocked, .unknown:
                return "The proposal is dismissed and no run starts."
            }
        case .dismiss:
            return "The item closes without taking the requested action."
        case .declare_host_lost:
            let ends =
                "Every attempt this item names ends without asking the host. Unexported work on it is lost. "
                + "A writer may still be running on the host"
            return hostLossSignIns(item).isEmpty ? ends + "." : ends + ", so rotate each sign-in named here."
        case .approve, .request_changes, .discuss, .finish_now, .apply_then_finish,
            .continue_under_policy, .convert_to_policy, .retry,
            .retry_with_capabilities, .retry_with_alternate_agent, .answer_and_retry, .answer_without_retry,
            .rerun_trust_evaluation,
            .inspect_trust_failure, .open_pr, .return_to_agent, .mark_seen,
            .start, .start_with_changes, .approve_with_changes, .snooze, .acknowledge, .run_doctor,
            .resume_unattended, .recover_review, .adopt_review_configuration,
            .resolve_reenrollment, .accept_recommended_route,
            .choose_alternative_route, .adjudicate_findings:
            return nil
        case .unknown:
            return nil
        }
    }

    static func label(_ outcome: Components.Schemas.ExecutionOutcomeStatus) -> String {
        switch outcome {
        case .failed: return "Failed"
        case .canceled: return "Canceled"
        case .lost: return "Lost"
        case .blocked: return "Blocked"
        case .unknown: return "Unknown"
        }
    }

    static func label(_ cause: Components.Schemas.FailureCause) -> String {
        switch cause {
        case .quota: return "Quota exhausted"
        case .credential_expired: return "Credential expired"
        case .credential_revoked: return "Credential revoked"
        case .service_capacity: return "Service at capacity"
        case .provider_unavailable: return "Provider unavailable"
        case .invalid_configuration: return "Invalid configuration"
        case .contract_contradiction: return "Contract contradiction"
        case .memory_limit: return "Memory limit reached"
        case .invalid_evidence: return "Invalid evidence"
        case .handoff_check: return "Handoff check refused"
        case .export_rejected: return "Export rejected"
        case .base_left_branch: return "Base left its branch"
        case .unknown: return "Unknown"
        }
    }

    static func label(_ check: Components.Schemas.WardCheck) -> String {
        switch check {
        case .credential_separation: return "Credential separation"
        case .control_plane_isolation: return "Control-plane isolation"
        case .writer_termination: return "Writer termination"
        case .exporter_allowlist: return "Exporter allowlist"
        case .in_exporter_verification: return "In-exporter verification"
        case .export_verification: return "Export verification"
        case .teardown: return "Teardown"
        case .writer_volume_exclusion: return "Writer volume exclusion"
        case .credential_containment: return "Credential containment"
        case .same_vm_refutation: return "Same-VM refutation"
        case .pre_job_probe: return "Pre-job probe"
        case .networkless_export: return "Networkless export"
        case .agent_egress: return "Agent egress"
        case .workspace_seeding: return "Workspace seeding"
        case .observed_base_identity: return "Observed base identity"
        case .auth_store_mutation_lease: return "Auth store mutation lease"
        case .recovery: return "Recovery"
        case .unknown: return "Unknown"
        }
    }

    package static func label(_ attention: Components.Schemas.ReviewAttention) -> String {
        switch attention {
        case .tradeoff: return "Tradeoff"
        case .contract: return "Contract"
        case .product: return "Product"
        case .risk: return "Risk"
        case .accessibility: return "Accessibility"
        case .unknown: return "Unknown"
        }
    }

    package static func label(_ side: Components.Schemas.ReviewExcerptSide) -> String {
        switch side {
        case .head: return "Head"
        case .base: return "Base"
        case .unknown: return "Unknown"
        }
    }

    package static func label(
        _ reason: Components.Schemas.ReviewExcerptUnresolved,
        side: Components.Schemas.ReviewExcerptSide
    ) -> String {
        switch reason {
        case .path_missing:
            return "No such file at the \(label(side).lowercased())."
        case .range_out_of_file:
            return "The lines run past the end of the file."
        case .binary:
            return "The file is binary."
        case .too_large:
            return "The lines are too large to show."
        case .unknown:
            return "The lines can't be shown."
        }
    }

    package static func excerptRange(_ excerpt: Components.Schemas.ReviewExcerpt) -> String {
        excerpt.start_line == excerpt.end_line
            ? "\(excerpt.path):\(excerpt.start_line)"
            : "\(excerpt.path):\(excerpt.start_line)-\(excerpt.end_line)"
    }

    package static func excerptSpokenRange(_ excerpt: Components.Schemas.ReviewExcerpt) -> String {
        excerpt.start_line == excerpt.end_line
            ? "\(excerpt.path), line \(excerpt.start_line)"
            : "\(excerpt.path), lines \(excerpt.start_line) to \(excerpt.end_line)"
    }

    package static func reviewGuideTrim(_ trim: Components.Schemas.ReviewGuideTrim) -> String {
        let stop = trim.stop.map { "Stop \($0 + 1)" }
        let excerpt = trim.excerpt.map { "excerpt \($0 + 1)" }
        let place = [stop, excerpt].compactMap { $0 }.joined(separator: ", ")
        let kept = "\(trim.limit) of \(trim.found)"
        switch trim.cap {
        case .stops: return "Kept the first \(kept) stops."
        case .questions: return "Kept the first \(kept) questions."
        case .stop_excerpts: return "\(place): kept the first \(kept) excerpts."
        case .excerpt_lines: return "\(place): kept the first \(kept) lines."
        case .title: return "\(place): title cut to \(kept) characters."
        case .summary: return "\(place): summary cut to \(kept) characters."
        case .caption: return "\(place): caption cut to \(kept) characters."
        case .question:
            return "Question \((trim.question ?? 0) + 1): cut to \(kept) characters."
        case .notes: return "Notes cut to \(kept) characters."
        case .unknown: return "Cut to fit a size limit."
        }
    }

    package static func label(_ omission: Components.Schemas.ReviewGuideOmission) -> String {
        switch omission {
        case .file_too_large:
            return "The agent wrote a guide over 64 KiB, so it isn't shown."
        case .unknown:
            return "The agent wrote a guide that isn't shown."
        }
    }

    package static func reviewStopAccessibilityLabel(
        _ stop: Components.Schemas.ReviewStop, number: Int, of count: Int
    ) -> String {
        "Stop \(number) of \(count), \(label(stop.attention)), \(stop.title). \(stop.summary)"
    }

    package static func label(_ stage: Components.Schemas.StageName) -> String {
        switch stage {
        case .specification: return "Specification"
        case .implementation: return "Implementation"
        case .review: return "Review"
        case .verification: return "Verification"
        case .unknown: return "Unknown Stage"
        }
    }

    static func label(_ rule: Components.Schemas.TrustRule) -> String {
        switch rule {
        case .recipe_unapproved: return "Verification recipe not approved"
        case .verification_failed: return "Verification failed"
        case .trust_profile_drift: return "Trust profile drifted"
        case .target_base_advanced: return "Target base advanced"
        case .unknown: return "Unrecognized trust rule"
        }
    }

    static func label(_ reason: Components.Schemas.RunHoldReason) -> String {
        RunDisplay.label(reason)
    }

    package static func diagnosticLabel(_ code: String) -> String {
        let words = code.split(whereSeparator: { "_.-".contains($0) }).joined(separator: " ")
        return words.prefix(1).uppercased() + words.dropFirst()
    }

    static func label(_ capability: Components.Schemas.ImpairedCapability) -> String {
        switch capability {
        case .unattended_admission: return "Unattended admission"
        case .run_visibility: return "Run visibility"
        case .agent_credential: return "Agent credential"
        case .none: return "No capability"
        case .unknown: return "Unrecognized capability"
        }
    }

    static func label(_ kind: Components.Schemas.BlockedWaitKind) -> String {
        switch kind {
        case .spec_approval: return "Specification approval"
        case .pr_checks: return "PR checks"
        case .external_review: return "External review"
        case .unknown: return "Unrecognized wait"
        }
    }

    private static func phrase(_ kind: Components.Schemas.BlockedWaitKind) -> String {
        switch kind {
        case .spec_approval: return "specification approval"
        case .pr_checks: return "PR checks"
        case .external_review: return "external review"
        case .unknown: return "a wait this app doesn't recognize"
        }
    }

    package static func label(_ status: Components.Schemas.ItemStatus) -> String {
        switch status {
        case .open: return "Open"
        case .resolved: return "Resolved"
        case .superseded: return "Superseded"
        case .dismissed: return "Dismissed"
        case .expired: return "Expired"
        case .unknown: return "Unknown"
        }
    }

    package static func label(_ posture: Components.Schemas.HealthPosture) -> String {
        switch posture {
        case .blocking: return "Blocking"
        case .advisory: return "Advisory"
        case .unknown: return "Unknown"
        }
    }

    package static func label(_ notice: Components.Schemas.CommitPlanNoticeReason) -> String {
        switch notice {
        case .absent: return "No plan provided"
        case .structural: return "Plan rejected (structure)"
        case .screening: return "Plan rejected (message screening)"
        case .present_but_not_honored: return "Plan present, not honored"
        case .unknown: return "Unrecognized notice"
        }
    }

    static func subject(_ item: Components.Schemas.AttentionItem) -> SubjectLine {
        switch item.subject {
        case .run(let run), .proposal_batch(let run):
            return SubjectLine(lead: item.project_id, identifier: run.subject_id)
        case .project(let unscoped), .system(let unscoped):
            return SubjectLine(lead: unscoped.subject_id, identifier: nil)
        case .task(let task):
            return SubjectLine(lead: item.project_id, identifier: task.subject_id)
        }
    }

    package static func rowContext(_ item: Components.Schemas.AttentionItem) -> RowContext {
        let names = item.display_names?.value1
        let project = RowContext.Segment(
            value: nonempty(names?.project.text) ?? item.project_id,
            isIdentifier: names.map { $0.project.source == .identifier } ?? true
        )
        let workUnit: RowContext.Segment?
        switch item.subject {
        case .run(let run), .proposal_batch(let run):
            workUnit = .init(
                value: nonempty(names?.task.text) ?? run.subject_id,
                isIdentifier: names.map { $0.task.source == .identifier } ?? true,
                isAgentClaim: names?.task.source == .agent
            )
        case .project, .system:
            workUnit = nil
        case .task(let task):
            workUnit = .init(
                value: nonempty(names?.task.text) ?? task.task_id,
                isIdentifier: names.map { $0.task.source == .identifier } ?? true,
                isAgentClaim: names?.task.source == .agent)
        }
        return .init(project: project, workUnit: workUnit)
    }

    static func subjectTaskID(_ item: Components.Schemas.AttentionItem) -> String? {
        switch item.subject {
        case .task(let task): task.task_id
        case .run(let run), .proposal_batch(let run): run.task_id
        case .project, .system: nil
        }
    }

    package static func copyableSubjectReference(
        _ item: Components.Schemas.AttentionItem
    ) -> CopyableSubjectReference? {
        switch item.subject {
        case .run(let run):
            return .init(label: "Copy run reference", value: run.subject_id)
        case .proposal_batch(let batch):
            return .init(label: "Copy proposal batch reference", value: batch.subject_id)
        case .task(let task):
            return .init(label: "Copy task reference", value: task.task_id)
        case .project, .system:
            return nil
        }
    }

    package static func relativeRowTime(
        _ item: Components.Schemas.AttentionItem,
        now: Date
    ) -> String? {
        if item.status == .open, let due = item.expires_when {
            let remaining = due.timeIntervalSince(now)
            if abs(remaining) < 60 {
                return "due now"
            }
            if remaining > 0 {
                return "due \(relativeDuration(remaining))"
            }
            return "overdue \(relativeDuration(-remaining))"
        }
        guard let created = item.created_at else { return nil }
        return relativeDuration(max(0, now.timeIntervalSince(created)))
    }

    package static func relativeRowTime(_ date: Date, now: Date) -> String {
        relativeDuration(max(0, now.timeIntervalSince(date)))
    }

    package static func exactRowTimestamp(
        _ item: Components.Schemas.AttentionItem,
        now: Date
    ) -> String? {
        if item.status == .open, let due = item.expires_when {
            return due.formatted(.iso8601)
        }
        return item.created_at?.formatted(.iso8601)
    }

    package static func showsLifecycleBadge(_ status: Components.Schemas.ItemStatus) -> Bool {
        status != .open
    }

    package static func isUnviewed(_ item: Components.Schemas.AttentionItem) -> Bool {
        item.status == .open && item.surface_first_opened_at == nil
    }

    package static func showsDegradedBadge(_ item: Components.Schemas.AttentionItem) -> Bool {
        item.readiness?.value1._class == .ready_degraded
    }

    package static func uniqueEvidenceDigests(
        _ item: Components.Schemas.AttentionItem
    ) -> [String] {
        var seen: Set<String> = []
        return item.evidence_snapshot.compactMap { artifact in
            seen.insert(artifact.digest).inserted ? artifact.digest : nil
        }
    }

    static func attachmentDigestRows(
        _ item: Components.Schemas.AttentionItem
    ) -> [BindingRow] {
        var rows: [BindingRow] = []
        var representedDigests: Set<String> = []
        var seenEvidenceDigests: Set<String> = []
        var seenClaimDigests: Set<String> = []

        func append(_ label: String, _ digest: String, seen: inout Set<String>) {
            guard seen.insert(digest).inserted else { return }
            rows.append(.init(label: label, value: digest))
            representedDigests.insert(digest)
        }

        for artifact in item.evidence_snapshot {
            append("Evidence Digest", artifact.digest, seen: &seenEvidenceDigests)
        }
        for claim in item.agent_claims {
            let label =
                claim.label == AgentClaimLabels.specification
                ? "Specification Digest" : "Claim Digest"
            append(label, claim.digest, seen: &seenClaimDigests)
        }
        for digest in item.artifact_digests {
            guard representedDigests.insert(digest).inserted else { continue }
            rows.append(.init(label: "Artifact Digest", value: digest))
        }
        return rows
    }

    package static func unavailableActionRows(
        _ actions: [Components.Schemas.Action]
    ) -> [BindingRow] {
        actions.map { .init(label: "Requested, Not Available Here", value: label($0)) }
    }

    package static func detailIdentifierRows(
        _ item: Components.Schemas.AttentionItem,
        priorProposalDigest: String? = nil,
        proposalDigest: String? = nil
    ) -> [BindingRow] {
        var rows: [BindingRow] = []
        if let created = item.created_at {
            rows.append(.init(label: "Created", value: created.formatted(.iso8601)))
        }
        if let due = item.expires_when {
            rows.append(.init(label: "Due", value: due.formatted(.iso8601)))
        }
        switch item.subject {
        case .project(let unscoped), .system(let unscoped):
            rows.append(.init(label: "Subject", value: unscoped.subject_id))
        case .run, .proposal_batch, .task:
            break
        }
        if let wait = item.blocked_on?.value1 {
            rows.append(
                .init(label: "Waiting Since", value: wait.since.formatted(.iso8601)))
            if let blockingItem = wait.item_id {
                rows.append(.init(label: "Blocking Item", value: blockingItem))
            }
        }
        if let hold = item.publish_block?.value1.hold_reason?.value1 {
            rows.append(.init(label: "Hold Code", value: hold.rawValue))
        }
        if let diagnostic = item.health_diagnostic?.value1 {
            rows.append(.init(label: "Diagnostic Code", value: diagnostic.code))
        }
        for elapsed in item.elapsed_deadlines ?? [] {
            guard let label = elapsedDeadlineIdentifierLabel(elapsed.kind) else { continue }
            rows.append(.init(label: label, value: elapsed.elapsed_at.formatted(.iso8601)))
        }
        rows.append(.init(label: "Item Version", value: "\(item.item_version)"))
        if !item.pr_head_sha.isEmpty {
            rows.append(.init(label: "PR Head", value: item.pr_head_sha))
        }
        if let diff = item.diff_stats?.value1 {
            rows.append(.init(label: "Diff Base", value: diff.base_sha))
            rows.append(.init(label: "Diff Head", value: diff.head_sha))
        }
        rows.append(contentsOf: attachmentDigestRows(item))
        if let priorProposalDigest {
            rows.append(.init(label: "Prior Proposal", value: priorProposalDigest))
        }
        if let proposalDigest {
            rows.append(.init(label: "Proposal", value: proposalDigest))
        }
        rows.append(contentsOf: reviewRecoveryBindingRows(item))
        rows.append(contentsOf: reviewConfigurationRecoveryRows(item))
        rows.append(contentsOf: codexReenrollmentRecoveryRows(item))
        rows.append(contentsOf: findingAdjudicationRows(item))
        rows.append(contentsOf: readinessIdentifierRows(item))
        if let drift = item.review_diminishing?.value1.drift_audit?.value1 {
            rows.append(.init(label: "Drift Audit", value: drift.audit_digest))
        }
        return rows
    }

    package static func detailReadingRows(
        _ item: Components.Schemas.AttentionItem, includesReviewRounds: Bool = true
    ) -> [BindingRow] {
        var rows: [BindingRow] = []
        if let posture = item.posture?.value1 {
            rows.append(.init(label: "Posture", value: label(posture)))
        }
        rows.append(contentsOf: readinessReadingRows(item))
        if includesReviewRounds { rows.append(contentsOf: reviewYieldRows(item)) }
        return rows
    }

    private static func nonempty(_ value: String?) -> String? {
        guard let value, !value.isEmpty else { return nil }
        return value
    }

    private static func requiredCheckFact(_ check: Components.Schemas.RequiredCheck) -> FactRow {
        var parts: [String]
        switch check.state {
        case .pending: parts = ["Pending"]
        case .passed: parts = ["Passed"]
        case .failed:
            parts = ["Failed"]
            if let failureClass = check.failure_class?.value1 {
                switch failureClass {
                case .infrastructure: parts.append("runner never started")
                case .code: parts.append("a job failed")
                case .other: parts.append("needs a look")
                case .unknown: break
                }
            }
        case .unknown: parts = ["Unknown"]
        }
        if check.reruns > 0 {
            parts.append("rerun \(check.reruns) of 2")
        }
        if let jobs = check.failed_jobs, !jobs.isEmpty {
            parts.append(jobs.joined(separator: ", "))
        }
        return .init("Required check", parts.joined(separator: " · "))
    }

    private static func elapsedDeadlineFact(
        _ elapsed: Components.Schemas.ElapsedDeadline,
        now: Date
    ) -> FactRow? {
        let duration = deadlineDuration(elapsed.deadline_seconds)
        let ago = "elapsed \(relativeRowTime(elapsed.elapsed_at, now: now)) ago"
        switch elapsed.kind {
        case .pr_checks_deadline:
            return .init("Checks", "Not confirmed after \(duration) · \(ago)")
        case .review_wait_threshold:
            return .init("Review", "None after \(duration) · \(ago)")
        case .installation_poll, .doctor, .janitor, .image_upkeep, .agent_base_bump:
            return nil
        case .unknown:
            return nil
        }
    }

    private static func elapsedDeadlineIdentifierLabel(_ kind: Components.Schemas.ScheduleKind) -> String? {
        switch kind {
        case .pr_checks_deadline: return "Checks Deadline Elapsed"
        case .review_wait_threshold: return "Review Deadline Elapsed"
        case .installation_poll, .doctor, .janitor, .image_upkeep, .agent_base_bump: return nil
        case .unknown: return nil
        }
    }

    private static func deadlineDuration(_ seconds: Int64) -> String {
        seconds < 3_600 ? "\(max(1, seconds / 60)) min" : "\(seconds / 3_600) h"
    }

    private static func relativeDuration(_ interval: TimeInterval) -> String {
        if interval < 3_600 {
            return "\(max(1, Int(interval / 60)))m"
        }
        if interval < 86_400 {
            return "\(Int(interval / 3_600))h"
        }
        return "\(Int(interval / 86_400))d"
    }

    package static func reviewYieldRows(
        _ item: Components.Schemas.AttentionItem
    ) -> [BindingRow] {
        guard let history = item.yield_history?.value1 else { return [] }
        var rows = history.rounds.map { round in
            BindingRow(
                label: "Review Round \(round.round)",
                value: "\(reviewOutcomeLabel(round.outcome)) · \(round.findings_ingested) findings · "
                    + "\(round.new_findings) new · \(round.recurring_findings) recurring · "
                    + "\(round.fixed) fixed · \(round.declined) declined · \(round.deferred) deferred"
            )
        }
        rows.append(
            .init(
                label: "Terminal Review",
                value: reviewOutcomeLabel(history.terminal_outcome)))
        return rows
    }

    private static func reviewOutcomeLabel(
        _ outcome: Components.Schemas.ReviewOutcome
    ) -> String {
        switch outcome {
        case .clean: return "Clean"
        case .findings: return "Findings"
        case .unknown: return "Unknown"
        }
    }

    static func readinessIdentifierRows(
        _ item: Components.Schemas.AttentionItem
    ) -> [BindingRow] {
        guard let readiness = item.readiness?.value1 else { return [] }
        var rows = [BindingRow(label: "Evaluation Set", value: readiness.evaluation_set_digest)]
        guard let detail = item.readiness_detail?.value1 else { return rows }
        rows.append(BindingRow(label: "Bound Head", value: detail.candidate_head))
        rows.append(
            BindingRow(label: "Bound Base", value: "\(detail.base.base_ref)@\(detail.base.base_sha)"))
        if let tip = detail.handoff_tip {
            rows.append(BindingRow(label: "Handoff Tip", value: tip))
        }
        if let merge = detail.handoff_merge {
            rows.append(BindingRow(label: "Handoff Merge", value: merge.merge_sha))
        }
        return rows
    }

    static func readinessReadingRows(
        _ item: Components.Schemas.AttentionItem
    ) -> [BindingRow] {
        guard let readiness = item.readiness?.value1 else { return [] }
        let verdict: String
        switch readiness._class {
        case .ready_clean: verdict = "Clean"
        case .ready_degraded: verdict = "Degraded"
        case .unknown: verdict = "Unknown"
        }
        var rows = [BindingRow(label: "Readiness", value: verdict)]
        guard let detail = item.readiness_detail?.value1 else { return rows }
        for requirement in detail.requirements {
            var value = [
                label(requirement.check_class), label(requirement.kind), label(requirement.state),
            ].joined(separator: ", ")
            if let proof = requirement.proof_recipe_digest?.value1 {
                value += ", proof \(proof)"
            }
            rows.append(BindingRow(label: "Requirement \(requirement.requirement_key)", value: value))
            if let waiver = requirement.waiver?.value1 {
                rows.append(
                    BindingRow(
                        label: "Waiver \(waiver.id)",
                        value:
                            "\(waiver.dimension), \(label(waiver.authority)), "
                            + waiver.granted_at.formatted(.iso8601)))
            }
        }
        return rows
    }

    package static func shortRevision(_ value: String) -> String {
        guard value.count > 8, value.allSatisfy(\.isHexDigit) else { return value }
        return String(value.prefix(8))
    }

    package static func label(_ state: Components.Schemas.ReadinessRequirementState) -> String {
        switch state {
        case .passed: return "Passed"
        case .failed: return "Failed"
        case .not_run: return "Not run"
        case .not_applicable: return "Not applicable"
        case .unknown: return "Unknown"
        }
    }

    static func label(_ checkClass: Components.Schemas.VerificationCheckClass) -> String {
        switch checkClass {
        case .clean_verification: return "Clean verification"
        case .independent_review: return "Independent review"
        case .repo_change_policy: return "Repo change policy"
        case .unknown: return "Unrecognized check"
        }
    }

    static func label(_ kind: Components.Schemas.RequirementKind) -> String {
        switch kind {
        case .required: return "Required"
        case .optional: return "Optional"
        case .unknown: return "Unknown"
        }
    }

    package static func label(_ authority: Components.Schemas.WaiverGrantingAuthority) -> String {
        switch authority {
        case .explicit_human_approval: return "Explicit human approval"
        case .daemon_trusted_configuration: return "Daemon trusted configuration"
        case .unknown: return "Unrecognized authority"
        }
    }

    package static func label(_ reason: Components.Schemas.ReadinessInvalidationReason) -> String {
        switch reason {
        case .head_changed: return "Head changed"
        case .base_advanced: return "Base advanced"
        case .retargeted: return "Retargeted"
        case .identity_changed: return "Identity changed"
        case .unknown: return "Unrecognized reason"
        }
    }

    static func findingAdjudicationRows(
        _ item: Components.Schemas.AttentionItem
    ) -> [BindingRow] {
        guard let binding = item.finding_adjudication?.value1 else { return [] }
        return [
            BindingRow(label: "Adjudication Digest", value: binding.adjudication_digest),
            BindingRow(label: "Adjudication Run", value: binding.run_id),
            BindingRow(label: "Adjudication Round", value: "\(binding.round)"),
        ]
    }

    package static func label(_ route: Components.Schemas.AdjudicationRoute) -> String {
        switch route {
        case .remediate: return "Fix in this PR"
        case .park_revision: return "Park: revise the work unit"
        case .park_separate_work: return "Park: needs separate work"
        case .attention_human_decision: return "Park: needs a human decision"
        case .park_unknown: return "Park: can't tell where it belongs"
        case ._defer: return "Defer to later work"
        case .decline: return "Decline the finding"
        case .dispute: return "Park: dispute the finding"
        case .attention_unclear: return "Park: unclear if the goal needs it"
        case .unknown: return "Unrecognized route"
        }
    }

    static func label(_ site: Components.Schemas.JudgmentSite) -> String {
        switch site {
        case .finding_adjudicator: return "Finding adjudicator"
        case .task_namer: return "Task namer"
        case .unknown: return "Unrecognized site"
        }
    }

    static func label(_ relationship: Components.Schemas.GoalRelationship) -> String {
        switch relationship {
        case .required: return "Required"
        case .adjacent: return "Adjacent"
        case .contradictory: return "Contradictory"
        case .unclear: return "Unclear"
        case .unknown: return "Unknown"
        }
    }

    package static func label(_ confidence: Components.Schemas.AdjudicationConfidence) -> String {
        switch confidence {
        case .low: return "Low"
        case .medium: return "Medium"
        case .high: return "High"
        case .unknown: return "Unknown"
        }
    }

    package static func findingLocation(_ location: Components.Schemas.FindingLocation) -> String {
        if location.start_line == 0 && location.end_line == 0 {
            return location.path
        }
        if location.start_line == location.end_line {
            return "\(location.path):\(location.start_line)"
        }
        return "\(location.path):\(location.start_line)-\(location.end_line)"
    }

    package struct AdjudicationProducerPresentation: Equatable {
        package static let keyword = "Proposed Route"

        package let modelBacked: Bool
        package let mark: String
        package let sentence: String
        package let spokenConfidence: String?

        package var spokenKeyword: String {
            modelBacked ? "\(Self.keyword) (unverified)" : Self.keyword
        }
    }

    package static func adjudicationProducerPresentation(
        _ producer: Components.Schemas.AdjudicationProducer,
        confidence: Components.Schemas.AdjudicationConfidence?
    ) -> AdjudicationProducerPresentation {
        switch producer {
        case .engine:
            return .init(
                modelBacked: false, mark: "Daemon", sentence: "Daemon recommendation",
                spokenConfidence: nil)
        case .human:
            return .init(
                modelBacked: false, mark: "Human", sentence: "Human decision",
                spokenConfidence: nil)
        case .model:
            let confidence = confidence.map { label($0).lowercased() }
            return .init(
                modelBacked: true,
                mark: confidence.map { "Agent · \($0)" } ?? "Agent",
                sentence: "Model proposal (unverified)",
                spokenConfidence: confidence.map { "\($0) confidence" })
        case .engine_model:
            return .init(
                modelBacked: true, mark: "Agent · engine may fix",
                sentence: "Model judgment with engine-authorized remediation",
                spokenConfidence: nil)
        case .unknown:
            return .init(
                modelBacked: true, mark: "Unverified", sentence: "Unverified proposal",
                spokenConfidence: nil)
        }
    }

    static func label(_ compatibility: Components.Schemas.WorkUnitCompatibility?) -> String {
        guard let compatibility else { return "Not assessed" }
        switch compatibility {
        case .allowed: return "Allowed"
        case .work_unit_revision_required: return "Work-unit revision required"
        case .separate_work_required: return "Separate work required"
        case .human_decision_required: return "Human decision required"
        case .unknown: return "Unknown"
        }
    }

    static func reviewRecoveryBindingRows(
        _ item: Components.Schemas.AttentionItem
    ) -> [BindingRow] {
        guard let binding = item.review_recovery_binding?.value1 else { return [] }
        return [
            BindingRow(label: "Recovery Run", value: binding.run_id),
            BindingRow(label: "Invocation", value: binding.invocation_id),
            BindingRow(label: "Round", value: "\(binding.round)"),
            BindingRow(label: "Base", value: binding.base_sha),
            BindingRow(label: "Head", value: binding.head_sha),
            BindingRow(label: "Failure Digest", value: binding.failure_digest),
        ]
    }

    static func reviewConfigurationRecoveryRows(
        _ item: Components.Schemas.AttentionItem
    ) -> [BindingRow] {
        guard let binding = item.review_configuration_recovery?.value1 else { return [] }
        return [
            BindingRow(label: "Recovery Run", value: binding.run_id),
            BindingRow(label: "Invocation", value: binding.invocation_id),
            BindingRow(label: "Round", value: "\(binding.round)"),
            BindingRow(label: "Base", value: binding.base_sha),
            BindingRow(label: "Head", value: binding.head_sha),
            BindingRow(label: "Failure Digest", value: binding.failure_digest),
            BindingRow(label: "Repository", value: binding.repo),
            BindingRow(label: "Superseded Profile", value: binding.superseded_profile_digest),
        ]
    }

    package struct HostLoss: Equatable {
        package struct Launch: Equatable {
            package let invocationID: String
            package let signIn: String
        }

        package let host: String
        package let launches: [Launch]
        package let signInLabel: String
        package let signIns: String
        package let guidance: String?
    }

    package static func hostLoss(
        _ item: Components.Schemas.AttentionItem, hosts: ExecutionHostNames
    ) -> HostLoss? {
        guard let host = hostLossName(item, hosts: hosts), let signInRow = hostLossSignInRow(item) else { return nil }
        let guidance: String? =
            if item.conclusion?.value1.decision?.value1.action == .declare_host_lost {
                "A writer may still be running on \(host)."
                    + (hostLossSignIns(item).isEmpty ? "" : " Rotate each sign-in named here.")
            } else if item.status == .open, item.requested_decision.contains(.declare_host_lost) {
                confirmationConsequence(.declare_host_lost, for: item)
            } else {
                nil
            }
        return .init(
            host: host,
            launches: hostLossLaunchRows(item).map { .init(invocationID: $0.label, signIn: $0.value) },
            signInLabel: signInRow.label, signIns: signInRow.value, guidance: guidance)
    }

    package static func hostLossRows(
        _ item: Components.Schemas.AttentionItem, hosts: ExecutionHostNames
    ) -> [FactRow] {
        guard let host = hostLossName(item, hosts: hosts), let signIns = hostLossSignInRow(item) else { return [] }
        return [.init("Host", host)] + hostLossLaunchRows(item) + [signIns]
    }

    package static func hostLossName(
        _ item: Components.Schemas.AttentionItem, hosts: ExecutionHostNames
    ) -> String? {
        item.host_loss_binding.map { ExecutionHostDisplay.name($0.value1.host_id, in: hosts) }
    }

    package static func hostLossLaunchRows(_ item: Components.Schemas.AttentionItem) -> [FactRow] {
        (item.host_loss_binding?.value1.launches ?? []).map {
            .init($0.invocation_id, $0.auth_identity_id.map { "Sign-in \($0)" } ?? "No sign-in")
        }
    }

    package static func hostLossSignInRow(_ item: Components.Schemas.AttentionItem) -> FactRow? {
        guard item.host_loss_binding != nil else { return nil }
        let signIns = hostLossSignIns(item)
        let rotates = item.status == .open || item.conclusion?.value1.decision?.value1.action == .declare_host_lost
        return .init(
            rotates ? "Sign-ins to Rotate" : "Sign-ins", signIns.isEmpty ? "None" : signIns.joined(separator: ", "))
    }

    private static func hostLossSignIns(_ item: Components.Schemas.AttentionItem) -> [String] {
        Set(item.host_loss_binding?.value1.launches.compactMap(\.auth_identity_id) ?? []).sorted()
    }

    static func codexReenrollmentRecoveryRows(
        _ item: Components.Schemas.AttentionItem
    ) -> [BindingRow] {
        guard let binding = item.codex_reenrollment_recovery_binding?.value1 else { return [] }
        return [
            BindingRow(label: "Auth Identity", value: binding.auth_identity_id),
            BindingRow(label: "Lease Fence", value: "\(binding.lease_fence)"),
            BindingRow(label: "Auth Store Digest", value: binding.auth_store_digest),
            BindingRow(
                label: "Token Expires",
                value: binding.access_token_expires_at.formatted(.iso8601)
            ),
        ]
    }
}
