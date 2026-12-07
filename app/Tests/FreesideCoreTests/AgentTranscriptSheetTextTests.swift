import Foundation
import FreesideAPI
import Testing

@testable import FreesideCore

struct AgentTranscriptSheetTextTests {
    @Test func agentLinksAreInertAndShowTheirDestination() {
        let text = AgentTranscriptSheetText.inertMarkdown(
            "See [the fix](https://example.com/a) and <https://example.com/b>, in `rig/`.")
        #expect(
            String(text.characters)
                == "See the fix (https://example.com/a) and https://example.com/b, in rig/.")
        #expect(text.runs.allSatisfy { $0.link == nil })
        #expect(text.runs.contains { $0.inlinePresentationIntent?.contains(.code) == true })
    }

    @Test func anOperatorMessageIsDrawnVerbatim() {
        let typed = "See [the fix](https://example.com/a), ![shot](https://example.com/s.png), and **this**."
        let text = AgentTranscriptSheetText.operatorMessage(typed)
        #expect(String(text.characters) == typed)
        #expect(text.runs.count == 1)
        #expect(text.runs.allSatisfy { $0.link == nil && $0.imageURL == nil && $0.inlinePresentationIntent == nil })
        let message = Components.Schemas.OperatorMessage(
            command_id: "m", sender: "device:d", run_id: "r", invocation_id: "i", text: typed, ordinal: 1,
            recorded_at: Date(timeIntervalSince1970: 0), state: .refused,
            settled_at: Date(timeIntervalSince1970: 1), refusal: .init(value1: .input_closed))
        #expect(
            AgentTranscriptSheetText.operatorMessageCaption(message)
                == "You · Refused: The agent had finished its turn and stopped taking messages")
    }

    @Test func theRunningClockCountsToTheSecondAndDropsAnUnknownTime() {
        let locale = Locale(identifier: "en_US")
        #expect(AgentTranscriptSheetText.working(4 * 60 + 12.7, locale: locale) == "Working for 4m 12s")
        #expect(AgentTranscriptSheetText.working(-3, locale: locale) == "Working for 0s")
        #expect(AgentTranscriptSheetText.working(nil, locale: locale) == "Working")
    }
}
