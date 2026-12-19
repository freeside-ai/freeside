import Foundation
import FreesideAPI
import FreesideModel

struct TranscriptConversation {
    enum Row: Identifiable, Equatable {
        case entry(AgentTranscriptPresentation.Entry)
        case operatorMessage(Components.Schemas.OperatorMessage)

        var id: String {
            switch self {
            case .entry(let entry): "entry-\(entry.id)"
            case .operatorMessage(let message): "message-\(message.command_id)"
            }
        }
    }

    let folded: [Row]
    let shown: [Row]
    let trailing: [Components.Schemas.OperatorMessage]

    var rows: [Row] { folded + shown }

    var foldedEndings: [AgentTranscriptPresentation.TurnEnding.Outcome] { Self.endings(folded) }

    init(
        presentation: AgentTranscriptPresentation, prompt: String?,
        operatorMessages: [Components.Schemas.OperatorMessage]
    ) {
        guard presentation.reportsTurns else {
            folded = presentation.entries.map(Row.entry)
            shown = []
            trailing = operatorMessages
            return
        }
        var rows: [Row] = []
        var lastTurnStart = 0
        var unplaced = operatorMessages.filter { $0.state != .refused }.sorted { $0.ordinal < $1.ordinal }
        var placed: Set<String> = []
        var isFirstPrompt = true
        for entry in presentation.entries {
            guard case .prompt(_, let text) = entry else {
                rows.append(.entry(entry))
                continue
            }
            lastTurnStart = rows.count
            let repeatsHeader = isFirstPrompt && prompt.map { Self.trimmed($0) == Self.trimmed(text) } == true
            isFirstPrompt = false
            if repeatsHeader { continue }
            guard let run = Self.run(of: unplaced, joinedAs: text) else {
                rows.append(.entry(entry))
                continue
            }
            rows += unplaced[run].map(Row.operatorMessage)
            placed.formUnion(unplaced[run].map(\.command_id))
            unplaced.removeFirst(run.upperBound)
        }
        let earlier = Array(rows[..<lastTurnStart])
        let foldsEarlier = !Self.endings(earlier).isEmpty
        folded = foldsEarlier ? earlier : []
        shown = foldsEarlier ? Array(rows[lastTurnStart...]) : rows
        trailing = operatorMessages.filter { !placed.contains($0.command_id) }
    }

    private static func endings(_ rows: [Row]) -> [AgentTranscriptPresentation.TurnEnding.Outcome] {
        rows.compactMap { row in
            if case .entry(.turnEnding(let ending)) = row { return ending.outcome }
            return nil
        }
    }

    private static func run(
        of messages: [Components.Schemas.OperatorMessage], joinedAs text: String
    ) -> Range<Int>? {
        for start in messages.indices {
            var joined = messages[start].text
            var end = start + 1
            while joined != text, end < messages.count, text.hasPrefix(joined) {
                joined += "\n\n" + messages[end].text
                end += 1
            }
            if joined == text { return start..<end }
        }
        return nil
    }

    private static func trimmed(_ text: String) -> String {
        text.trimmingCharacters(in: .whitespacesAndNewlines)
    }
}
