import Foundation

public enum NotificationLink: Equatable, Sendable {
    public static let scheme = "freeside"

    case attentionItem(itemID: String, channel: String, attempt: Int)
    case inbox

    public init?(_ url: URL) {
        guard
            let components = URLComponents(url: url, resolvingAgainstBaseURL: false),
            components.scheme?.lowercased() == Self.scheme,
            components.user == nil, components.password == nil,
            components.port == nil, components.fragment == nil
        else { return nil }
        let afterScheme = url.absoluteString.dropFirst(Self.scheme.count)
        if afterScheme == "://inbox" {
            self = .inbox
            return
        }
        let segments = components.percentEncodedPath.split(separator: "/", omittingEmptySubsequences: false)
        guard afterScheme.hasPrefix("://attention/"),
            segments.count == 3, segments[0].isEmpty, segments[1] == "items",
            let itemID = String(segments[2]).removingPercentEncoding, Self.isPathValue(itemID),
            let query = Self.singleValues(components.queryItems ?? []),
            query.count == 2,
            let channel = query["channel"], Self.isPathValue(channel),
            let attempt = query["attempt"].flatMap(Self.attemptNumber)
        else { return nil }
        self = .attentionItem(itemID: itemID, channel: channel, attempt: attempt)
    }

    private static func isPathValue(_ text: String) -> Bool {
        !text.isEmpty && text != "." && text != ".."
            && !text.unicodeScalars.contains { $0.properties.generalCategory == .control }
    }

    private static func singleValues(_ items: [URLQueryItem]) -> [String: String]? {
        var values: [String: String] = [:]
        for item in items {
            guard let value = item.value, values.updateValue(value, forKey: item.name) == nil else {
                return nil
            }
        }
        return values
    }

    private static func attemptNumber(_ text: String) -> Int? {
        guard text.utf8.first != UInt8(ascii: "0"),
            !text.isEmpty, text.utf8.allSatisfy({ (UInt8(ascii: "0")...UInt8(ascii: "9")).contains($0) }),
            let attempt = Int(text), attempt >= 1
        else { return nil }
        return attempt
    }
}
