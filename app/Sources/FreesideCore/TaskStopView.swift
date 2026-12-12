import FreesideAPI
import SwiftUI

struct TaskStopView: View {
    let coordinator: SyncCoordinator
    let taskID: String
    var explanationExpanded: Binding<Bool>? = nil
    @State private var showsExplanation = false

    private var model: TaskStopModel { coordinator.taskStop }
    private var snapshot: Components.Schemas.TaskSnapshot? {
        coordinator.tasks.first { $0.task.id == taskID }
    }

    var isQuiet: Bool {
        snapshot?.task.cancellation == nil && !model.sending.contains(taskID)
            && !model.confirming.contains(taskID)
            && model.pending(for: taskID) == nil && model.unavailableReason == nil
            && model.messages[taskID] == nil
    }

    var cancellationMayBeOutdated: Bool {
        let freshness = coordinator.store.freshness
        return freshness.isFailing || (freshness == .unvalidated && coordinator.lastUpdatedAt == nil)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            if let cancellation = snapshot?.task.cancellation?.value1 {
                Self.cancellationNotice(cancellation.state, lifecycle: snapshot?.task.lifecycle)
                if cancellationMayBeOutdated {
                    note("Last synced status. Refresh to check current task state.")
                }
            }
            if model.sending.contains(taskID) {
                note("Sending Stop…")
            } else if model.confirming.contains(taskID) {
                note("Checking current task state…")
            } else if let pending = model.pending(for: taskID) {
                if pending.receipt != nil {
                    if snapshot?.task.cancellation == nil {
                        Notice(
                            tone: .neutral, keyword: "Requested",
                            sentence: "Stop accepted; waiting for the daemon to confirm."
                        )
                        .accessibilityElement(children: .combine)
                    }
                } else {
                    Notice(
                        tone: .accent, keyword: "Unconfirmed",
                        sentence: snapshot?.task.cancellation == nil
                            ? "The daemon did not answer the stop. Nothing is assumed."
                            : "The original request's receipt is unresolved."
                    )
                    .accessibilityElement(children: .combine)
                }
            }
            if let reason = model.unavailableReason { note(reason) }
            if let message = model.messages[taskID] { note(message, color: .ink) }
            if let explanation {
                SentenceDisclosure(label: "What Happened", isExpanded: explanationExpanded ?? $showsExplanation) {
                    note(explanation)
                }
            }
            if snapshot?.task.cancellation != nil || model.pending(for: taskID) != nil || model.unavailableReason != nil
            {
                ViewThatFits(in: .horizontal) {
                    HStack(spacing: FreesideLadder.current.controlGap) {
                        controls(expands: false)
                    }
                    VStack(spacing: FreesideLadder.current.controlGap) {
                        controls(expands: true)
                    }
                }
            }
        }
        .fixedSize(horizontal: false, vertical: true)
    }

    private var unanswered: PendingTaskStop? {
        guard !model.sending.contains(taskID), let pending = model.pending(for: taskID),
            pending.receipt == nil
        else { return nil }
        return pending
    }

    @ViewBuilder
    private func controls(expands: Bool) -> some View {
        if let unanswered {
            Button("Retry Sending Stop") {
                Task { await model.retry(unanswered.command.command_id) }
            }
            .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: expands))
            .disabled(coordinator.store.freshness == .unauthenticated)
        }
        Button("Refresh Task Status") { Task { await model.refresh() } }
            .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: expands))
    }

    private var explanation: String? {
        let cancellation = snapshot?.task.cancellation?.value1
        if !model.sending.contains(taskID), let pending = model.pending(for: taskID), pending.receipt == nil {
            return cancellation == nil
                ? "Retry sends the same request to recover its result."
                : "Retry recovers that receipt; it does not restart cancellation."
        }
        if cancellation?.state == .failed_to_stop {
            return "Refresh to check again; sending Stop again does not restart cancellation."
        }
        return nil
    }

    private func note(_ text: String, color: Color = .inkDim) -> some View {
        Text(text)
            .font(FreesideFont.cardBody)
            .foregroundStyle(color)
    }

    private static func cancellationNotice(
        _ state: Components.Schemas.TaskCancellationState, lifecycle: Components.Schemas.Task.lifecyclePayload? = nil
    ) -> some View {
        let (tone, keyword): (Notice.Tone, String) =
            switch state {
            case .requested: (.neutral, "Requested")
            case .failed_to_stop: (.wax, "Unconfirmed")
            case .confirmed: (.neutral, "Recorded")
            case .unknown: (.wax, "Unrecognized")
            }
        return Notice(tone: tone, keyword: keyword, sentence: cancellationText(state, lifecycle: lifecycle))
            .accessibilityElement(children: .combine)
    }

    static func cancellationText(
        _ state: Components.Schemas.TaskCancellationState, lifecycle: Components.Schemas.Task.lifecyclePayload? = nil
    ) -> String {
        switch state {
        case .requested:
            switch lifecycle {
            case .completing: "Stopping this task's work before marking it finished."
            case .deleting: "Stopping this task's work before deleting it."
            case .active, .finished, .stopped, .abandoned, ._empty, .unknown, nil:
                "Stop sent; waiting for the daemon to confirm."
            }
        case .failed_to_stop:
            "Freeside starts no new work for this task but hasn't confirmed that work already running has ended."
        case .confirmed: "Stop confirmed by the daemon. Existing history and PRs remain available."
        case .unknown: "The daemon reports a stop state this app doesn't recognize."
        }
    }
}

