import Foundation
import FreesideAPI
import SwiftUI

private typealias CardScale = DecisionCardComposition.Scale

#if os(iOS)
    import UIKit
#elseif os(macOS)
    import AppKit
#endif

struct TaskProposalRevisionSheet: View {
    private static var header: FreesideSheetHeader {
        FreesideSheetHeader(eyebrow: "Start with changes", ask: "What should change before it starts?")
    }

    @Environment(\.dismiss) private var dismiss
    @State private var expectedCostText: String
    @State private var componentCount: Int
    @State private var touchesControlPlane: Bool
    @State private var isSubmitting = false
    private let originalFacts: Components.Schemas.TaskProposalFactsSnapshot
    let submit: (Components.Schemas.TaskProposalRevisionInput) async -> Bool

    init(
        facts: Components.Schemas.TaskProposalFactsSnapshot,
        submit: @escaping (Components.Schemas.TaskProposalRevisionInput) async -> Bool
    ) {
        _expectedCostText = State(initialValue: String(facts.expected_cost_units))
        _componentCount = State(initialValue: facts.scope.component_count)
        _touchesControlPlane = State(initialValue: facts.scope.touches_control_plane)
        originalFacts = facts
        self.submit = submit
    }

    private var revision: Components.Schemas.TaskProposalRevisionInput? {
        guard let expectedCost = DecisionDetailView.parseExpectedCost(expectedCostText) else {
            return nil
        }
        return DecisionDetailView.taskProposalRevision(
            from: originalFacts,
            expectedCost: expectedCost,
            componentCount: componentCount,
            touchesControlPlane: touchesControlPlane)
    }

    var body: some View {
        VStack(spacing: 0) {
            Self.header
            Form {
                LabeledContent("Intent", value: "Implement subject")
                    .listRowBackground(Color.ground2)
                LabeledContent("Expected cost (units)") {
                    expectedCostField
                }
                .listRowBackground(Color.ground2)
                Stepper("Components: \(componentCount)", value: $componentCount, in: 1...32)
                    .listRowBackground(Color.ground2)
                LabeledContent(
                    "Declared paths", value: "\(originalFacts.scope.declared_path_count)"
                )
                .listRowBackground(Color.ground2)
                Toggle("Touches control plane", isOn: $touchesControlPlane)
                    .listRowBackground(Color.ground2)
            }
            .formStyle(.grouped)
            .font(FreesideFont.body)
            .foregroundStyle(Color.ink)
            .tint(.accentText)
            .scrollContentBackground(.hidden)

            FreesideSheetActionRow(
                submitLabel: "Submit",
                isSubmitEnabled: revision != nil && !isSubmitting,
                submit: performSubmit,
                cancel: { dismiss() })
        }
        .background(Color.ground)
        .freesideSheetPresentation()
        .frame(minWidth: 380, minHeight: 280)
    }

    private func performSubmit() {
        guard !isSubmitting, let revision else { return }
        isSubmitting = true
        Task {
            let didClaimCommand = await submit(revision)
            isSubmitting = false
            if didClaimCommand {
                dismiss()
            }
        }
    }

    func screenshotContent() -> some View {
        VStack(alignment: .leading, spacing: 0) {
            Self.header
            VStack(alignment: .leading, spacing: 18) {
                VStack(alignment: .leading, spacing: 8) {
                    KeywordLabel(text: "Intent")
                    Text("Implement subject")
                    Divider()
                    KeywordLabel(text: "Expected cost")
                    Text("\(expectedCostText) units")
                    Divider()
                    KeywordLabel(text: "Components")
                    Text("\(componentCount)")
                    Divider()
                    KeywordLabel(text: "Declared paths")
                    Text("\(originalFacts.scope.declared_path_count)")
                    Divider()
                    KeywordLabel(text: "Touches control plane")
                    Text(touchesControlPlane ? "Yes" : "No")
                }
                .font(FreesideFont.body)
                .padding(14)
                .freesideCard()
                Text("Expected cost must be a whole number from 1 to 1,000,000 units.")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            }
            .padding(.horizontal, 16)
            .padding(.bottom, 16)
            FreesideSheetActionRow(
                submitLabel: "Submit",
                isSubmitEnabled: revision != nil,
                submit: {}, cancel: {})
        }
        .frame(maxWidth: 560, alignment: .leading)
        .foregroundStyle(Color.ink)
        .background(Color.ground)
    }

    @ViewBuilder private var expectedCostField: some View {
        let field = TextField("Expected cost", text: $expectedCostText)
            .labelsHidden()
            .accessibilityLabel("Expected cost")
            .multilineTextAlignment(.trailing)

        #if os(iOS)
            field.keyboardType(.numberPad)
        #else
            field
        #endif
    }
}

