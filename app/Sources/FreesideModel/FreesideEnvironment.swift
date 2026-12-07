import Foundation

public enum FreesideEnvironment: String, CaseIterable, Sendable {
    case prod
    case dev
    case ephemeral

    public struct ResolutionError: Error, Equatable, CustomStringConvertible {
        public let source: String
        public let value: String

        public var description: String {
            let allowed = FreesideEnvironment.allCases.map(\.rawValue).joined(separator: ", ")
            return "\(source) is \"\(value)\", not one of \(allowed)"
        }
    }

    public static let environmentVariable = "FREESIDE_ENV"
    public static let infoPlistKey = "FreesideEnvironment"

    public static func resolve(
        environmentVariable: String?, infoPlistValue: String?, isDebugBuild: Bool
    ) throws -> FreesideEnvironment {
        for (source, value) in [
            (Self.environmentVariable, environmentVariable),
            ("Info.plist \(infoPlistKey)", infoPlistValue),
        ] {
            guard let value else { continue }
            guard let environment = FreesideEnvironment(rawValue: value) else {
                throw ResolutionError(source: source, value: value)
            }
            return environment
        }
        return isDebugBuild ? .ephemeral : .prod
    }

    public static func current(isDebugBuild: Bool) throws -> FreesideEnvironment {
        try resolve(
            environmentVariable: ProcessInfo.processInfo.environment[environmentVariable],
            infoPlistValue: Bundle.main.object(forInfoDictionaryKey: infoPlistKey) as? String,
            isDebugBuild: isDebugBuild)
    }

    public var isSupervised: Bool {
        switch self {
        case .prod, .dev: true
        case .ephemeral: false
        }
    }

    public var look: FreesideLook {
        switch self {
        case .prod: .prod
        case .dev, .ephemeral: .dev
        }
    }

    public var statusItemName: String {
        switch self {
        case .prod: "Freeside"
        case .dev: "Freeside Dev"
        case .ephemeral: "Freeside Ephemeral"
        }
    }

    public var displayName: String? {
        switch self {
        case .prod: "Freeside"
        case .dev: "Freeside Dev"
        case .ephemeral: nil
        }
    }

    public var bundleIdentifier: String? {
        switch self {
        case .prod: "ai.freeside.app.macos"
        case .dev: "ai.freeside.app.macos.dev"
        case .ephemeral: "ai.freeside.app.macos.ephemeral"
        }
    }

    public var launchdLabel: String? {
        switch self {
        case .prod: "ai.freeside.daemon"
        case .dev: "ai.freeside.daemon.dev"
        case .ephemeral: nil
        }
    }

    public var launchAgentPlistName: String? {
        launchdLabel.map { "\($0).plist" }
    }

    public var supervisedAPIURL: URL? {
        switch self {
        case .prod: URL(string: "http://127.0.0.1:7331")
        case .dev: URL(string: "http://127.0.0.1:7332")
        case .ephemeral: nil
        }
    }

    public func stateRoot(fileManager: FileManager = .default) -> URL? {
        guard let displayName else { return nil }
        return fileManager.urls(for: .applicationSupportDirectory, in: .userDomainMask).first?
            .appendingPathComponent(displayName, isDirectory: true)
    }

    public func daemonStateDirectory(fileManager: FileManager = .default) -> URL? {
        stateRoot(fileManager: fileManager)?.appendingPathComponent("daemon", isDirectory: true)
    }
}

public enum FreesideLook: Sendable {
    case prod
    case dev
}
