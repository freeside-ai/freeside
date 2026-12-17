import Foundation
import FreesideAPI

public struct AgentQuestionPresentation: Equatable, Sendable {
    public struct Option: Equatable, Sendable {
        public let label: String
        public let tradeoffs: String
        public let recommended: Bool
        public let number: Int
    }

    public struct Decision: Equatable, Sendable {
        public let question: String
        public let whyBlocking: String
        public let options: [Option]
        public let recommendation: String
        public let previousAnswer: PreviousAnswer?

        public var previousChoice: Choice? {
            switch previousAnswer {
            case .option(let label)?: .option(label)
            case .note?: .other
            case nil: nil
            }
        }
    }

    public enum PreviousAnswer: Equatable, Sendable {
        case option(String)
        case note(String)

        public var text: String {
            switch self {
            case .option(let label), .note(let label): label
            }
        }
    }

    public enum Choice: Hashable, Sendable {
        case option(String)
        case other
    }

    public static let otherAnswerLabel = "Other answer"
    public static let writeOwnAnswerLabel = "Write Your Own Answer"

    public let stage: Components.Schemas.StageName
    public let kind: Components.Schemas.BlockedKind?
    public let decisions: [Decision]
    public let scopeConflict: Components.Schemas.ScopeConflictFacts?

    public init?(_ item: Components.Schemas.AttentionItem) {
        guard item._type == .agent_question, let facts = item.agent_question?.value1 else {
            return nil
        }
        stage = facts.stage
        kind = facts.kind?.value1
        scopeConflict = facts.scope_conflict?.value1
        let previous = Dictionary(
            (facts.previous_answers ?? []).compactMap { answer -> (Int, PreviousAnswer)? in
                if let label = answer.option_label { return (answer.decision_index, .option(label)) }
                if let note = answer.note { return (answer.decision_index, .note(note)) }
                return nil
            },
            uniquingKeysWith: { first, _ in first })
        decisions = facts.decisions.enumerated().map { index, decision in
            Decision(
                question: decision.question,
                whyBlocking: decision.why_blocking,
                options: Self.recommendedFirst(
                    decision.options.enumerated().map { index, option in
                        Option(
                            label: option.label, tradeoffs: option.tradeoffs,
                            recommended: option.label == decision.recommendation, number: index + 1)
                    }),
                recommendation: decision.recommendation,
                previousAnswer: previous[index])
        }
    }

    public var previousChoices: [Int: Choice] {
        var choices: [Int: Choice] = [:]
        for (index, decision) in decisions.enumerated() {
            choices[index] = decision.previousChoice
        }
        return choices
    }

    public func choices(picked: [Int: Choice]) -> [Int: Choice] {
        previousChoices.merging(picked) { _, picked in picked }
    }

    public func previousNote(_ choices: [Int: Choice]) -> String? {
        var notes: [String] = []
        for (index, decision) in decisions.enumerated() {
            guard choices[index] == .other, case .note(let note)? = decision.previousAnswer,
                !notes.contains(note)
            else { continue }
            notes.append(note)
        }
        return notes.isEmpty ? nil : notes.joined(separator: "\n\n")
    }

    static func recommendedFirst(_ options: [Option]) -> [Option] {
        options.filter(\.recommended) + options.filter { !$0.recommended }
    }

    public func answers(_ choices: [Int: Choice]) -> [Components.Schemas.QuestionAnswer]? {
        var answers: [Components.Schemas.QuestionAnswer] = []
        for index in decisions.indices {
            guard let answer = answer(at: index, choices) else { return nil }
            answers.append(answer)
        }
        return answers.isEmpty ? nil : answers
    }

    func answer(at index: Int, _ choices: [Int: Choice]) -> Components.Schemas.QuestionAnswer? {
        guard decisions.indices.contains(index) else { return nil }
        switch choices[index] {
        case .option(let label)?:
            guard decisions[index].options.contains(where: { $0.label == label }) else { return nil }
            return .init(decision_index: index, option_label: label)
        case .other?:
            return .init(decision_index: index, option_label: nil)
        case nil:
            return nil
        }
    }

    public func isAnswered(_ index: Int, _ choices: [Int: Choice]) -> Bool {
        answer(at: index, choices) != nil
    }

    public enum SubmittedAnswer: Equatable, Sendable {
        case perQuestion([String], note: String?)
        case message(String)
        case unavailable
    }

