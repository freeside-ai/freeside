import Foundation
import FreesideAPI
import Testing

@Suite struct ActionOutcomeTests {
    private struct VectorEntry: Decodable {
        let action: String
        let status: String
        let kind: String
        let byItemType: [ItemTypeOverride]
    }

    private struct ItemTypeOverride: Decodable {
        let itemType: String
        let status: String
        let kind: String
    }

    private static func loadVector() throws -> [VectorEntry] {
        let repositoryRoot = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        let url = repositoryRoot.appendingPathComponent(
            "daemon/internal/signet/testdata/action-outcomes.golden")
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        return try decoder.decode([VectorEntry].self, from: Data(contentsOf: url))
    }

    private static func clientOutcome(status: String, kind: String) -> ActionOutcome? {
        let concluded = Components.Schemas.ItemStatus(rawValue: status)
        switch (kind, concluded) {
        case ("concludes", let status?):
            return .concludes(status)
        case ("reruns_trust_evaluation", let status?),
            ("accepts_recommended_route", let status?),
            ("chooses_alternative_route", let status?),
            ("adjudicates_findings", let status?),
            ("starts_proposal", let status?),
            ("declines_proposal", let status?),
            ("answers_and_retries", let status?),
            ("returns_to_agent", let status?),
            ("retries_with_capabilities", let status?),
            ("retries_with_alternate_agent", let status?),
            ("declares_host_lost", let status?):
            return .concludes(status)
        case ("revises_and_starts_proposal", .resolved?):
            return .revisesProposal
        case ("runs_doctor", nil):
            return .records
        case ("records", nil):
            return .records
        case ("discusses", nil):
            return .discusses
        case ("pending", nil):
            return .pending
        case ("snoozes_proposal", nil):
            return .snoozesProposal
        case ("stops_unattended", .resolved?):
            return .stopsUnattended
        case ("resumes_unattended", .resolved?):
            return .resumesUnattended
        case ("recovers_review", .resolved?):
            return .recoversReview
        case ("adopts_review_configuration", .resolved?):
            return .adoptsReviewConfiguration
        case ("resolves_reenrollment", .resolved?):
            return .resolvesReenrollment
        default:
            return nil
        }
    }

    @Test func outcomeTableMatchesDaemonVector() throws {
        let vector = try Self.loadVector()
        for entry in vector {
            let action = try #require(
                Components.Schemas.Action(rawValue: entry.action),
                "daemon action \(entry.action) is not a client Action")
            let expected = try #require(
                Self.clientOutcome(status: entry.status, kind: entry.kind),
                "no client mapping for \(entry.action): (\"\(entry.status)\", \(entry.kind))")
            #expect(ActionOutcome.of(action) == expected, "action \(entry.action)")
            for override in entry.byItemType {
                let typed = try #require(
                    Self.clientOutcome(status: override.status, kind: override.kind),
                    """
                    no client mapping for \(entry.action) on \(override.itemType): \
                    ("\(override.status)", \(override.kind))
                    """)
                #expect(
                    ActionOutcome.of(action) == typed,
                    "action \(entry.action) on \(override.itemType)")
            }
        }
        let actions = vector.map(\.action)
        #expect(actions.count == Set(actions).count)
        let wireActions = Components.Schemas.Action.allCases.filter { $0 != .unknown }
        #expect(Set(actions) == Set(wireActions.map(\.rawValue)))
        #expect(Set(vector.filter { $0.kind == "pending" }.map(\.action)) == ["convert_to_policy"])
        #expect(ActionOutcome.of(.unknown) == .pending)
    }
}
