import Foundation
import FreesideAPI
import Observation
import OpenAPIRuntime

@MainActor
@Observable
public final class TaskSubmissionModel {
    public enum SubmissionState: Equatable {
        case idle
        case submitting
        case submitted(taskID: String)
        case lost
        case rejected(String)
    }

    public private(set) var state: SubmissionState = .idle

    private let coordinator: SyncCoordinator
    private var lastCommand: Components.Schemas.ClientCommand?

    public init(coordinator: SyncCoordinator) {
        self.coordinator = coordinator
    }

    public static func canCompose(freshness: InboxStore.Freshness) -> Bool {
        composeBlockedReason(freshness: freshness) == nil
    }

    public static func composeBlockedReason(freshness: InboxStore.Freshness) -> String? {
        switch freshness {
        case .fresh, .unvalidated:
            return nil
        case .unreachable:
            return "New tasks need the daemon, which is unreachable."
        case .syncFailing:
            return "New tasks need a working sync with the daemon."
        case .incompatible:
            return "New tasks need an app and daemon that can talk to each other."
        case .unauthenticated:
            return "New tasks need this device to be paired again."
        }
    }

    public var freshness: InboxStore.Freshness { coordinator.store.freshness }
    public var promptHistory: TaskPromptHistory { coordinator.promptHistory }
    public var agentCatalog: Components.Schemas.AgentCatalog? { coordinator.agentCatalog }
    public var routingPolicy: Components.Schemas.RoutingPolicy? { coordinator.routingPolicy?.policy }
    public var usagePools: [Components.Schemas.UsagePoolSnapshot] { coordinator.usagePools }

    public var pendingSubmissions: [Components.Schemas.ClientCommand] {
        coordinator.pendingTaskSubmissions.values.sorted { $0.command_id < $1.command_id }
    }

    public func selectPending(_ commandID: String) -> Components.Schemas.SubmitTaskPayload? {
        guard let command = coordinator.pendingTaskSubmissions[commandID],
            case .submit_task(let payload) = command.payload
        else { return nil }
        lastCommand = command
        state = .lost
        return payload
    }

    @discardableResult
    public func submit(
        projectID: String, source: String, name: String? = nil,
        taskLines: [Components.Schemas.TaskLineInput]? = nil,
        attachments: TaskAttachmentDraft = TaskAttachmentDraft()
    ) async -> String? {
        state = .submitting
        guard await coordinator.refreshAfterCommit() else {
            state = .rejected(
                "Freeside couldn't confirm the daemon's current state. Nothing was sent. Try again.")
            return nil
        }
        guard !Task.isCancelled else {
            state = .idle
            return nil
        }
        let command = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString,
            device_id: coordinator.store.device.deviceID,
            payload: .submit_task(
                .init(
                    kind: .submit_task, project_id: projectID, source: source, name: name, task_lines: taskLines,
                    attachments: attachments.inputs))
        )
        lastCommand = command
        return await send(command, attachmentBytes: attachments.bytesByDigest)
    }

    @discardableResult
    public func retry() async -> String? {
        guard let command = lastCommand else { return nil }
        return await send(command)
    }

    private func send(
        _ command: Components.Schemas.ClientCommand, attachmentBytes: [String: Data] = [:]
    ) async -> String? {
        guard coordinator.retainTaskSubmission(command, attachmentBytes: attachmentBytes) else {
            state = .rejected(
                "The submission could not be saved. Nothing was sent. Try again when storage is available.")
            return nil
        }
        state = .submitting
        do {
            guard try await uploadAttachments(of: command) else { return nil }
            let output = try await coordinator.store.client.submitCommand(body: .json(command))
            switch output {
            case .ok(let ok):
                let result = try ok.body.json
                guard CommandResultTrust.accepts(result, for: command),
                    case .submit_task(let record) = result.record
                else {
                    state = .lost
                    return nil
                }
                if case .submit_task(let payload) = command.payload {
                    coordinator.promptHistory.record(
                        projectID: payload.project_id, source: payload.source, taskID: record.task_id)
                }
                await coordinator.refreshAfterCommit()
                coordinator.finishTaskSubmission(command.command_id)
                state = .submitted(taskID: record.task_id)
                return record.task_id
            case .conflict:
                coordinator.finishTaskSubmission(command.command_id)
                state = .rejected("the daemon rejected the submission as out of date")
                return nil
            case .badRequest(let refusal):
                coordinator.finishTaskSubmission(command.command_id)
                state = .rejected(
                    CommandRefusal.message(refusal, otherwise: "the daemon rejected the submission (status 400)"))
                return nil
            case .unauthorized, .forbidden, .notFound, .contentTooLarge, .internalServerError, .undocumented:
                let statusCode = output.statusCode
                if (400..<500).contains(statusCode), statusCode != 401, statusCode != 403 {
                    coordinator.finishTaskSubmission(command.command_id)
                }
                switch statusCode {
                case 401, 403:
                    coordinator.store.publish(.unauthenticated)
                    state = .lost
                case 400..<500:
                    state = .rejected("the daemon rejected the submission (status \(statusCode))")
                default:
                    state = .lost
                }
                return nil
            }
        } catch {
            state = .lost
            return nil
        }
    }

    private func uploadAttachments(of command: Components.Schemas.ClientCommand) async throws -> Bool {
        guard case .submit_task(let payload) = command.payload else { return true }
        for attachment in payload.attachments ?? [] {
            guard let bytes = coordinator.submissionAttachmentBytes(digest: attachment.digest) else { continue }
            let output = try await coordinator.store.client.uploadAttachment(
                path: .init(digest: attachment.digest), body: .binary(HTTPBody(bytes)))
            switch output {
            case .created, .ok:
                continue
            case .unprocessableContent:
                coordinator.finishTaskSubmission(command.command_id)
                state = .rejected("\(attachment.name) changed after it was saved, so nothing was submitted.")
                return false
            case .forbidden:
                coordinator.store.publish(.unauthenticated)
                state = .lost
                return false
            case .undocumented(let statusCode, _):
                switch statusCode {
                case 401, 403:
                    coordinator.store.publish(.unauthenticated)
                    state = .lost
                case 400..<500:
                    coordinator.finishTaskSubmission(command.command_id)
                    state = .rejected(
                        "the daemon refused \(attachment.name) (status \(statusCode)), so nothing was submitted")
                default:
                    state = .lost
                }
                return false
            }
        }
        return true
    }
}
