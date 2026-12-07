import Foundation

public struct DaemonStartFailure: Equatable, Sendable {
    public let message: String
    public let loggedAt: Date
    public let logURL: URL

    public init(message: String, loggedAt: Date, logURL: URL) {
        self.message = message
        self.loggedAt = loggedAt
        self.logURL = logURL
    }
}

public struct DaemonStartFailureReader: Sendable {
    public static let fileName = "freesided.log"
    public static let prefix = "freesided: "
    public static let maxTailBytes = 64 * 1024

    private let modificationDate: @Sendable (URL) -> Date?

    public init(
        modificationDate: @escaping @Sendable (URL) -> Date? = { url in
            try? url.resourceValues(forKeys: [.contentModificationDateKey])
                .contentModificationDate
        }
    ) {
        self.modificationDate = modificationDate
    }

    public func read(at url: URL) -> DaemonStartFailure? {
        if (try? url.resourceValues(forKeys: [.isDirectoryKey]).isDirectory) == true {
            return nil
        }
        guard let loggedAt = modificationDate(url) else { return nil }
        do {
            let handle = try FileHandle(forReadingFrom: url)
            defer { try? handle.close() }
            let size = try handle.seekToEnd()
            guard size > 0 else { return nil }
            let cap = UInt64(Self.maxTailBytes)
            let truncatedAtStart = size > cap
            let offset = truncatedAtStart ? size - cap : 0
            try handle.seek(toOffset: offset)
            guard let data = try handle.read(upToCount: Self.maxTailBytes), !data.isEmpty else {
                return nil
            }
            let tail = String(decoding: data, as: UTF8.self)
            guard let message = Self.parseMessage(from: tail, truncatedAtStart: truncatedAtStart) else {
                return nil
            }
            return DaemonStartFailure(message: message, loggedAt: loggedAt, logURL: url)
        } catch {
            return nil
        }
    }

    public static func parseMessage(from tail: String, truncatedAtStart: Bool = false) -> String? {
        var slice = tail[...]
        if truncatedAtStart {
            guard let firstNewline = slice.firstIndex(where: \.isNewline) else { return nil }
            slice = slice[slice.index(after: firstNewline)...]
        }
        let lines = slice.split(whereSeparator: \.isNewline)
        guard
            let lastLine = lines.last(where: { !$0.trimmingCharacters(in: .whitespaces).isEmpty })?
                .trimmingCharacters(in: .whitespaces),
            lastLine.hasPrefix(prefix)
        else { return nil }
        let message = lastLine.dropFirst(prefix.count).trimmingCharacters(in: .whitespaces)
        return message.isEmpty ? nil : message
    }

    public static func fileURL(inStateDirectory directory: URL) -> URL {
        directory.appendingPathComponent(fileName, isDirectory: false)
    }
}
