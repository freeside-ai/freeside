import FreesideAPI

package struct DecisionRecommendationPresentation: Equatable {
    package enum Register: Equatable {
        case daemonFact
        case agentClaim
        case projectPolicy

        package var isUnverifiedClaim: Bool { self == .agentClaim }
    }

    package struct SourceFact: Equatable, Identifiable {
        package let label: String
        package let value: String
        let monospaced: Bool

        package var id: String { label }
    }

    package let action: Components.Schemas.Action
    package let reason: String
    let confidence: String?
    package let register: Register
    package let sourceFacts: [SourceFact]

    init?(_ recommendation: Components.Schemas.Recommendation) {
        let provenance = recommendation.provenance
        let daemonPolicy = provenance.daemon_policy?.value1
        let agentJudgment = provenance.agent_judgment?.value1
        let projectPolicy = provenance.project_policy?.value1
        let present =
            [daemonPolicy != nil, agentJudgment != nil, projectPolicy != nil]
            .filter { $0 }.count
        guard present == 1 else { return nil }

        switch recommendation.source {
        case .daemon_policy:
            guard let daemonPolicy else { return nil }
            register = .daemonFact
            sourceFacts = [
                .init(label: "Rule Digest", value: daemonPolicy.rule_digest, monospaced: true),
                .init(label: "Input Digest", value: daemonPolicy.input_digest, monospaced: true),
            ]
        case .agent_judgment:
            guard let agentJudgment else { return nil }
            register = .agentClaim
            sourceFacts = [
                .init(
                    label: "Judgment Site",
                    value: AttentionDisplay.label(agentJudgment.judgment_site),
                    monospaced: false),
                .init(
                    label: "Judgment Invocation",
                    value: agentJudgment.invocation_id, monospaced: true),
                .init(
                    label: "Artifact Digest",
                    value: agentJudgment.artifact_digest, monospaced: true),
            ]
        case .project_policy:
            guard let projectPolicy else { return nil }
            register = .projectPolicy
            sourceFacts = [
                .init(label: "Policy Key", value: projectPolicy.policy_key, monospaced: true),
                .init(
                    label: "Policy Digest",
                    value: projectPolicy.resolved_policy_digest, monospaced: true),
                .init(
                    label: "Application Digest",
                    value: projectPolicy.application_digest, monospaced: true),
            ]
        case .unknown:
            return nil
        }

        action = recommendation.action
        reason = recommendation.reason
        confidence = recommendation.confidence.map { AttentionDisplay.label($0.value1) }
    }

    package static let keyword = "Recommendation"

    var actor: String {
        switch register {
        case .agentClaim: "The agent"
        case .daemonFact: "Daemon policy"
        case .projectPolicy: "Project policy"
        }
    }

    package func sentence(for item: Components.Schemas.AttentionItem?) -> String {
        let confidence = confidence.map { ", with \($0.lowercased()) confidence" } ?? ""
        return "\(actor) recommends \(Self.actionPhrase(action, for: item))\(confidence)."
    }

    package func faceReason(for item: Components.Schemas.AttentionItem) -> String? {
        Self.foldsReason(item) ? nil : reason
    }

    package func provenanceReason(for item: Components.Schemas.AttentionItem) -> String? {
        Self.foldsReason(item) ? reason : nil
    }

    private static func foldsReason(_ item: Components.Schemas.AttentionItem) -> Bool {
        item._type == .finding_adjudication
    }

    static func actionPhrase(
        _ action: Components.Schemas.Action,
        for item: Components.Schemas.AttentionItem?
    ) -> String {
        if action == .accept_recommended_route,
            let binding = item?.finding_adjudication?.value1
        {
            return acceptancePhrase(findingCount: binding.proposals.count)
        }
        return AttentionDisplay.label(action, for: item)
    }

    static func acceptancePhrase(findingCount: Int) -> String {
        findingCount == 1
            ? "accepting the proposed route for the one finding above"
            : "accepting the proposed route for each of the \(findingCount) findings above"
    }

    package static func of(
        _ item: Components.Schemas.AttentionItem
    ) -> DecisionRecommendationPresentation? {
        item.recommendation.flatMap { DecisionRecommendationPresentation($0.value1) }
    }
}
