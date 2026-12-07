import Foundation

public struct DaemonReadiness: Equatable, Sendable {
    public enum ParseError: Error, Equatable {
        case malformedDocument
        case invalidFields
        case invalidAPIURL
        case missingStamp
    }

    public let apiURL: URL
    public let pairingCode: String
    public let environment: FreesideEnvironment
    public let runID: String
    public let expiresAt: Date?

    public init(
        apiURL: URL, pairingCode: String, environment: FreesideEnvironment, runID: String,
        expiresAt: Date? = nil
    ) {
        self.apiURL = apiURL
        self.pairingCode = pairingCode
        self.environment = environment
        self.runID = runID
        self.expiresAt = expiresAt
    }

    private static let stampedKeys: Set<String> = ["api_url", "pairing_code", "environment", "run_id"]

    public static func parse(_ data: Data) throws -> DaemonReadiness {
        guard
            let object = try? JSONSerialization.jsonObject(with: data),
            let fields = object as? [String: Any]
        else {
            throw ParseError.malformedDocument
        }
        if Set(fields.keys) == ["api_url", "pairing_code"] {
            throw ParseError.missingStamp
        }
        let keys = Set(fields.keys)
        let expiresAt: Date?
        if keys == stampedKeys {
            expiresAt = nil
        } else if keys == stampedKeys.union(["expires_at"]),
            let raw = fields["expires_at"] as? String,
            let date = parseRFC3339(raw)
        {
            expiresAt = date
        } else {
            throw ParseError.invalidFields
        }
        guard
            let apiURLRaw = fields["api_url"] as? String,
            let pairingCode = fields["pairing_code"] as? String,
            !pairingCode.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
            let environment = (fields["environment"] as? String).flatMap(FreesideEnvironment.init(rawValue:)),
            let runID = fields["run_id"] as? String,
            !runID.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        else {
            throw ParseError.invalidFields
        }
        guard
            let components = URLComponents(string: apiURLRaw),
            components.scheme?.lowercased() == "http",
            components.host == "127.0.0.1" || components.host == "::1",
            let port = components.port, (1...65_535).contains(port),
            components.user == nil,
            components.password == nil,
            components.query == nil,
            components.fragment == nil,
            components.path.isEmpty || components.path == "/",
            let apiURL = components.url
        else {
            throw ParseError.invalidAPIURL
        }
        return DaemonReadiness(
            apiURL: apiURL, pairingCode: pairingCode, environment: environment, runID: runID,
            expiresAt: expiresAt)
    }

    private static func parseRFC3339(_ raw: String) -> Date? {
        let whole = ISO8601DateFormatter()
        whole.formatOptions = [.withInternetDateTime]
        if let date = whole.date(from: raw) { return date }
        let fractional = ISO8601DateFormatter()
        fractional.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return fractional.date(from: raw)
    }
}

public enum DaemonReadinessRefusal: Equatable, Sendable, CustomStringConvertible {
    case environmentMismatch(app: FreesideEnvironment, daemon: FreesideEnvironment)
    case daemonTooOld(app: FreesideEnvironment)

    public var description: String {
        switch self {
        case .environmentMismatch(let app, let daemon):
            "This \(app.rawValue) app found a readiness file from a \(daemon.rawValue) daemon and will not connect to it."
        case .daemonTooOld(let app):
            "This \(app.rawValue) app found a readiness file with no environment stamp. Upgrade freesided (re-run the installer with --daemon-path) and restart it."
        }
    }
}

public enum DaemonReadinessOutcome: Equatable, Sendable {
    case absent
    case refused(DaemonReadinessRefusal)
    case ready(DaemonReadiness)
    case expired(DaemonReadiness)

    public var readiness: DaemonReadiness? {
        if case .ready(let readiness) = self { readiness } else { nil }
    }
}

public struct DaemonReadinessReader: Sendable {
    public static let fileName = "readiness.json"
    public static let pairingCodeLifetime: TimeInterval = 10 * 60

    private let now: @Sendable () -> Date
    private let modificationDate: @Sendable (URL) -> Date?

    public init(
        now: @escaping @Sendable () -> Date = Date.init,
        modificationDate: @escaping @Sendable (URL) -> Date? = { url in
            try? url.resourceValues(forKeys: [.contentModificationDateKey])
                .contentModificationDate
        }
    ) {
        self.now = now
        self.modificationDate = modificationDate
    }

    public func read(at url: URL, expecting environment: FreesideEnvironment) -> DaemonReadinessOutcome {
        guard
            let publishedAt = modificationDate(url),
            let data = try? Data(contentsOf: url, options: .mappedIfSafe)
        else { return .absent }
        let readiness: DaemonReadiness
        do {
            readiness = try DaemonReadiness.parse(data)
        } catch DaemonReadiness.ParseError.missingStamp {
            return .refused(.daemonTooOld(app: environment))
        } catch {
            return .absent
        }
        guard readiness.environment == environment else {
            return .refused(.environmentMismatch(app: environment, daemon: readiness.environment))
        }
        let now = now()
        let live: Bool
        if let expiresAt = readiness.expiresAt {
            live = now < expiresAt
        } else {
            let age = now.timeIntervalSince(publishedAt)
            live = age >= 0 && age < Self.pairingCodeLifetime
        }
        return live ? .ready(readiness) : .expired(readiness)
    }

    public static func fileURL(inStateDirectory directory: URL) -> URL {
        directory.appendingPathComponent(fileName, isDirectory: false)
    }
}
