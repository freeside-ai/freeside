import FreesideAPI
import FreesideModel
import Testing

@testable import FreesideCore

@Suite struct DecisionConsequenceFactsTests {
    private static let types: [Components.Schemas.AttentionType] = [
        .publish_blocked, .task_proposal, .effect_proposal, .system_health,
    ]

    private func ranking(
        _ item: Components.Schemas.AttentionItem, recommending action: Components.Schemas.Action? = nil
    ) -> DecisionActionRanking {
        DecisionActionRanking(requested: item.requested_decision, recommendedAction: action)
    }

    private func publishBlock(
        _ rule: Components.Schemas.TrustRule?, hold: Components.Schemas.RunHoldReason? = nil, published: Bool = false
    ) -> Components.Schemas.AttentionItem {
        var item = AttentionFixtures.fixture(type: .publish_blocked).item
        item.publish_block = .init(
            value1: .init(
                hold_reason: hold.map { .init(value1: $0) }, trust_rule: rule.map { .init(value1: $0) }))
        item.pr_reference = published ? .init(value1: .init(repo: "owner/repo", number: 123)) : nil
        return item
    }

    @Test(arguments: types)
    func everyRankedActionIsOfferedOnceWithAtMostOneFill(type: Components.Schemas.AttentionType) {
        let item = AttentionFixtures.fixture(type: type).item
        for recommended in [nil] + item.requested_decision.map(Optional.some) {
            let ranking = ranking(item, recommending: recommended)
            let offered = DecisionCardComposition.readerActions(for: item, ranking: ranking) + ranking.overflow
            #expect(Set(offered) == Set(item.requested_decision))
            #expect(offered.count == item.requested_decision.count)
            let primary = DecisionCardComposition.readerPrimary(for: item, ranking: ranking)
            #expect(
                !(primary != nil
                    && DecisionCardComposition.recommendationIsFilled(
                        for: item, ranking: ranking, holdsPick: false))
            )
        }
    }

    @Test func declaringAHostLostIsNeverTheFilledAction() {
        let item = ExecutionHostFixtures.unreachableNotice().item
        #expect(DecisionCardComposition.readerPrimary(for: item, ranking: ranking(item)) == .acknowledge)
        #expect(AttentionDisplay.confirmationConsequence(.declare_host_lost, for: item) != nil)
        var onlyLoss = item
        onlyLoss.requested_decision = [.declare_host_lost]
        #expect(DecisionCardComposition.readerPrimary(for: onlyLoss, ranking: ranking(onlyLoss)) == nil)
    }

    @Test func aPublishedPullRequestNeverMakesRepublishingThePrimaryAction() {
        var item = publishBlock(.trust_profile_drift)
        item.requested_decision = [.rerun_trust_evaluation, .inspect_trust_failure, .stop]
        #expect(DecisionCardComposition.readerPrimary(for: item, ranking: ranking(item)) == .rerun_trust_evaluation)
        #expect(AttentionDisplay.publishBlockNote(item)?.contains("can publish it") == true)

        item.pr_reference = .init(value1: .init(repo: "owner/repo", number: 123))
        #expect(DecisionCardComposition.readerPrimary(for: item, ranking: ranking(item)) == nil)
        #expect(AttentionDisplay.publishBlockNote(item)?.contains("can publish it") == false)

        item.requested_decision = [.open_pr, .rerun_trust_evaluation, .inspect_trust_failure, .stop]
        #expect(DecisionCardComposition.readerPrimary(for: item, ranking: ranking(item)) == .open_pr)
        #expect(
            DecisionCardComposition.readerActions(for: item, ranking: ranking(item))
                == [.open_pr, .rerun_trust_evaluation, .inspect_trust_failure])
    }

    @Test func publishBlockHeadlinesKeepEveryCauseApart() {
        let rules: [Components.Schemas.TrustRule?] = Components.Schemas.TrustRule.allCases.map(Optional.some) + [nil]
        let unpublished =
            rules.map { DecisionHeadline.text(for: publishBlock($0)) }
            + [DecisionHeadline.text(for: publishBlock(nil, hold: .admission_policy_refused))]
        #expect(Set(unpublished).count == unpublished.count)
        let published = [
            publishBlock(.verification_failed, published: true), publishBlock(.trust_profile_drift, published: true),
            publishBlock(nil, hold: .admission_policy_refused, published: true),
        ].map { DecisionHeadline.text(for: $0) }
        #expect(Set(published).count == published.count)
        #expect(published.allSatisfy { $0.hasPrefix("PR #123 is open") })
    }

    @Test(arguments: types)
    func everyTerminalStateNamesItsOwnCauseAndADaemonClosureIsNoDecision(
        type: Components.Schemas.AttentionType
    ) {
        let source = AttentionFixtures.fixture(type: type)
        let daemon = [Components.Schemas.ConclusionCause.expired, .superseded, .resolved_by_daemon].map {
            DecisionHeadline.text(
                for: AttentionFixtures.closedByDaemon(
                    source, id: "closed", cause: $0, after: 60, reason: "Closed.", successor: nil
                ).item)
        }
        let replaced = DecisionHeadline.text(
            for: AttentionFixtures.closedByDaemon(
                source, id: "closed", cause: .superseded, after: 60, reason: "Closed.", successor: "item-next"
            ).item)
        #expect(Set(daemon + [replaced]).count == daemon.count + 1)
        #expect(!(daemon + [replaced]).contains(DecisionHeadline.originalRequest(source.item)))
        #expect(!daemon.contains { $0.localizedCaseInsensitiveContains("approved") })
    }

    @Test func onlyAnOpenAgentWrittenTaskTitleCarriesItsAuthor() {
        var snapshot = AttentionFixtures.fixture(type: .task_proposal)
        snapshot.item.display_names?.value1.task = .init(text: "Bound the retry budget", source: .agent)
        #expect(DecisionHeadline.text(for: snapshot.item) == "Start \u{201C}Bound the retry budget\u{201D}?")
        #expect(DecisionHeadline.attribution(for: snapshot.item) != nil)

        snapshot.item.display_names?.value1.task.source = .name
        #expect(DecisionHeadline.attribution(for: snapshot.item) == nil)

        snapshot.item.display_names?.value1.task.source = .identifier
        #expect(DecisionHeadline.text(for: snapshot.item) == "Start this proposed task?")
    }

    @Test func aClosureReferenceReadsAsVerifiedOnlyWhenTheDaemonBoundIt() throws {
        var facts = try #require(
            AttentionFixtures.effectProposalFacts(for: AttentionFixtures.fixture(type: .effect_proposal)))
        for provenance in Components.Schemas.ClosureProvenance.allCases {
            facts.source_issue_closure?.value1.provenance = provenance
            #expect(
                AttentionDisplay.closureReference(facts)?.title
                    == (provenance == .verified ? "Verified Reference" : "Unconfirmed Reference"))
        }
        let filing = AttentionFixtures.followUpFilingEffectProposal()
        #expect(
            AttentionDisplay.closureReference(try #require(AttentionFixtures.effectProposalFacts(for: filing))) == nil)
    }

    @Test func hostLossGuidanceOutlivesTheDeclarationAndNoOtherClosure() throws {
        let open = try #require(
            AttentionDisplay.hostLoss(ExecutionHostFixtures.unreachableNotice().item, hosts: .init()))
        #expect(open.launches.count == 3)
        #expect(open.guidance?.contains("rotate each sign-in") == true)
        let declared = try #require(
            AttentionDisplay.hostLoss(ExecutionHostFixtures.declaredLostNotice().item, hosts: .init()))
        #expect(declared.guidance?.contains("Rotate each sign-in") == true)
        #expect(declared.signIns == open.signIns)

        let returned = AttentionFixtures.closedByDaemon(
            ExecutionHostFixtures.unreachableNotice(), id: "returned", cause: .resolved_by_daemon, after: 60,
            reason: "Resolved when the host returned.")
        #expect(AttentionDisplay.hostLoss(returned.item, hosts: .init())?.guidance == nil)
    }
}
