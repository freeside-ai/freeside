import Foundation
import FreesideAPI
import Testing

@testable import FreesideCore

struct AgentTranscriptSheetTextTests {
    /// Agent prose keeps its formatting but no live link, and a label
    /// never hides its destination.
    @Test func agentLinksAreInertAndShowTheirDestination() {
        let text = AgentTranscriptSheetText.inertMarkdown(
            "See [the fix](https://example.com/a) and <https://example.com/b>, in `rig/`.")
        #expect(
            String(text.characters)
                == "See the fix (https://example.com/a) and https://example.com/b, in rig/.")
        #expect(text.runs.allSatisfy { $0.link == nil })
        #expect(text.runs.contains { $0.inlinePresentationIntent?.contains(.code) == true })
    }

    /// An operator's message is the operator's own text, drawn as typed:
    /// no Markdown link, image, or styling is read into it (#3633).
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

    /// The running clock counts to the second and drops a time it can't
    /// know rather than guess one (#1926).
    @Test func theRunningClockCountsToTheSecondAndDropsAnUnknownTime() {
        let locale = Locale(identifier: "en_US")
        #expect(AgentTranscriptSheetText.working(4 * 60 + 12.7, locale: locale) == "Working for 4m 12s")
        #expect(AgentTranscriptSheetText.working(-3, locale: locale) == "Working for 0s")
        #expect(AgentTranscriptSheetText.working(nil, locale: locale) == "Working")
    }
}
