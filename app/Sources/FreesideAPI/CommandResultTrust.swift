import Foundation

package enum LaunchLimit {
    package static let unlimited = -1

    package static func valid(_ value: Int) -> Bool {
        value == unlimited || value > 0
    }

    package static func label(_ value: Int) -> String {
        value == unlimited ? "Unlimited" : String(value)
    }
}

public enum CommandResultTrust {
    public static func accepts(
        _ result: Components.Schemas.CommandResult,
        for command: Components.Schemas.ClientCommand
    ) -> Bool {
        guard result.revision >= 1 else { return false }
        switch command.payload {
        case .decision(let payload):
            guard case .decision(let record) = result.record,
                let expectedMessage = try? recordedMessage(payload)
            else { return false }
            return record.command_id == command.command_id
                && record.device_id == command.device_id
                && record.item_id == payload.item_id
                && record.item_version == payload.item_version
                && record.pr_head_sha == payload.pr_head_sha
                && record.artifact_digests == Array(Set(payload.artifact_digests)).sorted()
                && record.action == payload.action
                && record.message == expectedMessage
                && record.attachments == (payload.attachments ?? [])
                && record.question_answers == payload.question_answers.map(recordedQuestionAnswers)
        case .stop_task(let payload):
            guard case .stop_task(let record) = result.record else { return false }
            return record.command_id == command.command_id && record.device_id == command.device_id
                && record.task_id == payload.task_id && record.project_id == payload.project_id
                && record.expected_sync_epoch == payload.expected_sync_epoch
                && record.expected_entity_version == command.expected_entity_version
                && record.cancellation.target.task_id == payload.task_id
                && record.cancellation.target.project_id == payload.project_id
                && record.cancellation.fence_revision <= result.revision
                && record.expected_entity_version < result.revision
                && record.cancellation.sync_epoch == payload.expected_sync_epoch
                && MockContractValidation.cancellationBreach(record.cancellation) == nil
        case .complete_task(let payload):
            guard case .complete_task(let record) = result.record else { return false }
            let cancellationMatches =
                record.cancellation.map { wrapped in
                    let cancellation = wrapped.value1
                    return cancellation.target.task_id == payload.task_id
                        && cancellation.target.project_id == payload.project_id
                        && cancellation.target.episode_ordinal == record.episode_ordinal
                        && cancellation.fence_revision <= result.revision
                        && cancellation.sync_epoch == payload.expected_sync_epoch
                        && MockContractValidation.cancellationBreach(cancellation) == nil
                } ?? true
            return record.command_id == command.command_id && record.device_id == command.device_id
                && record.task_id == payload.task_id && record.project_id == payload.project_id
                && record.expected_sync_epoch == payload.expected_sync_epoch
                && record.expected_entity_version == command.expected_entity_version
                && record.expected_entity_version < result.revision
                && record.episode_ordinal >= 1
                && cancellationMatches
        case .delete_task(let payload):
            guard case .delete_task(let record) = result.record else { return false }
            return record.command_id == command.command_id && record.device_id == command.device_id
                && record.task_id == payload.task_id && record.project_id == payload.project_id
                && record.expected_sync_epoch == payload.expected_sync_epoch
                && record.expected_entity_version == command.expected_entity_version
                && record.expected_entity_version < result.revision
                && record.cancellation_request_id.map { !$0.isEmpty } ?? true
        case .submit_task(let payload):
            guard case .submit_task(let record) = result.record else { return false }
            return record.command_id == command.command_id
                && record.origin == .device
                && record.device_id == command.device_id
                && record.project_id == payload.project_id
                && record.source_digest.value1 == MockContractValidation.sha256Digest(of: payload.source)
                && !record.task_id.isEmpty
                && !record.specification_run_id.isEmpty
        case .refresh_usage(let payload):
            guard case .refresh_usage(let record) = result.record else { return false }
            return record.command_id == command.command_id && record.device_id == command.device_id
                && record.pool == payload.pool
        case .set_pool_limit(let payload):
            guard case .set_pool_limit(let record) = result.record,
                record.command_id == command.command_id, record.device_id == command.device_id,
                !payload.pool.isEmpty, record.pool == payload.pool,
                payload.max_parallel_executions != nil || payload.max_calls_per_site != nil,
                record.requested_max_parallel_executions == payload.max_parallel_executions,
                record.requested_max_calls_per_site == payload.max_calls_per_site,
                LaunchLimit.valid(record.previous_max_parallel_executions), record.previous_max_calls_per_site > 0,
                LaunchLimit.valid(record.max_parallel_executions), record.max_calls_per_site > 0
            else { return false }
            return record.max_parallel_executions
                == (payload.max_parallel_executions ?? record.previous_max_parallel_executions)
                && record.max_calls_per_site == (payload.max_calls_per_site ?? record.previous_max_calls_per_site)
                && record.recorded
                    == (record.max_parallel_executions != record.previous_max_parallel_executions
                        || record.max_calls_per_site != record.previous_max_calls_per_site)
        case .reassign_collector(let payload):
            guard case .reassign_collector(let record) = result.record else { return false }
            return record.command_id == command.command_id && record.device_id == command.device_id
                && record.pool == payload.pool && record.collector == payload.enrollment_id
        case .change_task_line(let payload):
            guard case .change_task_line(let record) = result.record else { return false }
            let selection = payload.selection?.value1
            let line = record.line?.value1
            return record.command_id == command.command_id && record.device_id == command.device_id
                && record.task_id == payload.task_id && record.role == payload.role
                && record.agent == nil && record.selection?.value1 == selection
                && line?.agent == nil && line?.selection?.value1 == selection
                && (line.map { $0.task_id == payload.task_id && $0.role == payload.role } ?? true)
                && (!record.recorded || line.map { $0.source == .client_line_change } ?? true)
        case .move_parked_task(let payload):
            guard case .move_parked_task(let record) = result.record else { return false }
            let retry = record.retry
            return record.command_id == command.command_id && record.device_id == command.device_id
                && record.task_id == payload.task_id && record.choice == payload.choice
                && retry.command_id == command.command_id && retry.task_id == payload.task_id
                && chose(payload.choice, retry.selection) && retry.item_id.isEmpty && retry.role == .implementer
                && record.lines.allSatisfy {
                    $0.task_id == payload.task_id && $0.source == .alternate_agent_move && $0.set_by == retry.id
                }
                && record.lines.contains {
                    $0.role == .implementer && $0.agent == nil && $0.selection?.value1 == retry.selection
                }
        case .set_routing_policy(let payload):
            guard case .set_routing_policy(let record) = result.record,
                let roles = try? MockContractValidation.canonicalRoutingPolicyRoles(payload.roles)
            else { return false }
            let expected = payload.expected_revision ?? 0
            return record.command_id == command.command_id && record.device_id == command.device_id
                && record.expected_revision == payload.expected_revision
                && record.policy.roles == roles
                && record.policy.drain_first_account == payload.drain_first_account
                && record.policy.revision == (record.recorded ? expected + 1 : expected)
                && (!record.recorded || record.policy.source == .client_routing_set)
        case .control_automation(let payload):
            guard case .control_automation(let record) = result.record else { return false }
            return record.command_id.utf8.elementsEqual(command.command_id.utf8)
                && record.device_id.utf8.elementsEqual(command.device_id.utf8)
                && record.sync_epoch.utf8.elementsEqual(payload.sync_epoch.utf8)
                && record.project_id.utf8.elementsEqual(payload.project_id.utf8)
                && record.repository_id == payload.repository_id && record.role.rawValue == payload.role.rawValue
                && record.generation == payload.generation && record.control_revision == payload.control_revision
                && record.action.rawValue == payload.action.rawValue
        case .set_workflow_policy(let payload):
            guard case .set_workflow_policy(let record) = result.record else { return false }
            let expected = payload.expected_revision ?? 0
            return record.command_id == command.command_id && record.device_id == command.device_id
                && record.scope == payload.scope && record.project_id == payload.project_id
                && record.key == payload.key && record.value == payload.value
                && record.expected_revision == payload.expected_revision
                && record.revision == (record.recorded ? expected + 1 : expected)
        case .send_writer_message(let payload):
            guard case .send_writer_message(let record) = result.record else { return false }
            let settledFieldsMatch: Bool
            switch record.state {
            case .recorded: settledFieldsMatch = record.settled_at == nil && record.refusal == nil
            case .delivered: settledFieldsMatch = record.settled_at != nil && record.refusal == nil
            case .refused: settledFieldsMatch = record.settled_at != nil && record.refusal != nil
            case .unknown: settledFieldsMatch = true
            }
            return record.command_id == command.command_id && record.sender == "device:" + command.device_id
                && record.run_id == payload.run_id && record.invocation_id == payload.invocation_id
                && record.text == payload.text && record.ordinal >= 1 && settledFieldsMatch
        }
    }

