import FreesideAPI
import Testing

@testable import FreesideModel

struct AgentQuestionPresentationTests {
    @Test func scopeConflictKeepsFactsAndOmitsRetryRoute() throws {
        let item = AttentionFixtures.scopeConflictQuestion().item
        let presentation = try #require(AgentQuestionPresentation(item))
        #expect(presentation.scopeConflict?.paths == ["AGENTS.md"])
        #expect(presentation.scopeConflict?.declared_paths == ["devlog/*.md", "src/*.ts"])
        #expect(AgentQuestionPresentation.answerRoute(for: item) == nil)
        #expect(AgentQuestionPresentation.answerRoutes(for: item) == [])
        #expect(item.requested_decision == [.answer_without_retry, .stop])
        #expect(AttentionFixtures.scopeKeptReady().item.scope_decision?.value1.paths == ["AGENTS.md"])
    }
    @Test func presentsTypedDecisionsWithTheRecommendationMarked() throws {
        let item = AttentionFixtures.fixture(type: .agent_question).item
        let presentation = try #require(AgentQuestionPresentation(item))

        #expect(presentation.stage == .implementation)
        #expect(presentation.kindLabel == "Owner decision")
        #expect(presentation.decisions.count == AttentionFixtures.agentQuestionDecisions.count)
        let decision = try #require(presentation.decisions.first)
        #expect(decision.question == "Which order should the migration run in?")
        #expect(decision.options.map(\.recommended) == [true, false])
        #expect(decision.options.map(\.label) == ["Store first, then API", "API first, then store"])
        #expect(AgentQuestionPresentation.answerRoute(for: item) == .retry_implementation)
        #expect(
            AgentQuestionPresentation.answerRoutes(for: item)
                == [.retry_implementation, .revise_specification])
        #expect(AgentQuestionPresentation.answerRouteLabel(.retry_implementation) == "Retry the implementer")
        #expect(AgentQuestionPresentation.answerRouteLabel(.revise_specification) == "Revise the specification")
    }

    @Test func specificationStageCarriesNoKindAndNoRoute() throws {
        var item = AttentionFixtures.fixture(type: .agent_question).item
        item.agent_question = .init(
            value1: .init(
                stage: .specification, invocation_id: "inv-specify-1", kind: nil,
                decisions: AttentionFixtures.agentQuestionDecisions))
        let presentation = try #require(AgentQuestionPresentation(item))

        #expect(presentation.stage == .specification)
        #expect(presentation.kindLabel == nil)
        #expect(AgentQuestionPresentation.answerRoute(for: item) == nil)
        #expect(AgentQuestionPresentation.answerRoutes(for: item) == [])
    }

    @Test func otherTypesAndMissingFactsPresentNothing() {
        let approval = AttentionFixtures.fixture(type: .spec_approval).item
        #expect(AgentQuestionPresentation(approval) == nil)
        #expect(AgentQuestionPresentation.answerRoute(for: approval) == nil)
        #expect(AgentQuestionPresentation.answerRoute(for: nil) == nil)
        #expect(AgentQuestionPresentation.answerRoutes(for: approval) == [])
        #expect(AgentQuestionPresentation.answerRoutes(for: nil) == [])
    }
}

