import FreesideAPI
import Testing

@testable import FreesideCore

@Suite struct DecisionActionRankingTests {
    @Test func everyFixtureFiltersExactlyThePendingActionSet() {
        for type in AttentionFixtures.phase1Types {
            let requested = AttentionFixtures.phase1ActionSets[type] ?? []
            let ranking = DecisionActionRanking(requested: requested)
            let expectedUnavailable = requested.filter { ActionOutcome.of($0) == .pending }
            let visible =
                ranking.principal
                + [ranking.reviewing].compactMap { $0 }
                + ranking.overflow

            #expect(ranking.unavailable == expectedUnavailable)
            #expect(visible.allSatisfy { ActionOutcome.of($0) != .pending })
            #expect(Set(visible + ranking.unavailable) == Set(requested))
        }
    }

    @Test func holdAfterPublicationKeepsBothNavigationActionsVisible() {
        // Both actions are reviewing-class and only one fills the reviewing
        // slot, so the other must stay visible as a principal action.
        let requested = AttentionFixtures.publishBlockedAfterPublication().item.requested_decision
        let ranking = DecisionActionRanking(requested: requested)
        #expect(ranking.reviewing == .inspect_trust_failure)
        #expect(ranking.principal == [.open_pr])
        #expect(ranking.overflow.isEmpty)
        #expect(ranking.unavailable.isEmpty)
        #expect(!ranking.notDecidableHere)
    }

    @Test func servedSurfaceIsAuthoritativeOverTheLocalFilter() {
        // The daemon-served surface offers only two of the three requested
        // actions, so the third is unavailable even though it is not `.pending`.
        let requested: [Components.Schemas.Action] = [.approve, .request_changes, .discuss]
        let served: [Components.Schemas.Action] = [.approve, .discuss]
        let ranking = DecisionActionRanking(requested: requested, servedActions: served)
        #expect(Set(ranking.unavailable) == [.request_changes])
        let visible =
            ranking.principal + [ranking.reviewing].compactMap { $0 } + ranking.overflow
            + [ranking.recommended].compactMap { $0 }
        #expect(Set(visible) == Set(served))
    }

    @Test func anEmptyServedSurfaceIsNotDecidableHere() {
        // The device is offered nothing for the item: not decidable here, and
        // every requested action is unavailable.
        let ranking = DecisionActionRanking(
            requested: [.approve, .discuss], servedActions: [])
        #expect(ranking.notDecidableHere)
        #expect(Set(ranking.unavailable) == [.approve, .discuss])
    }

