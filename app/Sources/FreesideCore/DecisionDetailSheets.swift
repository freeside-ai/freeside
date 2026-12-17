import Foundation
import FreesideAPI
import SwiftUI

private typealias CardScale = DecisionCardComposition.Scale

#if os(iOS)
    import UIKit
#elseif os(macOS)
    import AppKit
#endif

private struct ProposalSheet<Fields: View>: View {
    static var submittingSentence: String { "Sending. Nothing changes until the daemon confirms it." }

    let title: String
    let context: String?
    let submitLabel: String
    let hint: String
    let isReady: Bool
    var notSent = "This wasn't sent. Your changes are still here, so you can try again."
    let rendersInteractiveControls: Bool
    let submit: () async -> Bool
    @ViewBuilder let fields: Fields
    @Environment(\.dismiss) private var dismiss
    @State private var isSubmitting = false
    @State private var wasNotSent = false

    var body: some View {
        VStack(spacing: 0) {
            ReaderSheetScroll(scrolls: rendersInteractiveControls) {
                VStack(alignment: .leading, spacing: 0) {
                    ReaderSheetHeader(title: title, context: context)
                    VStack(alignment: .leading, spacing: 14) {
                        fields.disabled(isSubmitting)
                        if isSubmitting {
                            ReaderSheetNote(text: Self.submittingSentence)
                        } else if wasNotSent {
                            ReaderSheetNote(text: notSent, color: .waxText)
                        } else {
                            ReaderSheetNote(text: hint)
                        }
                    }
                    .padding(.horizontal, ReaderSheetScale.inset)
                    .padding(.bottom, 20)
                }
            }
            FreesideSheetActionRow(
                submitLabel: submitLabel, isSubmitEnabled: isReady && !isSubmitting, placement: .trailing,
                submit: performSubmit, cancel: { dismiss() })
        }
        .readerSheet(width: rendersInteractiveControls ? ReaderSheetScale.formWidth : nil)
    }

    private func performSubmit() {
        guard isReady, !isSubmitting else { return }
        isSubmitting = true
        wasNotSent = false
        Task {
            let didClaimCommand = await submit()
            isSubmitting = false
            wasNotSent = !didClaimCommand
            if didClaimCommand { dismiss() }
        }
    }
}

private struct SheetSwitch: View {
    let title: String
    @Binding var isOn: Bool
    let rendersInteractiveControls: Bool

    var body: some View {
        Group {
            if rendersInteractiveControls {
                Toggle(isOn: $isOn) { label }
                    .toggleStyle(.switch)
                    .tint(.accentText)
            } else {
                HStack(alignment: .firstTextBaseline, spacing: 12) {
                    label
                    Text(isOn ? "On" : "Off")
                        .font(FreesideFont.readerBody)
                        .foregroundStyle(Color.inkDim)
                }
            }
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 12)
    }

    private var label: some View {
        Text(title)
            .font(FreesideFont.readerChoice)
            .foregroundStyle(Color.ink)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
    }
}

struct TaskProposalRevisionSheet: View {
    static let costRule = "Expected cost must be a whole number from 1 to 1,000,000 units."
    static let unchangedRule = "Change at least one of these to start with changes."
    static let readyNote = "The task starts from this revised proposal, which replaces the original."

    @State private var expectedCostText: String
    @State private var componentCount: Int
    @State private var touchesControlPlane: Bool
    @FocusState private var isCostFocused: Bool
    private let originalFacts: Components.Schemas.TaskProposalFactsSnapshot
    private let proposalName: String?
    private let rendersInteractiveControls: Bool
    let submit: (Components.Schemas.TaskProposalRevisionInput) async -> Bool

    init(
        facts: Components.Schemas.TaskProposalFactsSnapshot,
        proposalName: String? = nil,
        rendersInteractiveControls: Bool = true,
        submit: @escaping (Components.Schemas.TaskProposalRevisionInput) async -> Bool
    ) {
        _expectedCostText = State(initialValue: String(facts.expected_cost_units))
        _componentCount = State(initialValue: facts.scope.component_count)
        _touchesControlPlane = State(initialValue: facts.scope.touches_control_plane)
        originalFacts = facts
        self.proposalName = proposalName
        self.rendersInteractiveControls = rendersInteractiveControls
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

    private var hint: String {
        if DecisionDetailView.parseExpectedCost(expectedCostText) == nil { return Self.costRule }
        return revision == nil ? Self.unchangedRule : Self.readyNote
    }

    private var intent: String {
        switch originalFacts.intent {
        case .implement_subject: "Implement subject"
        }
    }

    private func submitRevision() async -> Bool {
        guard let revision else { return false }
        return await submit(revision)
    }

    var body: some View {
        ProposalSheet(
            title: "Start With Changes", context: proposalName, submitLabel: "Start Task", hint: hint,
            isReady: revision != nil, rendersInteractiveControls: rendersInteractiveControls,
            submit: submitRevision
        ) {
            VStack(alignment: .leading, spacing: 0) {
                ReaderSheetField(label: "Intent") { Text(intent) }
                ReaderSheetField(label: "Declared Paths") { Text("\(originalFacts.scope.declared_path_count)") }
            }
            .padding(.horizontal, -16)
            VStack(alignment: .leading, spacing: 0) {
                ReaderSheetField(label: "Expected Cost (Units)") { expectedCostField }
                ReaderRule().padding(.horizontal, 6)
                ReaderSheetField(label: "Components") { componentStepper }
                ReaderRule().padding(.horizontal, 6)
                SheetSwitch(
                    title: "Touches Control Plane", isOn: $touchesControlPlane,
                    rendersInteractiveControls: rendersInteractiveControls)
            }
            .readerBlock()
        }
    }

    @ViewBuilder private var componentStepper: some View {
        if rendersInteractiveControls {
            Stepper("\(componentCount)", value: $componentCount, in: 1...32)
                .accessibilityLabel("Components")
                .accessibilityValue("\(componentCount)")
        } else {
            Text("\(componentCount)")
        }
    }

    @ViewBuilder private var expectedCostField: some View {
        Group {
            if rendersInteractiveControls {
                TextField("Expected cost", text: $expectedCostText)
                    .labelsHidden()
                    .textFieldStyle(.plain)
                    .focused($isCostFocused)
                    .accessibilityLabel("Expected cost")
                    #if os(iOS)
                        .keyboardType(.numberPad)
                    #endif
            } else {
                Text(expectedCostText).frame(maxWidth: .infinity, alignment: .leading)
            }
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 7)
        .background(RoundedRectangle(cornerRadius: 8).fill(Color.ground))
        .overlay {
            RoundedRectangle(cornerRadius: 8)
                .strokeBorder(isCostFocused ? Color.accentBorder : Color.itemBorder, lineWidth: 1)
        }
    }
}

struct EffectProposalRevisionSheet: View {
    @State private var resolves: Bool
    private let originalFacts: Components.Schemas.EffectProposalFactsSnapshot
    private let rendersInteractiveControls: Bool
    let submit: (Components.Schemas.EffectProposalRevisionInput) async -> Bool

