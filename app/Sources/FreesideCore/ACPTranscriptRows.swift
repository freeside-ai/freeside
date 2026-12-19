import Foundation
import FreesideModel
import SwiftUI

extension AgentTranscriptPresentation {
    var proposalFolds: Set<String> {
        Set(
            entries.flatMap { entry -> [String] in
                guard case .toolCall(let call) = entry else { return [] }
                return call.proposals.map(\.fold)
            })
    }
}

extension AgentTranscriptPresentation.ToolCall {
    struct Proposal: Identifiable {
        let fold: String
        let edit: AgentTranscriptPresentation.ProposedEdit

        var id: String { fold }
    }

    var proposals: [Proposal] {
        (permissions.flatMap(\.edits) + reportedEdits).enumerated().map { index, edit in
            Proposal(fold: "proposal-\(id)-\(index)", edit: edit)
        }
    }
}

extension AgentTranscriptSheetText {
    typealias ToolCall = AgentTranscriptPresentation.ToolCall
    typealias TurnEnding = AgentTranscriptPresentation.TurnEnding

    static func worked(
        _ time: TimeInterval?, foldedTurns: [TurnEnding.Outcome], locale: Locale
    ) -> String {
        let worked = worked(time, locale: locale)
        guard !foldedTurns.isEmpty else { return worked }
        var counts: [(name: String, count: Int)] = []
        for name in foldedTurns.map(turnOutcome) {
            if let index = counts.firstIndex(where: { $0.name == name }) {
                counts[index].count += 1
            } else {
                counts.append((name, 1))
            }
        }
        let summary = counts.map { "\($0.count.formatted()) \($0.name)" }.joined(separator: ", ")
        let turns = foldedTurns.count == 1 ? "turn" : "turns"
        return "\(worked) · \(foldedTurns.count.formatted()) earlier \(turns): \(summary)"
    }

    nonisolated static let invocationEnded = "Invocation ended"
    nonisolated static let outcomeUnreported = "Freeside hasn’t reported its outcome yet."

    nonisolated static func callVerb(_ kind: String?) -> String {
        switch kind {
        case "read": "Read"
        case "edit": "Edit"
        case "delete": "Delete"
        case "move": "Move"
        case "search": "Search"
        case "execute": "Run"
        case "think": "Think"
        case "fetch": "Fetch"
        default: "Tool"
        }
    }

    nonisolated static func callState(_ state: ToolCall.State) -> String {
        switch state {
        case .pending: "pending"
        case .awaitingAnswer: "awaiting permission"
        case .allowed: "allowed"
        case .running: "running"
        case .done: "done"
        case .doneWithoutPermission: "reported done, no permission shown"
        case .doneDespiteRefusal: "reported done despite refusal"
        case .failed: "failed"
        case .refused: "refused"
        case .cancelled: "permission cancelled"
        case .unanswered: "never answered"
        case .unreported: "no result reported"
        case .unrecognized(let status): status
        }
    }

    nonisolated static func isTroubled(_ state: ToolCall.State) -> Bool {
        switch state {
        case .doneWithoutPermission, .doneDespiteRefusal, .failed, .refused: true
        case .pending, .awaitingAnswer, .allowed, .running, .done, .cancelled, .unanswered, .unreported,
            .unrecognized:
            false
        }
    }

    nonisolated static func permission(_ permission: AgentTranscriptPresentation.Permission) -> String {
        let (answer, prefix): (String, String?) =
            switch permission.decision {
            case .allowed: ("Permission allowed", "allowed: ")
            case .refused: ("Permission refused", "rejected: ")
            case .cancelled: ("Permission cancelled", "cancelled: ")
            case .unclear(let option): ("Permission answered “\(option)”", nil)
            case nil: ("Permission requested", nil)
            }
        guard let reason = permission.reason, !reason.isEmpty else { return answer }
        guard let prefix, reason.hasPrefix(prefix) else { return "\(answer): \(reason)" }
        return "\(answer): \(reason.dropFirst(prefix.count))"
    }

    nonisolated static func proposal(
        _ edit: AgentTranscriptPresentation.ProposedEdit, state: ToolCall.State
    ) -> String {
        state == .done ? "Change the agent reported to \(edit.path)" : "Proposed change to \(edit.path)"
    }