    /// Every Section 4 Phase 1 action, against the client's capability table:
    /// one it can faithfully collect and execute is offered, one it cannot is
    /// omitted from the action surface and recorded in the drill-down. No
    /// action reaches a disabled control or roadmap copy (plan §9).
    @Test func everyPhase1ActionIsEitherOfferedOrRecordedAsUnavailable() {
        for action in Components.Schemas.Action.allCases {
            let ranking = DecisionActionRanking(requested: [action])
            let offered =
                ranking.principal + [ranking.reviewing].compactMap { $0 } + ranking.overflow
            let executable = ActionOutcome.of(action) != .pending

            #expect(offered == (executable ? [action] : []))
            #expect(ranking.unavailable == (executable ? [] : [action]))
            #expect(ranking.notDecidableHere == !executable)
            #expect(
                AttentionDisplay.unavailableActionRows(ranking.unavailable).count
                    == (executable ? 0 : 1))
        }
    }

    /// Revision 40 carves `convert_to_policy` out of the Phase 1 decidability
    /// claim: it is omitted from the action surface, never rendered as a
    /// disabled control, and still recorded for the audit.
    @Test func convertToPolicyIsOmittedFromEveryOfferedBucket() {
        let ranking = DecisionActionRanking(
            requested: [.finish_now, .convert_to_policy, .continue_under_policy])
        let offered = ranking.principal + [ranking.reviewing].compactMap { $0 } + ranking.overflow

        #expect(!offered.contains(.convert_to_policy))
        #expect(ranking.unavailable == [.convert_to_policy])
        #expect(!ranking.notDecidableHere)
        #expect(
            AttentionDisplay.unavailableActionRows(ranking.unavailable)
                == [.init(label: "Requested, Not Available Here", value: "Convert to Policy")])
    }

    @Test func answerAndReturnActionsAreOffered() {
        let ranking = DecisionActionRanking(
            requested: [.answer_and_retry, .answer_without_retry, .return_to_agent])

        #expect(ranking.principal == [.answer_and_retry, .answer_without_retry, .return_to_agent])
        #expect(ranking.reviewing == nil)
        #expect(ranking.overflow.isEmpty)
        #expect(!ranking.notDecidableHere)
        #expect(ranking.unavailable.isEmpty)
    }

    @Test func recommendationIsExplicitNeverOfferOrder() {
        let requested: [Components.Schemas.Action] = [.approve, .retry]

        let absent = DecisionActionRanking(requested: requested)
        let explicit = DecisionActionRanking(
            requested: requested,
            recommendedAction: .retry)

        #expect(absent.recommended == nil)
        #expect(absent.principal == requested)
        #expect(explicit.recommended == .retry)
        #expect(explicit.principal == [.approve])
    }

    @Test func invalidOrUnavailableRecommendationDoesNotAcquireAuthority() {
        let requested: [Components.Schemas.Action] = [.approve, .convert_to_policy]

        #expect(
            DecisionActionRanking(requested: requested, recommendedAction: .retry)
                .recommended == nil)
        #expect(
            DecisionActionRanking(requested: requested, recommendedAction: .convert_to_policy)
                .recommended == nil)
    }

    @Test func reviewingAndOverflowActionsAreRankedByJob() {
        let ranking = DecisionActionRanking(
            requested: [.stop, .dismiss, .open_pr, .mark_seen, .snooze, .approve])

        #expect(ranking.principal == [.approve])
        #expect(ranking.reviewing == .open_pr)
        #expect(ranking.overflow == [.snooze, .mark_seen, .dismiss, .stop])
    }

    /// The frames put continuing under policy and resuming unattended work
    /// under More Actions, ahead of the consequential entries, and keep
    /// Acknowledge in the row (R6).
    @Test func continuingAndResumingSitUnderMoreActionsAndAcknowledgeDoesNot() {
        let ranking = DecisionActionRanking(
            requested: [
                .stop_unattended, .resume_unattended, .acknowledge, .continue_under_policy,
                .finish_now, .snooze,
            ])

        #expect(ranking.principal == [.acknowledge, .finish_now])
        #expect(
            ranking.overflow
                == [.snooze, .continue_under_policy, .resume_unattended, .stop_unattended])
    }

    /// A card names the one further action it moves under More Actions; the
    /// partition is otherwise the same on every card.
    @Test func aCardMayMoveOneMoreActionUnderMoreActions() {
        let requested: [Components.Schemas.Action] = [.approve, .request_changes, .discuss, .stop]
        let shared = DecisionActionRanking(requested: requested)
        #expect(shared.principal == [.approve, .request_changes, .discuss])
        #expect(shared.overflow == [.stop])

        let moved = DecisionActionRanking(requested: requested, alsoOverflowing: [.discuss])
        #expect(moved.principal == [.approve, .request_changes])
        #expect(moved.overflow == [.discuss, .stop])

        // A recommended action stays the recommendation, wherever it would sit.
        let recommended = DecisionActionRanking(
            requested: requested, recommendedAction: .discuss, alsoOverflowing: [.discuss])
        #expect(recommended.recommended == .discuss)
        #expect(!recommended.overflow.contains(.discuss))
    }

    @Test func recommendationIsExcludedFromEverySecondaryActionBucket() {
        let reviewing = DecisionActionRanking(
            requested: [.approve, .open_pr],
            recommendedAction: .open_pr)
        let overflow = DecisionActionRanking(
            requested: [.approve, .stop],
            recommendedAction: .stop)

        #expect(reviewing.recommended == .open_pr)
        #expect(reviewing.principal == [.approve])
        #expect(reviewing.reviewing == nil)
        #expect(reviewing.overflow.isEmpty)
        #expect(overflow.recommended == .stop)
        #expect(overflow.principal == [.approve])
        #expect(overflow.reviewing == nil)
        #expect(overflow.overflow.isEmpty)
    }

    @Test func undisplayedRecommendationRemainsADecidingAction() {
        let ranking = DecisionActionRanking(
            requested: [.approve, .retry],
            recommendedAction: .approve,
            reservesRecommendedAction: false)

        #expect(ranking.recommended == nil)
        #expect(ranking.principal == [.approve, .retry])
    }

    @Test func pendingDecisionRendersCapabilityMismatch() {
        let ranking = DecisionActionRanking(
            requested: [.convert_to_policy])

        #expect(ranking.notDecidableHere)
        #expect(ranking.principal.isEmpty)
        #expect(ranking.reviewing == nil)
        #expect(ranking.overflow.isEmpty)
    }

    @Test func emptyInformationalItemIsNotCapabilityMismatch() {
        #expect(!DecisionActionRanking(requested: []).notDecidableHere)
    }

    @Test func confirmationsAreLimitedToConsequentialActions() {
        let item = AttentionFixtures.fixture(type: .execution_failure).item
        let confirmed: [Components.Schemas.Action] = [
            .stop, .stop_unattended, .decline, .dismiss, .declare_host_lost,
        ]
        for action in AttentionFixtures.phase1Actions {
            #expect(
                (AttentionDisplay.confirmationConsequence(action, for: item) != nil)
                    == confirmed.contains(action))
        }
        #expect(AttentionDisplay.confirmationConsequence(.approve, for: item) == nil)
        #expect(AttentionDisplay.confirmationConsequence(.snooze, for: item) == nil)
    }

    /// `-FreesideComposer` opens a composer only where a click on its button
    /// could: offered, served to this device, validated, and submittable.
    @Test func aLaunchComposerOpensOnlyWhereItsButtonIsEnabled() {
        let requested = AttentionFixtures.fixture(type: .spec_approval).item.requested_decision
        func canPresent(
            _ action: Components.Schemas.Action,
            served: [Components.Schemas.Action]? = nil,
            actionsEnabled: Bool = true,
            isSubmittable: Bool = true
        ) -> Bool {
            DecisionLaunchComposerGate.canPresent(
                action,
                requested: requested,
                unavailable: DecisionActionRanking(requested: requested, servedActions: served)
                    .unavailable,
                actionsEnabled: actionsEnabled,
                isSubmittable: isSubmittable)
        }

        #expect(canPresent(.discuss))
        #expect(canPresent(.request_changes, served: requested))
        // Not offered on this item.
        #expect(!canPresent(.return_to_agent))
        // Offered, but the served surface leaves it out on this device.
        #expect(!canPresent(.discuss, served: [.approve, .request_changes, .stop]))
        // Not yet validated, or a command is in flight.
        #expect(!canPresent(.discuss, actionsEnabled: false))
        // Discuss while the conversation awaits the agent.
        #expect(!canPresent(.discuss, isSubmittable: false))
    }

    @Test func iconsAreLimitedToNavigationRetryAndLossRisk() {
        let iconActions: [Components.Schemas.Action] = [
            .open_pr, .retry, .snooze, .stop, .stop_unattended,
        ]
        for action in AttentionFixtures.phase1Actions {
            #expect((AttentionDisplay.systemImage(action) != nil) == iconActions.contains(action))
        }
    }
}
