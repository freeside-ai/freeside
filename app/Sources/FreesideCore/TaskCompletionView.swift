import FreesideAPI
import SwiftUI

struct TaskCompletionView: View {
    let coordinator: SyncCoordinator
    let taskID: String
    @State private var showsExplanation = false

    private var model: TaskCompletionModel { coordinator.taskCompletion }
    private var snapshot: Components.Schemas.TaskSnapshot? {
        coordinator.tasks.first { $0.task.id == taskID }
    }

    var showsSyncedCompletion: Bool {
        guard let task = snapshot?.task else { return false }
        return task.lifecycle == .completing || TaskDisplay.isOperatorCompleted(task)
    }

    var isQuiet: Bool {
        !model.sending.contains(taskID)
            && !model.confirming.contains(taskID)
            && model.pending(for: taskID) == nil
            && model.messages[taskID] == nil
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            if model.sending.contains(taskID) {
                note("Sending Mark Complete…")
            } else if model.confirming.contains(taskID) {
                note("Checking current task state…")
            } else if let pending = model.pending(for: taskID) {
                if pending.receipt != nil {
                    if !showsSyncedCompletion {
                        Notice(
                            tone: .neutral, keyword: "Requested",
                            sentence: "Mark Complete accepted; waiting for the daemon to confirm."
                        )
                        .accessibilityElement(children: .combine)
                    }
                } else {
                    Notice(
                        tone: .accent, keyword: "Unconfirmed",
                        sentence: showsSyncedCompletion
                            ? "The original request's receipt is unresolved."
                            : "The daemon did not answer Mark Complete. Nothing is assumed."
                    )
                    .accessibilityElement(children: .combine)
                }
            }
            if let reason = model.unavailableReason { note(reason) }
            if let message = model.messages[taskID] { note(message, color: .ink) }
            if let explanation {
                SentenceDisclosure(label: "What Happened", isExpanded: $showsExplanation) {
                    note(explanation)
                }
            }
            if model.pending(for: taskID) != nil || model.unavailableReason != nil {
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

    private var unanswered: PendingTaskCompletion? {
        guard !model.sending.contains(taskID), let pending = model.pending(for: taskID),
            pending.receipt == nil
        else { return nil }
        return pending
    }

    @ViewBuilder
    private func controls(expands: Bool) -> some View {
        if let unanswered {
            Button("Retry Sending Mark Complete") {
                Task { await model.retry(unanswered.command.command_id) }
            }
            .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: expands))
            .disabled(coordinator.store.freshness == .unauthenticated)
        }
        Button("Refresh Task Status") { Task { await model.refresh() } }
            .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: expands))
    }

    private var explanation: String? {
        guard !model.sending.contains(taskID), let pending = model.pending(for: taskID),
            pending.receipt == nil
        else { return nil }
        return showsSyncedCompletion
            ? "Retry recovers that receipt; it does not complete the task again."
            : "Retry sends the same request to recover its result."
    }

    private func note(_ text: String, color: Color = .inkDim) -> some View {
        Text(text)
            .font(FreesideFont.cardBody)
            .foregroundStyle(color)
    }
}

extension View {
    func taskCompletionConfirmation(
        _ confirmation: Binding<TaskCompletionModel.Confirmation?>, model: TaskCompletionModel,
        dynamicTypeSize: DynamicTypeSize
    ) -> some View {
        sheet(item: confirmation) { prepared in
            TaskCompletionConfirmationView(entry: prepared.entry) {
                confirmation.wrappedValue = nil
                Task { await model.confirm(prepared) }
            }
            .dynamicTypeSize(dynamicTypeSize)
        }
    }
}

struct TaskCompletionConfirmationView: View {
    static let consequence =
        "Stop any work still running for this task, mark it finished, and retire its open review and decision cards. "
        + "Nothing changes on GitHub."

    let entry: PendingTaskCompletion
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
                eyebrow: "Mark task complete", ask: "Mark this task complete?", consequence: Self.consequence,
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
            submitLabel: "Mark Complete", submitHint: Self.consequence,
            submitsOnReturn: false, submit: onConfirm, cancel: { dismiss() })
    }
}
