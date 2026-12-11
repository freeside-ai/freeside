import FreesideAPI

package struct LiveTranscriptBuffer: Sendable, Equatable {
    package static let byteLimit = 8 << 20

    package private(set) var bytes: [UInt8] = []
    package private(set) var end: Int64 = 0
    package private(set) var omittedBefore = false
    package private(set) var unreadableRecords = 0

    package init() {}

    package mutating func append(_ live: Components.Schemas.LiveTranscript) {
        if live.start != end {
            bytes = []
            omittedBefore = true
        }
        bytes.append(contentsOf: live.records.data)
        end = live.end
        unreadableRecords = live.unreadable_records
        guard bytes.count > Self.byteLimit else { return }
        let excess = bytes.count - Self.byteLimit
        let cut = bytes[excess...].firstIndex(of: 10).map { $0 + 1 } ?? bytes.count
        bytes.removeFirst(cut)
        omittedBefore = true
    }

    package enum Next: Equatable, Sendable {
        case showLive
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
        append(live)
        return .showLive
    }

    package mutating func drop() {
        self = Self()
    }
}
