import FreesideAPI
import FreesideModel
import SwiftUI

struct ConsequenceSheet: View {
    let action: Components.Schemas.Action
    let item: Components.Schemas.AttentionItem
    var rendersScrollableContent = true
    let submit: () -> Void
    let cancel: () -> Void

    @Environment(\.executionHostNames) private var hosts

    var body: some View {
        ReaderConfirmationSheet(
            title: title,
            subject: subject,
            consequence: AttentionDisplay.confirmationConsequence(action, for: item) ?? "",
            submitLabel: actionLabel,
            submitsOnReturn: true,
            rendersScrollableContent: rendersScrollableContent,
            submit: submit,
            cancel: cancel
        ) {
            if action == .declare_host_lost { hostLoss }
        }
    }

    private var hostLoss: some View {
        VStack(alignment: .leading, spacing: 0) {
            ReaderHeading(title: "Affected Launches")
                .padding(.bottom, 8)
            VStack(alignment: .leading, spacing: 0) {
                ForEach(AttentionDisplay.hostLossLaunchRows(item)) { launch in
                    LaunchRow(invocation: launch.label, signIn: launch.value)
                    ReaderRule().padding(.horizontal, 6)
                }
                if let signIns = AttentionDisplay.hostLossSignInRow(item) {
                    LaunchRow(invocation: signIns.label, signIn: signIns.value, isSummary: true)
                }
            }
            .readerBlock()
        }
    }

    private var actionLabel: String {
        AttentionDisplay.label(action, for: item)
    }

    private var hostName: String? {
        action == .declare_host_lost ? AttentionDisplay.hostLossName(item, hosts: hosts) : nil
    }

    private var title: String {
        switch action {
        case .stop: "\(actionLabel) this run?"
        case .stop_unattended: "Stop unattended operation?"
        case .decline: "\(actionLabel) this proposal?"
        case .dismiss: "\(actionLabel) this item?"
        case .declare_host_lost: "Declare \(hostName ?? "this host") lost?"
        default: "Confirm \(actionLabel.lowercased())?"
        }
    }

    private var subject: ReaderSheetSubject {
        let names = AttentionDisplay.rowContext(item)
        let type = AttentionDisplay.title(item)
        if action == .stop_unattended {
            return .init(name: "Unattended Operation", context: "Every project · \(type)", reference: bindingLine)
        }
        if let workUnit = names.workUnit {
            return .init(
                name: workUnit.value, context: "\(names.project.value) · \(type)", reference: bindingLine,
                isAgentClaim: workUnit.isAgentClaim)
        }
        return .init(name: hostName ?? names.project.value, context: type, reference: bindingLine)
    }

    private var bindingLine: String {
        let subjectID: String
        switch item.subject {
        case .run(let scoped), .proposal_batch(let scoped):
            subjectID = scoped.subject_id
        case .project(let unscoped), .system(let unscoped):
            subjectID = unscoped.subject_id
        case .task(let task):
            subjectID = task.subject_id
        }
        return "\(subjectID) · item version \(item.item_version)"
    }
}

private struct LaunchRow: View {
    let invocation: String
    let signIn: String
    var isSummary = false

    var body: some View {
        ViewThatFits(in: .horizontal) {
            HStack(alignment: .firstTextBaseline, spacing: 16) {
                label
                Spacer(minLength: 0)
                value
            }
            VStack(alignment: .leading, spacing: 3) {
                label
                value
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 10)
        .textSelection(.enabled)
        .accessibilityElement(children: .combine)
    }

    private var label: some View {
        Text(invocation)
            .font(isSummary ? FreesideFont.readerHeading : FreesideFont.monoValue)
            .foregroundStyle(Color.ink)
    }

    private var value: some View {
        Text(signIn)
            .font(isSummary ? FreesideFont.readerHeading : FreesideFont.readerContext)
            .foregroundStyle(isSummary ? Color.ink : Color.inkDim)
    }
}