extension AgentQuestionPresentationTests {
    @Test func drawsTheRecommendedOptionFirstAndKeepsTheRestInOrder() throws {
        let item = AttentionFixtures.longQuestion().item
        let presentation = try #require(AgentQuestionPresentation(item))
        #expect(
            presentation.decisions.map { $0.options.map(\.label) } == [
                ["Copy to a new table, then switch readers", "Rewrite rows in place"],
                ["Translate for one release", "Reject the old shape", "Translate indefinitely"],
            ])
        #expect(presentation.decisions.map { $0.options.map(\.number) } == [[2, 1], [2, 1, 3]])
        #expect(item.agent_question?.value1.decisions[0].options[0].label == "Rewrite rows in place")
    }

    @Test func answersNeedAValidChoiceForEveryDecision() throws {
        let presentation = try #require(AgentQuestionPresentation(AttentionFixtures.longQuestion().item))
        let first = AgentQuestionPresentation.Choice.option("Rewrite rows in place")
        #expect(presentation.answers([:]) == nil)
        #expect(presentation.answers([0: first]) == nil)
        #expect(presentation.answers([0: first, 1: .option("Rewrite rows in place")]) == nil)
        #expect(presentation.answers([0: first, 2: .other]) == nil)

        let answers = try #require(presentation.answers([1: .other, 0: first]))
        #expect(
            answers == [
                .init(decision_index: 0, option_label: "Rewrite rows in place"),
                .init(decision_index: 1, option_label: nil),
            ])
        #expect(AgentQuestionPresentation.needsNote(answers))
        #expect(!AgentQuestionPresentation.needsNote([answers[0]]))
        #expect(
            AgentQuestionPresentation.choiceLines(answers)
                == ["Decision 1: Rewrite rows in place", "Decision 2: Other answer"])
    }

    @Test func confirmLabelNamesTheOneChoiceOrCountsThem() {
        let one: [Components.Schemas.QuestionAnswer] = [.init(decision_index: 0, option_label: "Store first, then API")]
        #expect(
            AgentQuestionPresentation.confirmLabel(.answer_and_retry, answers: one)
                == "Answer and Retry: Store first, then API")
        #expect(
            AgentQuestionPresentation.confirmLabel(
                .answer_without_retry, answers: [.init(decision_index: 0, option_label: nil)])
                == "Record: Other answer")
        let long = String(repeating: "x", count: 41)
        #expect(
            AgentQuestionPresentation.confirmLabel(
                .answer_and_retry, answers: [.init(decision_index: 0, option_label: long)])
                == "Answer and Retry: \(String(repeating: "x", count: 39))\u{2026}")
        #expect(
            AgentQuestionPresentation.confirmLabel(
                .answer_without_retry, answers: one + [.init(decision_index: 1, option_label: nil)])
                == "Record with 2 Answers")
    }
}

extension AgentQuestionPresentationTests {
    @Test func previousAnswersStartAsTheChoicesAndAPickReplacesThem() throws {
        let item = AttentionFixtures.previouslyAnsweredQuestion().item
        let presentation = try #require(AgentQuestionPresentation(item))
        #expect(
            presentation.decisions.map(\.previousAnswer) == [
                .option("Rewrite rows in place"), .note(AttentionFixtures.previousTypedAnswer),
            ])
        #expect(presentation.previousChoices == [0: .option("Rewrite rows in place"), 1: .other])
        #expect(presentation.previousNote(presentation.previousChoices) == AttentionFixtures.previousTypedAnswer)
        let answers = try #require(presentation.answers(presentation.choices(picked: [:])))
        #expect(
            answers == [
                .init(decision_index: 0, option_label: "Rewrite rows in place"),
                .init(decision_index: 1, option_label: nil),
            ])

        let picked = presentation.choices(picked: [1: .option("Reject the old shape")])
        #expect(picked == [0: .option("Rewrite rows in place"), 1: .option("Reject the old shape")])
        #expect(presentation.previousNote(picked) == nil)
    }

    @Test func aQuestionWithoutPreviousAnswersStartsUnchosen() throws {
        let presentation = try #require(AgentQuestionPresentation(AttentionFixtures.longQuestion().item))
        #expect(presentation.decisions.allSatisfy { $0.previousAnswer == nil })
        #expect(presentation.previousChoices.isEmpty)
        #expect(presentation.previousNote(presentation.choices(picked: [0: .other, 1: .other])) == nil)
    }
}