struct TaskActionsMenu: View {
    struct Action {
        let title: String
        let perform: () -> Void
    }

    let coordinator: SyncCoordinator
    let taskID: String
    var actions: [Action] = []
    let confirmation: Binding<TaskStopModel.Confirmation?>
    let completion: Binding<TaskCompletionModel.Confirmation?>
    let deletion: Binding<TaskDeletionModel.Confirmation?>
    let lineChange: Binding<TaskLineChangeRequest?>
    var rendersInteractiveControls = true
    var outlined = false

    private var model: TaskStopModel { coordinator.taskStop }
    private var completionModel: TaskCompletionModel { coordinator.taskCompletion }
    private var deletionModel: TaskDeletionModel { coordinator.taskDeletion }
    private var snapshot: Components.Schemas.TaskSnapshot? {
        coordinator.tasks.first { $0.task.id == taskID }
    }

    var offersStop: Bool {
        snapshot?.task.cancellation == nil && !model.sending.contains(taskID)
            && !model.confirming.contains(taskID) && model.pending(for: taskID) == nil
    }

    var stopIsUnavailable: Bool { model.unavailableReason != nil || snapshot == nil }

    var offersCompletion: Bool {
        guard let task = snapshot?.task else { return false }
        return TaskDisplay.offersCompletion(task) && !completionModel.sending.contains(taskID)
            && !completionModel.confirming.contains(taskID) && completionModel.pending(for: taskID) == nil
    }

    var completionIsUnavailable: Bool { completionModel.unavailableReason != nil || snapshot == nil }

    var offersDeletion: Bool {
        guard deletionModel.isServed, let task = snapshot?.task else { return false }
        return TaskDisplay.offersDeletion(task) && !deletionModel.sending.contains(taskID)
            && !deletionModel.confirming.contains(taskID) && deletionModel.pending(for: taskID) == nil
    }

    var deletionIsUnavailable: Bool { deletionModel.unavailableReason != nil }

    var offersLineChange: Bool { offersStop && TaskLineChangeMenu.offers(snapshot?.task) }

    var drawsMenu: Bool {
        offersStop || offersCompletion || offersDeletion || !actions.isEmpty || offersLineChange
    }

    var isDisabled: Bool {
        actions.isEmpty && !offersLineChange
            && (!offersStop || stopIsUnavailable)
            && (!offersCompletion || completionIsUnavailable)
            && (!offersDeletion || deletionIsUnavailable)
    }

    func requestStop() {
        confirmation.wrappedValue = model.prepare(taskID: taskID)
    }

    func requestCompletion() {
        completion.wrappedValue = completionModel.prepare(taskID: taskID)
    }

    func requestDeletion() {
        deletion.wrappedValue = deletionModel.prepare(taskID: taskID)
    }

    @ViewBuilder var body: some View {
        if drawsMenu {
            if rendersInteractiveControls {
                Menu {
                    if offersLineChange, let task = snapshot?.task {
                        TaskLineChangeMenu(coordinator: coordinator, task: task, request: lineChange)
                        if !actions.isEmpty { Divider() }
                    }
                    ForEach(Array(actions.enumerated()), id: \.offset) { _, action in
                        Button(action.title, action: action.perform)
                    }
                    if offersCompletion || offersStop || offersDeletion {
                        if !actions.isEmpty || offersLineChange { Divider() }
                        if offersCompletion {
                            Button("Mark Complete…", action: requestCompletion)
                                .disabled(completionIsUnavailable)
                        }
                        if offersStop {
                            Button("Stop Task…", role: .destructive, action: requestStop)
                                .disabled(stopIsUnavailable)
                        }
                        if offersDeletion {
                            Button("Delete Task…", role: .destructive, action: requestDeletion)
                                .disabled(deletionIsUnavailable)
                        }
                    }
                } label: {
                    label
                }
                .menuStyle(.button)
                .buttonStyle(.plain)
                .menuIndicator(.hidden)
                .fixedSize()
                .freesideFocusRing(cornerRadius: outlined ? PinnedRowButtonFrame.cornerRadius : 4)
                .disabled(isDisabled)
                .textSelection(.disabled)
                .accessibilityLabel("Task actions")
                .accessibilityHint(hint)
            } else {
                label
            }
        }
    }