struct EffectProposalRevisionSheet: View {
    private static var header: FreesideSheetHeader {
        FreesideSheetHeader(eyebrow: "Approve with changes", ask: "Should merging close the issue?")
    }

    @Environment(\.dismiss) private var dismiss
    @State private var resolves: Bool
    @State private var isSubmitting = false
    private let originalFacts: Components.Schemas.EffectProposalFactsSnapshot
    let submit: (Components.Schemas.EffectProposalRevisionInput) async -> Bool

    init(
        facts: Components.Schemas.EffectProposalFactsSnapshot,
        submit: @escaping (Components.Schemas.EffectProposalRevisionInput) async -> Bool
    ) {
        _resolves = State(initialValue: facts.source_issue_closure?.value1.resolves ?? false)
        originalFacts = facts
        self.submit = submit
    }

    private var toggleTitle: String {
        guard let closure = originalFacts.source_issue_closure?.value1 else {
            return "Close the issue when this PR merges"
        }
        return "Close #\(closure.target.issue_number) when this PR merges"
    }

    private var revision: Components.Schemas.EffectProposalRevisionInput? {
        DecisionDetailView.effectProposalRevision(from: originalFacts, resolves: resolves)
    }

    var body: some View {
        VStack(spacing: 0) {
            Self.header
            Form {
                Toggle(toggleTitle, isOn: $resolves)
                    .listRowBackground(Color.ground2)
            }
            .formStyle(.grouped)
            .font(FreesideFont.body)
            .foregroundStyle(Color.ink)
            .tint(.accentText)
            .scrollContentBackground(.hidden)

            FreesideSheetActionRow(
                submitLabel: "Approve",
                isSubmitEnabled: revision != nil && !isSubmitting,
                submit: performSubmit,
                cancel: { dismiss() })
        }
        .background(Color.ground)
        .freesideSheetPresentation()
        .frame(minWidth: 380, minHeight: 220)
    }

    private func performSubmit() {
        guard !isSubmitting, let revision else { return }
        isSubmitting = true
        Task {
            let didClaimCommand = await submit(revision)
            isSubmitting = false
            if didClaimCommand {
                dismiss()
            }
        }
    }

    func screenshotContent() -> some View {
        VStack(alignment: .leading, spacing: 0) {
            Self.header
            VStack(alignment: .leading, spacing: 18) {
                VStack(alignment: .leading, spacing: 8) {
                    KeywordLabel(text: "On merge")
                    Text(resolves ? "Closes the issue" : "Doesn't close the issue")
                    Divider()
                    Text(toggleTitle)
                }
                .font(FreesideFont.body)
                .padding(14)
                .freesideCard()
                Text("Approving with changes flips only whether the pull request closes the issue.")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            }
            .padding(.horizontal, 16)
            .padding(.bottom, 16)
            FreesideSheetActionRow(
                submitLabel: "Approve",
                isSubmitEnabled: revision != nil,
                submit: {}, cancel: {})
        }
        .frame(maxWidth: 560, alignment: .leading)
        .foregroundStyle(Color.ink)
        .background(Color.ground)
    }
}

struct TaskProposalSnoozeSheet: View {
    private static var header: FreesideSheetHeader {
        FreesideSheetHeader(eyebrow: "Snooze proposal", ask: "When should this proposal return?")
    }

    @Environment(\.dismiss) private var dismiss
    @State private var until: Date
    @State private var isSubmitting = false
    let now: Date
    private let screenshotTimeZone: TimeZone
    let submit: (Date) async -> Bool

    init(
        now: Date = Date(),
        screenshotTimeZone: TimeZone = .current,
        submit: @escaping (Date) async -> Bool
    ) {
        self.now = now
        _until = State(initialValue: now.addingTimeInterval(60 * 60))
        self.screenshotTimeZone = screenshotTimeZone
        self.submit = submit
    }

    static func isValidSnooze(until: Date, now: Date) -> Bool {
        until > now
    }

    private var formattedScreenshotUntil: String {
        let formatter = DateFormatter()
        formatter.dateStyle = .medium
        formatter.timeStyle = .short
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.timeZone = screenshotTimeZone
        return formatter.string(from: until)
    }

    var body: some View {
        VStack(spacing: 0) {
            Self.header
            Form {
                DatePicker(
                    "Snooze until", selection: $until, in: now...,
                    displayedComponents: [.date, .hourAndMinute]
                )
                .listRowBackground(Color.ground2)
            }
            .formStyle(.grouped)
            .font(FreesideFont.body)
            .foregroundStyle(Color.ink)
            .tint(.accentText)
            .scrollContentBackground(.hidden)

            FreesideSheetActionRow(
                submitLabel: "Snooze",
                isSubmitEnabled: Self.isValidSnooze(until: until, now: Date()) && !isSubmitting,
                submit: performSubmit,
                cancel: { dismiss() })
        }
        .background(Color.ground)
        .freesideSheetPresentation()
        .frame(minWidth: 380, minHeight: 220)
    }