    init(
        facts: Components.Schemas.EffectProposalFactsSnapshot,
        resolves: Bool? = nil,
        rendersInteractiveControls: Bool = true,
        submit: @escaping (Components.Schemas.EffectProposalRevisionInput) async -> Bool
    ) {
        _resolves = State(initialValue: resolves ?? facts.source_issue_closure?.value1.resolves ?? false)
        originalFacts = facts
        self.rendersInteractiveControls = rendersInteractiveControls
        self.submit = submit
    }

    private var closure: Components.Schemas.SourceIssueClosureFacts? { originalFacts.source_issue_closure?.value1 }

    private var issue: String { closure.map { "#\($0.target.issue_number)" } ?? "the issue" }

    private var revision: Components.Schemas.EffectProposalRevisionInput? {
        DecisionDetailView.effectProposalRevision(from: originalFacts, resolves: resolves)
    }

    private var hint: String {
        guard revision == nil else {
            return "Approving with changes flips only whether the pull request closes the issue."
        }
        return closure?.resolves == true
            ? "The original proposal closes \(issue) on merge. Turn this off to approve with changes."
            : "The original proposal leaves \(issue) open on merge. Turn this on to approve with changes."
    }

    private func submitRevision() async -> Bool {
        guard let revision else { return false }
        return await submit(revision)
    }

    var body: some View {
        ProposalSheet(
            title: "Approve With Changes",
            context: closure.map { "Source issue · \($0.target.repo)#\($0.target.issue_number)" },
            submitLabel: "Approve", hint: hint, isReady: revision != nil,
            rendersInteractiveControls: rendersInteractiveControls,
            submit: submitRevision
        ) {
            SheetSwitch(
                title: "Close \(issue) when this pull request merges", isOn: $resolves,
                rendersInteractiveControls: rendersInteractiveControls
            )
            .readerBlock()
        }
    }
}

struct TaskProposalSnoozeSheet: View {
    static let returnNote = "The proposal becomes active again at this time."
    static let passedNote = "That time has passed. Pick a later one."
    static let notSentNote = "This wasn't sent, so the proposal is still active. You can try again."

    @State private var until: Date
    @State private var hasPassed = false
    let now: Date
    private let proposalName: String?
    private let screenshotTimeZone: TimeZone?
    let submit: (Date) async -> Bool

    init(
        now: Date = Date(),
        proposalName: String? = nil,
        screenshotTimeZone: TimeZone? = nil,
        submit: @escaping (Date) async -> Bool
    ) {
        self.now = now
        _until = State(initialValue: now.addingTimeInterval(60 * 60))
        self.proposalName = proposalName
        self.screenshotTimeZone = screenshotTimeZone
        self.submit = submit
    }

    static func isValidSnooze(until: Date, now: Date) -> Bool {
        until > now
    }

    var body: some View {
        ProposalSheet(
            title: "Snooze Proposal", context: proposalName, submitLabel: "Snooze",
            hint: Self.returnNote, isReady: Self.isValidSnooze(until: until, now: now),
            notSent: hasPassed ? Self.passedNote : Self.notSentNote,
            rendersInteractiveControls: screenshotTimeZone == nil, submit: snooze
        ) {
            ReaderSheetField(label: "Snooze Until") {
                if let screenshotTimeZone {
                    Text(Self.formatted(until, in: screenshotTimeZone))
                } else {
                    DatePicker(
                        "Snooze until", selection: $until, in: now..., displayedComponents: [.date, .hourAndMinute]
                    )
                    .labelsHidden()
                    .tint(.accentText)
                }
            }
            .readerBlock()
            .onChange(of: until) { hasPassed = false }
        }
    }

    private func snooze() async -> Bool {
        guard Self.isValidSnooze(until: until, now: Date()) else {
            hasPassed = true
            return false
        }
        return await submit(until)
    }

    private static func formatted(_ date: Date, in timeZone: TimeZone) -> String {
        let formatter = DateFormatter()
        formatter.dateStyle = .medium
        formatter.timeStyle = .short
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.timeZone = timeZone
        return formatter.string(from: date)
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
