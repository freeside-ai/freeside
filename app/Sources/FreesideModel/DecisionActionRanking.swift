import FreesideAPI

package struct DecisionActionRanking: Equatable {
    package let recommended: Components.Schemas.Action?
    package let principal: [Components.Schemas.Action]
    package let reviewing: Components.Schemas.Action?
    package let overflow: [Components.Schemas.Action]
    package let unavailable: [Components.Schemas.Action]
    package let notDecidableHere: Bool

    package init(
        requested: [Components.Schemas.Action],
        recommendedAction: Components.Schemas.Action? = nil,
        reservesRecommendedAction: Bool = true,
        servedActions: [Components.Schemas.Action]? = nil,
        alsoOverflowing: Set<Components.Schemas.Action> = []
    ) {
        let available: [Components.Schemas.Action]
        if let servedActions {
            let served = Set(servedActions)
            available = requested.filter { served.contains($0) }
            unavailable = requested.filter { !served.contains($0) }
        } else {
            unavailable = requested.filter { ActionOutcome.of($0) == .pending }
            available = requested.filter { ActionOutcome.of($0) != .pending }
        }
        let authoritativeRecommendation =
            reservesRecommendedAction
            ? recommendedAction.flatMap { recommendation in
                available.contains(recommendation) ? recommendation : nil
            }
            : nil
        recommended = authoritativeRecommendation

        let secondaryActions = available.filter { $0 != authoritativeRecommendation }

        let reviewingAction = secondaryActions.first(where: Self.isReviewing)
        reviewing = reviewingAction

        let overflows = { (action: Components.Schemas.Action) in
            Self.isOverflow(action) || alsoOverflowing.contains(action)
        }
        let overflowActions = secondaryActions.filter(overflows).sorted {
            Self.overflowRank($0) < Self.overflowRank($1)
        }
        overflow = overflowActions

        principal = secondaryActions.filter { action in
            action != reviewingAction && !overflows(action)
        }
        notDecidableHere =
            !requested.isEmpty
            && authoritativeRecommendation == nil
            && principal.isEmpty
            && reviewingAction == nil
            && overflowActions.isEmpty
    }

    private static func isReviewing(_ action: Components.Schemas.Action) -> Bool {
        switch action {
        case .open_pr, .inspect_trust_failure: return true
        case .approve, .request_changes, .discuss, .stop, .finish_now,
            .apply_then_finish, .continue_under_policy, .convert_to_policy,
            .retry, .retry_with_capabilities, .retry_with_alternate_agent, .answer_and_retry,
            .answer_without_retry, .rerun_trust_evaluation,
            .return_to_agent, .mark_seen, .dismiss,
            .start, .start_with_changes, .approve_with_changes, .decline, .snooze, .acknowledge,
            .run_doctor, .stop_unattended, .resume_unattended, .recover_review,
            .adopt_review_configuration, .resolve_reenrollment, .declare_host_lost,
            .accept_recommended_route, .choose_alternative_route, .adjudicate_findings:
            return false
        case .unknown: return false
        }
    }

    private static func isOverflow(_ action: Components.Schemas.Action) -> Bool {
        switch action {
        case .snooze, .mark_seen, .continue_under_policy, .resume_unattended, .dismiss,
            .decline, .stop, .stop_unattended:
            return true
        case .approve, .request_changes, .discuss, .finish_now,
            .apply_then_finish, .convert_to_policy,
            .retry, .retry_with_capabilities, .retry_with_alternate_agent, .answer_and_retry,
            .answer_without_retry, .rerun_trust_evaluation,
            .inspect_trust_failure, .open_pr,
            .return_to_agent, .start, .start_with_changes, .approve_with_changes, .acknowledge,
            .run_doctor, .recover_review, .adopt_review_configuration,
            .resolve_reenrollment, .declare_host_lost, .accept_recommended_route,
            .choose_alternative_route, .adjudicate_findings:
            return false
        case .unknown: return false
        }
    }

    private static func overflowRank(_ action: Components.Schemas.Action) -> Int {
        switch action {
        case .snooze: return 0
        case .mark_seen: return 1
        case .discuss: return 2
        case .continue_under_policy: return 3
        case .resume_unattended: return 4
        case .dismiss: return 10
        case .decline: return 11
        case .stop: return 12
        case .stop_unattended: return 13
        case .approve, .request_changes, .finish_now,
            .apply_then_finish, .convert_to_policy,
            .retry, .retry_with_capabilities, .retry_with_alternate_agent, .answer_and_retry,
            .answer_without_retry, .rerun_trust_evaluation,
            .inspect_trust_failure, .open_pr,
            .return_to_agent, .start, .start_with_changes, .approve_with_changes, .acknowledge,
            .run_doctor, .recover_review, .adopt_review_configuration,
            .resolve_reenrollment, .declare_host_lost, .accept_recommended_route,
            .choose_alternative_route, .adjudicate_findings:
            return .max
        case .unknown: return .max
        }
    }
}
