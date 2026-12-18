import Foundation
import FreesideAPI
import Testing

@testable import FreesideCore
@testable import FreesideModel

@Suite struct DecisionCardCompositionTests {
    @Test(arguments: AttentionFixtures.phase1Types)
    func summaryLayerIsReservedForNonMechanicalCards(type: Components.Schemas.AttentionType) {
        let composition = DecisionCardComposition.forType(type)
        let summaries = composition.summaries(from: AttentionFixtures.fixture(type: type).item.agent_claims)

        if type == .system_health {
            #expect(!composition.modules.contains(.summary))
            #expect(summaries.isEmpty)
        } else {
            #expect(composition.modules.contains(.summary))
            if type == .task_proposal || type == .effect_proposal {
                #expect(summaries.isEmpty)
            } else {
                #expect(summaries.count == 1)
            }
        }
    }

    private static let unverifiedContexts: [DecisionCardComposition.UnverifiedContext] =
        DecisionCardComposition.UnverifiedContext.Platform.allCases.flatMap { platform in
            [false, true].map { recommended in
                .init(platform: platform, drawsUnverifiedRecommendation: recommended)
            }
        }

    @Test(arguments: AttentionFixtures.fixtureTypes)
    func unverifiedExplanationIsOnDemandFromOneControlOnEveryCard(
        type: Components.Schemas.AttentionType
    ) {
        let item = AttentionFixtures.fixture(type: type).item
        let composition = DecisionCardComposition.forType(type)
        for context in Self.unverifiedContexts {
            let slots = composition.unverifiedSlots(for: item, in: context)
            #expect(Set(slots).count == slots.count)
            #expect(composition.infoSlot(for: item, in: context) == slots.first)
            if context.drawsUnverifiedRecommendation {
                #expect(!slots.isEmpty)
            }
        }
    }

    @Test func aCardWithOnlyFoldedUnverifiedKeywordsNamesNoSlot() throws {
        var item = AttentionFixtures.fixture(type: .system_health).item
        let composition = DecisionCardComposition.forType(.system_health)
        let claims = try #require(composition.modules.firstIndex(of: .claims))
        #expect(claims >= composition.actionInsertionIndex)

        #expect(composition.infoSlot(for: item, in: .init(platform: .phone)) == nil)
        #expect(composition.infoSlot(for: item, in: .init(platform: .mac)) == nil)

        item.agent_claims[0].text = .init(media_type: .text_sol_plain, content: "The daemon restarted cleanly.")
        #expect(composition.infoSlot(for: item, in: .init(platform: .phone)) == nil)
        #expect(composition.infoSlot(for: item, in: .init(platform: .mac)) == .actionRegion)
    }

    @Test func anAgentWrittenReasonUnderTheAskIsLabeled() throws {
        var untyped = AttentionFixtures.fixture(type: .agent_question).item
        untyped.agent_question = nil
        let reason = try #require(DecisionCardComposition.reason(for: untyped))
        #expect(reason.isAgentWritten)
        #expect(reason.label == "Agent reason")
        for platform in DecisionCardComposition.UnverifiedContext.Platform.allCases {
            #expect(
                DecisionCardComposition.forType(.agent_question)
                    .infoSlot(for: untyped, in: .init(platform: platform)) == .reason)
        }

