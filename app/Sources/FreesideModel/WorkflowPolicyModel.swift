import Foundation
import FreesideAPI
import Observation

public struct PendingWorkflowPolicyChange: Codable, Equatable, Sendable {
    public let command: Components.Schemas.ClientCommand
    public let syncEpoch: String
    public var receipt: Components.Schemas.CommandResult?

    func isValid(deviceID: String) -> Bool {
        guard case .set_workflow_policy = command.payload else { return false }
        if let receipt, !CommandResultTrust.accepts(receipt, for: command) { return false }
        return !command.command_id.isEmpty && !deviceID.isEmpty && command.device_id == deviceID
            && !syncEpoch.isEmpty && command.expected_entity_version == nil && command.expected_bindings == nil
    }
}

package struct WorkflowPolicyFailure: Equatable {
    package let message: String
    package var currentPolicy: Components.Schemas.WorkflowPolicySnapshot? = nil
}

package enum WorkflowPolicySection: Hashable {
    case general
    case project(String)

    package var projectID: String? {
        if case .project(let id) = self { id } else { nil }
    }
}

@MainActor @Observable
package final class WorkflowPolicyModel {
    private let coordinator: SyncCoordinator

    package init(coordinator: SyncCoordinator) { self.coordinator = coordinator }

    package var sending: Bool { coordinator.workflowPolicySending }
    package var failure: WorkflowPolicyFailure? {
        get { coordinator.workflowPolicyFailure }
        set { coordinator.workflowPolicyFailure = newValue }
    }

    package var policy: Components.Schemas.WorkflowPolicySnapshot? { coordinator.workflowPolicy }
    package var pending: PendingWorkflowPolicyChange? { coordinator.pendingWorkflowPolicyChange }
    package var confirmed: Components.Schemas.WorkflowPolicyChangeRecord? {
        coordinator.confirmedWorkflowPolicyChange.flatMap { $0.revision == policy?.revision ? $0 : nil }
    }

    package var sections: [WorkflowPolicySection] {
        [.general] + (policy?.projects.map { .project($0.project_id) } ?? [])
    }

    package func settings(in section: WorkflowPolicySection) -> [Components.Schemas.WorkflowPolicySetting] {
        switch section {
        case .general: policy?.general ?? []
        case .project(let id): policy?.projects.first { $0.project_id == id }?.settings ?? []
        }
    }

    package func overrides(projectID: String) -> [Components.Schemas.WorkflowPolicySetting] {
        settings(in: .project(projectID)).filter { $0.origin == .project }
    }

    package func followingGeneralCount(projectID: String) -> Int {
        settings(in: .project(projectID)).count - overrides(projectID: projectID).count
    }

    package func overridable(projectID: String) -> [Components.Schemas.WorkflowPolicySetting] {
        settings(in: .project(projectID)).filter { $0.origin != .project && $0.key != .unknown }
    }

    package func addOverride(_ key: Components.Schemas.WorkflowPolicyKey, projectID: String) async {
        guard let current = overridable(projectID: projectID).first(where: { $0.key == key }) else { return }
        await set(key, to: current.value, in: .project(projectID))
    }

    package static func canReset(
        _ setting: Components.Schemas.WorkflowPolicySetting, in section: WorkflowPolicySection
    )
        -> Bool
    {
        section.projectID != nil && setting.origin == .project && setting.key != .unknown
    }

    package var unavailableReason: String? {
        switch coordinator.store.freshness {
        case .fresh, .unvalidated:
            return coordinator.cursors == nil || policy == nil
                ? "Refresh before changing the workflow policy." : nil
        case .unauthenticated: return "Pair this device again before changing the workflow policy."
        case .unreachable: return "Offline. Connect to the daemon before changing the workflow policy."
        case .syncFailing: return "The workflow policy isn't current. Refresh before changing it."
        case .incompatible: return "Update the app or the daemon before changing the workflow policy."
        }
    }

    package var canEdit: Bool { unavailableReason == nil && pending == nil && !sending }

    package func set(
        _ key: Components.Schemas.WorkflowPolicyKey, to value: String, in section: WorkflowPolicySection
    )
        async
    {
        guard key.accepts(value) else { return }
        await save(key: key, value: value, in: section)
    }

    package func resetToGeneral(_ key: Components.Schemas.WorkflowPolicyKey, projectID: String) async {
        await save(key: key, value: nil, in: .project(projectID))
    }

    private func save(
        key: Components.Schemas.WorkflowPolicyKey, value: String?, in section: WorkflowPolicySection
    )
        async
    {
        guard canEdit, let policy, let epoch = coordinator.cursors?.syncEpoch else { return }
        failure = nil
        coordinator.clearConfirmedWorkflowPolicyChange()
        let command = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: coordinator.store.device.deviceID,
            payload: .set_workflow_policy(
                .init(
                    kind: .set_workflow_policy, scope: section.projectID == nil ? .general : .project,
                    project_id: section.projectID, key: key, value: value,
                    expected_revision: policy.revision == 0 ? nil : policy.revision)))
        let entry = PendingWorkflowPolicyChange(command: command, syncEpoch: epoch)
        guard coordinator.retainWorkflowPolicyChange(entry) else {
            failure = WorkflowPolicyFailure(
                message: "The change couldn't be saved on this device. Nothing was sent. Try again.")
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

    private func send(_ entry: PendingWorkflowPolicyChange) async {
        guard !sending else { return }
        coordinator.workflowPolicySending = true
        failure = nil
        defer { coordinator.workflowPolicySending = false }
        do {
            let output = try await coordinator.store.client.submitCommand(body: .json(entry.command))
            switch output {
            case .ok(let ok):
                let receipt = try ok.body.json
                guard CommandResultTrust.accepts(receipt, for: entry.command) else { return }
                var accepted = entry
                accepted.receipt = receipt
                _ = coordinator.retainWorkflowPolicyChange(accepted)
                await coordinator.refreshAfterCommit()
                coordinator.settleWorkflowPolicyChange()
            case .conflict(let conflict):
                guard case .WorkflowPolicyRejection(let rejection) = try conflict.body.json,
                    case .set_workflow_policy(let payload) = entry.command.payload,
                    rejection.current_workflow_policy.revision != (payload.expected_revision ?? 0)
                else { return }
                coordinator.finishWorkflowPolicyChange()
                failure = WorkflowPolicyFailure(
                    message: "The workflow policy changed before your change reached the daemon. Nothing was changed.",
                    currentPolicy: rejection.current_workflow_policy)
                await coordinator.refreshAfterCommit()
            case .badRequest(let refusal):
                coordinator.finishWorkflowPolicyChange()
                failure = WorkflowPolicyFailure(
                    message: CommandRefusal.message(
                        refusal, otherwise: "The daemon rejected the change (status 400). Nothing was changed."))
                await coordinator.refreshAfterCommit()
            case .unauthorized, .forbidden, .notFound, .contentTooLarge, .internalServerError, .undocumented:
                let status = output.statusCode
                switch status {
                case 404:
                    coordinator.finishWorkflowPolicyChange()
                    failure = WorkflowPolicyFailure(
                        message: "The daemon rejected the change (status \(status)). Nothing was changed.")
                    await coordinator.refreshAfterCommit()
                case 401, 403: coordinator.store.publish(.unauthenticated)
                default: break
                }
            }
        } catch {
        }
    }
}
