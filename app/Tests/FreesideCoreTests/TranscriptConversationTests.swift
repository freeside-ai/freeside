import Foundation
import FreesideAPI
import Testing

@testable import FreesideCore
@testable import FreesideModel

struct TranscriptConversationTests {
    private typealias Presentation = AgentTranscriptPresentation

    private static func prompt(_ id: Int, _ text: String) -> String {
        #"{"dir":"out","msg":{"jsonrpc":"2.0","id":\#(id),"method":"session/prompt","params":{"prompt":[{"type":"text","text":"\#(text)"}]}}}"#
    }

    private static func say(_ text: String) -> String {
        #"{"dir":"in","msg":{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"\#(text)"}}}}}"#
    }

    private static func ended(_ id: Int) -> String {
        #"{"dir":"in","msg":{"jsonrpc":"2.0","id":\#(id),"result":{"stopReason":"end_turn"}}}"#
    }

    private static func read(_ lines: [String]) -> Presentation {
        Presentation(bytes: Array((lines.joined(separator: "\n") + "\n").utf8), streamEnded: true, format: .acp)
    }

    private static func message(
        _ ordinal: Int64, _ text: String, _ state: Components.Schemas.OperatorMessageState = .delivered
    ) -> Components.Schemas.OperatorMessage {
        .init(
            command_id: "m\(ordinal)", sender: "device:d", run_id: "r", invocation_id: "i", text: text,
            ordinal: ordinal, recorded_at: Date(timeIntervalSince1970: 0), state: state,
            settled_at: nil, refusal: nil)
    }

    private static func summary(_ rows: [TranscriptConversation.Row]) -> [String] {
        rows.map { row in
            switch row {
            case .operatorMessage(let message): message.command_id
            case .entry(.prompt(_, let text)): "prompt \(text)"
            case .entry(.message(_, let text)): text
            case .entry(.turnEnding): "ending"
            case .entry: "other"
            }
        }
    }

    @Test func eachPromptIsDrawnOnceAndDeliveredMessagesSitWhereTheyWereSent() {
        let value = Self.read([
            Self.prompt(3, "Fix it."), Self.say("On it."), Self.prompt(4, #"Also vet.\n\nAnd test."#),
            Self.say("Vetted."), Self.ended(4), Self.prompt(5, "Wrap up."), Self.ended(5),
        ])
        let messages = [
            Self.message(1, "Also vet."), Self.message(2, "And test."), Self.message(3, "Too late.", .refused),
            Self.message(4, "Waiting.", .recorded),
        ]
        let conversation = TranscriptConversation(
            presentation: value, prompt: "Fix it.\n", operatorMessages: messages)
        #expect(
            Self.summary(conversation.rows) == [
                "On it.", "ending", "m1", "m2", "Vetted.", "ending", "prompt Wrap up.", "ending",
            ])
        #expect(Self.summary(conversation.shown) == ["prompt Wrap up.", "ending"])
        #expect(conversation.foldedEndings == [.superseded, .ended])
        #expect(conversation.trailing.map(\.command_id) == ["m3", "m4"])
    }

    @Test func aSingleTurnIsNeverFoldedAway() {
        let value = Self.read([Self.prompt(3, "Fix it."), Self.say("Done."), Self.ended(3)])
        let repeated = TranscriptConversation(presentation: value, prompt: "Fix it.", operatorMessages: [])
        #expect(repeated.folded.isEmpty)
        #expect(Self.summary(repeated.shown) == ["Done.", "ending"])
        let different = TranscriptConversation(presentation: value, prompt: "Something else", operatorMessages: [])
        #expect(Self.summary(different.shown) == ["prompt Fix it.", "Done.", "ending"])
    }

    @Test func aStreamWithoutTurnsKeepsItsMessagesAfterItsRecords() {
        let claude = Presentation(
            bytes: Array(RunFixtures.runningTranscript.utf8), streamEnded: true, format: .claude)
        let conversation = TranscriptConversation(
            presentation: claude, prompt: "Fix it.", operatorMessages: [Self.message(1, "Also vet.")])
        #expect(conversation.rows == claude.entries.map(TranscriptConversation.Row.entry))
        #expect(conversation.shown.isEmpty)
        #expect(conversation.trailing.map(\.command_id) == ["m1"])
    }

    @Test func aKeptACPTranscriptDoesNotGuessTheInvocationsOutcome() {
        let ended = Array((Self.prompt(3, "Go.") + "\n" + Self.ended(3) + "\n").utf8)
        #expect(RunningTranscriptSheet.unreportedOutcome(bytes: ended, format: .acp) == .ended)
        #expect(RunningTranscriptSheet.unreportedOutcome(bytes: ended, format: .raw) == .finished)
        #expect(RunningTranscriptSheet.unreportedOutcome(bytes: ended, format: .claude) == .failed)
        #expect(RunningTranscriptSheet.shownOutcome(kept: .ended, reported: nil) == .ended)
        #expect(RunningTranscriptSheet.shownOutcome(kept: .ended, reported: .failed) == .failed)
        #expect(RunningTranscriptSheet.shownOutcome(kept: .finished, reported: .failed) == .finished)
        #expect(RunningTranscriptSheet.shownOutcome(kept: nil, reported: .finished) == .running)
    }

    @Test @MainActor func foldedTurnsAreCountedByTheirEnding() {
        let locale = Locale(identifier: "en_US")
        #expect(
            AgentTranscriptSheetText.worked(960, foldedTurns: [.superseded, .refused, .declined], locale: locale)
                == "Worked for 16m · 3 earlier turns: 1 replaced, 2 refused")
        #expect(
            AgentTranscriptSheetText.worked(960, foldedTurns: [], locale: locale)
                == AgentTranscriptSheetText.worked(960, locale: locale))
    }

    @Test func aPolicyReasonThatDisagreesWithItsAnswerIsShownWhole() throws {
        func label(_ option: String, _ policy: String) throws -> String {
            let lines = [
                #"{"dir":"in","msg":{"jsonrpc":"2.0","id":0,"method":"session/request_permission","params":{"options":[{"optionId":"allow","kind":"allow_once"},{"optionId":"deny","kind":"reject_once"}],"toolCall":{"toolCallId":"c1"}}}}"#,
                #"{"dir":"out","msg":{"jsonrpc":"2.0","id":0,"result":{"outcome":{"outcome":"selected","optionId":"\#(option)"}}},"policy":"\#(policy)"}"#,
            ]
            guard case .toolCall(let call)? = Self.read(lines).entries.first else { return "" }
            return AgentTranscriptSheetText.permission(try #require(call.permissions.first))
        }
        let agreed = try label("deny", "rejected: not a read")
        #expect(agreed.hasSuffix(": not a read") && !agreed.contains("rejected"))
        let disagreed = try label("allow", "rejected: not a read")
        #expect(disagreed.hasSuffix(": rejected: not a read"))
    }
}