extension AgentQuestionPresentationTests {
    @Test func pickProgressCountsChoicesAndNamesTheFirstUnansweredQuestion() throws {
        let presentation = try #require(AgentQuestionPresentation(AttentionFixtures.longQuestion().item))
        #expect(
            presentation.pickProgress([:])
                == .init(count: "0 of 2 choices selected", prompt: "Choose an answer to question 1 to continue."))
        #expect(
            presentation.pickProgress([0: .option("Rewrite rows in place")])
                == .init(count: "1 of 2 choices selected", prompt: "Choose an answer to question 2 to continue."))
        #expect(
            presentation.pickProgress([1: .other])
                == .init(count: "1 of 2 choices selected", prompt: "Choose an answer to question 1 to continue."))
        let all: [Int: AgentQuestionPresentation.Choice] = [0: .option("Rewrite rows in place"), 1: .other]
        #expect(presentation.pickProgress(all) == nil)
        #expect(presentation.answers(all) != nil)
    }

    @Test func aStaleOptionLabelIsNotAnAnswer() throws {
        let presentation = try #require(AgentQuestionPresentation(AttentionFixtures.longQuestion().item))
        let stale: [Int: AgentQuestionPresentation.Choice] = [
            0: .option("Rewrite rows in place"), 1: .option("Rewrite rows in place"),
        ]
        #expect(presentation.isAnswered(0, stale))
        #expect(!presentation.isAnswered(1, stale))
        #expect(presentation.pickProgress(stale)?.prompt == "Choose an answer to question 2 to continue.")
        #expect(presentation.answers(stale) == nil)
    }

    @Test func aOneDecisionOrPrefilledQuestionHasNoProgressLine() throws {
        let one = try #require(AgentQuestionPresentation(AttentionFixtures.fixture(type: .agent_question).item))
        #expect(one.decisions.count == 1)
        #expect(one.pickProgress([:]) == nil)

        let previous = try #require(
            AgentQuestionPresentation(AttentionFixtures.previouslyAnsweredQuestion().item))
        let choices = previous.choices(picked: [:])
        #expect(previous.decisions.indices.allSatisfy { previous.isAnswered($0, choices) })
        #expect(previous.pickProgress(choices) == nil)
    }
}

extension AgentQuestionPresentationTests {
    private static let commandID = "cmd-answer"
    private static let answers: [Components.Schemas.QuestionAnswer] = [
        .init(decision_index: 0, option_label: "Rewrite rows in place"),
        .init(decision_index: 1, option_label: nil),
    ]

    private func answered(
        _ action: Components.Schemas.Action = .answer_and_retry
    ) -> Components.Schemas.AttentionItem {
        AttentionFixtures.closedByDecision(
            AttentionFixtures.longQuestion(), id: "item-long-question", status: .resolved, after: 60,
            commandID: Self.commandID, action: action, deviceID: DeviceFixtures.currentDeviceID,
            deviceName: "This Mac"
        ).item
    }

    private func record(
        _ message: String, answers: [Components.Schemas.QuestionAnswer]? = nil,
        itemID: String = "item-long-question", commandID: String = commandID
    ) -> Components.Schemas.CommandRecord {
        .init(
            kind: .decision, command_id: commandID, device_id: DeviceFixtures.currentDeviceID, item_id: itemID,
            item_version: 1, pr_head_sha: "cafebabe", artifact_digests: [], action: .answer_and_retry,
            message: message, attachments: [], question_answers: answers)
    }

    @Test func aSubmittedAnswerSitsWithTheQuestionItAnswered() throws {
        let message = try #require(
            Components.Schemas.QuestionAnswer.renderedMessage(Self.answers, note: "Keep both for a week."))
        #expect(
            AgentQuestionPresentation.submittedAnswer(for: answered(), record: record(message, answers: Self.answers))
                == .perQuestion(
                    ["Rewrite rows in place", AgentQuestionPresentation.answerInNote],
                    note: "Keep both for a week."))
        #expect(
            AgentQuestionPresentation.submittedAnswer(for: answered(), record: record("Do the safe one."))
                == .message("Do the safe one."))
    }

    @Test func aMissingAnswerIsNeverFilledFromTheRecommendation() throws {
        let message = try #require(
            Components.Schemas.QuestionAnswer.renderedMessage(Self.answers, note: "Keep both for a week."))
        for unusable in [
            nil, record(""), record(message, answers: Self.answers, itemID: "item-other"),
            record(message, answers: Self.answers, commandID: "cmd-other"),
        ] {
            #expect(
                AgentQuestionPresentation.submittedAnswer(for: answered(), record: unusable) == .unavailable)
        }
    }

    @Test func onlyAClosedAnswerReadsAsSubmitted() {
        let open = AttentionFixtures.longQuestion().item
        #expect(AgentQuestionPresentation.submittedAnswer(for: open, record: record("Do the safe one.")) == nil)
        #expect(
            AgentQuestionPresentation.submittedAnswer(for: answered(.stop), record: record("Do the safe one."))
                == nil)
    }
}
