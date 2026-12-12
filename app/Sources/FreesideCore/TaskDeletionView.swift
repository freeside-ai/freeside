import FreesideAPI
import SwiftUI

struct TaskDeletionView: View {
    let coordinator: SyncCoordinator
    let taskID: String
    @State private var showsExplanation = false

    private var model: TaskDeletionModel { coordinator.taskDeletion }
    private var snapshot: Components.Schemas.TaskSnapshot? {
        coordinator.tasks.first { $0.task.id == taskID }
    }

    var showsSyncedDeletion: Bool {
        snapshot?.task.lifecycle == .deleting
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
                note("Sending Delete…")
            } else if model.confirming.contains(taskID) {
                note("Checking current task state…")
            } else if let pending = model.pending(for: taskID) {
                if pending.receipt != nil {
                    if !showsSyncedDeletion {
                        Notice(
                            tone: .neutral, keyword: "Requested",
                            sentence: "Delete accepted; waiting for the daemon to confirm."
                        )
                        .accessibilityElement(children: .combine)
                    }
                } else {
                    Notice(
                        tone: .accent, keyword: "Unconfirmed",
                        sentence: showsSyncedDeletion
                            ? "The original request's receipt is unresolved."
                            : "The daemon did not answer Delete. Nothing is assumed."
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

    private var unanswered: PendingTaskDeletion? {
        guard !model.sending.contains(taskID), let pending = model.pending(for: taskID),
            pending.receipt == nil
        else { return nil }
        return pending
    }

    @ViewBuilder
    private func controls(expands: Bool) -> some View {
        if let unanswered {
            Button("Retry Sending Delete") {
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
        return showsSyncedDeletion
            ? "Retry recovers that receipt; it does not delete the task again."
            : "Retry sends the same request to recover its result."
    }

    private func note(_ text: String, color: Color = .inkDim) -> some View {
        Text(text)
            .font(FreesideFont.cardBody)
            .foregroundStyle(color)
    }
}

extension View {
    func taskDeletionConfirmation(
        _ confirmation: Binding<TaskDeletionModel.Confirmation?>, model: TaskDeletionModel,
        dynamicTypeSize: DynamicTypeSize
    ) -> some View {
        sheet(item: confirmation) { prepared in
            TaskDeletionConfirmationView(confirmation: prepared) {
                confirmation.wrappedValue = nil
                Task { await model.confirm(prepared) }
            }
            .dynamicTypeSize(dynamicTypeSize)
        }
    }
}

struct TaskDeletionConfirmationView: View {
    static let consequence =
        "Stop any work still running for this task, then remove the task and its cards from Freeside. "
        + "Freeside keeps the task's records, but the app can't restore a deleted task yet. "
        + "Nothing is closed or deleted on GitHub."

    static let reintakeWarning =
        "If the issue is still open with the intake label, Freeside will pick it up again. "
        + "To prevent that, remove the label or close the issue."

    let confirmation: TaskDeletionModel.Confirmation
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

    private var entry: PendingTaskDeletion { confirmation.entry }

    private var facts: some View {
        VStack(alignment: .leading, spacing: 0) {
            FreesideSheetHeader(
                eyebrow: "Delete task", ask: "Delete this task?", consequence: Self.consequence,
                binding: entry.taskID, askLineLimit: nil)
            FactGroup(spacing: 11) {
                FactRow(label: "Task", value: entry.taskName)
                FactRow(label: "Project", value: entry.projectName)
            }
            .padding(.horizontal, 16)
            .padding(.bottom, 16)
            if confirmation.isFromLabelIntake {
                Notice(tone: .accent, keyword: "Label Intake", sentence: Self.reintakeWarning)
                    .accessibilityElement(children: .combine)
                    .padding(.horizontal, 16)
                    .padding(.bottom, 16)
            }
        }
    }

    private var actionRow: some View {
        FreesideSheetActionRow(
            submitLabel: "Delete Task", tone: .destructive, submitHint: Self.consequence,
            submitsOnReturn: false, submit: onConfirm, cancel: { dismiss() })
    }
}
