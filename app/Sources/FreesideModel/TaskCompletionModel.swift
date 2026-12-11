import Foundation
import FreesideAPI
import Observation

public struct PendingTaskCompletion: Codable, Equatable, Sendable {
    public let command: Components.Schemas.ClientCommand
    public let taskName: String
    public let projectName: String
    public var receipt: Components.Schemas.CommandResult?

    package var taskID: String {
        guard case .complete_task(let payload) = command.payload else { return "" }
        return payload.task_id
    }

    func isValid(commandID: String, deviceID: String) -> Bool {
        guard case .complete_task(let payload) = command.payload else { return false }
        if let receipt, !CommandResultTrust.accepts(receipt, for: command) { return false }
        return !commandID.isEmpty && command.command_id == commandID && command.device_id == deviceID
            && !deviceID.isEmpty && !payload.task_id.isEmpty && !payload.project_id.isEmpty
            && !payload.expected_sync_epoch.isEmpty && (command.expected_entity_version ?? 0) > 0
            && command.expected_bindings == nil
    }
}

@MainActor @Observable
package final class TaskCompletionModel {
    package struct Confirmation: Identifiable {
        package let entry: PendingTaskCompletion
        package var id: String { entry.command.command_id }
    }

    private unowned let coordinator: SyncCoordinator
    package private(set) var sending: Set<String> = []
    package private(set) var confirming: Set<String> = []
    package private(set) var messages: [String: String] = [:]

    init(coordinator: SyncCoordinator) { self.coordinator = coordinator }

    package var pending: [PendingTaskCompletion] {
        coordinator.pendingTaskCompletions.values.sorted { $0.command.command_id < $1.command.command_id }
    }

    package func pending(for taskID: String) -> PendingTaskCompletion? {
        pending.first { $0.taskID == taskID }
    }

    package var unavailableReason: String? {
        switch coordinator.store.freshness {
        case .fresh, .unvalidated:
            return coordinator.cursors == nil ? "Refresh task state before sending Mark Complete." : nil
        case .unauthenticated: return "Pair this device again before sending Mark Complete."
        case .unreachable: return "Offline. Connect to the daemon before sending Mark Complete."
        case .syncFailing: return "Task state is not current. Refresh before sending Mark Complete."
        case .incompatible: return "Update the app or the daemon before sending Mark Complete."
        }
    }

    package func prepare(taskID: String) -> Confirmation? {
        guard unavailableReason == nil, pending(for: taskID) == nil, !confirming.contains(taskID),
            let snapshot = coordinator.tasks.first(where: { $0.task.id == taskID }),
            TaskDisplay.offersCompletion(snapshot.task), snapshot.entity_version > 0,
            let epoch = coordinator.cursors?.syncEpoch
        else { return nil }
        let command = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: coordinator.store.device.deviceID,
            expected_entity_version: snapshot.entity_version,
            payload: .complete_task(
                .init(
                    kind: .complete_task, task_id: taskID,
                    project_id: snapshot.task.project_id, expected_sync_epoch: epoch)))
        return Confirmation(
            entry: PendingTaskCompletion(
                command: command,
                taskName: snapshot.task.display_names.task.text, projectName: TaskDisplay.projectName(snapshot.task)))
    }

    package func confirm(_ confirmation: Confirmation) async {
        let entry = confirmation.entry
        guard !confirming.contains(entry.taskID) else { return }
        confirming.insert(entry.taskID)
        defer { confirming.remove(entry.taskID) }
        messages[entry.taskID] = nil
        guard await coordinator.refreshAfterCommit() else {
            messages[entry.taskID] =
                "Freeside couldn't confirm the task's current state. Nothing was sent. Try again."
            return
        }
        let task = coordinator.tasks.first { $0.task.id == entry.taskID }?.task
        if task?.lifecycle == .completing || task?.lifecycle == .finished { return }
        guard case .complete_task(let payload) = entry.command.payload,
            let task, TaskDisplay.offersCompletion(task),
            unavailableReason == nil, pending(for: entry.taskID) == nil,
            coordinator.cursors?.syncEpoch == payload.expected_sync_epoch,
            task.project_id == payload.project_id
        else {
            messages[entry.taskID] = "Task state changed. Refresh and confirm Mark Complete again."
            return
        }
        await send(entry)
    }

    package func retry(_ commandID: String) async {
        guard let entry = coordinator.pendingTaskCompletions[commandID], entry.receipt == nil else { return }
        guard coordinator.store.freshness != .unauthenticated else { return }
        await send(entry)
    }

    package func refresh() async { await coordinator.refreshAfterCommit() }

    private func send(_ entry: PendingTaskCompletion) async {
        let taskID = entry.taskID
        guard !sending.contains(taskID) else { return }
        guard coordinator.retainTaskCompletion(entry) else {
            messages[taskID] =
                "Mark Complete could not be saved. Nothing was sent. Try again when storage is available."
            return
        }
        sending.insert(taskID)
        messages[taskID] = nil
        defer { sending.remove(taskID) }
        do {
            let output = try await coordinator.store.client.submitCommand(body: .json(entry.command))
            switch output {
            case .ok(let ok):
                let receipt = try ok.body.json
                guard CommandResultTrust.accepts(receipt, for: entry.command) else { return }
                var accepted = entry
                accepted.receipt = receipt
                _ = coordinator.retainTaskCompletion(accepted)
                await coordinator.refreshAfterCommit()
                coordinator.settleTaskCompletions()
            case .conflict(let conflict):
                guard case .StaleTaskRejection(let rejection) = try conflict.body.json,
                    case .complete_task(let payload) = entry.command.payload,
                    rejection.replacement_task.task.id == payload.task_id,
                    rejection.replacement_task.task.project_id == payload.project_id,
                    !rejection.sync_epoch.isEmpty, rejection.replacement_task.entity_version > 0,
                    rejection.replacement_task.entity_version == rejection.replacement_task.as_of_revision,
                    rejection.sync_epoch != payload.expected_sync_epoch
                        || rejection.replacement_task.entity_version != entry.command.expected_entity_version
                else { return }
                coordinator.finishTaskCompletion(entry.command.command_id)
                messages[taskID] = "Task state changed. Review the refreshed task and confirm Mark Complete again."
                await coordinator.refreshAfterCommit()
            case .badRequest(let refusal):
                coordinator.finishTaskCompletion(entry.command.command_id)
                messages[taskID] = CommandRefusal.message(
                    refusal,
                    otherwise:
                        "Mark Complete was rejected by the daemon (status 400). Review the refreshed task before confirming again."
                )
                await coordinator.refreshAfterCommit()
            case .unauthorized, .forbidden, .notFound, .contentTooLarge, .internalServerError, .undocumented:
                let status = output.statusCode
                switch status {
                case 404:
                    coordinator.finishTaskCompletion(entry.command.command_id)
                    messages[taskID] =
                        "Mark Complete was rejected by the daemon (status \(status)). Review the refreshed task before confirming again."
                    await coordinator.refreshAfterCommit()
                case 401, 403: coordinator.store.publish(.unauthenticated)
                default: break
                }
            }
        } catch {
        }
    }
}
