public enum ActionOutcome: Equatable {
    case concludes(Components.Schemas.ItemStatus)
    case discusses
    case records
    case pending
    case stopsUnattended
    case resumesUnattended
    case recoversReview
    case adoptsReviewConfiguration
    case resolvesReenrollment
    case revisesProposal
    case snoozesProposal

    public static func of(_ action: Components.Schemas.Action) -> ActionOutcome {
        switch action {
        case .dismiss, .decline:
            return .concludes(.dismissed)
        case .approve, .stop, .finish_now, .apply_then_finish, .retry,
            .continue_under_policy,
            .accept_recommended_route, .choose_alternative_route, .adjudicate_findings,
            .rerun_trust_evaluation, .start, .declare_host_lost:
            return .concludes(.resolved)
        case .request_changes:
            return .concludes(.superseded)
        case .answer_and_retry, .return_to_agent, .retry_with_capabilities, .retry_with_alternate_agent:
            return .concludes(.superseded)
        case .answer_without_retry:
            return .concludes(.resolved)
        case .discuss:
            return .discusses
        case .stop_unattended:
            return .stopsUnattended
        case .resume_unattended:
            return .resumesUnattended
        case .recover_review:
            return .recoversReview
        case .adopt_review_configuration:
            return .adoptsReviewConfiguration
        case .resolve_reenrollment:
            return .resolvesReenrollment
        case .start_with_changes, .approve_with_changes:
            return .revisesProposal
        case .snooze:
            return .snoozesProposal
        case .open_pr, .mark_seen, .acknowledge, .inspect_trust_failure, .run_doctor:
            return .records
        case .convert_to_policy:
            return .pending
        case .unknown:
            return .pending
        }
    }
}