    private func performSubmit() {
        guard !isSubmitting, Self.isValidSnooze(until: until, now: Date()) else { return }
        let chosenUntil = until
        isSubmitting = true
        Task {
            let didClaimCommand = await submit(chosenUntil)
            isSubmitting = false
            if didClaimCommand {
                dismiss()
            }
        }
    }

    func screenshotContent() -> some View {
        VStack(alignment: .leading, spacing: 0) {
            Self.header
            VStack(alignment: .leading, spacing: 18) {
                VStack(alignment: .leading, spacing: 8) {
                    KeywordLabel(text: "Snooze until")
                    Text(formattedScreenshotUntil)
                }
                .font(FreesideFont.body)
                .padding(14)
                .freesideCard()
                Text("The proposal becomes active again at this date or time.")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            }
            .padding(.horizontal, 16)
            .padding(.bottom, 16)
            FreesideSheetActionRow(
                submitLabel: "Snooze",
                isSubmitEnabled: Self.isValidSnooze(until: until, now: now),
                submit: {}, cancel: {})
        }
        .frame(maxWidth: 560, alignment: .leading)
        .foregroundStyle(Color.ink)
        .background(Color.ground)
    }
}

extension StateChip {
    init(posture: Components.Schemas.HealthPosture) {
        let color: Color =
            switch posture {
            case .blocking, .unknown: .waxText
            case .advisory: .inkDim
            }
        self.init(label: AttentionDisplay.label(posture), color: color)
    }
}

extension View {
    func detailCard(compact: Bool, topMargin: CGFloat? = nil) -> some View {
        var margin = CardScale.paneMargin(compact: compact)
        if let topMargin { margin.top = topMargin }
        return pageCard(compact: compact)
            .frame(maxWidth: CardScale.columnCap, alignment: .topLeading)
            .padding(margin)
            .frame(maxWidth: .infinity, alignment: CardScale.columnAlignment)
    }

    @ViewBuilder
    func proseMeasure() -> some View {
        #if os(macOS)
            frame(maxWidth: CardScale.proseMeasure, alignment: .leading)
        #else
            self
        #endif
    }

    func pageCard(compact: Bool) -> some View {
        padding(CardScale.padding(compact: compact))
            .frame(maxWidth: .infinity, alignment: .topLeading)
            .freesideCard(cornerRadius: CardScale.cornerRadius)
    }

    func pageColumn(compact: Bool, topMargin: CGFloat? = nil) -> some View {
        var margin = CardScale.paneMargin(compact: compact)
        if let topMargin { margin.top = topMargin }
        return frame(maxWidth: ReaderScale.columnCap, alignment: .topLeading)
            .padding(margin)
            .frame(maxWidth: .infinity, alignment: .top)
    }

    @ViewBuilder
    func decisionPageCard(for type: Components.Schemas.AttentionType, compact: Bool) -> some View {
        if DecisionCardComposition.drawsReader(type) {
            frame(maxWidth: .infinity, alignment: .topLeading)
        } else {
            pageCard(compact: compact)
        }
    }

    @ViewBuilder
    func decisionDetailCard(
        for type: Components.Schemas.AttentionType, compact: Bool, topMargin: CGFloat?
    ) -> some View {
        if DecisionCardComposition.drawsReader(type) {
            pageColumn(compact: compact, topMargin: topMargin)
                .background(Color.ground)
        } else {
            detailCard(compact: compact, topMargin: topMargin)
        }
    }

    func timelinePage(compact: Bool, topMargin: CGFloat? = nil) -> some View {
        var margin = compact ? EdgeInsets() : CardScale.paneMargin(compact: false)
        if !compact, let topMargin { margin.top = topMargin }
        let inset =
            compact
            ? EdgeInsets(top: 24, leading: 24, bottom: 24, trailing: 24)
            : CardScale.padding(compact: false)
        return padding(inset)
            .frame(maxWidth: compact ? 820 : .infinity, alignment: compact ? .leading : .topLeading)
            .background {
                if !compact { Color.clear.freesideCard(cornerRadius: CardScale.cornerRadius) }
            }
            .frame(maxWidth: compact ? nil : CardScale.columnCap, alignment: .topLeading)
            .padding(margin)
            .frame(maxWidth: compact ? nil : .infinity, alignment: CardScale.columnAlignment)
    }
}
