import FreesideAPI
import FreesideModel
import Testing

@testable import FreesideCore

@Suite struct DecisionReaderCardTests {
    private static let reviewTypes = AttentionFixtures.fixtureTypes.filter {
        DecisionCardComposition.drawsReader($0) && $0 != .agent_question
    }

    private func ranking(
        _ item: Components.Schemas.AttentionItem, recommending action: Components.Schemas.Action? = nil
    ) -> DecisionActionRanking {
        DecisionActionRanking(
            requested: item.requested_decision, recommendedAction: action,
            alsoOverflowing: DecisionCardComposition.overflowActions(for: item._type))
    }

    @Test(arguments: reviewTypes)
    func theActionRowAndMenuOfferEveryRankedActionOnce(type: Components.Schemas.AttentionType) {
        let item = AttentionFixtures.fixture(type: type).item
        for recommended in [nil] + item.requested_decision.map(Optional.some) {
            let ranking = ranking(item, recommending: recommended)
            let offered = DecisionCardComposition.readerActions(for: item, ranking: ranking) + ranking.overflow
            let ranked =
                [ranking.recommended, ranking.reviewing].compactMap(\.self) + ranking.principal + ranking.overflow
            #expect(Set(offered) == Set(ranked))
            #expect(offered.count == Set(offered).count)
        }
    }

    @Test(arguments: reviewTypes)
    func atMostOneActionIsFilledAndNeverADestructiveOne(type: Components.Schemas.AttentionType) {
        let item = AttentionFixtures.fixture(type: type).item
        for recommended in [nil] + item.requested_decision.map(Optional.some) {
            let ranking = ranking(item, recommending: recommended)
            let primary = DecisionCardComposition.readerPrimary(for: item, ranking: ranking)
            let recommendationFilled = DecisionCardComposition.recommendationIsFilled(
                for: item, ranking: ranking, holdsPick: false)
            #expect(!(primary != nil && recommendationFilled))
            if let primary {
                #expect(AttentionDisplay.confirmationConsequence(primary, for: item) == nil)
            }
        }
    }

    @Test func aFailureAndAStaleReviewFillNothingOnTheirOwn() {
        let failure = AttentionFixtures.quotaFailure().item
        #expect(DecisionCardComposition.readerPrimary(for: failure, ranking: ranking(failure)) == nil)
        var stale = AttentionFixtures.staleReady().item
        stale.status = .open
        let staleRanking = ranking(stale)
        #expect(DecisionCardComposition.readerPrimary(for: stale, ranking: staleRanking) == nil)
        #expect(
            DecisionCardComposition.readerActions(for: stale, ranking: staleRanking).last == staleRanking.reviewing)
    }

    @Test func finalReviewHeadlinesKeepReadinessStatesApart() {
        var stale = AttentionFixtures.staleReady().item
        stale.status = .open
        stale.conclusion = nil
        var unread = AttentionFixtures.fixture(type: .ready_for_final_review).item
        unread.readiness = nil
        let headlines = [
            AttentionFixtures.fixture(type: .ready_for_final_review).item,
            AttentionFixtures.degradedReady().item, stale, unread,
        ].map { DecisionHeadline.text(for: $0) }
        #expect(Set(headlines).count == headlines.count)
        #expect(!headlines.contains { $0.contains("files") })
    }

    @Test(arguments: reviewTypes)
    func aDaemonClosureNeverReadsAsAnOperatorDecision(type: Components.Schemas.AttentionType) {
        let source = AttentionFixtures.fixture(type: type)
        for cause: Components.Schemas.ConclusionCause in [.expired, .superseded, .resolved_by_daemon] {
            let closed = AttentionFixtures.closedByDaemon(
                source, id: "closed-\(type.rawValue)", cause: cause, after: 60, reason: "Closed.")
            let headline = DecisionHeadline.text(for: closed.item)
            #expect(headline != DecisionHeadline.originalRequest(closed.item))
            #expect(!headline.contains("approved") && !headline.contains("have a decision"))
            #expect(!headline.contains("replaced"))
            #expect(RecordedFindingRoutes(closed.item)?.decided ?? 0 == 0)
        }
    }

    @Test func aDisputeClaimsEveryFindingOnlyWhenEachRouteIsRecorded() throws {
        var item = AttentionFixtures.decidedReviewDispute().item
        #expect(DecisionHeadline.text(for: item) == "Both findings have a decision.")
        let recorded = try #require(item.conclusion?.value1.decision?.value1.finding_routes)
        item.conclusion?.value1.decision?.value1.finding_routes = Array(recorded.dropLast())
        #expect(RecordedFindingRoutes(item)?.isComplete == false)
        #expect(DecisionHeadline.text(for: item) != "Both findings have a decision.")
    }
}