        var legacy = AttentionFixtures.fixture(type: .spec_approval).item
        legacy.agent_claims.removeAll { $0.label == AgentClaimLabels.summary }
        #expect(
            DecisionCardComposition.forType(.spec_approval)
                .infoSlot(for: legacy, in: .init(platform: .phone)) == .reason)
    }

    @Test(arguments: AttentionFixtures.fixtureTypes)
    func detailsCarryTheFullReasonOnEveryType(type: Components.Schemas.AttentionType) throws {
        let item = AttentionFixtures.fixture(type: type).item
        let reason = try #require(DecisionCardComposition.reason(for: item))
        #expect(reason.text == item.reason)
        #expect(reason.isAgentWritten == [.spec_approval, .agent_question].contains(type))
        #expect(reason.label == (reason.isAgentWritten ? "Agent reason" : "Reason"))
    }

    @Test func detailsCarryTheBindingLineADiminishingCardDoesNotDraw() throws {
        var item = AttentionFixtures.fixture(type: .review_diminishing_returns).item
        item.reason =
            "Review yield has remained low under the resolved policy.\n"
            + #"Binding: {"run_id":"run-1","round":3}"#
        #expect(!DecisionCardComposition.forType(item._type).drawsReason(for: item))
        #expect(try #require(DecisionCardComposition.reason(for: item)).text == item.reason)
    }

    @Test(arguments: AttentionFixtures.fixtureTypes)
    func everyCardFactHasOneDestination(type: Components.Schemas.AttentionType) {
        let item = AttentionFixtures.fixture(type: type).item
        let now = Date(timeIntervalSince1970: 0)
        let facts = AttentionDisplay.cardFacts(item, now: now)
        let placement = DecisionFactPlacement(
            item, includesCommitPlan: false, now: now, pools: [], locale: .current, timeZone: .current)
        let folds: [Components.Schemas.AttentionType] = [.agent_question, .review_dispute]

        let placedFolds = placement.folds.flatMap { fold -> [AttentionDisplay.FactRow] in
            switch fold.content {
            case .facts(let rows): rows
            case .offers(let offers): [.init(fold.title, offers: offers)]
            }
        }

        #expect(DecisionCardComposition.foldsRoutineFacts(type) == folds.contains(type))
        #expect(placement.visible + placement.folded + placedFolds == facts)
        #expect(placement.folded == (folds.contains(type) ? facts : []))
        #expect(placement.folds.isEmpty == (type != .execution_failure))
    }

    @Test func quotaFailureShowsTheOffersReadings() throws {
        let now = Date(timeIntervalSince1970: 1_767_400_000)
        let locale = Locale(identifier: "en_US_POSIX")
        let utc = try #require(TimeZone(identifier: "UTC"))
        let pools = UsageFixtures.alternatesUsagePools(now: now)
        var item = AttentionFixtures.quotaFailure().item
        item.alternate_agents = UsageFixtures.alternateAgentOffers()

        let placement = DecisionFactPlacement(
            item, includesCommitPlan: false, now: now, pools: pools, locale: locale, timeZone: utc)
        let fold = try #require(placement.folds.first { $0.disclosure == .otherAgents })
        let reading = try #require(
            AgentChoiceDisplay.reading(
                for: UsageFixtures.readingSecondEnrollmentID, pools: pools, now: now, locale: locale,
                timeZone: utc))
        guard case .offers(let offers) = fold.content else {
            Issue.record("Other Agents holds \(fold.content)")
            return
        }
        #expect(offers.first == .init(enrollment: UsageFixtures.readingSecondEnrollmentID, reading: reading))
        #expect(offers.count == 3)
        #expect(fold.title == "Other Agents")
        #expect(fold.summary == "3 enrollments · 1 with quota left")
        #expect(!placement.visible.contains { $0.label == "Other Agents" })
        #expect(placement.folded.isEmpty)
    }

    @Test func failureCardFoldsItsRunFactsAndOtherAgents() {
        let now = Date(timeIntervalSince1970: 1_767_400_000)
        var item = AttentionFixtures.quotaFailure().item
        item.alternate_agents = UsageFixtures.alternateAgentOffers()
        let placement = DecisionFactPlacement(
            item, includesCommitPlan: false, now: now, pools: UsageFixtures.alternatesUsagePools(now: now),
            locale: .current, timeZone: .current)

        #expect(placement.visible.map(\.label) == ["Outcome", "Cause", "Stage"])
        #expect(placement.folds.map(\.disclosure) == [.runDetails, .otherAgents])
        #expect(placement.folds.map(\.title) == ["Run Details", "Other Agents"])
        #expect(placement.folds.first?.summary == "invocation · harness · model · effort · enrollment · 5 more")

        var unrecorded = AttentionFixtures.fixture(type: .execution_failure).item
        unrecorded.execution_failure?.value1.admitted = nil
        let bare = DecisionFactPlacement(
            unrecorded, includesCommitPlan: false, now: now, pools: [], locale: .current, timeZone: .current)
        #expect(bare.folds.map(\.disclosure) == [.runDetails])
        #expect(bare.folds.first?.summary == "invocation")
    }

    @Test func foldSummariesNameAndCount() {
        let rows = ["Invocation", "Harness", "Model", "Effort", "Enrollment", "Selection"].map {
            AttentionDisplay.FactRow($0, "value")
        }
        #expect(
            DecisionFactPlacement.runDetailsSummary(Array(rows.prefix(5)))
                == "invocation · harness · model · effort · enrollment")
        #expect(
            DecisionFactPlacement.runDetailsSummary(rows)
                == "invocation · harness · model · effort · enrollment · 1 more")

        let now = Date(timeIntervalSince1970: 1_767_400_000)
        let pools = UsageFixtures.alternatesUsagePools(now: now)
        let offers = UsageFixtures.alternateAgentOffers()
        #expect(
            DecisionFactPlacement.otherAgentsSummary(Array(offers.suffix(1)), pools: pools, now: now)
                == "1 enrollment · none with quota left")
        #expect(
            DecisionFactPlacement.otherAgentsSummary(offers, pools: [], now: now)
                == "3 enrollments · none with quota left")
    }

    @Test func elapsedDeadlineIsAVisibleReadyFact() {
        let now = AttentionFixtures.createdInstant.addingTimeInterval(18 * 3_600)
        let placement = DecisionFactPlacement(
            AttentionFixtures.readyWithElapsedChecksDeadline().item, includesCommitPlan: false, now: now, pools: [],
            locale: .current, timeZone: .current)
        #expect(placement.visible.map(\.label) == ["Diff", "Checks"])
        #expect(placement.folded.isEmpty)
    }

    @Test(arguments: [Components.Schemas.AttentionType.agent_question, .review_dispute])
    func commitPlanNoticeNeverFolds(type: Components.Schemas.AttentionType) {
        var item = AttentionFixtures.fixture(type: type).item
        item.commit_plan_notice = .init(value1: .present_but_not_honored)
        let now = Date(timeIntervalSince1970: 0)
        let notice = AttentionDisplay.FactRow(
            "Commit plan", AttentionDisplay.label(.present_but_not_honored))

        let shown = DecisionFactPlacement(
            item, includesCommitPlan: true, now: now, pools: [], locale: .current, timeZone: .current)
        #expect(shown.visible == [notice])
        #expect(shown.folded == AttentionDisplay.cardFacts(item, now: now))

        let withChecklist = DecisionFactPlacement(
            item, includesCommitPlan: false, now: now, pools: [], locale: .current, timeZone: .current)
        #expect(withChecklist.visible.isEmpty)
    }

    @Test func whatAcceptingDoesStaysAheadOfTheActionsOnAFindingCard() {
        var item = AttentionFixtures.fixture(type: .finding_adjudication).item
        #expect(DecisionCardComposition.reasonPlacement(for: item) == .recordedContext)

        item.reason = [
            "Changed after Discuss: review-finding-17 moved from \"Decline\" to \"Fix in this PR\".",
            "Accepting starts a remediator that edits this PR. It may change only the "
                + "run's allowed paths (daemon/**), not just where a finding was reported.",
            "review-finding-17 (daemon/internal/signet/service.go:214-227): Fix in this PR.",
        ].joined(separator: "\n")
        #expect(
            DecisionCardComposition.reasonLead(for: item)
                == "Accepting starts a remediator that edits this PR.")

        item.reason = "Accepting parks the run: nothing is fixed or published."
        #expect(DecisionCardComposition.reasonLead(for: item) == item.reason)

        item.reason = "The reviewer and the agent disagree."
        #expect(DecisionCardComposition.reasonLead(for: item) == nil)

        item.reason = "Accepting parks the run: nothing is fixed or published."
        item.recommendation = nil
        #expect(DecisionCardComposition.reasonPlacement(for: item) == .underAsk)
        #expect(DecisionCardComposition.reasonLead(for: item) == nil)

        var other = AttentionFixtures.fixture(type: .task_proposal).item
        other.reason = item.reason
        #expect(DecisionCardComposition.reasonLead(for: other) == nil)
    }

    @Test func aTaskProposalAlwaysShowsWhyItWaits() {
        var item = AttentionFixtures.fixture(type: .task_proposal).item
        for interruption: Components.Schemas.InterruptionClass in [.planned_gate, .exceptional] {
            item.interruption_class = interruption
            #expect(DecisionCardComposition.reasonPlacement(for: item) == .underAsk)
        }
    }

    @Test func anEffectProposalReasonFoldsOnlyAtItsPlannedGate() {
        var item = AttentionFixtures.fixture(type: .effect_proposal).item
        item.interruption_class = .planned_gate
        #expect(DecisionCardComposition.reasonPlacement(for: item) == .recordedContext)
        #expect(DecisionCardComposition.reason(for: item)?.text == item.reason)

        item.interruption_class = .exceptional
        item.reason =
            "The source issue could not be closed automatically; decide the fallback. "
            + "This notice does not hold the pull request."
        #expect(DecisionCardComposition.reasonPlacement(for: item) == .underAsk)
    }

    @Test func aBlockedReasonLeavesTheFaceOnlyWhereTheLeadStatesTheWait() throws {
        let now = AttentionFixtures.createdInstant
        var item = AttentionFixtures.fixture(type: .blocked).item
        let wait = try #require(item.blocked_on?.value1)
        #expect(wait.kind == .spec_approval)
        #expect(DecisionCardComposition.reasonPlacement(for: item) == .detailsOnly)
        #expect(AttentionDisplay.ask(item) == "Waiting on specification approval.")
        #expect(AttentionDisplay.cardFacts(item, now: now).map(\.label).contains("Waiting"))
        #expect(DecisionCardComposition.reason(for: item)?.text == item.reason)

        for kind in [Components.Schemas.BlockedWaitKind.pr_checks, .external_review] {
            item.blocked_on = .init(
                value1: .init(kind: kind, since: wait.since, item_id: nil, pr_reference: nil))
            #expect(DecisionCardComposition.reasonPlacement(for: item) == .underAsk)
        }

        item.blocked_on = nil
        #expect(DecisionCardComposition.reasonPlacement(for: item) == .underAsk)
    }

    @Test func aFindingReasonFoldsOnlyWhileTheRecommendationStatesTheOutcome() {
        let recommended = AttentionFixtures.fixture(type: .finding_adjudication).item
        var unrecommended = recommended
        unrecommended.recommendation = nil

        #expect(DecisionRecommendationPresentation.of(recommended) != nil)
        #expect(DecisionCardComposition.reasonPlacement(for: recommended) == .recordedContext)
        #expect(DecisionCardComposition.reasonPlacement(for: unrecommended) == .underAsk)
    }

    @Test func disputeLeadsWithItsReadableClaim() {
        let item = AttentionFixtures.fixture(type: .review_dispute).item
        let composition = DecisionCardComposition.forType(.review_dispute)

        #expect(
            composition.claims(from: item.agent_claims, at: 1, prominentClaimIndex: nil)
                .map(\.label) == ["Shadow finding review-fixture"])
        #expect(
            composition.claims(from: item.agent_claims, at: 5, prominentClaimIndex: nil)
                .map(\.label) == ["screenshot"])
        #expect(
            composition.cardLeadClaims(from: item.agent_claims, prominentClaimIndex: nil)
                .map(\.label) == ["Shadow finding review-fixture"])
    }

    @Test func disputeWithoutInlineTextLeadsWithTheAttachment() {
        let item = AttentionFixtures.disputeWithoutInlineText().item
        let composition = DecisionCardComposition.forType(.review_dispute)

        let lead = composition.claims(from: item.agent_claims, at: 1, prominentClaimIndex: nil)
        #expect(lead.map(\.label) == ["screenshot", "Shadow finding review-fixture"])
        #expect(lead.allSatisfy { $0.text == nil })
        #expect(
            composition.claims(from: item.agent_claims, at: 5, prominentClaimIndex: nil).isEmpty)
        #expect(
            composition.cardLeadClaims(from: item.agent_claims, prominentClaimIndex: nil) == lead)
        #expect(composition.summaries(from: item.agent_claims).count == 1)
    }

    @Test func disputeWithoutAClaimDrawsNoClaimsSection() {
        var item = AttentionFixtures.fixture(type: .review_dispute).item
        item.agent_claims.removeAll { $0.label != AgentClaimLabels.summary }
        let composition = DecisionCardComposition.forType(.review_dispute)

        #expect(
            composition.claims(from: item.agent_claims, at: 1, prominentClaimIndex: nil).isEmpty)
        #expect(
            composition.claims(from: item.agent_claims, at: 5, prominentClaimIndex: nil).isEmpty)
        #expect(
            composition.cardLeadClaims(from: item.agent_claims, prominentClaimIndex: nil).isEmpty)
    }

    private func ranking(
        _ item: Components.Schemas.AttentionItem,
        recommending recommended: Components.Schemas.Action? = nil
    ) -> DecisionActionRanking {
        DecisionActionRanking(
            requested: item.requested_decision, recommendedAction: recommended,
            alsoOverflowing: DecisionCardComposition.overflowActions(for: item._type))
    }

    @Test func questionOptionsArePickableOnlyWhereAnAnswerCanCarryThem() {
        let item = AttentionFixtures.longQuestion().item
        #expect(DecisionDetailView.offersQuestionOptionChoice(item, served: true, isOpen: true))
        #expect(!DecisionDetailView.offersQuestionOptionChoice(item, served: false, isOpen: true))
        #expect(!DecisionDetailView.offersQuestionOptionChoice(item, served: true, isOpen: false))
        var untyped = item
        untyped.agent_question = nil
        #expect(!DecisionDetailView.offersQuestionOptionChoice(untyped, served: true, isOpen: true))
        var stopOnly = item
        stopOnly.requested_decision = [.stop]
        #expect(!DecisionDetailView.offersQuestionOptionChoice(stopOnly, served: true, isOpen: true))
        #expect(
            !DecisionDetailView.offersQuestionOptionChoice(
                AttentionFixtures.scopeConflictQuestion().item, served: true, isOpen: true))
    }

    @Test func aQuestionFillsItsAnswerWithoutClaimingARecommendation() {
        let item = AttentionFixtures.longQuestion().item
        let unrecommended = ranking(item)
        #expect(
            DecisionCardComposition.readerPrimary(for: item, ranking: unrecommended) == .answer_and_retry)
        #expect(
            !DecisionCardComposition.recommendationIsFilled(for: item, ranking: unrecommended, holdsPick: false))
        #expect(
            DecisionCardComposition.readerPrimary(
                for: AttentionFixtures.scopeConflictQuestion().item,
                ranking: ranking(AttentionFixtures.scopeConflictQuestion().item)) == .answer_without_retry)
    }

    @Test func aQuestionWithNoSafeAnswerFillsNothingInItsPlace() {
        let item = AttentionFixtures.longQuestion().item
        #expect(
            DecisionCardComposition.readerPrimary(for: item, ranking: ranking(item, recommending: .stop)) == nil)
        var stopOnly = item
        stopOnly.requested_decision = [.stop]
        #expect(DecisionCardComposition.readerPrimary(for: stopOnly, ranking: ranking(stopOnly)) == nil)
        let unserved = DecisionActionRanking(
            requested: item.requested_decision,
            servedActions: item.requested_decision.filter { $0 != .answer_and_retry },
            alsoOverflowing: DecisionCardComposition.overflowActions(for: item._type))
        #expect(DecisionCardComposition.readerPrimary(for: item, ranking: unserved) == nil)
    }

    @Test @MainActor func aHeldFindingPickMovesTheFillToChooseAnotherRoute() throws {
        let item = AttentionFixtures.fixture(type: .finding_adjudication).item
        let binding = try #require(item.finding_adjudication?.value1)
        let finding = try #require(binding.proposals.first)
        #expect(finding.route != .dispute)
        let picked = DecisionDetailView.selections([:], picking: .dispute, for: finding)
        let pickedBack = DecisionDetailView.selections(picked, picking: finding.route, for: finding)
        let held = !DecisionDetailView.selectedAlternatives(binding, selections: picked).isEmpty
        let cleared = !DecisionDetailView.selectedAlternatives(binding, selections: pickedBack).isEmpty
        #expect(held)
        #expect(!cleared)

        let recommending = ranking(item, recommending: .accept_recommended_route)
        #expect(recommending.principal.contains(.choose_alternative_route))
        let unrecommended = ranking(item)

        #expect(
            DecisionCardComposition.filledAction(for: item, ranking: recommending, holdsPick: held)
                == .choose_alternative_route)
        #expect(
            !DecisionCardComposition.recommendationIsFilled(
                for: item, ranking: recommending, holdsPick: held))

        for holdsPick in [false, cleared] {
            #expect(
                DecisionCardComposition.filledAction(
                    for: item, ranking: recommending, holdsPick: holdsPick) == nil)
            #expect(
                DecisionCardComposition.recommendationIsFilled(
                    for: item, ranking: recommending, holdsPick: holdsPick))
        }

        let unserved = DecisionActionRanking(
            requested: item.requested_decision, recommendedAction: .accept_recommended_route,
            servedActions: item.requested_decision.filter { $0 != .accept_recommended_route })
        #expect(unserved.recommended == nil)
        for noRecommendation in [unrecommended, unserved] {
            for holdsPick in [false, true] {
                #expect(
                    DecisionCardComposition.filledAction(
                        for: item, ranking: noRecommendation, holdsPick: holdsPick) == nil)
                #expect(
                    !DecisionCardComposition.recommendationIsFilled(
                        for: item, ranking: noRecommendation, holdsPick: holdsPick))
            }
        }

        for candidate in [recommending, unrecommended, unserved] {
            for holdsPick in [false, true] {
                let rowFilled =
                    DecisionCardComposition.filledAction(
                        for: item, ranking: candidate, holdsPick: holdsPick) != nil
                let recommendationFilled = DecisionCardComposition.recommendationIsFilled(
                    for: item, ranking: candidate, holdsPick: holdsPick)
                #expect(!(rowFilled && recommendationFilled))
            }
        }
    }

    @Test(arguments: AttentionFixtures.fixtureTypes)
    func aHeldPickMovesNoFillOnOtherTypes(type: Components.Schemas.AttentionType) {
        guard type != .finding_adjudication else { return }
        let item = AttentionFixtures.fixture(type: type).item
        var rankings = [ranking(item)]
        if let recommended = item.requested_decision.first {
            rankings.append(ranking(item, recommending: recommended))
        }
        for candidate in rankings {
            let filled = DecisionCardComposition.filledAction(
                for: item, ranking: candidate, holdsPick: true)
            #expect(filled == DecisionCardComposition.filledAction(for: item, ranking: candidate))
            let recommendationFilled = DecisionCardComposition.recommendationIsFilled(
                for: item, ranking: candidate, holdsPick: true)
            #expect(recommendationFilled == (candidate.recommended != nil))
            #expect(!(filled != nil && recommendationFilled))
        }
    }

    @Test(arguments: AttentionFixtures.fixtureTypes)
    func askIsDroppedOnlyWhereATypedQuestionLeads(type: Components.Schemas.AttentionType) {
        let item = AttentionFixtures.fixture(type: type).item
        #expect(DecisionCardComposition.rendersAsk(for: item) == (type != .agent_question))
    }

    @Test func questionWithoutTypedDecisionsKeepsTheAskAndItsContext() throws {
        let typed = AttentionFixtures.fixture(type: .agent_question).item
        #expect(!DecisionCardComposition.rendersAsk(for: typed))
        #expect(DecisionCardComposition.reasonPlacement(for: typed) == .recordedContext)

        var untyped = typed
        untyped.agent_question = nil
        #expect(DecisionCardComposition.rendersAsk(for: untyped))
        #expect(DecisionCardComposition.reasonPlacement(for: untyped) == .underAsk)

        var empty = typed
        var facts = try #require(empty.agent_question?.value1)
        facts.decisions = []
        empty.agent_question = .init(value1: facts)
        #expect(DecisionCardComposition.rendersAsk(for: empty))
        #expect(DecisionCardComposition.reasonPlacement(for: empty) == .underAsk)
    }

    @Test func severalDecisionsKeepTheirOrderAndTheirOwnOptions() throws {
        let item = AttentionFixtures.longQuestion().item
        let facts = try #require(item.agent_question?.value1)
        let presentation = try #require(AgentQuestionPresentation(item))

        #expect(facts.decisions.count == 2)
        #expect(presentation.decisions.map(\.question) == facts.decisions.map(\.question))
        #expect(
            presentation.decisions.map { Set($0.options.map { [$0.label, $0.tradeoffs] }) }
                == facts.decisions.map { Set($0.options.map { [$0.label, $0.tradeoffs] }) })
        #expect(
            presentation.decisions.map { $0.options.filter(\.recommended).map(\.label) }
                == facts.decisions.map { [$0.recommendation] })
        #expect(!DecisionCardComposition.rendersAsk(for: item))
    }

    @Test func aPreviouslyAnsweredQuestionNamesTheEarlierAnswers() throws {
        let item = AttentionFixtures.previouslyAnsweredQuestion().item
        let presentation = try #require(AgentQuestionPresentation(item))
        #expect(DecisionDetailView.offersQuestionOptionChoice(item, served: true, isOpen: true))
        #expect(
            presentation.decisions.compactMap { $0.previousAnswer.map(DecisionDetailView.previousAnswerLine) } == [
                "You answered this before: Rewrite rows in place",
                "You answered this before: \(AttentionFixtures.previousTypedAnswer)",
            ])
        #expect(presentation.decisions.map(\.previousChoice) == [.option("Rewrite rows in place"), .other])
    }

    @Test func foldedClaimSourceKeepsEveryIdentifier() throws {
        let item = AttentionFixtures.fixture(type: .agent_question).item
        let claim = try #require(item.agent_claims.first { $0.text != nil })
        let text = try #require(claim.text)

        let rows = DecisionDetailView.claimSourceRows(claim, text: text)
        #expect(
            rows.map(\.label) == ["Label", "Media Type", "Agent Invocation", "Claim Digest"])
        #expect(rows.first?.value == claim.label)
        #expect(rows[1].value == text.media_type.rawValue)
        #expect(rows[2].value == "inv-agent-agent_question")
        #expect(rows.last?.value == claim.digest)
    }

    @Test func reservedSummariesNeverRenderAsGenericClaims() throws {
        let item = AttentionFixtures.fixture(type: .ready_for_final_review).item
        let composition = DecisionCardComposition.forType(.ready_for_final_review)
        let summary = try #require(item.agent_claims.first { $0.label == AgentClaimLabels.summary })

        #expect(composition.summaries(from: item.agent_claims) == [summary])
        #expect(
            composition.claims(
                from: item.agent_claims,
                at: try #require(composition.modules.firstIndex(of: .claims)),
                prominentClaimIndex: nil
            ).allSatisfy { $0.label != AgentClaimLabels.summary })

        var artifactOnly = summary
        artifactOnly.text = nil
        #expect(composition.summaries(from: [artifactOnly]).isEmpty)
        #expect(
            composition.claims(
                from: [artifactOnly],
                at: try #require(composition.modules.firstIndex(of: .claims)),
                prominentClaimIndex: nil
            ) == [artifactOnly])
    }

    @Test(arguments: AttentionFixtures.fixtureTypes)
    func anAttachmentClaimRendersOnce(type: Components.Schemas.AttentionType) {
        let composition = DecisionCardComposition.forType(type)
        let claims = AttentionFixtures.fixture(type: type).item.agent_claims
        let modules = composition.modules.indices.filter { composition.modules[$0] == .claims }
        let foot = composition.footClaims(from: claims, prominentClaimIndex: nil)
        for platform in DecisionCardComposition.UnverifiedContext.Platform.allCases {
            let inCard = modules.flatMap {
                composition.claimsInCard(from: claims, at: $0, prominentClaimIndex: nil, on: platform)
            }
            #expect(inCard.allSatisfy { !foot.contains($0) })
            for claim in claims where claim.text == nil && !AgentClaimLabels.isApprovalMaterial(claim.label) {
                #expect((inCard + foot).filter { $0 == claim }.count == 1)
            }
        }
    }

    @Test func checklistUsesNeutralSuccessAndFailureOnlyWhereTheFactFails() throws {
        let clean = try #require(
            DecisionChecklistPresentation(
                AttentionFixtures.fixture(type: .ready_for_final_review).item))
        let degraded = try #require(
            DecisionChecklistPresentation(AttentionFixtures.degradedReady().item))

        #expect(clean.verdict?.result == .passed)
        #expect(clean.verdict?.value == "Clean")
        #expect(clean.rows.first(where: { $0.label == "Commit plan" })?.result == .note)
        #expect(clean.verdictLine == "Clean · 1 note · 5 passed")
        #expect(clean.summary == "Readiness checklist: Clean, 1 note, 5 passed.")
        #expect(
            clean.accessibilitySummary.contains(
                "Commit plan: Plan present, not honored, informational"))
        #expect(degraded.verdict?.result == .failed)
        #expect(degraded.verdict?.value == "Degraded")
        #expect(degraded.verdictLine == "Degraded · 1 waived · 1 advisory · 1 note · 5 passed")

        var invalidated = AttentionFixtures.fixture(type: .ready_for_final_review).item
        invalidated.status = .superseded
        invalidated.readiness_invalidation = .init(
            value1: .init(
                reason: .head_changed,
                bound: "cafebabe",
                observed: "feedface",
                observed_at: Date(timeIntervalSince1970: 0)))
        let invalidatedChecklist = try #require(DecisionChecklistPresentation(invalidated))
        #expect(invalidatedChecklist.verdict?.result == .failed)
        #expect(invalidatedChecklist.verdict?.value == "Stale")
        #expect(invalidatedChecklist.priorVerdict == "was Clean")
        #expect(
            invalidatedChecklist.summary
                == "Readiness checklist: Stale, was Clean, 1 note, 4 passed.")
        #expect(
            invalidatedChecklist.accessibilitySummary.contains(
                "Verification verdict: Stale, needs attention"))
        #expect(
            invalidatedChecklist.accessibilitySummary.contains(
                "Bound to: Head cafebabe → feedface · Base main@deadbeef, stale"))

        var legacyInvalidated = invalidated
        legacyInvalidated.readiness = nil
        legacyInvalidated.readiness_detail = nil
        let legacyChecklist = try #require(DecisionChecklistPresentation(legacyInvalidated))
        #expect(legacyChecklist.verdict?.result == .failed)
        #expect(legacyChecklist.verdict?.value == "Stale")
        #expect(legacyChecklist.priorVerdict == nil)
        #expect(
            legacyChecklist.accessibilitySummary.contains(
                "Verification verdict: Stale, needs attention"))
        #expect(
            legacyChecklist.rows.first
                == .init(
                    label: "Head changed", value: "cafebabe → feedface", result: .failed,
                    isStale: true))

        var informationalOnly = AttentionFixtures.fixture(type: .ready_for_final_review).item
        informationalOnly.readiness = nil
        informationalOnly.readiness_detail = nil
        informationalOnly.yield_history = nil
        let informationalChecklist = try #require(
            DecisionChecklistPresentation(informationalOnly))
        #expect(informationalChecklist.verdict?.result == .failed)
        #expect(informationalChecklist.rows.map(\.result) == [.note])
        #expect(informationalChecklist.verdict?.value == "Unavailable")
        #expect(informationalChecklist.summary == "Readiness checklist: Unavailable, 1 note.")
        #expect(
            informationalChecklist.accessibilitySummary.contains(
                "Verification verdict: Unavailable, needs attention"))

        informationalOnly.commit_plan_notice = nil
        let unavailableOnly = try #require(DecisionChecklistPresentation(informationalOnly))
        #expect(unavailableOnly.verdict?.result == .failed)
        #expect(unavailableOnly.rows.isEmpty)
        #expect(unavailableOnly.summary == "Readiness checklist: Unavailable.")

        var currentWithoutVerdict = AttentionFixtures.fixture(type: .ready_for_final_review).item
        currentWithoutVerdict.readiness = nil
        currentWithoutVerdict.readiness_detail = nil
        let currentChecklist = try #require(DecisionChecklistPresentation(currentWithoutVerdict))
        #expect(currentChecklist.verdict?.value == "Unavailable")
        #expect(
            currentChecklist.verdictLine == "Unavailable · 1 note · 1 passed")
        #expect(
            currentChecklist.summary == "Readiness checklist: Unavailable, 1 note, 1 passed.")
    }

    @Test func checklistListsEveryRequirementWithItsWaiverAndBoundCoordinates() throws {
        let clean = try #require(
            DecisionChecklistPresentation(
                AttentionFixtures.fixture(type: .ready_for_final_review).item))
        #expect(clean.verdict?.label == "Verification verdict")
        #expect(
            clean.rows.map(\.label) == [
                "Commit plan", "Bound to", "Checked at", "clean-verification", "independent-review",
                "Terminal review",
            ])
        #expect(
            clean.rows[1] == .init(label: "Bound to", value: "Head cafebabe · Base main@deadbeef", result: .passed))
        #expect(clean.rows[2] == .init(label: "Checked at", value: "Tip deadbeef", result: .passed))
        #expect(clean.rows[3] == .init(label: "clean-verification", value: "Passed", result: .passed))
        #expect(clean.passedRows.count == 5)
        #expect(clean.leadingRows.map(\.label) == ["Commit plan"])

        var movedItem = AttentionFixtures.fixture(type: .ready_for_final_review).item
        movedItem.readiness_detail = .init(
            value1: AttentionFixtures.movedTipReadinessDetail(head: movedItem.pr_head_sha))
        let moved = try #require(DecisionChecklistPresentation(movedItem))
        #expect(
            moved.rows.first(where: { $0.label == "Checked at" })
                == .init(
                    label: "Checked at",
                    value: "Tip facefeed · verified on merge 0ddba11 of the head into it",
                    result: .passed))
        var untippedItem = AttentionFixtures.fixture(type: .ready_for_final_review).item
        untippedItem.readiness_detail?.value1.handoff_tip = nil
        let untipped = try #require(DecisionChecklistPresentation(untippedItem))
        #expect(!untipped.rows.contains { $0.label == "Checked at" })

        let degraded = try #require(
            DecisionChecklistPresentation(AttentionFixtures.degradedReady().item))
        #expect(
            degraded.verdict == .init(label: "Verification verdict", value: "Degraded", result: .failed))
        #expect(
            degraded.rows.map(\.result) == [.waived, .advisory, .note, .passed, .passed, .passed, .passed, .passed])
        #expect(degraded.rows.first?.label == "repo-change-policy")
        #expect(
            degraded.rows.first(where: { $0.label == "license-headers (optional)" })
                == .init(
                    label: "license-headers (optional)", value: "Not run (advisory)",
                    result: .advisory))
        #expect(
            degraded.rows.first
                == .init(
                    label: "repo-change-policy",
                    value: "Failed, waived for repo_change_policy by explicit human approval, waiver waiver-1",
                    result: .waived))
        #expect(try #require(degraded.rows.first).value.count > FactRow.stackThreshold)
        #expect(degraded.passedRows.count == 5)
        #expect(
            degraded.summary
                == "Readiness checklist: Degraded, 1 waived, 1 advisory, 1 note, 5 passed.")

        let stale = try #require(DecisionChecklistPresentation(AttentionFixtures.staleReady().item))
        #expect(stale.verdict == .init(label: "Verification verdict", value: "Stale", result: .failed))
        #expect(
            stale.rows[0]
                == .init(
                    label: "Bound to", value: "Head cafebabe → feedface · Base main@deadbeef",
                    result: .failed, isStale: true))
        #expect(stale.rows.filter(\.isStale).count == 1)
        #expect(stale.rows[1].result == .note)

        var advanced = AttentionFixtures.staleReady().item
        advanced.readiness_invalidation?.value1.reason = .base_advanced
        advanced.readiness_invalidation?.value1.bound = "deadbeef"
        advanced.readiness_invalidation?.value1.observed = "0badf00d"
        let advancedChecklist = try #require(DecisionChecklistPresentation(advanced))
        #expect(
            advancedChecklist.verdict
                == .init(label: "Verification verdict", value: "Stale", result: .failed))
        #expect(advancedChecklist.priorVerdict == "was Clean")
        #expect(
            advancedChecklist.rows[0]
                == .init(
                    label: "Bound to", value: "Head cafebabe · Base main@deadbeef",
                    result: .failed, isStale: true))
        #expect(
            advancedChecklist.rows[1]
                == .init(
                    label: "Base advanced", value: "deadbeef → 0badf00d", result: .failed,
                    isStale: true))

        #expect(DecisionCardComposition.staleNotice(for: advanced) == nil)
        #expect(
            DecisionCardComposition.staleNotice(for: AttentionFixtures.staleReady().item)
                == "The head changed after verification. The verdict below was clean at head "
                + "cafebabe; the head is now at feedface.")
        var retargeted = AttentionFixtures.staleReady().item
        retargeted.readiness_invalidation?.value1.reason = .retargeted
        #expect(DecisionCardComposition.staleNotice(for: retargeted) == nil)
        var unverdicted = AttentionFixtures.staleReady().item
        unverdicted.readiness = nil
        #expect(DecisionCardComposition.staleNotice(for: unverdicted) == nil)
        #expect(
            DecisionCardComposition.staleNotice(
                for: AttentionFixtures.fixture(type: .ready_for_final_review).item) == nil)
        #expect(
            AttentionDisplay.shortRevision("0123456789abcdef0123456789abcdef01234567") == "01234567")
        #expect(AttentionDisplay.shortRevision("1071234567#1074") == "1071234567#1074")
        #expect(AttentionDisplay.shortRevision("1071234567#1075") == "1071234567#1075")
        #expect(
            AttentionDisplay.shortRevision("release/2026-09-candidate")
                == "release/2026-09-candidate")
    }

    @Test func checklistAccessibilityLabelNamesEveryRowIncludingCollapsedPassedOnes() throws {
        let degraded = try #require(
            DecisionChecklistPresentation(AttentionFixtures.degradedReady().item))

        #expect(degraded.passedRows.count == 5)
        #expect(
            degraded.accessibilitySummary.hasPrefix(
                "Readiness checklist: Degraded, 1 waived, 1 advisory, 1 note, 5 passed. "
                    + "Verification verdict: Degraded, needs attention;"))
        for row in degraded.rows {
            #expect(
                degraded.accessibilitySummary.contains(
                    "\(row.label): \(row.value), \(row.result.accessibilityState)"))
        }
        for row in degraded.passedRows {
            #expect(degraded.accessibilitySummary.contains("\(row.label): \(row.value), passed"))
        }
    }

    @Test func checklistDerivesUnresolvedReviewStateFromDispositions() throws {
        var dispositioned = AttentionFixtures.fixture(type: .ready_for_final_review).item
        let terminalIndex = try #require(dispositioned.yield_history?.value1.rounds.indices.last)
        dispositioned.yield_history?.value1.rounds[terminalIndex].findings_ingested = 1
        dispositioned.yield_history?.value1.rounds[terminalIndex].new_findings = 1
        dispositioned.yield_history?.value1.rounds[terminalIndex].fixed = 1
        dispositioned.yield_history?.value1.rounds[terminalIndex].outcome = .findings
        dispositioned.yield_history?.value1.terminal_outcome = .findings

        let resolvedChecklist = try #require(DecisionChecklistPresentation(dispositioned))
        let resolvedReview = try #require(
            resolvedChecklist.rows.first(where: { $0.label == "Terminal review" }))
        #expect(resolvedReview.value == "Findings dispositioned")
        #expect(resolvedReview.result == .passed)

        var earlierUnresolved = dispositioned
        earlierUnresolved.yield_history?.value1.rounds[0].deferred = 0
        let unresolvedChecklist = try #require(DecisionChecklistPresentation(earlierUnresolved))
        let unresolvedReview = try #require(
            unresolvedChecklist.rows.first(where: { $0.label == "Terminal review" }))
        #expect(unresolvedReview.value == "1 finding unresolved")
        #expect(unresolvedReview.result == .failed)

        var cleanWithEarlierUnresolved =
            AttentionFixtures.fixture(type: .ready_for_final_review).item
        cleanWithEarlierUnresolved.yield_history?.value1.rounds[0].deferred = 0
        let cleanUnresolvedChecklist = try #require(
            DecisionChecklistPresentation(cleanWithEarlierUnresolved))
        #expect(
            cleanUnresolvedChecklist.rows.first(where: { $0.label == "Terminal review" })?.value
                == "1 finding unresolved")
    }

    @Test func stageRailSummaryStatesTheSameFailureAsTheGraphic() throws {
        let presentation = try #require(
            DecisionStageRailPresentation.failure(
                stages: ["Import", "Build", "Verify", "Publish"],
                failedStageIndex: 2))

        #expect(presentation.entries.map(\.state) == [.completed, .completed, .failed, .pending])
        #expect(presentation.summary == "Verify failed, stage 3 of 4.")
    }

    @Test func theFailureCardListsReachedStagesNewestFirst() throws {
        let presentation = try #require(
            DecisionStageRailPresentation.failure(
                stages: ["Import", "Build", "Verify", "Publish"],
                failedStageIndex: 2))
        let listed = presentation.reachedNewestFirst

        #expect(listed.entries.map(\.title) == ["Verify", "Build", "Import"])
        #expect(listed.entries.map(\.state) == [.failed, .completed, .completed])
        #expect(listed.summary == presentation.summary)
    }

    @Test func yieldSummaryIsDerivedFromTheSameRoundCounts() throws {
        let presentation = try #require(
            DecisionYieldPresentation(
                AttentionFixtures.fixture(type: .ready_for_final_review).item))

        #expect(
            presentation.rounds.map(\.text) == [
                "Round 1: 2 new, 0 recurring",
                "Round 2: 1 new, 1 recurring",
                "Round 3: no findings",
            ])
        #expect(
            presentation.accessibilityValue
                == "Round 1: 2 new, 0 recurring; Round 2: 1 new, 1 recurring; Round 3: no findings."
        )

        let diminishing = try #require(
            DecisionYieldPresentation(
                AttentionFixtures.fixture(type: .review_diminishing_returns).item))
        #expect(
            diminishing.rounds.map(\.text) == [
                "Round 1: 4 new, 0 recurring",
                "Round 2: 1 new, 2 recurring",
                "Round 3: 0 new, 3 recurring",
            ])
        #expect(
            diminishing.accessibilityValue
                == "Round 1: 4 new, 0 recurring; Round 2: 1 new, 2 recurring; Round 3: 0 new, 3 recurring."
        )
    }

    @Test func yieldBarsDrawFromTheItemsOwnHistory() throws {
        let ready = try #require(
            DecisionYieldPresentation(
                AttentionFixtures.fixture(type: .ready_for_final_review).item))
        #expect(ready.drawsBars)
        #expect(ready.scale == 2)
        #expect(ready.rounds.map(ready.drawsBar) == [true, true, false])

        let diminishing = try #require(
            DecisionYieldPresentation(
                AttentionFixtures.fixture(type: .review_diminishing_returns).item))
        #expect(diminishing.drawsBars)
        #expect(diminishing.scale == 4)
        #expect(
            diminishing.rounds.map(diminishing.barFill) == [
                .init(new: 1, recurring: 0),
                .init(new: 0.25, recurring: 0.5),
                .init(new: 0, recurring: 0.75),
            ])

        #expect(
            !DecisionYieldPresentation(rounds: [
                .init(number: 1, newFindings: 3, recurringFindings: 1)
            ]).drawsBars)
        let empty = DecisionYieldPresentation(rounds: [
            .init(number: 1, newFindings: 0, recurringFindings: 0),
            .init(number: 2, newFindings: 0, recurringFindings: 0),
        ])
        #expect(!empty.drawsBars)
        #expect(empty.scale == 1)
    }

    @Test @MainActor func priorCommentsPairWithTheirOwnAddressal() throws {
        var item = AttentionFixtures.revisedSpecification().item
        var revision = try #require(item.spec_revision?.value1)
        let exchanges = DecisionDetailView.priorExchanges(in: item)

        #expect(exchanges.map(\.id) == revision.prior_comments.map(\.comment_id))
        #expect(exchanges.first?.marker == "on version \(revision.prior_comments[0].iteration)")
        #expect(exchanges.first?.response == revision.claimed_addressals.first?.response)

        revision.claimed_addressals = []
        item.spec_revision = .init(value1: revision)
        #expect(DecisionDetailView.priorExchanges(in: item).allSatisfy { $0.response == nil })

        item.spec_revision = nil
        #expect(DecisionDetailView.priorExchanges(in: item).isEmpty)
    }

    @Test func comparisonSummaryPreservesBothPositions() {
        let presentation = DecisionComparisonPresentation(
            positions: [
                .init(title: "Reviewer", text: "The guard is required."),
                .init(title: "Agent", text: "The state is unreachable."),
            ],
            verifiableFacts: [.init(label: "Caller", value: "Store reconstruction")])

        #expect(presentation.summary.contains("Reviewer: The guard is required."))
        #expect(presentation.summary.contains("Agent: The state is unreachable."))
    }

    @Test func specificationFixturesRepeatTheDaemonsSummaryRelation() throws {
        for item in [
            AttentionFixtures.fixture(type: .spec_approval).item,
            AttentionFixtures.revisedSpecification().item,
        ] {
            let summary = try #require(
                item.agent_claims.first { $0.label == AgentClaimLabels.summary }?.text?.content)
            #expect(item.reason == summary)
        }
    }

    @Test func legacySpecificationApprovalsKeepTheirReason() {
        let composition = DecisionCardComposition.forType(.spec_approval)
        var item = AttentionFixtures.fixture(type: .spec_approval).item
        #expect(!composition.drawsReason(for: item))
        item.agent_claims.removeAll { $0.label == AgentClaimLabels.summary }
        #expect(composition.drawsReason(for: item))
    }

    @Test func aDiminishingCardWithTypedFactsDropsTheBindingReason() {
        let composition = DecisionCardComposition.forType(.review_diminishing_returns)
        var item = AttentionFixtures.fixture(type: .review_diminishing_returns).item
        item.reason =
            "Review yield has remained low under the resolved policy.\n"
            + #"Binding: {"run_id":"run-1","round":3}"#
        #expect(!composition.drawsReason(for: item))

        item.review_diminishing = nil
        #expect(composition.drawsReason(for: item))
    }

    @Test func theRecommendedActionIsVisibleOnlyWhileItsButtonNotItsBlockIsOnScreen() {
        let viewport: CGFloat = 800

        #expect(
            DecisionDetailView.recommendationActionVisible(
                frame: CGRect(x: 0, y: 300, width: 560, height: 44),
                viewportHeight: viewport))
        #expect(
            !DecisionDetailView.recommendationActionVisible(
                frame: CGRect(x: 0, y: 900, width: 560, height: 44),
                viewportHeight: viewport))
        #expect(
            !DecisionDetailView.recommendationActionVisible(
                frame: CGRect(x: 0, y: -60, width: 560, height: 44),
                viewportHeight: viewport))
        #expect(
            DecisionDetailView.recommendationActionVisible(
                frame: CGRect(x: 0, y: -20, width: 560, height: 44),
                viewportHeight: viewport))
        #expect(
            DecisionDetailView.recommendationActionVisible(
                frame: CGRect(x: 0, y: 780, width: 560, height: 44),
                viewportHeight: viewport))
        #expect(
            DecisionDetailView.recommendationActionVisible(
                frame: CGRect(x: 0, y: 900, width: 560, height: 44),
                viewportHeight: nil))
    }

    @Test func eachBoundProposalGetsItsOwnCard() throws {
        let binding = try #require(
            AttentionFixtures.fixture(type: .finding_adjudication).item
                .finding_adjudication?.value1)
        let cards = FindingCardPresentation.cards(binding)

        #expect(cards.map(\.id) == binding.proposals.map(\.finding_id))
        #expect(cards.map(\.id) == ["review-finding-17", "review-finding-18"])
        #expect(cards.map(\.heading) == ["Finding 1", "Finding 2"])
    }

    @Test func aFindingCardShowsItsMessageRouteAndProducerBeforeAnythingOpens() throws {
        let binding = try #require(
            AttentionFixtures.fixture(type: .finding_adjudication).item
                .finding_adjudication?.value1)
        let cards = FindingCardPresentation.cards(binding)
        let model = try #require(cards.first)
        let engineModel = try #require(cards.last)

        #expect(model.message == binding.proposals[0].finding_message)
        #expect(model.route == "Decline the finding")
        #expect(model.rationale == binding.proposals[0].rationale)
        #expect(model.producer.spokenKeyword == "Proposed Route (unverified)")
        #expect(model.producer.mark == "Agent · high")
        #expect(model.producer.sentence == "Model proposal (unverified)")

        #expect(engineModel.message == binding.proposals[1].finding_message)
        #expect(engineModel.route == "Fix in this PR")
        #expect(engineModel.producer.spokenKeyword == "Proposed Route (unverified)")
        #expect(engineModel.producer.mark == "Agent · engine may fix")
        #expect(
            engineModel.producer.sentence == "Model judgment with engine-authorized remediation")
    }

    @Test func aFindingCardSplitsItsMessageIntoTitleAndBody() throws {
        var binding = try #require(
            AttentionFixtures.findingAdjudicationRealisticMessages().item
                .finding_adjudication?.value1)
        for card in FindingCardPresentation.cards(binding) {
            #expect(card.title.map { String($0.characters) } == card.message)
            #expect(card.body.isEmpty)
        }

        binding.proposals[0].finding_message = "The retry is unbounded. Cap `attempts` at three."
        let card = try #require(FindingCardPresentation.cards(binding).first)
        #expect(card.title.map { String($0.characters) } == "The retry is unbounded.")
        #expect(card.body.count == 1)
        #expect(card.messageAccessibilityLabel == "Finding 1. \(binding.proposals[0].finding_message)")
    }

    @Test func everyOtherFindingFieldHasADestinationInItsCardsDisclosure() throws {
        let binding = try #require(
            AttentionFixtures.fixture(type: .finding_adjudication).item
                .finding_adjudication?.value1)
        let proposal = try #require(binding.proposals.first)
        let card = try #require(FindingCardPresentation.cards(binding).first)

        #expect(card.rationale == proposal.rationale)
        #expect(
            card.qualities == "Contradicts the goal · High confidence · compatibility not assessed")
        #expect(card.modelBacked)
        #expect(card.evidence == proposal.evidence)
        #expect(
            card.daemonFacts == [
                .init("Finding", "review-finding-17", monospaced: true),
                .init("Location", "daemon/internal/signet/service.go:214-227", monospaced: true),
                .init("Run", binding.run_id, monospaced: true),
                .init("Round", "3", monospaced: true),
            ])
        #expect(
            AttentionDisplay.findingAdjudicationRows(
                AttentionFixtures.fixture(type: .finding_adjudication).item
            ).contains(.init(label: "Adjudication Digest", value: binding.adjudication_digest)))
        #expect(card.assumptions == proposal.assumptions)
        #expect(card.citedRules == proposal.cited_rules)
        #expect(card.citedRulesKeyword == "Cited Rules")
        #expect(
            card.routeOptions == [
                .init(
                    route: proposal.route, label: card.route, consequence: nil,
                    isProposed: true),
                .init(
                    route: .dispute, label: AttentionDisplay.label(.dispute),
                    consequence: "Park the run: nothing is declined, fixed, or published.",
                    isProposed: false),
            ])
        #expect(card.gatingQuestions == proposal.open_questions)
        #expect(card.gatingQuestionsKeyword == "Open Question")
    }

    @Test func aFindingWithNothingOptionalStillHasItsCard() throws {
        var binding = try #require(
            AttentionFixtures.fixture(type: .finding_adjudication).item
                .finding_adjudication?.value1)
        var proposal = try #require(binding.proposals.last)
        proposal.producer = .engine
        proposal.finding_location = nil
        proposal.confidence = nil
        proposal.finding_message = ""
        proposal.evidence = []
        proposal.assumptions = []
        proposal.cited_rules = []
        proposal.offered_alternatives = []
        proposal.open_questions = []
        binding.proposals = [proposal]
        let card = try #require(FindingCardPresentation.cards(binding).first)

        #expect(card.heading == "Finding 1")
        #expect(card.message.isEmpty)
        #expect(card.messageAccessibilityLabel == "Finding 1")
        #expect(card.producer.spokenKeyword == "Proposed Route")
        #expect(card.producer.mark == "Daemon")
        #expect(!card.modelBacked)
        #expect(!card.qualities.contains("confidence"))
        #expect(card.daemonFacts.map(\.label) == ["Finding", "Run", "Round"])
        #expect(card.evidence.isEmpty)
        #expect(card.assumptions.isEmpty)
        #expect(card.citedRules.isEmpty)
        #expect(card.routeOptions.isEmpty)
        #expect(card.gatingQuestions.isEmpty)
        #expect(card.disclosureSummary == nil)
    }

    @Test func theFindingFoldIsRenamedAndCountsWhatItHolds() throws {
        var binding = try #require(
            AttentionFixtures.fixture(type: .finding_adjudication).item
                .finding_adjudication?.value1)
        let cards = FindingCardPresentation.cards(binding)

        #expect(FindingCardPresentation.disclosureTitle == "Evidence and Alternatives")
        #expect(cards.first?.disclosureSummary == "2 evidence · 2 routes · 1 question")
        #expect(cards.last?.disclosureSummary == "1 evidence")

        binding.proposals[0].offered_alternatives += [
            .init(route: .park_separate_work, consequence: "Park the run.")
        ]
        binding.proposals[0].evidence = ["service.go:214 re-derives the command id"]
        binding.proposals[0].open_questions = []
        #expect(
            FindingCardPresentation.cards(binding).first?.disclosureSummary
                == "1 evidence · 3 routes")
    }

    @Test func aFindingCardIsSpokenWithItsFindingProducerAndRoute() throws {
        let binding = try #require(
            AttentionFixtures.fixture(type: .finding_adjudication).item
                .finding_adjudication?.value1)
        let card = try #require(FindingCardPresentation.cards(binding).first)

        #expect(
            card.messageAccessibilityLabel
                == "Finding 1. Command handler retries without preserving the write-once "
                + "command identity.")
        #expect(
            card.routeAccessibilityLabel
                == "Finding 1 Proposed Route (unverified), Model proposal (unverified), "
                + "high confidence: Decline the finding")
        #expect(
            card.disclosureAccessibilityLabel
                == "Evidence and Alternatives, Finding 1, 2 evidence · 2 routes · 1 question")
    }

    @Test func rerunReadsVerifyAgainOnlyOnAVerificationFailure() {
        let failed = AttentionFixtures.publishBlockedVerificationFailed().item
        let drifted = AttentionFixtures.fixture(type: .publish_blocked).item
        #expect(AttentionDisplay.label(.rerun_trust_evaluation, for: failed) == "Verify Again")
        #expect(AttentionDisplay.label(.rerun_trust_evaluation, for: drifted) == "Rerun Trust Evaluation")
        #expect(AttentionDisplay.label(.inspect_trust_failure, for: failed) == "Inspect Trust Failure")
    }

    @Test func acceptingStatesItsScopeFromTheBoundProposals() throws {
        let batch = AttentionFixtures.fixture(type: .finding_adjudication).item
        let single = AttentionFixtures.findingAdjudicationFixture(route: .remediate).item

        #expect(batch.finding_adjudication?.value1.proposals.count == 2)
        #expect(
            AttentionDisplay.label(.accept_recommended_route, for: batch)
                == "Accept All Dispositions")
        #expect(
            FindingCardPresentation.acceptanceScope(findingCount: 2)
                == "Accepting covers every proposed route above: all 2 findings.")

        var six = batch
        let proposals = try #require(batch.finding_adjudication?.value1.proposals)
        six.finding_adjudication?.value1.proposals = proposals + proposals + proposals
        #expect(
            AttentionDisplay.label(.accept_recommended_route, for: six)
                == "Accept All 6 Dispositions")
        var three = batch
        three.finding_adjudication?.value1.proposals = proposals + proposals.prefix(1)
        #expect(
            AttentionDisplay.label(.accept_recommended_route, for: three)
                == "Accept All 3 Dispositions")

        #expect(single.finding_adjudication?.value1.proposals.count == 1)
        #expect(
            AttentionDisplay.label(.accept_recommended_route, for: single)
                == "Accept Recommended Route")
        #expect(
            FindingCardPresentation.acceptanceScope(findingCount: 1)
                == "Accepting covers the proposed route for the one finding above.")

        #expect(
            AttentionDisplay.label(.choose_alternative_route, for: batch)
                == AttentionDisplay.label(.choose_alternative_route))
        #expect(
            AttentionDisplay.label(.accept_recommended_route, for: nil)
                == "Accept Recommended Route")
    }

    @Test func theRecommendedOptionStillReadsAsUnverified() {
        let recommended = AgentQuestionPresentation.Option(
            label: "Store first, then API", tradeoffs: "Existing rows migrate first.", recommended: true,
            number: 1)
        let other = AgentQuestionPresentation.Option(
            label: "API first, then store", tradeoffs: "Clients move immediately.", recommended: false,
            number: 2)
        #expect(
            DecisionDetailView.agentQuestionOptionAccessibilityLabel(recommended, number: 1)
                == "Option 1, Store first, then API, Agent recommends (unverified), Existing rows migrate first.")
        #expect(
            DecisionDetailView.agentQuestionOptionAccessibilityLabel(other, number: 2)
                == "Option 2, API first, then store, Clients move immediately.")
    }

    @MainActor @Test func theFootSummariesCountWhatEachFoldHolds() {
        #expect(DecisionDetailView.evidenceSummary(claims: 1, attachments: 0) == "1 agent claim")
        #expect(DecisionDetailView.evidenceSummary(claims: 0, attachments: 2) == "2 attachments")
        #expect(
            DecisionDetailView.evidenceSummary(claims: 2, attachments: 1)
                == "2 agent claims · 1 attachment")

        var item = AttentionFixtures.fixture(type: .ready_for_final_review).item
        item.item_version = 3
        item.pr_head_sha = "cafebabe1234567890"
        let rows: [AttentionDisplay.BindingRow] = [
            .init(label: "Item Version", value: "3"),
            .init(label: "Artifact Digest", value: "sha256:a"),
            .init(label: "Recipe Digest", value: "sha256:b"),
        ]
        #expect(
            DecisionDetailView.identifiersSummary(item, rows: rows)
                == "item v3 · pr head \(AttentionDisplay.shortRevision(item.pr_head_sha)) · 2 digests")
        item.pr_head_sha = ""
        #expect(DecisionDetailView.identifiersSummary(item, rows: Array(rows.prefix(2))) == "item v3 · 1 digest")
    }

    @MainActor @Test func anEvidenceFoldWithClaimsSaysTheyAreUnverified() {
        #expect(
            DecisionDetailView.evidenceSpokenLabel(claims: 2, attachments: 1)
                == "Evidence, 2 unverified agent claims, 1 attachment")
        #expect(
            DecisionDetailView.evidenceSpokenLabel(claims: 1, attachments: 0)
                == "Evidence, 1 unverified agent claim")
        #expect(DecisionDetailView.evidenceSpokenLabel(claims: 0, attachments: 3) == nil)
    }

    @Test func scopeKeptRowKeepsTheWholePathUnshortened() throws {
        let longPath =
            "daemon/internal/store/production_attempt/migrations/0007_add_publish_eligible.go"
        var item = AttentionFixtures.fixture(type: .ready_for_final_review).item
        item.scope_decision = .init(
            value1: .init(
                paths: [longPath], declared_paths: [longPath], head_sha: item.pr_head_sha,
                command_id: "scope-decision-long",
                answer: "Keep scope.", decided_at: Date(timeIntervalSince1970: 0)))

        let checklist = try #require(DecisionChecklistPresentation(item))

        let scopeRow = try #require(checklist.rows.first { $0.label == "Scope kept" })
        #expect(scopeRow.value.contains(longPath))
        #expect(longPath.count > FactRow.stackThreshold)
    }

    @Test func recordOnlyReceiptCountsARepeatBecauseTheItemLooksTheSame() {
        let item = AttentionFixtures.fixture(type: .system_health).item
        let first = DecisionCardComposition.recordOnlyReceipt(
            action: .acknowledge, item: item, repeatCount: 1)
        let second = DecisionCardComposition.recordOnlyReceipt(
            action: .acknowledge, item: item, repeatCount: 2)
        let third = DecisionCardComposition.recordOnlyReceipt(
            action: .acknowledge, item: item, repeatCount: 3)
        #expect(second == "Acknowledge recorded 2 times. This item stays open.")
        #expect(third == "Acknowledge recorded 3 times. This item stays open.")
        #expect(Set([first, second, third]).count == 3)
    }

    @Test func recordOnlyReceiptIsOnlyForARecordOnlyCommandOnAnOpenItem() {
        let open = AttentionFixtures.fixture(type: .system_health).item
        for action in Components.Schemas.Action.allCases
        where ActionOutcome.of(action) != .records {
            #expect(
                DecisionCardComposition.recordOnlyReceipt(
                    action: action, item: open, repeatCount: 1) == nil,
                "\(action.rawValue) is not record-only")
        }
        for status in Components.Schemas.ItemStatus.allCases where status != .open {
            var closed = open
            closed.status = status
            #expect(
                DecisionCardComposition.recordOnlyReceipt(
                    action: .acknowledge, item: closed, repeatCount: 1) == nil,
                "a \(status.rawValue) item keeps the head receipt")
        }
    }

    @Test func everyOpenItemRequestingARecordOnlyActionDrawsAControlGroup() {
        for snapshot in AttentionFixtures.defaultInbox() where snapshot.item.status == .open {
            let recordOnly = snapshot.item.requested_decision.filter {
                ActionOutcome.of($0) == .records
            }
            guard !recordOnly.isEmpty else { continue }
            #expect(DecisionDetailView.drawsControlGroup(snapshot.item), "\(snapshot.item.id)")
        }
    }

    @Test func closedItemsDrawNoControlGroupSinceTheyTakeNoCommand() {
        for snapshot in AttentionFixtures.closedInbox() {
            #expect(!snapshot.item.requested_decision.isEmpty, "\(snapshot.item.id)")
            #expect(!DecisionDetailView.drawsControlGroup(snapshot.item), "\(snapshot.item.id)")
        }
    }

    private static func guidedReady() -> (
        guided: Components.Schemas.AttentionItem, unguided: Components.Schemas.AttentionItem
    ) {
        let guided = AttentionFixtures.readyWithReviewGuide().item
        var unguided = guided
        unguided.review_guide = nil
        return (guided, unguided)
    }

    @Test func reviewGuideClaimIsListedOnlyWhenTheModuleDoesNotDrawIt() throws {
        let (guided, unguided) = Self.guidedReady()
        let composition = DecisionCardComposition.forType(.ready_for_final_review)
        let isGuideClaim = { (claim: Components.Schemas.AgentClaim) in
            claim.label == AgentClaimLabels.reviewGuide
        }
        #expect(guided.agent_claims.contains(where: isGuideClaim))
        for platform in DecisionCardComposition.UnverifiedContext.Platform.allCases {
            let drawn = DecisionCardComposition.listedClaims(guided)
            #expect(!composition.footClaims(from: drawn, prominentClaimIndex: nil).contains(where: isGuideClaim))
            #expect(
                !composition.evidenceClaims(from: drawn, prominentClaimIndex: nil, on: platform)
                    .contains(where: isGuideClaim))
            let listed = DecisionCardComposition.listedClaims(unguided)
            #expect(composition.footClaims(from: listed, prominentClaimIndex: nil).contains(where: isGuideClaim))
            #expect(
                composition.evidenceClaims(from: listed, prominentClaimIndex: nil, on: platform)
                    .contains(where: isGuideClaim))
        }
        var stray = guided
        var other = try #require(guided.agent_claims.first(where: isGuideClaim))
        other.digest = "sha256:another-guide"
        stray.agent_claims.append(other)
        #expect(DecisionCardComposition.listedClaims(stray).filter(isGuideClaim) == [other])
        let digest = try #require(guided.review_guide?.value1.claim_digest)
        #expect(
            DecisionDetailView.identifierRows(guided, proposalFacts: nil, effectProposalFacts: nil)
                .contains { $0.value == digest })
    }

    @Test func reviewGuideNamesItsProducerFromTheClaimItCites() throws {
        let (guided, unguided) = Self.guidedReady()
        let claim = try #require(DecisionCardComposition.reviewGuideClaim(guided))
        #expect(claim.digest == guided.review_guide?.value1.claim_digest)
        #expect(DecisionCardComposition.reviewGuideClaim(unguided) == nil)
    }

    @Test func reviewGuideKeywordCarriesTheUnverifiedRegisterOnlyWithAGuide() {
        let (guided, unguided) = Self.guidedReady()
        let composition = DecisionCardComposition.forType(.ready_for_final_review)
        let guideSlot = DecisionCardComposition.UnverifiedSlot.module(
            composition.modules.firstIndex(of: .reviewGuide)!)
        for platform in DecisionCardComposition.UnverifiedContext.Platform.allCases {
            let context = DecisionCardComposition.UnverifiedContext(platform: platform)
            #expect(composition.unverifiedSlots(for: guided, in: context).contains(guideSlot))
            #expect(!composition.unverifiedSlots(for: unguided, in: context).contains(guideSlot))
            #expect(composition.infoSlot(for: guided, in: context) != guideSlot)
        }
    }

    @Test func reviewStopsOpenOnlyWhereOpenPRIsServedAndTheItemIsCurrent() throws {
        let guided = AttentionFixtures.readyWithReviewGuide().item
        let offered = DecisionActionRanking(
            requested: guided.requested_decision, servedActions: guided.requested_decision)
        #expect(guided.requested_decision.contains(.open_pr))
        #expect(DecisionCardComposition.opensReviewStops(guided, ranking: offered))
        let withheld = DecisionActionRanking(
            requested: guided.requested_decision,
            servedActions: guided.requested_decision.filter { $0 != .open_pr })
        #expect(!DecisionCardComposition.opensReviewStops(guided, ranking: withheld))
        let recommended = DecisionActionRanking(
            requested: guided.requested_decision, recommendedAction: .open_pr,
            servedActions: guided.requested_decision)
        #expect(recommended.recommended == .open_pr)
        #expect(DecisionCardComposition.opensReviewStops(guided, ranking: recommended))
        var stale = AttentionFixtures.staleReady().item
        stale.review_guide = guided.review_guide
        #expect(DecisionCardComposition.isStale(stale))
        #expect(
            !DecisionCardComposition.opensReviewStops(
                stale,
                ranking: DecisionActionRanking(
                    requested: stale.requested_decision, servedActions: stale.requested_decision)))
    }

    @Test func aStopOpensAtItsFirstResolvedHeadExcerpt() throws {
        let guide = try #require(AttentionFixtures.readyWithReviewGuide().item.review_guide?.value1)
        let resolved = try #require(DecisionCardComposition.openingExcerpt(guide.stops[0]))
        #expect(resolved.path == "daemon/internal/domain/review_guide.go")
        #expect(resolved.start_line == 10)
        #expect(DecisionCardComposition.openingExcerpt(guide.stops[1]) == nil)
        var unresolvedHead = guide.stops[0]
        unresolvedHead.excerpts[0].text = nil
        unresolvedHead.excerpts[0].unresolved_reason = .init(value1: .path_missing)
        #expect(DecisionCardComposition.openingExcerpt(unresolvedHead) == nil)
    }

    @Test func excerptTextSplitsIntoNumberableLines() {
        #expect(DecisionReviewGuideView.lines("a\n\tb\n") == ["a", "\tb"])
        #expect(DecisionReviewGuideView.lines("a\n\nb") == ["a", "", "b"])
        #expect(DecisionReviewGuideView.lines("only") == ["only"])
        #expect(DecisionReviewGuideView.lines("\n") == [""])
        #expect(DecisionReviewGuideView.lines("a\r\nb\r\n") == ["a", "b"])
    }

    struct CopyablePRLinkCase: Sendable, CustomTestStringConvertible {
        let testDescription: String
        let type: Components.Schemas.AttentionType
        let repo: String?
        let number: Int
        let expected: String?
    }

    @Test(arguments: [
        CopyablePRLinkCase(
            testDescription: "valid final review reference",
            type: .ready_for_final_review, repo: "owner/repo", number: 42,
            expected: "https://github.com/owner/repo/pull/42"),
        CopyablePRLinkCase(
            testDescription: "missing reference",
            type: .ready_for_final_review, repo: nil, number: 0, expected: nil),
        CopyablePRLinkCase(
            testDescription: "path traversal repo",
            type: .ready_for_final_review, repo: "../other", number: 42, expected: nil),
        CopyablePRLinkCase(
            testDescription: "empty owner",
            type: .ready_for_final_review, repo: "/repo", number: 42, expected: nil),
        CopyablePRLinkCase(
            testDescription: "bad repo shape",
            type: .ready_for_final_review, repo: "owner-only", number: 42, expected: nil),
        CopyablePRLinkCase(
            testDescription: "number zero",
            type: .ready_for_final_review, repo: "owner/repo", number: 0, expected: nil),
        CopyablePRLinkCase(
            testDescription: "publish blocked with valid reference",
            type: .publish_blocked, repo: "owner/repo", number: 42, expected: nil),
    ])
    @MainActor
    func copyablePullRequestLinkBuildsOnlyForValidFinalReviewReferences(
        _ testCase: CopyablePRLinkCase
    ) {
        var item = AttentionFixtures.fixture(type: testCase.type).item
        if let repo = testCase.repo {
            item.pr_reference = .init(value1: .init(repo: repo, number: testCase.number))
        } else {
            item.pr_reference = nil
        }

        let link = DecisionCardComposition.copyablePullRequestLink(item)
        #expect(link == testCase.expected)
        if testCase.expected != nil, let reference = item.pr_reference?.value1 {
            #expect(link == DecisionModel.pullRequestURL(for: reference)?.absoluteString)
        }
    }
}

