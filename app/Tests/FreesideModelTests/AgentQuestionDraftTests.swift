import FreesideAPI
import Testing

@testable import FreesideModel

struct AgentQuestionDraftTests {
    private let copy = AgentQuestionPresentation.Choice.option("Copy to a new table, then switch readers")
    private let translate = AgentQuestionPresentation.Choice.option("Translate for one release")

    private func questions() throws -> AgentQuestionPresentation {
        try #require(AgentQuestionPresentation(AttentionFixtures.longQuestion().item))
    }

    @Test func aPickedAnswerTurnsCompactOnlyOnceTheOperatorMovesOn() throws {
        let questions = try questions()
        var draft = AgentQuestionDraft()
        draft.pick(copy, at: 0, in: questions)
        #expect(draft.compactAnswer(at: 0, in: questions) == nil)

        #expect(draft.moveOn(from: 0, in: questions) == 1)
        #expect(draft.compactAnswer(at: 0, in: questions) == "Copy to a new table, then switch readers")
        #expect(draft.compactAnswer(at: 1, in: questions) == nil)

        draft.pick(translate, at: 1, in: questions)
        #expect(draft.moveOn(from: 1, in: questions) == nil)
        #expect(draft.compactAnswer(at: 1, in: questions) == nil)
    }

    @Test func reopeningKeepsEveryPickAndTheSharedNote() throws {
        let questions = try questions()
        var draft = AgentQuestionDraft()
        draft.pick(copy, at: 0, in: questions)
        draft.pick(translate, at: 1, in: questions)
        draft.note = "Keep the old table."

        draft.activate(0)
        #expect(draft.compactAnswer(at: 0, in: questions) == nil)
        #expect(draft.compactAnswer(at: 1, in: questions) == "Translate for one release")
        draft.pick(.option("Rewrite rows in place"), at: 0, in: questions)
        #expect(draft.choices(in: questions) == [0: .option("Rewrite rows in place"), 1: translate])
        #expect(draft.note == "Keep the old table.")
    }

    @Test func aRecommendationAPriorAnswerOrAnOwnAnswerNeverReadsAsAPickedOption() throws {
        let questions = try questions()
        var draft = AgentQuestionDraft()
        draft.activate(1)
        #expect(draft.compactAnswer(at: 0, in: questions) == nil)

        let before = try #require(AgentQuestionPresentation(AttentionFixtures.previouslyAnsweredQuestion().item))
        #expect(draft.choices(in: before)[0] == .option("Rewrite rows in place"))
        #expect(draft.compactAnswer(at: 0, in: before) == nil)

        draft.pick(.other, at: 0, in: questions)
        #expect(draft.moveOn(from: 0, in: questions) == nil)
        draft.activate(1)
        #expect(draft.compactAnswer(at: 0, in: questions) == nil)
        #expect(draft.choices(in: questions) == [0: .other])
    }

    @Test func aPickNeverCarriesOverToADifferentQuestion() throws {
        let questions = try questions()
        var draft = AgentQuestionDraft()
        draft.pick(copy, at: 0, in: questions)
        draft.pick(.other, at: 1, in: questions)

        var item = AttentionFixtures.longQuestion().item
        var facts = try #require(item.agent_question?.value1)
        facts.decisions[0].question = "Should the importer keep its old checkpoint format?"
        facts.decisions[1].question = "Should old clients be warned first?"
        item.agent_question = .init(value1: facts)
        let revised = try #require(AgentQuestionPresentation(item))
        #expect(draft.choices(in: revised).isEmpty)
        #expect(draft.compactAnswer(at: 0, in: revised) == nil)
        #expect(revised.answers(draft.choices(in: revised)) == nil)
    }

    @Test func aSingleQuestionKeepsItsListOpen() throws {
        let one = try #require(AgentQuestionPresentation(AttentionFixtures.fixture(type: .agent_question).item))
        var draft = AgentQuestionDraft()
        draft.pick(.option("Store first, then API"), at: 0, in: one)
        #expect(draft.moveOn(from: 0, in: one) == nil)
        draft.activate(1)
        #expect(draft.compactAnswer(at: 0, in: one) == nil)
    }
}
