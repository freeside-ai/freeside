import Foundation
import FreesideAPI
import Observation

public struct PendingTaskLineChange: Codable, Equatable, Sendable {
    public let command: Components.Schemas.ClientCommand
    public let syncEpoch: String
    public var receipt: Components.Schemas.CommandResult?

    func isValid(deviceID: String) -> Bool {
        guard case .change_task_line = command.payload else { return false }
        if let receipt, !CommandResultTrust.accepts(receipt, for: command) { return false }
        return !command.command_id.isEmpty && !deviceID.isEmpty && command.device_id == deviceID
            && !syncEpoch.isEmpty && command.expected_entity_version == nil && command.expected_bindings == nil
    }

    var payload: Components.Schemas.ChangeTaskLinePayload? {
        guard case .change_task_line(let payload) = command.payload else { return nil }
        return payload
    }

    public var taskID: String? { payload?.task_id }
}

package struct TaskLineChangeFailure: Equatable, Sendable {
    package let taskID: String
    package let message: String
}

@MainActor @Observable
package final class TaskLineChangeModel {
    package typealias Role = Components.Schemas.TaskLineRole
    package typealias Selection = Components.Schemas.TaskLineSelection

    private let coordinator: SyncCoordinator

    package init(coordinator: SyncCoordinator) { self.coordinator = coordinator }

    package var sending: Bool { coordinator.taskLineChangeSending }
    package var failure: TaskLineChangeFailure? {
        get { coordinator.taskLineChangeFailure }
        set { coordinator.taskLineChangeFailure = newValue }
    }
    package var pending: PendingTaskLineChange? { coordinator.pendingTaskLineChange }

    package var unavailableReason: String? {
        switch coordinator.store.freshness {
        case .fresh, .unvalidated:
            return coordinator.cursors == nil ? "Refresh before changing the agent." : nil
        case .unauthenticated: return "Pair this device again before changing the agent."
        case .unreachable: return "Offline. Connect to the daemon before changing the agent."
        case .syncFailing: return "The task isn't current. Refresh before changing the agent."
        case .incompatible: return "Update the app or the daemon before changing the agent."
        }
    }

    package var canChange: Bool { unavailableReason == nil && pending == nil && !sending }

    package func change(taskID: String, role: Role, to selection: Selection?) async {
        guard canChange, let epoch = coordinator.cursors?.syncEpoch else { return }
        let command = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: coordinator.store.device.deviceID,
            payload: .change_task_line(
                .init(
                    kind: .change_task_line, task_id: taskID, role: role,
                    selection: selection.map { .init(value1: $0) })))
        let entry = PendingTaskLineChange(command: command, syncEpoch: epoch)
        guard coordinator.retainTaskLineChange(entry) else {
            failure = .init(
                taskID: taskID, message: "The change couldn't be saved on this device. Nothing was sent. Try again.")
            return
        }
        await send(entry)
    }

    package func retry() async {
        guard let entry = pending, entry.receipt == nil, entry.syncEpoch == coordinator.cursors?.syncEpoch,
            coordinator.store.freshness != .unauthenticated
        else { return }
        await send(entry)
    }

    private func send(_ entry: PendingTaskLineChange) async {
        guard !sending, let payload = entry.payload else { return }
        coordinator.taskLineChangeSending = true
        failure = nil
        defer { coordinator.taskLineChangeSending = false }
        do {
            let output = try await coordinator.store.client.submitCommand(body: .json(entry.command))
            switch output {
            case .ok(let ok):
                let receipt = try ok.body.json
                guard CommandResultTrust.accepts(receipt, for: entry.command) else { return }
                var accepted = entry
                accepted.receipt = receipt
                guard coordinator.retainTaskLineChange(accepted) else { return }
                await coordinator.refreshAfterCommit()
                coordinator.settleTaskLineChange()
            case .conflict(let conflict):
                guard case .TaskLineChangeRejection(let rejection) = try conflict.body.json,
                    rejection.replacement_task.task.id == payload.task_id
                else { return }
                coordinator.finishTaskLineChange()
                failure = .init(
                    taskID: payload.task_id,
                    message: Self.runningMessage(role: payload.role, task: rejection.replacement_task.task))
                await coordinator.refreshAfterCommit()
            case .badRequest(let refusal):
                coordinator.finishTaskLineChange()
                failure = .init(
                    taskID: payload.task_id,
                    message: CommandRefusal.message(
                        refusal, otherwise: "The daemon refused the change (status 400). Nothing was changed."))
                await coordinator.refreshAfterCommit()
            case .unauthorized, .forbidden, .notFound, .contentTooLarge, .internalServerError, .undocumented:
                let status = output.statusCode
                switch status {
                case 404:
                    coordinator.finishTaskLineChange()
                    failure = .init(
                        taskID: payload.task_id,
                        message: "The daemon refused the change (status \(status)). Nothing was changed.")
                    await coordinator.refreshAfterCommit()
                case 401, 403: coordinator.store.publish(.unauthenticated)
                default: break
                }
            }
        } catch {
        }
    }

    static func runningMessage(role: Role, task: Components.Schemas.Task) -> String {
        let line = task.task_lines.first { $0.role == role }
        let kept =
            line.flatMap { TaskDisplay.lineLabel(agent: $0.agent, selection: $0.selection?.value1) } ?? "the lineup"
        return "The \(AgentChoiceDisplay.title(for: role).lowercased()) is running, so its agent didn't change. "
            + "It stays on \(kept)."
    }
}