extension DecisionCardCompositionTests {
    private static let readyItem = AttentionFixtures.publishedTaskReady().item

    private static func readyTimeline() throws -> Components.Schemas.RunTimeline {
        try #require(RunFixtures.defaultTimelines().first { $0.run_id == RunFixtures.readyRunID })
    }

    private static func post(
        _ state: Components.Schemas.RunOutcomePostState,
        refusal: Components.Schemas.RunOutcomePost.refusal_reasonPayload? = nil,
        notice: String? = nil
    ) -> Components.Schemas.RunOutcomePost {
        .init(
            effect_kind: .issue_comment, finding_id: "finding-1", state: state,
            repository: .init(value1: .init(repo: "freeside-ai/freeside", repository_id: 1)),
            issue_number: 12, refusal_reason: refusal,
            notice: notice.map { .init(value1: .init(code: "issue_comment_refused", reason: $0)) })
    }

    @Test func theOutcomeListNamesEachPostAndFindingTheReadyRunLists() throws {
        let presentation = try #require(DecisionOutcomesPresentation(RunFixtures.readyOutcomes))
        #expect(
            presentation.posts == [
                .init(
                    kind: "Follow-up issue filing", value: "Completed · freeside-ai/freeside#3201",
                    reason: nil),
                .init(
                    kind: "Issue comment",
                    value: "Completed · freeside-ai/freeside#3188 · comment 6866052816", reason: nil),
                .init(
                    kind: "Follow-up issue filing", value: "Capped · freeside-ai/freeside",
                    reason: "This run already filed its limit of follow-up issues."),
            ])
        #expect(
            presentation.findings == [
                .init(
                    heading: "Declined in round 1 · finding-654-1",
                    message: "The retry loop has no upper bound.",
                    reason: "The caller bounds it at three attempts.")
            ])
        #expect(presentation.complete)
    }

    @Test func anAbsentOrEmptyOutcomeListDrawsNoModule() throws {
        #expect(DecisionOutcomesPresentation(nil) == nil)
        #expect(DecisionOutcomesPresentation(RunFixtures.noOutcomes) == nil)

        var older = try Self.readyTimeline()
        older.outcomes = nil
        let timelines = DecisionDetailView.RunTimelines(timelines: [RunFixtures.readyRunID: older])
        #expect(timelines.outcomes(for: Self.readyItem) == nil)
        #expect(DecisionDetailView.RunTimelines().outcomes(for: Self.readyItem) == nil)
        let loaded = DecisionDetailView.RunTimelines(
            timelines: [RunFixtures.readyRunID: try Self.readyTimeline()])
        #expect(loaded.outcomes(for: Self.readyItem) == RunFixtures.readyOutcomes)
    }

    @Test func anIncompleteListSaysItMayBeMissingEntries() throws {
        var outcomes = RunFixtures.readyOutcomes
        outcomes.complete = false
        let presentation = try #require(DecisionOutcomesPresentation(outcomes))
        #expect(!presentation.complete)
        let unread = try #require(
            DecisionOutcomesPresentation(.init(posts: [], findings: [], complete: false)))
        #expect(unread.posts.isEmpty && unread.findings.isEmpty && !unread.complete)
    }

    @Test func aRefusedPostShowsWhyItEndedThere() throws {
        func reason(_ post: Components.Schemas.RunOutcomePost) throws -> String? {
            try #require(DecisionOutcomesPresentation(.init(posts: [post], findings: [], complete: true)))
                .posts[0].reason
        }
        #expect(try reason(Self.post(.refused, refusal: .definite_rejection, notice: "Blocked.")) == "Blocked.")
        #expect(try reason(Self.post(.refused, refusal: .definite_rejection)) == "GitHub rejected the request.")
        #expect(try reason(Self.post(.capped, refusal: .precondition_failed)) == "A precondition for the post failed.")
        #expect(try reason(Self.post(.capped, refusal: .retry_bound_spent, notice: "")) == "The retries ran out.")
        #expect(try reason(Self.post(.ambiguous, notice: "Unconfirmed.")) == "Unconfirmed.")
        #expect(try reason(Self.post(.ambiguous)) == nil)
        #expect(try reason(Self.post(.completed, notice: "Ignored.")) == nil)
    }

    @Test func anUnreadablePostHasNoReferenceAndAnExternalFindingSaysSo() throws {
        let presentation = try #require(
            DecisionOutcomesPresentation(
                .init(
                    posts: [.init(effect_kind: .follow_up_filing, state: .unreadable)],
                    findings: [
                        .init(
                            finding_id: "ext-1", disposition: .deferred, round: 2, external: true,
                            message: "m", reason: "r")
                    ],
                    complete: false)))
        #expect(presentation.posts[0].value == "Unreadable")
        #expect(presentation.findings[0].heading == "Deferred in round 2 · external · ext-1")
    }

    @Test func onlyAListedFinalReviewLoadsItsRunTimeline() throws {
        let runs = RunFixtures.defaultRuns()
        let timelines = DecisionDetailView.RunTimelines(runs: runs, cacheDiscardGeneration: 3)
        let key = try #require(timelines.requestKey(for: Self.readyItem))
        #expect(key.runID == RunFixtures.readyRunID)
        #expect(
            key
                != DecisionDetailView.RunTimelines(runs: runs, cacheDiscardGeneration: 4)
                .requestKey(for: Self.readyItem))

        #expect(DecisionDetailView.RunTimelines().requestKey(for: Self.readyItem) == nil)
        for type in AttentionFixtures.fixtureTypes where type != .ready_for_final_review {
            var item = AttentionFixtures.fixture(type: type).item
            item.subject = Self.readyItem.subject
            #expect(timelines.requestKey(for: item) == nil, "\(type)")
        }
        var unsubjected = Self.readyItem
        unsubjected.subject = .system(.init(subject_type: .system, subject_id: "system"))
        #expect(timelines.requestKey(for: unsubjected) == nil)
    }

}