    static func chose(
        _ choice: Components.Schemas.AlternateAgentChoice, _ selection: Components.Schemas.TaskLineSelection
    ) -> Bool {
        selection.enrollment_id == choice.enrollment_id
            && (choice.model_id.map { $0 == selection.model_id } ?? true)
            && (choice.effort.map { $0 == selection.effort } ?? true)
    }

    static func alternateAgentChoiceMessage(_ choice: Components.Schemas.AlternateAgentChoice) -> String {
        "{\"enrollment_id\":\(MockContractValidation.goJSONString(choice.enrollment_id)),"
            + "\"model_id\":\(MockContractValidation.goJSONString(choice.model_id ?? "")),"
            + "\"effort\":\(MockContractValidation.goJSONString(choice.effort ?? ""))}"
    }

    static func recordedMessage(
        _ payload: Components.Schemas.DecisionPayload
    ) throws -> String {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys]
        switch payload.action {
        case .retry_with_capabilities:
            return payload.capability_manifest_digest?.value1 ?? ""
        case .retry_with_alternate_agent:
            return payload.alternate_agent_choice.map { alternateAgentChoiceMessage($0.value1) } ?? ""
        case .start_with_changes:
            guard let revision = payload.task_proposal_revision?.value1 else {
                return payload.message ?? ""
            }
            let touchesControlPlane = revision.scope.touches_control_plane ? "true" : "false"
            return "{\"intent\":\"\(revision.intent.rawValue)\","
                + "\"expected_cost_units\":\(revision.expected_cost_units),"
                + "\"scope\":{\"component_count\":\(revision.scope.component_count),"
                + "\"declared_path_count\":\(revision.scope.declared_path_count),"
                + "\"touches_control_plane\":\(touchesControlPlane)}}"
        case .approve_with_changes:
            guard let revision = payload.effect_proposal_revision?.value1 else {
                return payload.message ?? ""
            }
            let resolves = revision.source_issue_closure.resolves
            return "{\"resolves\":\(resolves ? "true" : "false")}"
        case .snooze:
            guard let until = payload.snooze_until else { return payload.message ?? "" }
            return try RFC3339DateTranscoder().encode(until)
        case .choose_alternative_route:
            guard let choices = payload.alternative_choices else { return payload.message ?? "" }
            return String(
                decoding: try encoder.encode(choices.sorted { $0.finding_id < $1.finding_id }),
                as: UTF8.self
            )
        case .adjudicate_findings:
            guard let routes = payload.finding_routes else { return payload.message ?? "" }
            return findingRoutesMessage(routes)
        case .answer_and_retry, .answer_without_retry:
            guard let answers = payload.question_answers else { return payload.message ?? "" }
            guard
                let rendered = Components.Schemas.QuestionAnswer.renderedMessage(
                    answers, note: payload.message ?? "")
            else { throw QuestionAnswersRefused() }
            return rendered
        default:
            return payload.message ?? ""
        }
    }

    struct QuestionAnswersRefused: Error {}

    static func recordedQuestionAnswers(
        _ answers: [Components.Schemas.QuestionAnswer]
    ) -> [Components.Schemas.QuestionAnswer] {
        answers.sorted { $0.decision_index < $1.decision_index }
    }

    static func findingRoutesMessage(
        _ routes: [Components.Schemas.FindingRouteChoice]
    ) -> String {
        let body = routes.sorted { $0.finding_id < $1.finding_id }.map { route in
            let reason = (route.reason ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            return "{\"finding_id\":\(MockContractValidation.goJSONString(route.finding_id)),"
                + "\"route\":\(MockContractValidation.goJSONString(route.route.rawValue))"
                + (reason.isEmpty ? "" : ",\"reason\":\(MockContractValidation.goJSONString(reason))")
                + "}"
        }.joined(separator: ",")
        return "[\(body)]"
    }
}

extension Components.Schemas.FindingRouteChoice {
    public static let maxReasonBytes = 2048

    public static func sendableReason(_ draft: String) -> String? {
        let trimmed = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty || trimmed.utf8.count > maxReasonBytes ? nil : trimmed
    }
}
