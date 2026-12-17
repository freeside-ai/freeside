#if os(macOS)
    import Foundation

    public enum ReleaseChannel: String, CaseIterable, Codable, Sendable {
        case stable
        case main

        public var title: String {
            switch self {
            case .stable: "Stable"
            case .main: "Main"
            }
        }
    }

    public struct InstalledRelease: Equatable, Sendable {
        public let bundleIdentifier: String
        public let team: String
        public let channel: ReleaseChannel
        public let sequence: Int
        public let version: String
        public let commit: String
        public let feedURL: URL
        public let publicKey: Data

        public init(
            bundleIdentifier: String, team: String, channel: ReleaseChannel, sequence: Int, version: String,
            commit: String, feedURL: URL, publicKey: Data
        ) {
            self.bundleIdentifier = bundleIdentifier
            self.team = team
            self.channel = channel
            self.sequence = sequence
            self.version = version
            self.commit = commit
            self.feedURL = feedURL
            self.publicKey = publicKey
        }

        public init?(infoDictionary info: [String: Any]) {
            guard let bundleIdentifier = info["CFBundleIdentifier"] as? String,
                let team = info["FreesideReleaseTeam"] as? String, ReleaseField.isTeam(team),
                let channel = (info["FreesideReleaseChannel"] as? String).flatMap(ReleaseChannel.init(rawValue:)),
                let sequence = (info["CFBundleVersion"] as? String).flatMap(ReleaseField.sequence),
                let version = info["CFBundleShortVersionString"] as? String, ReleaseField.isVersion(version),
                let commit = info["FreesideBuildCommit"] as? String, ReleaseField.isCommit(commit),
                let feedURL = (info["SUFeedURL"] as? String).flatMap(ReleaseField.secureURL),
                let publicKey = (info["SUPublicEDKey"] as? String).flatMap({ Data(base64Encoded: $0) }),
                publicKey.count == 32
            else { return nil }
            self.init(
                bundleIdentifier: bundleIdentifier, team: team, channel: channel, sequence: sequence,
                version: version, commit: commit, feedURL: feedURL, publicKey: publicKey)
        }
    }

    public struct ReleaseFeedItem: Equatable, Sendable {
        public var signatureVerified: Bool
        public var channel: String?
        public var build: String
        public var version: String
        public var archiveURL: URL?
        public var archiveLength: UInt64
        public var archiveSignature: String?
        public var minimumSystemVersion: String?
        public var fields: [String: String]

        public init(
            signatureVerified: Bool, channel: String?, build: String, version: String, archiveURL: URL?,
            archiveLength: UInt64, archiveSignature: String?, minimumSystemVersion: String?,
            fields: [String: String]
        ) {
            self.signatureVerified = signatureVerified
            self.channel = channel
            self.build = build
            self.version = version
            self.archiveURL = archiveURL
            self.archiveLength = archiveLength
            self.archiveSignature = archiveSignature
            self.minimumSystemVersion = minimumSystemVersion
            self.fields = fields
        }
    }

    public struct ReleaseArtifact: Equatable, Codable, Sendable {
        public let url: URL
        public let length: UInt64
        public let sha256: String

        public init(url: URL, length: UInt64, sha256: String) {
            self.url = url
            self.length = length
            self.sha256 = sha256
        }
    }

    public struct ReleaseOffer: Equatable, Codable, Sendable {
        public let channel: ReleaseChannel
        public let sequence: Int
        public let version: String
        public let commit: String
        public let daemonBuild: String
        public let launcherBuild: String
        public let daemonDigest: String
        public let archive: ReleaseArtifact
        public let archiveSignature: Data
        public let hostPackage: ReleaseArtifact

        public init(
            channel: ReleaseChannel, sequence: Int, version: String, commit: String, daemonBuild: String,
            launcherBuild: String, daemonDigest: String, archive: ReleaseArtifact, archiveSignature: Data,
            hostPackage: ReleaseArtifact
        ) {
            self.channel = channel
            self.sequence = sequence
            self.version = version
            self.commit = commit
            self.daemonBuild = daemonBuild
            self.launcherBuild = launcherBuild
            self.daemonDigest = daemonDigest
            self.archive = archive
            self.archiveSignature = archiveSignature
            self.hostPackage = hostPackage
        }
    }

    public enum ReleaseFeedError: Error, Equatable, LocalizedError {
        case unverifiedFeed
        case unchannelledEntry
        case duplicateEntry(ReleaseChannel)
        case missingChannel(ReleaseChannel)
        case malformedEntry(field: String)
        case wrongIdentity(field: String)
        case unsupportedSystem(minimum: String)

        public var errorDescription: String? {
            switch self {
            case .unverifiedFeed:
                "The update feed's signature could not be verified, so nothing in it is offered."
            case .unchannelledEntry:
                "The update feed has an entry with no channel, so nothing in it is offered."
            case .duplicateEntry(let channel):
                "The update feed lists more than one \(channel.title) release, so none is offered."
            case .missingChannel(let channel):
                "The update feed has no \(channel.title) release."
            case .malformedEntry(let field):
                "The update feed's release entry has a missing or malformed \(field)."
            case .wrongIdentity(let field):
                "The offered release is for a different \(field) than this installation."
            case .unsupportedSystem(let minimum):
                "The offered release needs macOS \(minimum) or later."
            }
        }
    }

    extension ReleaseOffer {
        public static let maximumArtifactLength: UInt64 = 1 << 30

        public static func newer(
            than installed: InstalledRelease, on channel: ReleaseChannel, in items: [ReleaseFeedItem],
            system: OperatingSystemVersion = ProcessInfo.processInfo.operatingSystemVersion
        ) throws -> ReleaseOffer? {
            guard items.allSatisfy(\.signatureVerified) else { throw ReleaseFeedError.unverifiedFeed }
            guard items.allSatisfy({ $0.channel != nil }) else { throw ReleaseFeedError.unchannelledEntry }
            let matching = items.filter { $0.channel == channel.rawValue }
            guard let item = matching.first else { throw ReleaseFeedError.missingChannel(channel) }
            guard matching.count == 1 else { throw ReleaseFeedError.duplicateEntry(channel) }
            let offer = try ReleaseOffer(item: item, channel: channel, installed: installed)
            guard offer.sequence > installed.sequence else { return nil }
            if let minimum = item.minimumSystemVersion, !ReleaseField.satisfies(minimum, system: system) {
                throw ReleaseFeedError.unsupportedSystem(minimum: minimum)
            }
            return offer
        }

        private init(item: ReleaseFeedItem, channel: ReleaseChannel, installed: InstalledRelease) throws {
            func field(_ name: String, _ isValid: (String) -> Bool) throws -> String {
                guard let value = item.fields[name], isValid(value) else {
                    throw ReleaseFeedError.malformedEntry(field: name)
                }
                return value
            }
            func length(_ value: UInt64, _ name: String) throws -> UInt64 {
                guard (1...Self.maximumArtifactLength).contains(value) else {
                    throw ReleaseFeedError.malformedEntry(field: name)
                }
                return value
            }
            guard try field("bundleIdentifier", { !$0.isEmpty }) == installed.bundleIdentifier else {
                throw ReleaseFeedError.wrongIdentity(field: "app")
            }
            guard try field("team", ReleaseField.isTeam) == installed.team else {
                throw ReleaseFeedError.wrongIdentity(field: "signing team")
            }
            guard try field("architecture", { !$0.isEmpty }) == "arm64" else {
                throw ReleaseFeedError.wrongIdentity(field: "architecture")
            }
            guard let sequence = ReleaseField.sequence(item.build),
                try field("sequence", { $0 == item.build }) == item.build
            else { throw ReleaseFeedError.malformedEntry(field: "sequence") }
            guard ReleaseField.isVersion(item.version) else {
                throw ReleaseFeedError.malformedEntry(field: "version")
            }
            guard let archiveURL = item.archiveURL.flatMap({ ReleaseField.secureURL($0.absoluteString) }) else {
                throw ReleaseFeedError.malformedEntry(field: "archive URL")
            }
            guard let signature = item.archiveSignature.flatMap({ Data(base64Encoded: $0) }),
                signature.count == 64
            else { throw ReleaseFeedError.malformedEntry(field: "archive signature") }
            guard
                let hostURL = try ReleaseField.secureURL(
                    field("hostPackageURL", { ReleaseField.secureURL($0) != nil })),
                let hostLength = try UInt64(field("hostPackageLength", { UInt64($0) != nil }))
            else { throw ReleaseFeedError.malformedEntry(field: "hostPackageURL") }
            self.init(
                channel: channel,
                sequence: sequence,
                version: item.version,
                commit: try field("commit", ReleaseField.isCommit),
                daemonBuild: try field("daemonBuild", ReleaseField.isCommit),
                launcherBuild: try field("launcherBuild", ReleaseField.isPrefixedDigest),
                daemonDigest: try field("daemonDigest", ReleaseField.isDigest),
                archive: ReleaseArtifact(
                    url: archiveURL,
                    length: try length(item.archiveLength, "archive length"),
                    sha256: try field("archiveSHA256", ReleaseField.isDigest)),
                archiveSignature: signature,
                hostPackage: ReleaseArtifact(
                    url: hostURL,
                    length: try length(hostLength, "hostPackageLength"),
                    sha256: try field("hostPackageSHA256", ReleaseField.isDigest)))
        }
    }

    enum ReleaseField {
        static func isCommit(_ value: String) -> Bool { isHex(value, count: 40) }
        static func isDigest(_ value: String) -> Bool { isHex(value, count: 64) }

        static func isPrefixedDigest(_ value: String) -> Bool {
            value.hasPrefix("sha256:") && isDigest(String(value.dropFirst("sha256:".count)))
        }

        static func isTeam(_ value: String) -> Bool {
            value.utf8.count == 10
                && value.utf8.allSatisfy { (0x30...0x39).contains($0) || (0x41...0x5A).contains($0) }
        }

        static func isVersion(_ value: String) -> Bool {
            let parts = value.split(separator: ".", omittingEmptySubsequences: false)
            return parts.count == 3 && parts.allSatisfy { number(String($0)) != nil }
        }

        static func sequence(_ value: String) -> Int? {
            number(value).flatMap { $0 > 0 ? $0 : nil }
        }

        static func secureURL(_ value: String) -> URL? {
            guard let url = URL(string: value), url.scheme == "https", let host = url.host(), !host.isEmpty,
                url.user() == nil, url.password() == nil, url.port == nil, url.fragment() == nil
            else { return nil }
            return url
        }

        static func satisfies(_ minimum: String, system: OperatingSystemVersion) -> Bool {
            let parts = minimum.split(separator: ".").map { number(String($0)) }
            guard (1...3).contains(parts.count), !parts.contains(nil) else { return false }
            let wanted = parts.compactMap(\.self) + Array(repeating: 0, count: 3 - parts.count)
            let running = [system.majorVersion, system.minorVersion, system.patchVersion]
            return !running.lexicographicallyPrecedes(wanted)
        }

        private static func number(_ value: String) -> Int? {
            guard let parsed = Int(value), parsed >= 0, String(parsed) == value else { return nil }
            return parsed
        }

        private static func isHex(_ value: String, count: Int) -> Bool {
            value.utf8.count == count
                && value.utf8.allSatisfy { (0x30...0x39).contains($0) || (0x61...0x66).contains($0) }
        }
    }

    @MainActor
    public protocol ReleaseFeedReading: AnyObject {
        func readFeed() async throws -> [ReleaseFeedItem]
    }
#endif
