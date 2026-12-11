import FreesideAPI

package struct LiveTranscriptBuffer: Sendable, Equatable {
    package static let byteLimit = 8 << 20

    package private(set) var bytes: [UInt8] = []
    package private(set) var end: Int64 = 0
    package private(set) var omittedBefore = false
    package private(set) var unreadableRecords = 0
    package private(set) var presentedFormat: AgentTranscriptPresentation.Format?
    private var parser: AgentTranscriptPresentation.Parser?
    private var parsedByteCount = 0

    package init() {}

    package mutating func append(_ live: Components.Schemas.LiveTranscript) {
        if live.start != end {
            bytes = []
            omittedBefore = true
            parser = nil
            parsedByteCount = 0
        }
        bytes.append(contentsOf: live.records.data)
        end = live.end
        unreadableRecords = live.unreadable_records
        guard bytes.count > Self.byteLimit else { return }
        let excess = bytes.count - Self.byteLimit
        let cut = bytes[excess...].firstIndex(of: 10).map { $0 + 1 } ?? bytes.count
        bytes.removeFirst(cut)
        omittedBefore = true
        parser = nil
        parsedByteCount = 0
    }

    package mutating func presentation(
        format: AgentTranscriptPresentation.Format = .claude
    ) -> AgentTranscriptPresentation {
        var current: AgentTranscriptPresentation.Parser
        if let existing = parser, existing.format == format {
            parser = nil
            current = existing
        } else {
            parser = nil
            current = AgentTranscriptPresentation.Parser(format: format)
            parsedByteCount = 0
        }
        let result = FreesideSignposts.transcript.interval("transcript.parse") {
            if parsedByteCount < bytes.count {
                current.append(bytes[parsedByteCount...])
                parsedByteCount = bytes.count
            }
            return current.presentation(of: bytes, streamEnded: false)
        }
        parser = current
        presentedFormat = format
        return result
    }

    package enum Next: Equatable, Sendable {
        case showLive
        case unchanged
        case keep
        case withheld
        case notKept
    }

    package mutating func take(_ answer: Components.Schemas.InvocationTranscript) -> Next {
        guard answer.availability == .live, let live = answer.live?.value1 else {
            switch answer.availability {
            case .available:
                drop()
                return .keep
            case .withheld:
                drop()
                return .withheld
            case .live, .unavailable, .unknown:
                return .notKept
            }
        }
        if presentedFormat != nil, parser != nil, parsedByteCount == bytes.count,
            live.start == end, live.records.data.isEmpty, live.end == end,
            live.unreadable_records == unreadableRecords
        {
            return .unchanged
        }
        append(live)
        return .showLive
    }

    package mutating func drop() {
        self = Self()
    }
}
