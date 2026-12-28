import Foundation
import Testing

@testable import FreesideAPI

@Suite struct CommandResultTrustTests {
    @Test func automationReceiptBindsEveryObservedField() throws {
        let command = Components.Schemas.ClientCommand(
            command_id: "control", device_id: "device",
            payload: .control_automation(
                .init(
                    kind: .control_automation, sync_epoch: "epoch", project_id: "project", repository_id: 12,
                    role: .merge_hyphen_cleanup, generation: 2, control_revision: 4, action: .pause)))
        let record = Components.Schemas.AutomationControlRecord(
            kind: .control_automation, command_id: "control", device_id: "device", sync_epoch: "epoch",
            project_id: "project", repository_id: 12, role: .merge_hyphen_cleanup, generation: 2,
            control_revision: 4, action: .pause)
        func accepts(_ record: Components.Schemas.AutomationControlRecord) -> Bool {
            CommandResultTrust.accepts(.init(record: .control_automation(record), revision: 7), for: command)
        }
        #expect(accepts(record))
        let changes: [(inout Components.Schemas.AutomationControlRecord) -> Void] = [
            { $0.command_id = "other" }, { $0.device_id = "other" }, { $0.sync_epoch = "other" },
            { $0.project_id = "other" }, { $0.repository_id += 1 }, { $0.role = .land_hyphen_approved_hyphen_prs },
            { $0.generation += 1 }, { $0.control_revision += 1 }, { $0.action = .resume },
        ]
        for change in changes {
            var changed = record
            change(&changed)
            #expect(!accepts(changed))
        }
        let data = try JSONEncoder().encode(command)
        let unsupported = String(decoding: data, as: UTF8.self).replacingOccurrences(of: "pause", with: "enable")
        #expect(throws: DecodingError.self) {
            try JSONDecoder().decode(Components.Schemas.ClientCommand.self, from: Data(unsupported.utf8))
        }
    }

    @Test func sha256DigestMatchesTheKnownVector() {
        #expect(
            MockContractValidation.sha256Digest(of: "abc")
                == "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad")
    }

    @Test func findingRoutesMessageMatchesGoBytes() {
        let routes: [Components.Schemas.FindingRouteChoice] = [
            .init(finding_id: "finding-2", route: ._defer),
            .init(
                finding_id: "finding-1", route: .decline,
                reason: "  Not <b>this</b> & \"that\":\na/b \\ é \u{2028} done.\n "),
        ]
        let goJSON =
            #"[{"finding_id":"finding-1","route":"decline","reason":"Not \u003cb\u003ethis\u003c/b\u003e \u0026 \"that\":\na/b \\ é \u2028 done."},{"finding_id":"finding-2","route":"defer"}]"#

        #expect(CommandResultTrust.findingRoutesMessage(routes) == goJSON)
    }

    @Test func alternateAgentChoiceMessageMatchesGoBytes() {
        #expect(
            CommandResultTrust.alternateAgentChoiceMessage(
                .init(enrollment_id: "claude-b/claude_code", model_id: "claude-opus-4-5", effort: "high"))
                == #"{"enrollment_id":"claude-b/claude_code","model_id":"claude-opus-4-5","effort":"high"}"#)
        #expect(
            CommandResultTrust.alternateAgentChoiceMessage(.init(enrollment_id: "a<b>&c", model_id: nil, effort: nil))
                == #"{"enrollment_id":"a\u003cb\u003e\u0026c","model_id":"","effort":""}"#)
    }

    @Test func goJSONStringEscapesPerScalarAsGoDoes() {
        let input = "a<\u{0338}b>\u{0338}&\u{0301} \"q\" \\ / \n\r\t\u{08}\u{0C}\u{01}\u{1F}\u{7F} é \u{2028}\u{2029} 😀"
        let goJSON =
            #""a\u003c\#u{0338}b\u003e\#u{0338}\u0026\#u{0301} \"q\" \\ / \n\r\t\b\f\u0001\u001f\#u{7F} é \u2028\u2029 😀""#
        #expect(Array(MockContractValidation.goJSONString(input).utf8) == Array(goJSON.utf8))
    }

    @Test func findingRouteReasonIsSendableOnlyTrimmedAndBounded() {
        typealias Choice = Components.Schemas.FindingRouteChoice
        #expect(Choice.sendableReason("  Out of scope.\n") == "Out of scope.")
        #expect(Choice.sendableReason(" \n\t ") == nil)
        #expect(Choice.sendableReason(String(repeating: "é", count: 1024)) != nil)
        #expect(Choice.sendableReason(String(repeating: "é", count: 1024) + "a") == nil)
    }

    @Test func recordedMessageMatchesTheDaemonsDurableBytes() throws {
        var payload = Components.Schemas.DecisionPayload(
            kind: .decision, item_id: "item-1", action: .start_with_changes, item_version: 1,
            pr_head_sha: "head", artifact_digests: [])
        payload.task_proposal_revision = .init(
            value1: .init(
                intent: .implement_subject, expected_cost_units: 25,
                scope: .init(component_count: 2, declared_path_count: 3, touches_control_plane: true)))
        #expect(
            try CommandResultTrust.recordedMessage(payload)
                == #"{"intent":"implement_subject","expected_cost_units":25,"scope":{"component_count":2,"declared_path_count":3,"touches_control_plane":true}}"#
        )

        payload.task_proposal_revision = nil
        payload.action = .choose_alternative_route
        payload.alternative_choices = [.init(finding_id: "review-finding-17", route: .dispute)]
        #expect(
            try CommandResultTrust.recordedMessage(payload)
                == #"[{"finding_id":"review-finding-17","route":"dispute"}]"#)
    }

    @Test func submitTaskTrustRejectsDaemonOriginRecord() {
        let source = "Add retries."
        let command = Components.Schemas.ClientCommand(
            command_id: "cmd-origin", device_id: "device-1",
            payload: .submit_task(.init(kind: .submit_task, project_id: "project-1", source: source)))
        var record = Components.Schemas.TaskSubmissionRecord(
            kind: .submit_task, command_id: "cmd-origin", origin: .device, device_id: "device-1",
            project_id: "project-1", source_digest: .init(value1: MockContractValidation.sha256Digest(of: source)),
            task_id: "task-1", specification_run_id: "run-spec-1",
            name: .init(value1: .init(text: "Add retries.", source: ._operator)))
        let result = Components.Schemas.CommandResult(record: .submit_task(record), revision: 2)
        #expect(record.origin == .device)
        #expect(CommandResultTrust.accepts(result, for: command))
        record.origin = .daemon
        record.device_id = nil
        let forged = Components.Schemas.CommandResult(record: .submit_task(record), revision: result.revision)
        #expect(!CommandResultTrust.accepts(forged, for: command))
    }

    @Test func stopTaskTrustChecksReceiptFieldsAndRevision() {
        let epoch = "epoch-1"
        let requestedAt = Date(timeIntervalSince1970: 1_786_500_000)
        let target = Components.Schemas.TaskCancellationTarget(
            task_id: "task-1", project_id: "project-1", episode_ordinal: 1,
            runs: [.init(run_id: "run-1")])
        let targetDigest = MockContractValidation.cancellationTargetDigest(target, epoch: epoch)
        let cancellation = Components.Schemas.TaskCancellation(
            request_id: "req-1", target: target, target_digest: targetDigest, sync_epoch: epoch,
            fence_revision: 11, requested_at: requestedAt, state: .requested)
        let command = Components.Schemas.ClientCommand(
            command_id: "stop", device_id: "device-1", expected_entity_version: 10,
            payload: .stop_task(
                .init(kind: .stop_task, task_id: "task-1", project_id: "project-1", expected_sync_epoch: epoch)))
        let receipt = Components.Schemas.StopTaskRecord(
            kind: .stop_task, command_id: "stop", device_id: "device-1", task_id: "task-1",
            project_id: "project-1", expected_sync_epoch: epoch, expected_entity_version: 10,
            cancellation: cancellation)
        let result = Components.Schemas.CommandResult(record: .stop_task(receipt), revision: 11)
        #expect(CommandResultTrust.accepts(result, for: command))

        for change in 0..<7 {
            var changed = receipt
            switch change {
            case 0: changed.device_id = "other"
            case 1: changed.task_id = "other"
            case 2: changed.expected_entity_version += 1
            case 3: changed.expected_sync_epoch = "other"
            case 4: changed.cancellation.target.runs = []
            case 5: changed.cancellation.state = .confirmed
            default: changed.cancellation.fence_revision = result.revision + 1
            }
            #expect(
                !CommandResultTrust.accepts(.init(record: .stop_task(changed), revision: result.revision), for: command)
            )
        }
        #expect(
            CommandResultTrust.accepts(
                .init(record: result.record, revision: receipt.expected_entity_version + 50), for: command))
        #expect(
            !CommandResultTrust.accepts(
                .init(record: result.record, revision: receipt.expected_entity_version), for: command))
        #expect(
            !CommandResultTrust.accepts(
                .init(record: result.record, revision: receipt.expected_entity_version - 1), for: command))
        #expect(
            CommandResultTrust.accepts(.init(record: result.record, revision: result.revision + 100), for: command))

        var confirmed = receipt
        confirmed.cancellation.state = .confirmed
        confirmed.cancellation.acknowledgement = .init(
            value1: .init(
                id: "explicit-test-evidence", request_id: cancellation.request_id,
                target_digest: cancellation.target_digest, state: .confirmed,
                evidence_digest: "sha256:" + String(repeating: "a", count: 64),
                recorded_at: requestedAt))
        #expect(
            CommandResultTrust.accepts(
                .init(record: .stop_task(confirmed), revision: result.revision), for: command))
    }

    @Test func completeTaskTrustChecksReceiptFieldsAndAnyCancellation() {
        let epoch = "epoch-1"
        let target = Components.Schemas.TaskCancellationTarget(
            task_id: "task-1", project_id: "project-1", episode_ordinal: 2,
            runs: [.init(run_id: "run-1")])
        let cancellation = Components.Schemas.TaskCancellation(
            request_id: "req-1", target: target,
            target_digest: MockContractValidation.cancellationTargetDigest(target, epoch: epoch), sync_epoch: epoch,
            fence_revision: 11, requested_at: Date(timeIntervalSince1970: 1_786_500_000), state: .requested)
        let command = Components.Schemas.ClientCommand(
            command_id: "complete", device_id: "device-1", expected_entity_version: 10,
            payload: .complete_task(
                .init(kind: .complete_task, task_id: "task-1", project_id: "project-1", expected_sync_epoch: epoch)))
        let receipt = Components.Schemas.CompleteTaskRecord(
            kind: .complete_task, command_id: "complete", device_id: "device-1", task_id: "task-1",
            project_id: "project-1", expected_sync_epoch: epoch, expected_entity_version: 10, episode_ordinal: 2,
            accepted_at: Date(timeIntervalSince1970: 1_786_500_000), cancellation: nil)
        var joined = receipt
        joined.cancellation = .init(value1: cancellation)
        for accepted in [receipt, joined] {
            #expect(CommandResultTrust.accepts(.init(record: .complete_task(accepted), revision: 11), for: command))
        }

        for change in 0..<9 {
            var changed = change == 5 ? receipt : joined
            switch change {
            case 0: changed.device_id = "other"
            case 1: changed.task_id = "other"
            case 2: changed.expected_entity_version += 1
            case 3: changed.expected_sync_epoch = "other"
            case 4: changed.episode_ordinal = 1
            case 5: changed.episode_ordinal = 0
            case 6: changed.cancellation?.value1.target.runs = []
            case 7: changed.cancellation?.value1.state = .confirmed
            default: changed.cancellation?.value1.fence_revision = 12
            }
            #expect(
                !CommandResultTrust.accepts(.init(record: .complete_task(changed), revision: 11), for: command))
        }
        #expect(!CommandResultTrust.accepts(.init(record: .complete_task(receipt), revision: 10), for: command))

        var stop = command
        stop.payload = .stop_task(
            .init(kind: .stop_task, task_id: "task-1", project_id: "project-1", expected_sync_epoch: epoch))
        #expect(!CommandResultTrust.accepts(.init(record: .complete_task(joined), revision: 11), for: stop))
    }

    @Test func deleteTaskTrustChecksReceiptFieldsAndRevision() {
        let command = Components.Schemas.ClientCommand(
            command_id: "delete", device_id: "device-1", expected_entity_version: 10,
            payload: .delete_task(
                .init(kind: .delete_task, task_id: "task-1", project_id: "project-1", expected_sync_epoch: "epoch-1")))
        let receipt = Components.Schemas.DeleteTaskRecord(
            kind: .delete_task, command_id: "delete", device_id: "device-1", task_id: "task-1",
            project_id: "project-1", expected_sync_epoch: "epoch-1", expected_entity_version: 10,
            cancellation_request_id: nil)
        #expect(CommandResultTrust.accepts(.init(record: .delete_task(receipt), revision: 11), for: command))
        var pending = receipt
        pending.cancellation_request_id = "cancel-1"
        #expect(CommandResultTrust.accepts(.init(record: .delete_task(pending), revision: 11), for: command))

        for change in 0..<5 {
            var changed = receipt
            switch change {
            case 0: changed.device_id = "other"
            case 1: changed.task_id = "other"
            case 2: changed.expected_entity_version += 1
            case 3: changed.expected_sync_epoch = "other"
            default: changed.cancellation_request_id = ""
            }
            #expect(!CommandResultTrust.accepts(.init(record: .delete_task(changed), revision: 11), for: command))
        }
        #expect(!CommandResultTrust.accepts(.init(record: .delete_task(receipt), revision: 10), for: command))
    }

    @Test func usageCommandTrustChecksRefreshAndReassign() {
        let now = Date(timeIntervalSince1970: 1_786_500_000)
        let refreshCommand = Components.Schemas.ClientCommand(
            command_id: "refresh", device_id: "device-1",
            payload: .refresh_usage(.init(kind: .refresh_usage, pool: UsageFixtures.readingPoolID)))
        let refreshed = Components.Schemas.CommandResult(
            record: .refresh_usage(
                .init(
                    kind: .refresh_usage, command_id: "refresh", device_id: "device-1",
                    pool: UsageFixtures.readingPoolID, requested_at: now)),
            revision: 2)
        #expect(CommandResultTrust.accepts(refreshed, for: refreshCommand))

        let reassignCommand = Components.Schemas.ClientCommand(
            command_id: "reassign", device_id: "device-1",
            payload: .reassign_collector(
                .init(
                    kind: .reassign_collector, pool: UsageFixtures.readingPoolID,
                    enrollment_id: UsageFixtures.readingSecondEnrollmentID)))
        let reassigned = Components.Schemas.CommandResult(
            record: .reassign_collector(
                .init(
                    kind: .reassign_collector, command_id: "reassign", device_id: "device-1",
                    pool: UsageFixtures.readingPoolID, collector: UsageFixtures.readingSecondEnrollmentID,
                    recorded_at: now)),
            revision: 3)
        #expect(CommandResultTrust.accepts(reassigned, for: reassignCommand))
        #expect(!CommandResultTrust.accepts(reassigned, for: refreshCommand))
    }

    @Test func changeTaskLineTrustChecksSetAndClear() {
        let now = Date(timeIntervalSince1970: 1_786_500_000)
        let selection = UsageFixtures.agentSelection("codex-primary")
        let changeCommand = Components.Schemas.ClientCommand(
            command_id: "line-1", device_id: "device-1",
            payload: .change_task_line(
                .init(
                    kind: .change_task_line, task_id: "task-1", role: .implementer,
                    selection: .init(value1: selection))))
        let line = Components.Schemas.TaskLine(
            id: "sha256:" + String(repeating: "a", count: 64), task_id: "task-1", role: .implementer,
            selection: .init(value1: selection), version: 1, source: .client_line_change,
            set_by: "line-1", set_at: now)
        let changed = Components.Schemas.CommandResult(
            record: .change_task_line(
                .init(
                    kind: .change_task_line, command_id: "line-1", device_id: "device-1",
                    task_id: "task-1", role: .implementer, selection: .init(value1: selection),
                    recorded: true, line: .init(value1: line))),
            revision: 2)
        #expect(CommandResultTrust.accepts(changed, for: changeCommand))

        let clearCommand = Components.Schemas.ClientCommand(
            command_id: "line-3", device_id: "device-1",
            payload: .change_task_line(
                .init(kind: .change_task_line, task_id: "task-1", role: .implementer, selection: nil)))
        let cleared = Components.Schemas.CommandResult(
            record: .change_task_line(
                .init(
                    kind: .change_task_line, command_id: "line-3", device_id: "device-1",
                    task_id: "task-1", role: .implementer, recorded: true, line: nil)),
            revision: 3)
        #expect(CommandResultTrust.accepts(cleared, for: clearCommand))
        #expect(!CommandResultTrust.accepts(cleared, for: changeCommand))
    }

    @Test func routingPolicyTrustChecksRevisionAndDrainFirstAccount() {
        let now = Date(timeIntervalSince1970: 1_786_500_000)
        let lineupRevision = "sha256:" + String(repeating: "a", count: 64)
        func policyCommand(
            _ id: String, expected: Int?, enrollments: [String], drainFirst: String? = nil
        ) -> Components.Schemas.ClientCommand {
            .init(
                command_id: id, device_id: "device-1",
                payload: .set_routing_policy(
                    .init(
                        kind: .set_routing_policy,
                        roles: [.init(role: .implementer, enrollments: enrollments)],
                        drain_first_account: drainFirst, expected_revision: expected)))
        }
        func routingPolicy(
            revision: Int, enrollments: [String], drainFirst: String? = nil
        ) -> Components.Schemas.RoutingPolicy {
            .init(
                revision: revision, roles: [.init(role: .implementer, enrollments: enrollments)],
                source: .client_routing_set, set_by: "device:device-1", set_at: now,
                lineup_revision: lineupRevision, drain_first_account: drainFirst)
        }

        let same = policyCommand("same", expected: 2, enrollments: [UsageFixtures.readingCollectorID])
        let held = Components.Schemas.CommandResult(
            record: .set_routing_policy(
                .init(
                    kind: .set_routing_policy, command_id: "same", device_id: "device-1",
                    expected_revision: 2, recorded: false,
                    policy: routingPolicy(revision: 2, enrollments: [UsageFixtures.readingCollectorID]))),
            revision: 4)
        #expect(CommandResultTrust.accepts(held, for: same))

        let setCommand = policyCommand("set", expected: 2, enrollments: [UsageFixtures.readingSecondEnrollmentID])
        let setRecord = Components.Schemas.RoutingPolicyChangeRecord(
            kind: .set_routing_policy, command_id: "set", device_id: "device-1",
            expected_revision: 2, recorded: true,
            policy: routingPolicy(revision: 3, enrollments: [UsageFixtures.readingSecondEnrollmentID]))
        let set = Components.Schemas.CommandResult(record: .set_routing_policy(setRecord), revision: 5)
        #expect(CommandResultTrust.accepts(set, for: setCommand))

        var forgedRevision = setRecord
        forgedRevision.policy.revision += 1
        #expect(
            !CommandResultTrust.accepts(
                .init(record: .set_routing_policy(forgedRevision), revision: set.revision), for: setCommand))

        let nameCommand = policyCommand(
            "name", expected: 3, enrollments: [UsageFixtures.readingCollectorID],
            drainFirst: UsageFixtures.unsupportedPoolID)
        let namedRecord = Components.Schemas.RoutingPolicyChangeRecord(
            kind: .set_routing_policy, command_id: "name", device_id: "device-1",
            expected_revision: 3, recorded: true,
            policy: routingPolicy(
                revision: 4, enrollments: [UsageFixtures.readingCollectorID],
                drainFirst: UsageFixtures.unsupportedPoolID))
        let named = Components.Schemas.CommandResult(record: .set_routing_policy(namedRecord), revision: 6)
        #expect(CommandResultTrust.accepts(named, for: nameCommand))

        var forgedDrain = namedRecord
        forgedDrain.policy.drain_first_account = nil
        #expect(
            !CommandResultTrust.accepts(
                .init(record: .set_routing_policy(forgedDrain), revision: named.revision), for: nameCommand))

        let clearCommand = policyCommand("clear", expected: 4, enrollments: [UsageFixtures.readingCollectorID])
        let cleared = Components.Schemas.CommandResult(
            record: .set_routing_policy(
                .init(
                    kind: .set_routing_policy, command_id: "clear", device_id: "device-1",
                    expected_revision: 4, recorded: true,
                    policy: routingPolicy(revision: 5, enrollments: [UsageFixtures.readingCollectorID]))),
            revision: 7)
        #expect(CommandResultTrust.accepts(cleared, for: clearCommand))

        let first = policyCommand("first", expected: nil, enrollments: [UsageFixtures.unsupportedCollectorID])
        let fromNone = Components.Schemas.CommandResult(
            record: .set_routing_policy(
                .init(
                    kind: .set_routing_policy, command_id: "first", device_id: "device-1",
                    expected_revision: nil, recorded: true,
                    policy: routingPolicy(revision: 1, enrollments: [UsageFixtures.unsupportedCollectorID]))),
            revision: 8)
        #expect(CommandResultTrust.accepts(fromNone, for: first))
    }

    @Test func workflowPolicyTrustChecksRecordedHeldAndForgedReceipts() {
        func change(_ id: String, value: String?, expected: Int?) -> Components.Schemas.ClientCommand {
            .init(
                command_id: id, device_id: "device-1",
                payload: .set_workflow_policy(
                    .init(
                        kind: .set_workflow_policy, scope: .general, project_id: nil,
                        key: .gates_period_issue_comment, value: value, expected_revision: expected)))
        }
        let command = change("set", value: "true", expected: 2)
        let record = Components.Schemas.WorkflowPolicyChangeRecord(
            kind: .set_workflow_policy, command_id: "set", device_id: "device-1",
            scope: .general, project_id: nil, key: .gates_period_issue_comment,
            value: "true", expected_revision: 2, recorded: true, revision: 3)
        let result = Components.Schemas.CommandResult(record: .set_workflow_policy(record), revision: 4)
        #expect(CommandResultTrust.accepts(result, for: command))

        let same = change("same", value: "true", expected: 3)
        let held = Components.Schemas.CommandResult(
            record: .set_workflow_policy(
                .init(
                    kind: .set_workflow_policy, command_id: "same", device_id: "device-1",
                    scope: .general, project_id: nil, key: .gates_period_issue_comment,
                    value: "true", expected_revision: 3, recorded: false, revision: 3)),
            revision: 4)
        #expect(CommandResultTrust.accepts(held, for: same))

        var forged = record
        forged.revision += 1
        #expect(
            !CommandResultTrust.accepts(
                .init(record: .set_workflow_policy(forged), revision: result.revision), for: command))
        forged = record
        forged.value = "false"
        #expect(
            !CommandResultTrust.accepts(
                .init(record: .set_workflow_policy(forged), revision: result.revision), for: command))
    }

    @Test func writerMessageTrustAcceptsDeliveredAndRefusedRecords() {
        let now = Date(timeIntervalSince1970: 1_786_500_000)
        let first = Components.Schemas.ClientCommand(
            command_id: "first", device_id: "device-1",
            payload: .send_writer_message(
                .init(
                    kind: .send_writer_message, run_id: RunFixtures.activeRunID,
                    invocation_id: "inv-\(RunFixtures.activeRunID)-2", text: "Keep the change to rig/.")))
        let delivered = Components.Schemas.CommandResult(
            record: .send_writer_message(
                .init(
                    kind: .send_writer_message, command_id: "first", sender: "device:device-1",
                    run_id: RunFixtures.activeRunID, invocation_id: "inv-\(RunFixtures.activeRunID)-2",
                    text: "Keep the change to rig/.", ordinal: 1, recorded_at: now, state: .delivered,
                    settled_at: now)),
            revision: 2)
        #expect(CommandResultTrust.accepts(delivered, for: first))

        let late = Components.Schemas.ClientCommand(
            command_id: "late", device_id: "device-1",
            payload: .send_writer_message(
                .init(
                    kind: .send_writer_message, run_id: RunFixtures.activeRunID,
                    invocation_id: "inv-\(RunFixtures.activeRunID)-1", text: "Keep the change to rig/.")))
        let refused = Components.Schemas.CommandResult(
            record: .send_writer_message(
                .init(
                    kind: .send_writer_message, command_id: "late", sender: "device:device-1",
                    run_id: RunFixtures.activeRunID, invocation_id: "inv-\(RunFixtures.activeRunID)-1",
                    text: "Keep the change to rig/.", ordinal: 1, recorded_at: now, state: .refused,
                    settled_at: now, refusal: .init(value1: .run_ended))),
            revision: 2)
        #expect(CommandResultTrust.accepts(refused, for: late))
    }

    @Test func aGateTakesOnlyTrueOrFalse() {
        #expect(!Components.Schemas.WorkflowPolicyKey.gates_period_issue_comment.accepts("yes"))
    }

    @Test(arguments: ["0", "02", "+3", "-1", "three", ""])
    func aCapTakesOnlyACanonicalPositiveDecimal(value: String) {
        #expect(!Components.Schemas.WorkflowPolicyKey.follow_up_filing_period_max_per_run.accepts(value))
    }
}
