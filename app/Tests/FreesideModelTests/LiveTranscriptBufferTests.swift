import FreesideAPI
import OpenAPIRuntime
import Testing

@testable import FreesideModel

@Suite struct LiveTranscriptBufferTests {
    private static func live(
        _ records: String, start: Int64, end: Int64? = nil, omitted: Bool = false, unreadable: Int = 0
    ) -> Components.Schemas.LiveTranscript {
        .init(
            start: start, end: end ?? start + Int64(records.utf8.count), records: .init(Array(records.utf8)),
            omitted_before: omitted, unreadable_records: unreadable)
    }

    @Test func appendsContiguousAnswers() {
        var buffer = LiveTranscriptBuffer()
        buffer.append(Self.live("{\"a\":1}\n", start: 0))
        buffer.append(Self.live("{\"b\":2}\n", start: 8, end: 40, unreadable: 1))
        #expect(String(decoding: buffer.bytes, as: UTF8.self) == "{\"a\":1}\n{\"b\":2}\n")
        #expect(buffer.end == 40)
        #expect(buffer.unreadableRecords == 1)
        #expect(!buffer.omittedBefore)
    }

    @Test func anAnswerThatSkipsAheadReplacesTheHeldRecords() {
        var buffer = LiveTranscriptBuffer()
        buffer.append(Self.live("{\"a\":1}\n", start: 0))
        buffer.append(Self.live("{\"z\":9}\n", start: 900, omitted: true))
        #expect(String(decoding: buffer.bytes, as: UTF8.self) == "{\"z\":9}\n")
        #expect(buffer.omittedBefore)
        #expect(buffer.end == 908)
    }

    @Test func keepsABoundedTailOfWholeRecords() {
        var buffer = LiveTranscriptBuffer()
        let record = "{\"r\":\"" + String(repeating: "y", count: 1 << 16) + "\"}\n"
        var end: Int64 = 0
        for _ in 0..<(LiveTranscriptBuffer.byteLimit / record.utf8.count + 4) {
            buffer.append(Self.live(record, start: end))
            end = buffer.end
        }
        #expect(buffer.bytes.count <= LiveTranscriptBuffer.byteLimit)
        #expect(buffer.bytes.count % record.utf8.count == 0)
        #expect(buffer.omittedBefore)
    }

    @Test func dropReleasesEverything() {
        var buffer = LiveTranscriptBuffer()
        buffer.append(Self.live("{\"a\":1}\n", start: 0, omitted: false, unreadable: 2))
        buffer.drop()
        #expect(buffer == LiveTranscriptBuffer())
    }

    @Test(arguments: [
        (Components.Schemas.InvocationTranscriptAvailability.available, LiveTranscriptBuffer.Next.keep),
        (.withheld, .withheld),
    ])
    func availableAndWithheldAnswersDropTheHeldRecords(
        availability: Components.Schemas.InvocationTranscriptAvailability, next: LiveTranscriptBuffer.Next
    ) {
        var buffer = LiveTranscriptBuffer()
        #expect(buffer.take(Self.answer(.live, live: Self.live("{\"a\":1}\n", start: 0, unreadable: 1))) == .showLive)
        #expect(!buffer.bytes.isEmpty)
        #expect(buffer.take(Self.answer(availability)) == next)
        #expect(buffer == LiveTranscriptBuffer())
    }

    @Test(arguments: [
        (Components.Schemas.InvocationTranscriptAvailability.unavailable, LiveTranscriptBuffer.Next.notKept),
        (.unknown, .notKept),
    ])
    func unavailableAndUnknownAnswersKeepTheHeldRecords(
        availability: Components.Schemas.InvocationTranscriptAvailability, next: LiveTranscriptBuffer.Next
    ) {
        var buffer = LiveTranscriptBuffer()
        #expect(buffer.take(Self.answer(.live, live: Self.live("{\"a\":1}\n", start: 0, unreadable: 1))) == .showLive)
        let before = buffer
        #expect(!before.bytes.isEmpty)
        #expect(buffer.take(Self.answer(availability)) == next)
        #expect(buffer == before)
    }

