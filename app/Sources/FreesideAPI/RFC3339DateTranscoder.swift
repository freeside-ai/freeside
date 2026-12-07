import Foundation
import OpenAPIRuntime

public struct RFC3339DateTranscoder: DateTranscoder {
    private static let whole: ISO8601DateTranscoder = .iso8601
    private static let fractional: ISO8601DateTranscoder = .iso8601WithFractionalSeconds

    public init() {}

    public func encode(_ date: Date) throws -> String {
        try Self.whole.encode(date)
    }

    public func decode(_ dateString: String) throws -> Date {
        if let date = try? Self.fractional.decode(dateString) {
            return date
        }
        return try Self.whole.decode(dateString)
    }
}

extension DateTranscoder where Self == RFC3339DateTranscoder {
    public static var rfc3339: Self { RFC3339DateTranscoder() }
}