    nonisolated static func turnOutcome(_ outcome: TurnEnding.Outcome) -> String {
        switch outcome {
        case .ended: "ended"
        case .refused, .declined: "refused"
        case .superseded: "replaced"
        case .cancelled: "cancelled"
        case .failed: "failed"
        case .cancelling, .unrecorded: "with no ending"
        }
    }

    nonisolated static func turnEnding(_ outcome: TurnEnding.Outcome) -> (title: String, detail: String?) {
        switch outcome {
        case .ended: ("Turn ended", nil)
        case .refused: ("Turn refused", "Freeside didn’t allow a request in this turn.")
        case .declined: ("Turn refused", "The agent declined the prompt.")
        case .superseded: ("Turn replaced", "A newer prompt took its place.")
        case .cancelled: ("Turn cancelled", "The agent confirmed the cancellation.")
        case .failed(let failure): ("Turn failed", turnFailure(failure))
        case .cancelling: ("Cancellation requested", "The agent hasn’t confirmed it yet.")
        case .unrecorded(cancelRequested: false): ("No ending was recorded for this turn", nil)
        case .unrecorded(cancelRequested: true):
            ("No ending was recorded for this turn", "Cancellation was requested but never confirmed.")
        }
    }

    private nonisolated static func turnFailure(_ failure: TurnEnding.Failure) -> String {
        switch failure {
        case .agentError(let code, let message): "The agent reported error \(code): \(message)"
        case .unreadableReply: "Freeside couldn’t read the agent’s final reply."
        case .stopReason("max_tokens"): "The agent reached its token limit."
        case .stopReason("max_turn_requests"): "The agent reached its request limit."
        case .stopReason(let reason?): "The agent stopped with the reason “\(reason)”."
        case .stopReason(nil): "The agent gave no reason for stopping."
        case .unrequestedCancellation: "The agent reported a cancellation nobody requested."
        case .refusedCallDone: "The agent reported a refused call as done."
        case .unapprovedCallDone: "The agent reported a call as done with no permission shown for it."
        }
    }

    nonisolated static func usage(_ usage: AgentTranscriptPresentation.TokenUsage) -> String? {
        let counts = [
            usage.input.map { "\($0.formatted()) input" },
            usage.output.map { "\($0.formatted()) output" },
            usage.cachedRead.flatMap { $0 == 0 ? nil : "\($0.formatted()) read from cache" },
            usage.cachedWrite.flatMap { $0 == 0 ? nil : "\($0.formatted()) written to cache" },
            usage.thought.map { "\($0.formatted()) thought" },
            usage.total.map { "\($0.formatted()) total" },
        ].compactMap { $0 }
        return counts.isEmpty ? nil : "Tokens: " + counts.joined(separator: " · ")
    }

    nonisolated static func contextUse(_ use: AgentTranscriptPresentation.ContextUse) -> String {
        "Last reported context: \(use.used.formatted()) of \(use.size.formatted()) tokens"
    }

    nonisolated static func note(_ note: AgentTranscriptPresentation.Note) -> String {
        switch note {
        case .requestFailed(let method, let code, let message):
            "Freeside’s \(method) request failed with error \(code): \(message)"
        case .methodNotOffered(let method): "The agent asked for \(method), which Freeside doesn’t offer."
        case .unmatchedReply: "A reply came with no request shown for it."
        case .unmatchedAnswer(let answer): "\(permission(answer)) (no request is shown for this answer)"
        }
    }
}

struct ToolCallRow: View {
    let call: AgentTranscriptPresentation.ToolCall
    let fold: (String) -> Binding<Bool>

    private var identifier: String? { call.title ?? call.paths.first }

    private var otherPaths: [String] {
        let named = call.proposals.map(\.edit.path)
        return call.paths.filter { path in !(identifier?.contains(path) ?? false) && !named.contains(path) }
    }

