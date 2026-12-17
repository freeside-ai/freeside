import Foundation

public struct AgentQuestionDraft: Equatable, Sendable {
    private struct Pick: Equatable, Sendable {
        let choice: AgentQuestionPresentation.Choice
        let decision: AgentQuestionPresentation.Decision
    }

    private var picks: [Int: Pick] = [:]
    public private(set) var activeQuestion: Int?
    public var note: String?

    public init() {}

    public func choices(in presentation: AgentQuestionPresentation) -> [Int: AgentQuestionPresentation.Choice] {
        presentation.choices(picked: picked(in: presentation))
    }

    public func compactAnswer(at index: Int, in presentation: AgentQuestionPresentation) -> String? {
        guard presentation.decisions.count > 1, activeQuestion != index,
            case .option(let label)? = picked(in: presentation)[index]
        else { return nil }
        return label
    }

    public mutating func pick(
        _ choice: AgentQuestionPresentation.Choice, at index: Int, in presentation: AgentQuestionPresentation
    ) {
        guard presentation.decisions.indices.contains(index) else { return }
        picks[index] = Pick(choice: choice, decision: presentation.decisions[index])
        activeQuestion = index
    }

    public mutating func moveOn(from index: Int, in presentation: AgentQuestionPresentation) -> Int? {
        let picked = picked(in: presentation)
        guard case .option? = picked[index] else { return nil }
        let others = presentation.decisions.indices
        guard
            let next = (others.filter { $0 > index } + others.filter { $0 < index })
                .first(where: { picked[$0] == nil })
        else { return nil }
        activeQuestion = next
        return next
    }

    public mutating func activate(_ index: Int) {
        activeQuestion = index
    }

    public var writtenNote: String? {
        let trimmed = note?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        return trimmed.isEmpty ? nil : trimmed
    }

    private func picked(in presentation: AgentQuestionPresentation) -> [Int: AgentQuestionPresentation.Choice] {
        picks.filter { index, pick in
            presentation.decisions.indices.contains(index) && presentation.decisions[index] == pick.decision
        }
        .mapValues(\.choice)
    }
}
