#if os(macOS)
    import Darwin
    import Foundation

    public struct ReleaseOperationStatus: Equatable, Decodable, Sendable {
        public enum Phase: String, Decodable, Sendable {
            case starting
            case recovering
            case verifying
            case checkingDatabase = "checking_database"
            case draining
            case drained
            case checkpointing
            case replacing
            case restarting
            case restoring
            case finished
        }

        public enum Outcome: String, Decodable, Sendable {
            case ready
            case stillChecking = "still_checking"
            case installedStopped = "installed_stopped"
            case unconfirmed
            case canceled
            case undone
            case newBuildKept = "new_build_kept"
            case notServing = "not_serving"
            case notExecuting = "not_executing"
            case databaseRestored = "database_restored"
            case failed
        }

        public struct Target: Equatable, Decodable, Sendable {
            public let channel: ReleaseChannel
            public let sequence: Int
            public let version: String

            public init(channel: ReleaseChannel, sequence: Int, version: String) {
                self.channel = channel
                self.sequence = sequence
                self.version = version
            }
        }

        public struct Blocker: Equatable, Decodable, Sendable {
            public let kind: String
            public let id: String?
            public let count: Int?

            public init(kind: String, id: String? = nil, count: Int? = nil) {
                self.kind = kind
                self.id = id
                self.count = count
            }
        }

        public var target: Target
        public var phase: Phase
        public var outcome: Outcome?
        public var message: String
        public var recoveryPending: Bool
        public var databaseMissing: Bool
        public var forced: Bool
        public var stuck: Bool
        public var keptLaunches: Int
        public var blockers: [Blocker]
        public var checkpointTakenAt: Date?

        public init(
            target: Target, phase: Phase, outcome: Outcome? = nil, message: String = "", recoveryPending: Bool = false,
            databaseMissing: Bool = false, forced: Bool = false, stuck: Bool = false,
            keptLaunches: Int = 0,
            blockers: [Blocker] = [], checkpointTakenAt: Date? = nil
        ) {
            self.target = target
            self.phase = phase
            self.outcome = outcome
            self.message = message
            self.recoveryPending = recoveryPending
            self.databaseMissing = databaseMissing
            self.forced = forced
            self.stuck = stuck
            self.keptLaunches = keptLaunches
            self.blockers = blockers
            self.checkpointTakenAt = checkpointTakenAt
        }

        private enum CodingKeys: String, CodingKey {
            case target, phase, outcome, message, database, forced, stuck, kept, blockers
            case recoveryPending = "recovery_pending"
            case checkpointTakenAt = "checkpoint_taken_at"
        }

        public init(from decoder: any Decoder) throws {
            let values = try decoder.container(keyedBy: CodingKeys.self)
            target = try values.decode(Target.self, forKey: .target)
            phase = try values.decode(Phase.self, forKey: .phase)
            outcome = try values.decodeIfPresent(String.self, forKey: .outcome)
                .map { Outcome(rawValue: $0) ?? .failed }
            message = try values.decodeIfPresent(String.self, forKey: .message) ?? ""
            recoveryPending = try values.decodeIfPresent(Bool.self, forKey: .recoveryPending) ?? false
            databaseMissing = try values.decodeIfPresent(String.self, forKey: .database) == "missing"
            forced = try values.decodeIfPresent(Bool.self, forKey: .forced) ?? false
            stuck = try values.decodeIfPresent(Bool.self, forKey: .stuck) ?? false
            keptLaunches = try values.decodeIfPresent(Int.self, forKey: .kept) ?? 0
            blockers = try values.decodeIfPresent([Blocker].self, forKey: .blockers) ?? []
            checkpointTakenAt = try values.decodeIfPresent(String.self, forKey: .checkpointTakenAt)
                .flatMap { try? Date($0, strategy: .iso8601) }
        }
    }

    public enum ReleaseOperationState: Equatable, Sendable {
        case none
        case running(ReleaseOperationStatus?)
        case interrupted(ReleaseOperationStatus?)
        case finished(ReleaseOperationStatus)

        public var needsRecovery: Bool {
            switch self {
            case .none, .running: false
            case .interrupted: true
            case .finished(let status): status.recoveryPending
            }
        }
    }

    public enum ReleasePreparation: Equatable, Sendable {
        case downloading(Double)
        case verifying
    }

    public enum ReleaseOperationError: Error, Equatable, LocalizedError {
        case busy
        case unfinished
        case unsafeDirectory
        case missingHelper
        case helperFailed(Int32)

        public var errorDescription: String? {
            switch self {
            case .busy: "Another update is running."
            case .unfinished: "An earlier update hasn't finished. Choose Finish Checking first."
            case .unsafeDirectory: "Freeside's update folder isn't a private folder of this account."
            case .missingHelper: "This copy of Freeside has no update helper. Install the release again."
            case .helperFailed(let code): "The update helper stopped before it began (exit \(code))."
            }
        }
    }

    public protocol ReleaseOperating: Sendable {
        func state() -> ReleaseOperationState
        func hasUnliftedDrain() -> Bool
        func prepare(
            _ offer: ReleaseOffer, for installed: InstalledRelease,
            progress: @escaping @Sendable (ReleasePreparation) -> Void
        ) async throws
        func start() async throws
        func resume() async throws
        func requestCancel() throws
        func requestForce() throws
    }

    public struct ReleaseOperation: ReleaseOperating {
        private static let helperFiles = ["freeside-update", "mac-update-transaction.sh"]
        private static let acceptanceTimeout = Duration.seconds(15)

        private let directory: URL
        private let helperSource: URL
        private let destination: URL
        private let makeConfiguration: @Sendable () -> URLSessionConfiguration

        public init(
            stateDirectory: URL, helperSource: URL, destination: URL,
            makeConfiguration: @escaping @Sendable () -> URLSessionConfiguration = { Self.downloadConfiguration }
        ) {
            directory = stateDirectory.appending(path: "release-update")
            self.helperSource = helperSource
            self.destination = destination
            self.makeConfiguration = makeConfiguration
        }

        public static var downloadConfiguration: URLSessionConfiguration {
            let configuration = URLSessionConfiguration.ephemeral
            configuration.urlCache = nil
            configuration.httpCookieStorage = nil
            configuration.urlCredentialStorage = nil
            configuration.httpShouldSetCookies = false
            configuration.timeoutIntervalForResource = 3600
            return configuration
        }

        public func state() -> ReleaseOperationState {
            let status = readStatus()
            if isLocked { return .running(status) }
            if let status, status.phase == .finished { return .finished(status) }
            return hasStatusFile ? .interrupted(status) : .none
        }

        public func hasUnliftedDrain() -> Bool {
            FileManager.default.fileExists(atPath: path("drain-requested").path)
        }

        public func prepare(
            _ offer: ReleaseOffer, for installed: InstalledRelease,
            progress: @escaping @Sendable (ReleasePreparation) -> Void
        ) async throws {
            try makePrivateDirectory()
            guard let lock = OperationLock(at: path("lock")) else { throw ReleaseOperationError.busy }
            defer { lock.release() }
            if hasStatusFile {
                guard let status = readStatus(), status.phase == .finished, !status.recoveryPending else {
                    throw ReleaseOperationError.unfinished
                }
            }
            try remove(["download", "staged", "cancel", "force", "error", "outcome"])
            do {
                try await stage(offer, for: installed, progress: progress)
                try remove(["download", "status.json"])
            } catch {
                try remove(["download", "staged"])
                throw error
            }
        }

        public func start() async throws { try await launch("start") }
        public func resume() async throws { try await launch("resume") }
        public func requestCancel() throws { try Data().write(to: path("cancel")) }
        public func requestForce() throws { try Data().write(to: path("force")) }

        private func stage(
            _ offer: ReleaseOffer, for installed: InstalledRelease,
            progress: @escaping @Sendable (ReleasePreparation) -> Void
        ) async throws {
            for folder in ["download", "staged"] {
                try FileManager.default.createDirectory(
                    at: path(folder), withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
            }
            let archive = path("download").appending(path: "Freeside.zip")
            progress(.downloading(0))
            try await ReleaseDownload.run(offer.archive, to: archive, configuration: makeConfiguration()) {
                progress(.downloading($0))
            }
            progress(.verifying)
            try ReleaseArchive.verify(archive, for: offer, publicKey: installed.publicKey)
            try await ReleaseArchive.unpack(archive, into: path("staged"))
            try Task.checkCancellation()
            try copyHelper()
            let encoder = JSONEncoder()
            encoder.keyEncodingStrategy = .convertToSnakeCase
            try encoder.encode(Request(offer: offer, team: installed.team, destination: destination.path))
                .write(to: path("request.json"), options: .atomic)
        }

        private struct Request: Encodable {
            let destination: String
            let team: String
            let channel: String
            let sequence: Int
            let version: String
            let commit: String
            let daemonBuild: String
            let daemonDigest: String
            let launcherBuild: String

            init(offer: ReleaseOffer, team: String, destination: String) {
                self.destination = destination
                self.team = team
                channel = offer.channel.rawValue
                sequence = offer.sequence
                version = offer.version
                commit = offer.commit
                daemonBuild = offer.daemonBuild
                daemonDigest = offer.daemonDigest
                launcherBuild = offer.launcherBuild
            }
        }

        private func launch(_ mode: String) async throws {
            if !FileManager.default.isExecutableFile(atPath: path(Self.helperFiles[0]).path) {
                try copyHelper()
            }
            let process = Process()
            process.executableURL = path(Self.helperFiles[0])
            process.arguments = [mode, directory.path]
            process.environment = ProcessInfo.processInfo.environment
                .filter { ["HOME", "USER", "LOGNAME", "TMPDIR"].contains($0.key) }
            process.standardInput = FileHandle.nullDevice
            process.standardOutput = FileHandle.nullDevice
            process.standardError = FileHandle.nullDevice
            let earlierStatus = statusFileNumber
            try process.run()
            let deadline = ContinuousClock.now + Self.acceptanceTimeout
            while process.isRunning, ContinuousClock.now < deadline {
                if let current = statusFileNumber, current != earlierStatus { return }
                try await Task.sleep(for: .milliseconds(50))
            }
            guard !process.isRunning else { return }
            switch process.terminationStatus {
            case EX_TEMPFAIL: throw ReleaseOperationError.busy
            case let code where code != 0 && readStatus()?.phase != .finished:
                throw ReleaseOperationError.helperFailed(code)
            default: return
            }
        }

        private func copyHelper() throws {
            let files = FileManager.default
            for name in Self.helperFiles {
                guard let contents = files.contents(atPath: helperSource.appending(path: name).path) else {
                    throw ReleaseOperationError.missingHelper
                }
                try contents.write(to: path(name), options: .atomic)
                try files.setAttributes([.posixPermissions: 0o700], ofItemAtPath: path(name).path)
            }
        }

        private func makePrivateDirectory() throws {
            if mkdir(directory.path, 0o700) != 0, errno != EEXIST {
                throw POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO)
            }
            var info = stat()
            guard lstat(directory.path, &info) == 0, info.st_mode & S_IFMT == S_IFDIR, info.st_uid == getuid(),
                chmod(directory.path, 0o700) == 0
            else { throw ReleaseOperationError.unsafeDirectory }
        }

        private func remove(_ names: [String]) throws {
            for name in names {
                do {
                    try FileManager.default.removeItem(at: path(name))
                } catch CocoaError.fileNoSuchFile {
                    continue
                }
            }
        }

        private func path(_ name: String) -> URL { directory.appending(path: name) }

        private var hasStatusFile: Bool { FileManager.default.fileExists(atPath: path("status.json").path) }

        private var statusFileNumber: Int? {
            let attributes = try? FileManager.default.attributesOfItem(atPath: path("status.json").path)
            return attributes?[.systemFileNumber] as? Int
        }

        private func readStatus() -> ReleaseOperationStatus? {
            FileManager.default.contents(atPath: path("status.json").path)
                .flatMap { try? JSONDecoder().decode(ReleaseOperationStatus.self, from: $0) }
        }

        private var isLocked: Bool {
            guard FileManager.default.fileExists(atPath: path("lock").path) else { return false }
            guard let lock = OperationLock(at: path("lock")) else { return true }
            lock.release()
            return false
        }
    }

    private struct OperationLock {
        private let descriptor: Int32

        init?(at url: URL) {
            descriptor = open(url.path, O_RDWR | O_CREAT | O_CLOEXEC | O_NOFOLLOW, 0o600)
            guard descriptor >= 0 else { return nil }
            guard flock(descriptor, LOCK_EX | LOCK_NB) == 0 else {
                close(descriptor)
                return nil
            }
        }

        func release() {
            flock(descriptor, LOCK_UN)
            close(descriptor)
        }
    }
#endif