    var body: some View {
        let isOpen = fold("call-\(call.id)")
        VStack(alignment: .leading, spacing: 8) {
            FoldRow(isOpen: isOpen, isFoldable: call.output != nil) {
                HStack(alignment: .firstTextBaseline, spacing: 6) {
                    Text(AgentTranscriptSheetText.callVerb(call.kind)).foregroundStyle(Color.inkDim).fixedSize()
                    if let identifier {
                        Text(verbatim: identifier)
                            .font(FreesideFont.monoValue)
                            .foregroundStyle(Color.ink)
                            .multilineTextAlignment(.leading)
                            .copyMenu {
                                Button("Copy") { Clipboard.copy(identifier) }
                            }
                    }
                    Text(verbatim: AgentTranscriptSheetText.callState(call.state))
                        .font(FreesideFont.monoValue)
                        .foregroundStyle(
                            AgentTranscriptSheetText.isTroubled(call.state) ? Color.waxText : Color.inkDim
                        )
                        .multilineTextAlignment(.leading)
                        .padding(.leading, 3)
                }
            }
            if let output = call.output, isOpen.wrappedValue {
                OutputBlock(output: output, showsAll: fold("all-\(call.id)"))
            }
            if !otherPaths.isEmpty || !call.permissions.isEmpty || !call.proposals.isEmpty {
                VStack(alignment: .leading, spacing: 8) {
                    ForEach(otherPaths, id: \.self) { path in
                        Text(verbatim: path).font(FreesideFont.monoValue).foregroundStyle(Color.inkDim)
                    }
                    ForEach(call.permissions.indices, id: \.self) { index in
                        Text(verbatim: AgentTranscriptSheetText.permission(call.permissions[index]))
                            .foregroundStyle(
                                call.permissions[index].decision == .refused ? Color.waxText : Color.inkDim
                            )
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    ForEach(call.proposals) { proposal in
                        ProposedEditRow(proposal: proposal, state: call.state, fold: fold)
                    }
                }
                .nestedWork()
            }
        }
    }
}

private struct ProposedEditRow: View {
    let proposal: AgentTranscriptPresentation.ToolCall.Proposal
    let state: AgentTranscriptPresentation.ToolCall.State
    let fold: (String) -> Binding<Bool>

    var body: some View {
        let isOpen = fold(proposal.fold)
        VStack(alignment: .leading, spacing: 8) {
            FoldRow(isOpen: isOpen) {
                Text(verbatim: AgentTranscriptSheetText.proposal(proposal.edit, state: state))
                    .foregroundStyle(Color.inkDim)
                    .multilineTextAlignment(.leading)
            }
            if isOpen.wrappedValue {
                if let old = proposal.edit.oldText {
                    text("Old text", old, showsAll: fold("old-\(proposal.fold)"))
                }
                text("New text", proposal.edit.newText, showsAll: fold("new-\(proposal.fold)"))
            }
        }
    }

    private func text(_ label: String, _ text: String, showsAll: Binding<Bool>) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(text.isEmpty ? "\(label): empty" : label).foregroundStyle(Color.inkDim)
            if !text.isEmpty {
                OutputBlock(output: .init(text.hasSuffix("\n") ? String(text.dropLast()) : text), showsAll: showsAll)
            }
        }
    }
}

struct TurnEndingRow: View {
    let ending: AgentTranscriptPresentation.TurnEnding

    private var isTroubled: Bool {
        switch ending.outcome {
        case .refused, .declined, .failed: true
        case .ended, .superseded, .cancelled, .cancelling, .unrecorded: false
        }
    }

    var body: some View {
        let words = AgentTranscriptSheetText.turnEnding(ending.outcome)
        VStack(alignment: .leading, spacing: 3) {
            Text(words.title)
                .font(FreesideFont.readerChoice)
                .foregroundStyle(isTroubled ? Color.waxText : Color.ink)
            if let detail = words.detail {
                Text(verbatim: detail).foregroundStyle(Color.ink)
            }
            if let usage = ending.usage.flatMap(AgentTranscriptSheetText.usage) {
                Text(usage).foregroundStyle(Color.inkDim)
            }
        }
        .fixedSize(horizontal: false, vertical: true)
        .accessibilityElement(children: .combine)
    }
}

struct TranscriptNoteRow: View {
    let text: String

    var body: some View {
        Text(verbatim: text)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
    }
}
