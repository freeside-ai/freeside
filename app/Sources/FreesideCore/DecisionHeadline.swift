import FreesideAPI

enum DecisionHeadline {
    static func text(
        for item: Components.Schemas.AttentionItem,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot? = nil
    ) -> String {
        if let closed = closedSentence(item) { return closed }
        return openSentence(item) ?? AttentionDisplay.ask(item, effectProposalFacts: effectProposalFacts)
    }

    static func originalRequest(
        _ item: Components.Schemas.AttentionItem,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot? = nil
    ) -> String {
        openSentence(item) ?? AttentionDisplay.ask(item, effectProposalFacts: effectProposalFacts)
    }

    static func attribution(for item: Components.Schemas.AttentionItem) -> String? {
        guard item.status == .open, AttentionDisplay.proposedTaskNameIsAgentWritten(item) else { return nil }
        return "An agent wrote this title. The daemon didn't check it."
    }

    static func failureQuestion(for item: Components.Schemas.AttentionItem) -> String? {
        guard item._type == .execution_failure, item.status == .open, failureSentence(item) != nil else {
            return nil
        }
        return "How Should This Run Continue?"
    }

    static func states(_ fact: AttentionDisplay.FactRow, for item: Components.Schemas.AttentionItem) -> Bool {
        if item._type == .system_health { return item.status == .open && fact.label == "Diagnostic" }
        guard item.interpretation_failure == nil, let failure = item.execution_failure?.value1,
            failure.outcome != .unknown
        else { return false }
        return fact.label == "Outcome" || (fact.label == "Cause" && failure.outcome == .failed)
    }

    private static func openSentence(_ item: Components.Schemas.AttentionItem) -> String? {
        switch item._type {
        case .spec_approval:
            DecisionDetailView.specificationVersion(in: item).map {
                "Approve specification version \($0) for implementation?"
            }
        case .execution_failure: failureSentence(item)
        case .ready_for_final_review: finalReviewSentence(item)
        case .review_dispute: disputeSentence(item)
        case .finding_adjudication: adjudicationSentence(item)
        case .review_diminishing_returns:
            item.requested_decision.contains(.continue_under_policy)
                ? "Is another review round worthwhile?" : nil
        case .agent_question, .review_contradiction, .review_configuration, .publish_blocked, .task_proposal,
            .effect_proposal, .system_health, .blocked, .unknown:
            nil
        }
    }

    private static func failureSentence(_ item: Components.Schemas.AttentionItem) -> String? {
        if let interpretation = item.interpretation_failure?.value1 {
            return unusedOutputSentence(interpretation.cause)
        }
        guard let failure = item.execution_failure?.value1 else { return nil }
        switch failure.outcome {
        case .failed: return failure.cause.map(failedSentence) ?? "Execution failed."
        case .canceled: return "Execution was canceled before it finished."
        case .lost: return "Freeside lost contact with this execution."
        case .blocked: return "Execution stopped because it was blocked."
        case .unknown: return nil
        }
    }

    private static func failedSentence(_ cause: Components.Schemas.FailureCause) -> String {
        let reason: String? =
            switch cause {
            case .quota: "the account ran out of quota"
            case .credential_expired: "its credential expired"
            case .credential_revoked: "its credential was revoked"
            case .service_capacity: "the service was at capacity"
            case .provider_unavailable: "the provider was unavailable"
            case .invalid_configuration: "its configuration was invalid"
            case .contract_contradiction: "its contract contradicted itself"
            case .memory_limit: "it reached its memory limit"
            case .invalid_evidence: "its evidence was invalid"
            case .handoff_check: "a handoff check refused its work"
            case .export_rejected: "its export was rejected"
            case .base_left_branch: "its base commit left the base branch"
            case .unknown: nil
            }
        return reason.map { "Execution failed because \($0)." } ?? "Execution failed for an unknown reason."
    }

    private static func unusedOutputSentence(
        _ cause: Components.Schemas.InterpretationFailureCause
    ) -> String {
        switch cause {
        case .research_url_refused: "Execution stopped because a research address was refused."
        case .research_too_large: "Execution stopped because a research page was too large."
        case .research_fetch_failed: "Execution stopped because a research page could not be fetched."
        case .iterations_exhausted: "Execution stopped because it used every allowed iteration."
        case .invalid_output: "Execution finished, but its output was invalid."
        case .transcript_unreadable: "Execution finished, but its transcript could not be read."
        case .input_undeliverable: "Execution stopped because its input could not be delivered."
        case .unknown: "Execution finished, but Freeside could not use its output."
        }
    }

