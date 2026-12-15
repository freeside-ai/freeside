import FreesideAPI
import SwiftUI

struct ConsequenceSheet: View {
    let action: Components.Schemas.Action
    let item: Components.Schemas.AttentionItem
    let submit: () -> Void
    let cancel: () -> Void

    @Environment(\.executionHostNames) private var hosts

    #if !os(macOS)
        @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    #endif

    var body: some View {
        #if os(macOS)
            content.frame(width: 380)
        #else
            ViewThatFits(in: .vertical) {
                content
                ScrollView { content }
            }
            .presentationDetents(dynamicTypeSize.isAccessibilitySize ? [.large] : [.medium])
            .presentationDragIndicator(.visible)
            .presentationBackground(Color.ground2)
        #endif
    }

    private var content: some View {
        VStack(alignment: .leading, spacing: 0) {
            FreesideSheetHeader(
                eyebrow: actionLabel, ask: title, consequence: consequence, binding: bindingLine,
                askLineLimit: nil)
            if !covered.isEmpty {
                VStack(alignment: .leading, spacing: 6) {
                    ForEach(covered) { FactRow(label: $0.label, value: $0.value) }
                }
                .padding(.horizontal, 16)
                .padding(.bottom, 16)
            }
            FreesideSheetActionRow(
                submitLabel: actionLabel,
                tone: .destructive,
                submitHint: consequence,
                submit: submit,
                cancel: cancel)
        }
        .background(Color.ground2)
    }

    private var actionLabel: String {
        AttentionDisplay.label(action, for: item)
    }

    private var covered: [AttentionDisplay.FactRow] {
        action == .declare_host_lost ? AttentionDisplay.hostLossRows(item, hosts: hosts) : []
    }

    private var title: String {
        switch action {
        case .stop: "\(actionLabel) this run?"
        case .decline: "\(actionLabel) this proposal?"
        case .dismiss: "\(actionLabel) this item?"
        case .declare_host_lost: "Declare this host lost?"
        default: "Confirm \(actionLabel.lowercased())?"
        }
    }

    private var consequence: String? {
        AttentionDisplay.confirmationConsequence(action, for: item)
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