    @ViewBuilder private var label: some View {
        let title = Text("Task Actions \u{25BE}")
        if outlined {
            title
                .font(FreesideFont.actionLabel)
                .foregroundStyle(isDisabled ? Color.inkFaint : Color.ink)
                .modifier(PinnedRowButtonFrame(isDisabled: isDisabled))
        } else {
            title
                .font(FreesideFont.noticeAction)
                .foregroundStyle(isDisabled ? Color.inkFaint : Color.inkDim)
                .padding(.horizontal, 8)
                .padding(.vertical, 5)
                .contentShape(Rectangle())
        }
    }

    private var hint: String {
        let items =
            (offersLineChange ? ["Change Agent, one role at a time"] : []) + actions.map(\.title)
            + (offersCompletion
                ? ["Mark Complete, which reviews what marking this task complete will do"] : [])
            + (offersStop ? ["Stop Task, which reviews what stopping this task will do"] : [])
            + (offersDeletion ? ["Delete Task, which reviews what deleting this task will do"] : [])
        return "Holds \(items.formatted(.list(type: .and)))"
    }
}

extension View {
    func taskStopConfirmation(
        _ confirmation: Binding<TaskStopModel.Confirmation?>, model: TaskStopModel,
        dynamicTypeSize: DynamicTypeSize
    ) -> some View {
        sheet(item: confirmation) { prepared in
            TaskStopConfirmationView(entry: prepared.entry) {
                confirmation.wrappedValue = nil
                Task { await model.confirm(prepared) }
            }
            .dynamicTypeSize(dynamicTypeSize)
        }
    }
}

struct TaskStopConfirmationView: View {
    static let consequence =
        "Stop any remaining work owned by this task and prevent further work. "
        + "Existing history and PRs remain. The daemon must confirm that execution has stopped."

    let entry: PendingTaskStop
    let onConfirm: () -> Void
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        VStack(spacing: 0) {
            ScrollView { facts }
            actionRow
        }
        .background(Color.ground2)
        .freesideSheetPresentation()
        .frame(idealWidth: 460, minHeight: 340)
    }

    var content: some View {
        VStack(spacing: 0) {
            facts
            actionRow
        }
        .background(Color.ground2)
    }

    private var facts: some View {
        VStack(alignment: .leading, spacing: 0) {
            FreesideSheetHeader(
                eyebrow: "Stop task", ask: "Stop this task?", consequence: Self.consequence,
                binding: entry.taskID, askLineLimit: nil)
            FactGroup(spacing: 11) {
                FactRow(label: "Task", value: entry.taskName)
                FactRow(label: "Project", value: entry.projectName)
            }
            .padding(.horizontal, 16)
            .padding(.bottom, 16)
        }
    }

    private var actionRow: some View {
        FreesideSheetActionRow(
            submitLabel: "Stop Task", tone: .destructive, submitHint: Self.consequence,
            submitsOnReturn: false, submit: onConfirm, cancel: { dismiss() })
    }
}

struct TaskStopRecoveryView: View {
    let coordinator: SyncCoordinator
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        VStack(spacing: 0) {
            ScrollView { entries }
            FreesideSheetActionRow.done { dismiss() }
        }
        .background(Color.ground2)
        .freesideSheetPresentation()
        .frame(idealWidth: 480, minHeight: 340)
    }

    var content: some View {
        VStack(spacing: 0) {
            entries
            FreesideSheetActionRow.done {}
        }
        .background(Color.ground2)
    }

    private var pending: [PendingTaskStop] { coordinator.taskStop.pending }

    private var entries: some View {
        VStack(alignment: .leading, spacing: 0) {
            FreesideSheetHeader(
                eyebrow: "Stop requests",
                chip: StateChip(label: "\(pending.count)", cut: .attention),
                ask: "Pending Stops",
                consequence:
                    "Saved requests stay here until their results are recovered. Opening this view never sends them.",
                askLineLimit: nil)
            VStack(alignment: .leading, spacing: 12) {
                ForEach(pending, id: \.command.command_id) { entry in
                    VStack(alignment: .leading, spacing: 11) {
                        FactGroup(spacing: 11) {
                            FactRow(label: "Task", value: entry.taskName)
                            FactRow(label: "Project", value: entry.projectName)
                        }
                        TaskStopView(coordinator: coordinator, taskID: entry.taskID)
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(16)
                    .background(Color.ground, in: RoundedRectangle(cornerRadius: 8))
                    .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Color.itemBorder, lineWidth: 1))
                }
                if pending.isEmpty {
                    Text("No pending Stop requests.")
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.inkDim)
                }
            }
            .padding(.horizontal, 16)
            .padding(.bottom, 16)
        }
    }
}