    public static let answerInNote = "Your own answer, in the note below"
    public static let submittedAnswerUnavailable =
        "The record includes the action, but the answer text is unavailable."

    public static func submittedAnswer(
        for item: Components.Schemas.AttentionItem, record: Components.Schemas.CommandRecord?
    ) -> SubmittedAnswer? {
        guard item._type == .agent_question, item.status != .open,
            let decision = item.conclusion?.value1.decision?.value1,
            decision.action == .answer_and_retry || decision.action == .answer_without_retry
        else { return nil }
        guard let record, record.item_id == item.id, record.command_id == decision.command_id,
            !record.message.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        else { return .unavailable }
        return AgentQuestionPresentation(item)?.perQuestionAnswer(record) ?? .message(record.message)
    }

    private func perQuestionAnswer(_ record: Components.Schemas.CommandRecord) -> SubmittedAnswer? {
        guard let answers = record.question_answers?.sorted(by: { $0.decision_index < $1.decision_index }),
            !decisions.isEmpty, answers.map(\.decision_index) == Array(decisions.indices)
        else { return nil }
        let choices = Components.Schemas.QuestionAnswer.renderedChoices(answers)
        guard record.message.hasPrefix(choices) else { return nil }
        let note = record.message.dropFirst(choices.count).trimmingCharacters(in: .whitespacesAndNewlines)
        if answers.map(\.option_label) == [nil], !note.isEmpty { return .perQuestion([note], note: nil) }
        return .perQuestion(
            answers.map { $0.option_label ?? Self.answerInNote }, note: note.isEmpty ? nil : note)
    }

    public struct PickProgress: Equatable, Sendable {
        public let count: String
        public let prompt: String
    }

    public func pickProgress(_ choices: [Int: Choice]) -> PickProgress? {
        guard decisions.count > 1,
            let firstUnanswered = decisions.indices.first(where: { !isAnswered($0, choices) })
        else { return nil }
        let answered = decisions.indices.filter { isAnswered($0, choices) }.count
        return PickProgress(
            count: "\(answered) of \(decisions.count) choices selected",
            prompt: "Choose an answer to question \(firstUnanswered + 1) to continue.")
    }

    public static func needsNote(_ answers: [Components.Schemas.QuestionAnswer]) -> Bool {
        answers.contains { $0.option_label == nil }
    }

    public static func choiceLines(_ answers: [Components.Schemas.QuestionAnswer]) -> [String] {
        answers.map { "Decision \($0.decision_index + 1): \($0.option_label ?? otherAnswerLabel)" }
    }

    public static func confirmLabel(
        _ action: Components.Schemas.Action, answers: [Components.Schemas.QuestionAnswer]
    ) -> String {
        let verb = action == .answer_without_retry ? "Record" : "Answer and Retry"
        guard answers.count == 1, let answer = answers.first else {
            return "\(verb) with \(answers.count) Answers"
        }
        let choice = answer.option_label ?? otherAnswerLabel
        let shown = choice.count > 40 ? choice.prefix(39) + "\u{2026}" : Substring(choice)
        return "\(verb): \(shown)"
    }

    public var kindLabel: String? {
        kind.map(Self.kindLabel)
    }

    static func kindLabel(_ kind: Components.Schemas.BlockedKind) -> String {
        switch kind {
        case .specification_contradiction: return "Specification contradiction"
        case .owner_decision: return "Owner decision"
        case .scope_expansion: return "Scope expansion"
        case .capability_unavailable: return "Capability unavailable"
        case .commit_plan_collision: return "Commit plan collision"
        case .unknown: return "Unrecognized blocker"
        }
    }

    public static func answerRoutes(
        for item: Components.Schemas.AttentionItem?
    ) -> [Components.Schemas.AnswerRoute] {
        guard let item, let presentation = AgentQuestionPresentation(item),
            presentation.stage == .implementation, presentation.scopeConflict == nil
        else { return [] }
        return [.retry_implementation, .revise_specification]
    }

    public static func answerRoute(
        for item: Components.Schemas.AttentionItem?
    ) -> Components.Schemas.AnswerRoute? {
        answerRoutes(for: item).first
    }

    public static func answerRouteLabel(_ route: Components.Schemas.AnswerRoute) -> String {
        switch route {
        case .retry_implementation: return "Retry the implementer"
        case .revise_specification: return "Revise the specification"
        case .unknown: return "Unrecognized route"
        }
    }
}
