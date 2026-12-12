import FreesideAPI
import FreesideModel
import SwiftUI

struct TaskLineChangeRequest: Identifiable, Equatable {
    let taskID: String
    let role: AgentChoiceDisplay.Role

    var id: String { "\(taskID) \(role.rawValue)" }
}

struct TaskLineChangeMenu: View {
    typealias Role = AgentChoiceDisplay.Role

    let coordinator: SyncCoordinator
    let task: Components.Schemas.Task
    let request: Binding<TaskLineChangeRequest?>

    private var model: TaskLineChangeModel { coordinator.taskLineChange }

    static func offers(_ task: Components.Schemas.Task?) -> Bool {
        task.map { TaskDisplay.isActive($0) && $0.cancellation == nil } ?? false
    }

    static func picker(
        _ role: Role, task: Components.Schemas.Task, coordinator: SyncCoordinator
    ) -> RolePicker {
        let line = task.task_lines.first { $0.role == role }
        return .change(
            role: role, current: line?.selection?.value1, byName: line?.selection == nil ? line?.agent : nil,
            catalog: coordinator.agentCatalog)
    }

    var blockedReason: String? { Self.blockedReason(taskID: task.id, coordinator: coordinator) }

    static func blockedReason(taskID: String, coordinator: SyncCoordinator) -> String? {
        let model = coordinator.taskLineChange
        if let reason = model.unavailableReason { return reason }
        if model.canChange { return nil }
        let waiting = model.pending.flatMap { pending in
            pending.taskID == taskID ? nil : coordinator.tasks.first { $0.task.id == pending.taskID }
        }
        guard let waiting else { return "An agent change is still waiting for the daemon." }
        return
            "An agent change on \u{201C}\(waiting.task.display_names.task.text)\u{201D} is still waiting for the daemon. "
            + "Retry it from that task's page."
    }

    var body: some View {
        Menu("Change Agent") {
            ForEach(AgentChoiceDisplay.roleOrder, id: \.self) { role in
                Button(roleTitle(role)) { request.wrappedValue = .init(taskID: task.id, role: role) }
            }
        }
        .disabled(blockedReason != nil)
        if let blockedReason { Text(blockedReason) }
    }

    private func roleTitle(_ role: Role) -> String {
        let line = task.task_lines.first { $0.role == role }
        let lineup = AgentChoiceDisplay.defaultSettingsLabel(
            role: role, policy: coordinator.routingPolicy?.policy, catalog: coordinator.agentCatalog)
        let current =
            line.flatMap { line in
                line.selection.map {
                    AgentChoiceDisplay.choiceLabel($0.value1, roles: [role], catalog: coordinator.agentCatalog)
                } ?? line.agent
            } ?? lineup.map { "lineup \($0)" } ?? "lineup"
        return "\(AgentChoiceDisplay.title(for: role)) · \(current)"
    }
}

struct TaskLineChangePicker: View {
    static let endedReason = "Stop was requested or the task ended, so its agent can't change."

    let request: TaskLineChangeRequest
    let coordinator: SyncCoordinator
    let onConfirm: (AgentChoiceDisplay.Selection?) -> Void
    let onCancel: () -> Void

    private var task: Components.Schemas.Task? {
        coordinator.tasks.first { $0.task.id == request.taskID }?.task
    }

    var unavailableReason: String? {
        let menu = TaskActionsMenu(
            coordinator: coordinator, taskID: request.taskID, confirmation: .constant(nil), completion: .constant(nil),
            deletion: .constant(nil), lineChange: .constant(nil))
        guard menu.offersLineChange else { return Self.endedReason }
        return TaskLineChangeMenu.blockedReason(taskID: request.taskID, coordinator: coordinator)
    }

    @discardableResult
    static func send(
        _ selection: AgentChoiceDisplay.Selection?, for opened: TaskLineChangeRequest,
        request: Binding<TaskLineChangeRequest?>, coordinator: SyncCoordinator
    ) -> Task<Void, Never>? {
        guard request.wrappedValue == opened else { return nil }
        request.wrappedValue = nil
        return Task {
            await coordinator.taskLineChange.change(taskID: opened.taskID, role: opened.role, to: selection)
        }
    }

    var body: some View {
        RolePickerView(
            picker: task.map { TaskLineChangeMenu.picker(request.role, task: $0, coordinator: coordinator) }
                ?? .change(role: request.role, current: nil, byName: nil, catalog: coordinator.agentCatalog),
            catalog: coordinator.agentCatalog, policy: coordinator.routingPolicy?.policy,
            pools: coordinator.usagePools,
            liveMode: task.map { TaskLineChangeMenu.picker(request.role, task: $0, coordinator: coordinator).mode },
            unavailableReason: unavailableReason, onConfirm: onConfirm, onCancel: onCancel)
    }
}

extension View {
    func taskLineChangePicker(
        _ request: Binding<TaskLineChangeRequest?>, coordinator: SyncCoordinator, dynamicTypeSize: DynamicTypeSize
    ) -> some View {
        rolePickerPresentation(item: request) { opened in
            TaskLineChangePicker(
                request: opened, coordinator: coordinator,
                onConfirm: { TaskLineChangePicker.send($0, for: opened, request: request, coordinator: coordinator) },
                onCancel: { request.wrappedValue = nil }
            )
            .dynamicTypeSize(dynamicTypeSize)
        }
    }
}

struct TaskLineChangeView: View {
    let model: TaskLineChangeModel
    let taskID: String

    private var pending: PendingTaskLineChange? {
        model.pending.flatMap { $0.taskID == taskID ? $0 : nil }
    }

    private var failure: String? {
        model.failure.flatMap { $0.taskID == taskID ? $0.message : nil }
    }

    var isQuiet: Bool { pending == nil && failure == nil }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            if let pending {
                if pending.receipt == nil, !model.sending {
                    statement("The daemon didn't answer the change. Retry sends the same request.")
                    Button("Retry Sending Change") { Task { await model.retry() } }
                        .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
                } else {
                    statement("Changing the agent. The page updates once the daemon records the change.")
                }
            }
            if let failure {
                statement(failure)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func statement(_ text: String) -> some View {
        Text(text)
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
    }
}
