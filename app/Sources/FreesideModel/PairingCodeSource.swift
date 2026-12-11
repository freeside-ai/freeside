import Foundation

public struct MintedPairingCode: Equatable, Sendable, CustomStringConvertible,
    CustomDebugStringConvertible
{
    public let code: String
    public let expiresAt: Date
    public let apiURL: URL

    public init(code: String, expiresAt: Date, apiURL: URL) {
        self.code = code
        self.expiresAt = expiresAt
        self.apiURL = apiURL
    }

    public var formattedCode: String {
        PairingModel.groupPairingCode(PairingModel.canonicalPairingCode(code))
    }

    public var description: String {
        "MintedPairingCode(expiresAt: \(expiresAt.formatted(.iso8601)), apiURL: \(apiURL.absoluteString))"
    }

    public var debugDescription: String { description }

    public static func parse(_ data: Data) -> MintedPairingCode? {
        guard
            let object = try? JSONSerialization.jsonObject(with: data),
            let fields = object as? [String: Any],
            Set(fields.keys) == ["api_url", "pairing_code", "expires_at"],
            let code = fields["pairing_code"] as? String,
            !code.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
            let expiresAt = (fields["expires_at"] as? String).flatMap(parseInstant),
            let apiURL = (fields["api_url"] as? String).flatMap(parseAPIURL)
        else { return nil }
        return MintedPairingCode(code: code, expiresAt: expiresAt, apiURL: apiURL)
    }

    private static func parseInstant(_ value: String) -> Date? {
        let date =
            (try? Date.ISO8601FormatStyle(includingFractionalSeconds: true).parse(value))
            ?? (try? Date.ISO8601FormatStyle().parse(value))
        guard let date, date.timeIntervalSince1970 > 0 else { return nil }
        return date
    }

    private static func parseAPIURL(_ value: String) -> URL? {
        guard
            let components = URLComponents(string: value),
            components.scheme?.lowercased() == "http",
            let host = components.host, !host.isEmpty,
            let port = components.port, (1...65_535).contains(port),
            components.user == nil, components.password == nil,
            components.query == nil, components.fragment == nil,
            components.path.isEmpty || components.path == "/"
        else { return nil }
        return components.url
    }
}

public enum PairingCodeFailure: Error, Equatable, Sendable {
    case unavailable
    case refused(exitStatus: Int32)
    case timedOut
    case unreadableOutput

    public var message: String {
        switch self {
        case .unavailable:
            "This app can't find its bundled freesided, so it can't ask the daemon for a code."
        case .refused:
            "The daemon didn't give a code. Check that it's running, then try again."
        case .timedOut:
            "The daemon took too long to give a code."
        case .unreadableOutput:
            "The daemon's answer couldn't be read. This app and the daemon may be different versions."
        }
    }
}

public enum PairingCodeScope: Sendable, Equatable, Hashable, CaseIterable {
    case fullOperator
    case submitOnly

    public var label: String {
        switch self {
        case .fullOperator: "Full operator"
        case .submitOnly: "Submit only"
        }
    }
}

public protocol PairingCodeSource: Sendable {
    func mint(scope: PairingCodeScope) async throws(PairingCodeFailure) -> MintedPairingCode
}
