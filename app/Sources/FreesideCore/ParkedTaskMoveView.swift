import FreesideAPI
import FreesideModel
import SwiftUI

struct ParkedTaskMoveView: View {
    let coordinator: SyncCoordinator
    let taskID: String
    let offers: [Components.Schemas.AlternateAgentOffer]

    private var model: ParkedTaskMoveModel { coordinator.parkedTaskMove }

    var pending: PendingParkedTaskMove? {
        model.pending.flatMap { $0.taskID == taskID ? $0 : nil }
    }

    var failure: String? {
        model.failure.flatMap { $0.taskID == taskID ? $0.message : nil }
    }

    var offersMove: Bool { !offers.isEmpty && model.isServed }

    var isQuiet: Bool { !offersMove && pending == nil && failure == nil }

    var blockedReason: String? {
        if let reason = model.unavailableReason { return reason }
        if model.canMove { return nil }
        guard let pending = model.pending, pending.taskID != taskID,
            let waiting = coordinator.tasks.first(where: { $0.task.id == pending.taskID })
        else { return "A move is still waiting for the daemon." }
        let name = "\u{201C}\(waiting.task.display_names.task.text)\u{201D}"
        if model.sending || pending.receipt != nil { return "A move of \(name) is being recorded." }
        return "A move of \(name) is still waiting for the daemon. Retry it from that task's page."
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            if let pending {
                if pending.receipt == nil, !model.sending {
                    statement("The daemon didn't answer the move. Retry sends the same request.")
                    Button("Retry Sending Move") { Task { await model.retry() } }
                        .buttonStyle(FreesideActionButtonStyle(tone: .secondary))
                        .disabled(!model.canRetry)
                    if let reason = model.unavailableReason {
                        statement(reason)
                    }
                } else {
                    statement("Moving the task. The page updates once the daemon records the move.")
                }
            } else if offersMove {
                menu
                if let blockedReason {
                    statement(blockedReason)
                }
            }
            if let failure {
                statement(failure)
            }
        }
    }

    private var menu: some View {
        Menu {
            ForEach(AgentChoiceDisplay.offerOptions(offers, pools: coordinator.usagePools, now: Date())) { option in
                Button(option.label) {
                    Task { await model.move(taskID: taskID, to: option.choice) }
                }
            }
        } label: {
            Text("Move to Another Agent \u{25BE}")
        }
        .menuStyle(.button)
        .buttonStyle(FreesideActionButtonStyle(tone: .secondary))
        .disabled(blockedReason != nil)
        .accessibilityLabel("Move to another agent")
        .accessibilityHint("Offers \(offers.map(\.enrollment).formatted(.list(type: .or)))")
    }

    private func statement(_ text: String) -> some View {
        Text(text)
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
    }
}