    @Test func anUnchangedLiveAnswerSkipsReparsingAfterPresentation() {
        var buffer = LiveTranscriptBuffer()
        #expect(buffer.take(Self.answer(.live, live: Self.live("", start: 0, end: 0))) == .showLive)
        #expect(buffer.presentedFormat == nil)
        let empty = buffer.presentation(format: .claude)
        #expect(buffer.presentedFormat == .claude)
        let afterEmpty = buffer
        #expect(buffer.take(Self.answer(.live, live: Self.live("", start: 0, end: 0))) == .unchanged)
        #expect(buffer == afterEmpty)
        #expect(buffer.presentation(format: .claude) == empty)

        let record = Self.assistantMessage("First update.")
        #expect(buffer.take(Self.answer(.live, live: Self.live(record, start: 0, unreadable: 1))) == .showLive)
        let shown = buffer.presentation(format: .claude)
        let beforePoll = buffer
        #expect(
            buffer.take(Self.answer(.live, live: Self.live("", start: buffer.end, end: buffer.end, unreadable: 1)))
                == .unchanged)
        #expect(buffer == beforePoll)
        #expect(buffer.presentation(format: .claude) == shown)

        #expect(
            buffer.take(Self.answer(.live, live: Self.live("", start: buffer.end, end: buffer.end, unreadable: 2)))
                == .showLive)
        #expect(buffer.unreadableRecords == 2)

        buffer.drop()
        #expect(buffer == LiveTranscriptBuffer())
        #expect(buffer.take(Self.answer(.live, live: Self.live("", start: 0, end: 0))) == .showLive)
    }

    @Test func aChangedFormatReparsesTheHeldRecords() {
        var buffer = LiveTranscriptBuffer()
        let message = #"{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Hi"}]}}"#
        buffer.append(Self.live(message + "\n", start: 0))
        let claude = buffer.presentation(format: .claude)
        #expect(claude.entries.count == 1)
        let raw = buffer.presentation(format: .raw)
        #expect(buffer.presentedFormat == .raw)
        #expect(raw.entries.isEmpty && raw.unreadable.isEmpty)
        #expect(Array(raw.lines) == [message])
        #expect(buffer.presentation(format: .claude) == claude)
    }

    @Test func aNonContiguousLiveAnswerResetsAndRebuildsPresentation() {
        var buffer = LiveTranscriptBuffer()
        let first = Self.assistantMessage("Before jump.")
        #expect(buffer.take(Self.answer(.live, live: Self.live(first, start: 0))) == .showLive)
        _ = buffer.presentation(format: .claude)

        let jumped = Self.assistantMessage("After jump.")
        #expect(buffer.take(Self.answer(.live, live: Self.live(jumped, start: 900, omitted: true))) == .showLive)
        let afterJump = buffer.presentation(format: .claude)
        #expect(afterJump == AgentTranscriptPresentation(bytes: buffer.bytes, streamEnded: false))
        #expect(afterJump.entries == [.message(id: 0, text: "After jump.")])
        #expect(buffer.omittedBefore)

        let rewound = Self.assistantMessage("After rewind.")
        #expect(buffer.take(Self.answer(.live, live: Self.live(rewound, start: 0))) == .showLive)
        let afterRewind = buffer.presentation(format: .claude)
        #expect(afterRewind == AgentTranscriptPresentation(bytes: buffer.bytes, streamEnded: false))
        #expect(afterRewind.entries == [.message(id: 0, text: "After rewind.")])
        #expect(buffer.omittedBefore)
    }

    @Test func trimmingAtTheByteLimitRebuildsCleanlyAcrossPartialLines() {
        var buffer = LiveTranscriptBuffer()
        let padding = String(repeating: "y", count: 1 << 19)
        let count = LiveTranscriptBuffer.byteLimit / padding.utf8.count + 4
        var end: Int64 = 0
        var trimmedWithPartialLine = false

        for index in 0..<count {
            let record = Self.assistantMessage("m\(index) \(padding)")
            let split = record.index(record.startIndex, offsetBy: record.count / 2)
            let firstHalf = String(record[..<split])
            let secondHalf = String(record[split...])

            let firstResult = buffer.take(Self.answer(.live, live: Self.live(firstHalf, start: end)))
            #expect(firstResult == .showLive)
            end = buffer.end
            let midPresentation = buffer.presentation(format: .claude)
            #expect(midPresentation == AgentTranscriptPresentation(bytes: buffer.bytes, streamEnded: false))
            #expect(midPresentation.endsWithPartialLine)
            if buffer.omittedBefore { trimmedWithPartialLine = true }
            let midIDs = midPresentation.entries.map(\.id)
            #expect(midIDs == midIDs.sorted())
            #expect(Set(midIDs).count == midIDs.count)

            let secondResult = buffer.take(Self.answer(.live, live: Self.live(secondHalf, start: end)))
            #expect(secondResult == .showLive)
            end = buffer.end
            let fullPresentation = buffer.presentation(format: .claude)
            #expect(fullPresentation == AgentTranscriptPresentation(bytes: buffer.bytes, streamEnded: false))
            #expect(!fullPresentation.endsWithPartialLine)
            let fullIDs = fullPresentation.entries.map(\.id)
            #expect(fullIDs == fullIDs.sorted())
            #expect(Set(fullIDs).count == fullIDs.count)
        }

        #expect(buffer.bytes.count <= LiveTranscriptBuffer.byteLimit)
        #expect(buffer.omittedBefore)
        #expect(trimmedWithPartialLine)
    }

    @Test func anACPUpdateChangesItsShownCallInPlaceAndAGapRebuilds() {
        func update(_ fields: String) -> String {
            #"{"dir":"in","msg":{"jsonrpc":"2.0","method":"session/update","params":{"update":{\#(fields)}}}}"# + "\n"
        }
        func states(_ value: AgentTranscriptPresentation) -> [AgentTranscriptPresentation.ToolCall.State] {
            value.entries.compactMap { if case .toolCall(let call) = $0 { call.state } else { nil } }
        }
        var buffer = LiveTranscriptBuffer()
        let call = update(
            #""sessionUpdate":"tool_call","toolCallId":"c1","kind":"read","title":"read_file(a)","status":"in_progress""#
        )
        #expect(buffer.take(Self.answer(.live, live: Self.live(call, start: 0))) == .showLive)
        let first = buffer.presentation(format: .acp)
        #expect(states(first) == [.running])

        let done = update(#""sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed""#)
        let split = done.index(done.startIndex, offsetBy: 30)
        buffer.append(Self.live(String(done[..<split]), start: buffer.end))
        #expect(states(buffer.presentation(format: .acp)) == [.running])
        buffer.append(Self.live(String(done[split...]), start: buffer.end))
        let second = buffer.presentation(format: .acp)
        #expect(states(second) == [.done])
        #expect(second.entries.map(\.id) == first.entries.map(\.id))
        #expect(second == AgentTranscriptPresentation(bytes: buffer.bytes, streamEnded: false, format: .acp))

        #expect(buffer.presentation(format: .claude).entries.isEmpty)
        #expect(buffer.presentation(format: .acp) == second)

        buffer.append(Self.live(done, start: 900, omitted: true))
        let rebuilt = buffer.presentation(format: .acp)
        #expect(rebuilt == AgentTranscriptPresentation(bytes: buffer.bytes, streamEnded: false, format: .acp))
        #expect(states(rebuilt) == [.doneWithoutPermission])
    }

    private static func assistantMessage(_ text: String) -> String {
        #"{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"\#(text)"}]}}"# + "\n"
    }

    private static func answer(
        _ availability: Components.Schemas.InvocationTranscriptAvailability,
        live: Components.Schemas.LiveTranscript? = nil
    ) -> Components.Schemas.InvocationTranscript {
        .init(
            run_id: "run-1", invocation_id: "inv-1", availability: availability, format: .claude_stream_json,
            transcript: nil, live: live.map { .init(value1: $0) }, prompt: nil, operator_messages: [])
    }
}
