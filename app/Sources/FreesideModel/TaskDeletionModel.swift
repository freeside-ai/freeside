import Foundation
import FreesideAPI
import Observation

public struct PendingTaskDeletion: Codable, Equatable, Sendable {
    public let command: Components.Schemas.ClientCommand
    public let taskName: String
    public let projectName: String
    public var receipt: Components.Schemas.CommandResult?

    package var taskID: String {
        guard case .delete_task(let payload) = command.payload else { return "" }
        return payload.task_id
    }

    func isValid(commandID: String, deviceID: String) -> Bool {
        guard case .delete_task(let payload) = command.payload else { return false }
        if let receipt, !CommandResultTrust.accepts(receipt, for: command) { return false }
        return !commandID.isEmpty && command.command_id == commandID && command.device_id == deviceID
            && !deviceID.isEmpty && !payload.task_id.isEmpty && !payload.project_id.isEmpty
            && !payload.expected_sync_epoch.isEmpty && (command.expected_entity_version ?? 0) > 0
            && command.expected_bindings == nil
    }
}

@MainActor @Observable
package final class TaskDeletionModel {
    package struct Confirmation: Identifiable {
        package let entry: PendingTaskDeletion
        package let isFromLabelIntake: Bool
        package var id: String { entry.command.command_id }
    }

    private unowned let coordinator: SyncCoordinator
    package private(set) var sending: Set<String> = []
    package private(set) var confirming: Set<String> = []
    package private(set) var messages: [String: String] = [:]

    init(coordinator: SyncCoordinator) { self.coordinator = coordinator }

    package var isServed: Bool { coordinator.daemonFeatures.contains(.task_delete) }

    package var pending: [PendingTaskDeletion] {
        coordinator.pendingTaskDeletions.values.sorted { $0.command.command_id < $1.command.command_id }
    }

    package func pending(for taskID: String) -> PendingTaskDeletion? {
        pending.first { $0.taskID == taskID }
    }

    package var unavailableReason: String? {
        switch coordinator.store.freshness {
        case .fresh, .unvalidated:
            return coordinator.cursors == nil ? "Refresh task state before sending Delete." : nil
        case .unauthenticated: return "Pair this device again before sending Delete."
        case .unreachable: return "Offline. Connect to the daemon before sending Delete."
        case .syncFailing: return "Task state is not current. Refresh before sending Delete."
        case .incompatible: return "Update the app or the daemon before sending Delete."
        }
    }

    package func prepare(taskID: String) -> Confirmation? {
        guard isServed, unavailableReason == nil, pending(for: taskID) == nil, !confirming.contains(taskID),
            let snapshot = coordinator.tasks.first(where: { $0.task.id == taskID }),
            TaskDisplay.offersDeletion(snapshot.task), snapshot.entity_version > 0,
            let epoch = coordinator.cursors?.syncEpoch
        else { return nil }
        let command = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: coordinator.store.device.deviceID,
            expected_entity_version: snapshot.entity_version,
            payload: .delete_task(
                .init(
                    kind: .delete_task, task_id: taskID,
                    project_id: snapshot.task.project_id, expected_sync_epoch: epoch)))
        return Confirmation(
            entry: PendingTaskDeletion(
                command: command,
                taskName: snapshot.task.display_names.task.text, projectName: TaskDisplay.projectName(snapshot.task)),
            isFromLabelIntake: TaskDisplay.isFromLabelIntake(snapshot.task))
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
        guard let task = listedTask(entry.taskID), task.lifecycle != .deleting else { return }
        guard case .delete_task(let payload) = entry.command.payload,
            isServed, TaskDisplay.offersDeletion(task),
            unavailableReason == nil, pending(for: entry.taskID) == nil,
            coordinator.cursors?.syncEpoch == payload.expected_sync_epoch,
            task.project_id == payload.project_id
        else {
            messages[entry.taskID] = "Task state changed. Refresh and confirm Delete again."
            return
        }
        await send(entry)
    }

    package func retry(_ commandID: String) async {
        guard let entry = coordinator.pendingTaskDeletions[commandID], entry.receipt == nil else { return }
        guard coordinator.store.freshness != .unauthenticated else { return }
        await send(entry)
    }

    package func refresh() async { await coordinator.refreshAfterCommit() }

    private func listedTask(_ taskID: String) -> Components.Schemas.Task? {
        coordinator.tasks.first { $0.task.id == taskID }?.task
    }

    private func send(_ entry: PendingTaskDeletion) async {
        let taskID = entry.taskID
        guard !sending.contains(taskID) else { return }
        guard coordinator.retainTaskDeletion(entry) else {
            messages[taskID] =
                "Delete could not be saved. Nothing was sent. Try again when storage is available."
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
                _ = coordinator.retainTaskDeletion(accepted)
                await coordinator.refreshAfterCommit()
                coordinator.settleTaskDeletions()
            case .conflict(let conflict):
                guard case .StaleTaskRejection(let rejection) = try conflict.body.json,
                    case .delete_task(let payload) = entry.command.payload,
                    rejection.replacement_task.task.id == payload.task_id,
                    rejection.replacement_task.task.project_id == payload.project_id,
                    !rejection.sync_epoch.isEmpty, rejection.replacement_task.entity_version > 0,
                    rejection.replacement_task.entity_version == rejection.replacement_task.as_of_revision,
                    rejection.sync_epoch != payload.expected_sync_epoch
                        || rejection.replacement_task.entity_version != entry.command.expected_entity_version
                else { return }
                coordinator.finishTaskDeletion(entry.command.command_id)
                messages[taskID] = "Task state changed. Review the refreshed task and confirm Delete again."
                await coordinator.refreshAfterCommit()
            case .badRequest(let refusal):
                coordinator.finishTaskDeletion(entry.command.command_id)
                messages[taskID] = CommandRefusal.message(
                    refusal,
                    otherwise:
                        "Delete was rejected by the daemon (status 400). Review the refreshed task before confirming again."
                )
                await coordinator.refreshAfterCommit()
            case .unauthorized, .forbidden, .notFound, .contentTooLarge, .internalServerError, .undocumented:
                let status = output.statusCode
                switch status {
                case 404:
                    coordinator.finishTaskDeletion(entry.command.command_id)
                    await coordinator.refreshAfterCommit()
                    if listedTask(taskID) != nil {
                        messages[taskID] =
                            "Delete was rejected by the daemon (status \(status)). Review the refreshed task before confirming again."
                    }
                case 401, 403: coordinator.store.publish(.unauthenticated)
                default: break
                }
            }
        } catch {
        }
    }
}
