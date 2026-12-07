import Foundation
import FreesideAPI
import Observation

public struct PendingParkedTaskMove: Codable, Equatable, Sendable {
    public let command: Components.Schemas.ClientCommand
    public let syncEpoch: String
    public var receipt: Components.Schemas.CommandResult?

    func isValid(deviceID: String) -> Bool {
        guard case .move_parked_task = command.payload else { return false }
        if let receipt, !CommandResultTrust.accepts(receipt, for: command) { return false }
        return !command.command_id.isEmpty && !deviceID.isEmpty && command.device_id == deviceID
            && !syncEpoch.isEmpty && command.expected_entity_version == nil && command.expected_bindings == nil
    }

    public var taskID: String? {
        guard case .move_parked_task(let payload) = command.payload else { return nil }
        return payload.task_id
    }
}

package struct ParkedTaskMoveFailure: Equatable, Sendable {
    package let taskID: String
    package let message: String
}

@MainActor @Observable
package final class ParkedTaskMoveModel {
    private let coordinator: SyncCoordinator

    package init(coordinator: SyncCoordinator) { self.coordinator = coordinator }

    package var sending: Bool { coordinator.parkedTaskMoveSending }
    package var failure: ParkedTaskMoveFailure? {
        get { coordinator.parkedTaskMoveFailure }
        set { coordinator.parkedTaskMoveFailure = newValue }
    }
    package var pending: PendingParkedTaskMove? { coordinator.pendingParkedTaskMove }

    package var unavailableReason: String? {
        switch coordinator.store.freshness {
        case .fresh, .unvalidated:
            return coordinator.cursors == nil ? "Refresh before moving the task." : nil
        case .unauthenticated: return "Pair this device again before moving the task."
        case .unreachable: return "Offline. Connect to the daemon before moving the task."
        case .syncFailing: return "The task isn't current. Refresh before moving it."
        case .incompatible: return "Update the app or the daemon before moving the task."
        }
    }

    package var isServed: Bool { coordinator.daemonFeatures.contains(.parked_task_move) }

    package var canMove: Bool { isServed && unavailableReason == nil && pending == nil && !sending }

    package func move(taskID: String, to choice: Components.Schemas.AlternateAgentChoice) async {
        guard canMove, let epoch = coordinator.cursors?.syncEpoch else { return }
        let command = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: coordinator.store.device.deviceID,
            payload: .move_parked_task(.init(kind: .move_parked_task, task_id: taskID, choice: choice)))
        let entry = PendingParkedTaskMove(command: command, syncEpoch: epoch)
        guard coordinator.retainParkedTaskMove(entry) else {
            failure = .init(
                taskID: taskID, message: "The move couldn't be saved on this device. Nothing was sent. Try again.")
            return
        }
        await send(entry)
    }

    package var canRetry: Bool {
        guard let entry = pending else { return false }
        return entry.receipt == nil && entry.syncEpoch == coordinator.cursors?.syncEpoch
            && coordinator.store.freshness != .unauthenticated
    }

    package func retry() async {
        guard canRetry, let entry = pending else { return }
        await send(entry)
    }

    private func send(_ entry: PendingParkedTaskMove) async {
        guard !sending else { return }
        coordinator.parkedTaskMoveSending = true
        failure = nil
        defer { coordinator.parkedTaskMoveSending = false }
        do {
            let output = try await coordinator.store.client.submitCommand(body: .json(entry.command))
            switch output {
            case .ok(let ok):
                let receipt = try ok.body.json
                guard CommandResultTrust.accepts(receipt, for: entry.command) else { return }
                var accepted = entry
                accepted.receipt = receipt
                guard coordinator.retainParkedTaskMove(accepted) else { return }
                await coordinator.refreshAfterCommit()
                coordinator.settleParkedTaskMove()
            case .conflict:
                break
            case .badRequest(let refusal):
                coordinator.finishParkedTaskMove()
                let message = CommandRefusal.message(
                    refusal, otherwise: "The daemon refused the move (status 400). Nothing was changed.")
                failure = entry.taskID.map { .init(taskID: $0, message: message) }
                await coordinator.refreshAfterCommit()
            case .unauthorized, .forbidden, .notFound, .contentTooLarge, .internalServerError, .undocumented:
                let status = output.statusCode
                switch status {
                case 404:
                    coordinator.finishParkedTaskMove()
                    let message = "The daemon refused the move (status \(status)). Nothing was changed."
                    failure = entry.taskID.map { .init(taskID: $0, message: message) }
                    await coordinator.refreshAfterCommit()
                case 401, 403: coordinator.store.publish(.unauthenticated)
                default: break
                }
            }
        } catch {
        }
    }
}