    private static func finalReviewSentence(_ item: Components.Schemas.AttentionItem) -> String {
        let subject = item.pr_reference.map { "Pull request #\($0.value1.number)" } ?? "This change"
        if item.readiness_invalidation != nil { return "\(subject) changed after it was verified." }
        return switch item.readiness?.value1._class {
        case .ready_clean: "\(subject) is ready for your review."
        case .ready_degraded: "\(subject) is ready for your review with degraded readiness."
        case .unknown, nil: "\(subject) needs your review without a readiness verdict."
        }
    }

    private static func disputeSentence(_ item: Components.Schemas.AttentionItem) -> String? {
        guard let findings = item.review_dispute?.value1.findings, !findings.isEmpty else { return nil }
        let kind = findings.allSatisfy { $0.external != nil } ? "external review" : "review"
        return findings.count == 1
            ? "How should this \(kind) finding be handled?"
            : "How should these \(counted(findings.count)) \(kind) findings be handled?"
    }

    private static func adjudicationSentence(_ item: Components.Schemas.AttentionItem) -> String? {
        guard let count = item.finding_adjudication?.value1.proposals.count, count > 0,
            item.requested_decision.contains(.accept_recommended_route)
        else { return nil }
        return switch count {
        case 1: "Accept the proposed route for this finding?"
        case 2: "Accept the proposed routes for both findings?"
        default: "Accept the proposed routes for all \(counted(count)) findings?"
        }
    }

    private static func closedSentence(_ item: Components.Schemas.AttentionItem) -> String? {
        guard let recorded = ConclusionDisplay.leadSentence(item) else { return nil }
        guard let noun = closedNoun(item._type), let conclusion = item.conclusion?.value1 else { return recorded }
        switch conclusion.cause {
        case .decision:
            return decidedSentence(item) ?? recorded
        case .expired:
            return "This \(noun) expired before a decision."
        case .superseded:
            return conclusion.successor_item_id == nil
                ? "This \(noun) was superseded." : "A newer \(noun) replaced this one."
        case .resolved_by_daemon:
            return "Freeside closed this \(noun)."
        case .unknown:
            return recorded
        }
    }

    private static func decidedSentence(_ item: Components.Schemas.AttentionItem) -> String? {
        guard item.status != .superseded else { return nil }
        if item._type == .spec_approval, item.conclusion?.value1.decision?.value1.action == .approve {
            return DecisionDetailView.specificationVersion(in: item).map { "Specification version \($0) approved." }
        }
        let answered = RecordedFindingRoutes(item)
        guard let answered, answered.isComplete else { return nil }
        return switch answered.total {
        case 1: "The finding has a decision."
        case 2: "Both findings have a decision."
        default: "All \(counted(answered.total)) findings have a decision."
        }
    }

    private static func closedNoun(_ type: Components.Schemas.AttentionType) -> String? {
        switch type {
        case .spec_approval: "specification approval"
        case .execution_failure: "execution failure"
        case .review_diminishing_returns: "diminishing-returns decision"
        case .review_dispute: "review dispute"
        case .review_contradiction: "review contradiction"
        case .review_configuration: "review configuration change"
        case .finding_adjudication: "finding adjudication"
        case .ready_for_final_review: "final review"
        case .publish_blocked: "publication block"
        case .task_proposal: "task proposal"
        case .effect_proposal: "proposal"
        case .system_health: "notice"
        case .agent_question, .blocked, .unknown:
            nil
        }
    }

    private static func counted(_ count: Int) -> String {
        let words = ["two", "three", "four", "five", "six", "seven", "eight", "nine"]
        return (2...9).contains(count) ? words[count - 2] : "\(count)"
    }
}

struct RecordedFindingRoutes: Equatable {
    let total: Int
    let decided: Int

    var isComplete: Bool { decided == total }

    init?(_ item: Components.Schemas.AttentionItem) {
        let proposals: [(id: String, route: Components.Schemas.AdjudicationRoute?)]
        if let findings = item.review_dispute?.value1.findings {
            proposals = findings.map { ($0.finding_id, $0.settled_route?.value1) }
        } else if let binding = item.finding_adjudication?.value1 {
            proposals = binding.proposals.map { ($0.finding_id, $0.route) }
        } else {
            return nil
        }
        guard !proposals.isEmpty else { return nil }
        total = proposals.count
        decided = proposals.count {
            ConclusionDisplay.appliedRoute(for: $0.id, proposed: $0.route, in: item) != nil
        }
    }
}
