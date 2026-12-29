import Crypto
import Foundation
import FreesideAPI
import Observation

@MainActor
@Observable
public final class AppSession {
    public enum PhaseState {
        case needsConnection
        case needsPairing(PairingModel)
        case ready(SyncCoordinator)
    }

    public private(set) var phase: PhaseState
    public private(set) var connectionRefusal: DaemonReadinessRefusal?

    private struct Connection {
        let client: any APIProtocol
        let credentials: any DeviceCredentialStore
        let cache: any CacheStore
        let submissionAttachments: any SubmissionAttachmentStore
        let deploymentURL: URL?
        let displayName: String?
    }

    private var connection: Connection?
    public var serverURL: URL? { connection?.deploymentURL }
    public var ntfySubscription: DeviceNtfySubscription? {
        guard case .ready = phase else { return nil }
        return (try? connection?.credentials.load())?.ntfySubscription
    }
    public var readinessDirectory: URL? {
        guard let readinessRun, serverURL == readinessRun.deploymentURL else { return nil }
        return readinessRun.directory
    }
    var readinessRun: ReadinessRun?
    private let persistServerURL: (URL) -> Void
    private let localDaemonURL: URL?
    private let cacheRoot: URL?
    private let credentialStore: (URL) -> any DeviceCredentialStore
    private var lastReadiness: DaemonReadiness?
    private let pairingCodeSource: (any PairingCodeSource)?

    public init(
        client: any APIProtocol,
        credentials: any DeviceCredentialStore,
        cache: any CacheStore,
        submissionAttachments: any SubmissionAttachmentStore = InMemorySubmissionAttachmentStore(),
        pairingCode: String = "",
        displayName: String? = nil,
        deploymentURL: URL? = nil,
        localDaemonURL: URL? = nil,
        cacheRoot: URL? = AppSession.defaultCacheRoot,
        credentialStore: @escaping (URL) -> any DeviceCredentialStore = { _ in InMemoryCredentialStore() },
        persistServerURL: @escaping (URL) -> Void = AppSession.persistServerURLToDefaults,
        pairingCodeSource: (any PairingCodeSource)? = nil
    ) {
        self.connection = Connection(
            client: client, credentials: credentials, cache: cache,
            submissionAttachments: submissionAttachments,
            deploymentURL: deploymentURL, displayName: displayName)
        self.persistServerURL = persistServerURL
        self.localDaemonURL = localDaemonURL
        self.cacheRoot = cacheRoot
        self.credentialStore = credentialStore
        self.pairingCodeSource = pairingCodeSource
        if let credential = try? credentials.load() {
            phase = .ready(
                Self.coordinator(
                    client: client, cache: cache, submissionAttachments: submissionAttachments,
                    credential: credential, deploymentURL: deploymentURL, cacheRoot: cacheRoot))
            if let deploymentURL {
                persistServerURL(deploymentURL)
            }
        } else {
            phase = .needsPairing(
                PairingModel(
                    client: client, credentials: credentials, pairingCode: pairingCode,
                    displayName: displayName,
                    codeSource: Self.localCodeSource(
                        pairingCodeSource, deploymentURL: deploymentURL, localDaemonURL: localDaemonURL)))
        }
    }

    static func localCodeSource(
        _ source: (any PairingCodeSource)?, deploymentURL: URL?, localDaemonURL: URL?
    ) -> (any PairingCodeSource)? {
        guard let source, let deploymentURL, let localDaemonURL,
            deploymentKey(for: deploymentURL) == deploymentKey(for: localDaemonURL)
        else { return nil }
        return source
    }

    public func completePairing(_ credential: DeviceCredential) {
        guard let connection else {
            preconditionFailure("Pairing requires a configured connection")
        }
        if let deploymentURL = connection.deploymentURL {
            persistServerURL(deploymentURL)
        }
        phase = .ready(
            Self.coordinator(
                client: connection.client, cache: connection.cache,
                submissionAttachments: connection.submissionAttachments, credential: credential,
                deploymentURL: connection.deploymentURL, cacheRoot: cacheRoot))
    }

    public func rePair() throws {
        guard case .ready(let coordinator) = phase, let connection else { return }
        do {
            try connection.credentials.delete()
        } catch let deleteError {
            let credentialGone: Bool
            do {
                credentialGone = try connection.credentials.load() == nil
            } catch {
                throw deleteError
            }
            if !credentialGone { throw deleteError }
        }
        coordinator.automations.endSession()
        phase = .needsPairing(
            PairingModel(
                client: connection.client, credentials: connection.credentials,
                displayName: connection.displayName,
                codeSource: Self.localCodeSource(
                    pairingCodeSource, deploymentURL: connection.deploymentURL, localDaemonURL: localDaemonURL)))
        applyReadiness(lastReadiness)
    }

    public func rePair(endingPairingOf coordinator: SyncCoordinator) throws {
        guard case .ready(let current) = phase, current === coordinator else { return }
        try rePair()
    }

    public func open(
        _ link: NotificationLink, in navigation: NavigationModel,
        recording opens: NotificationOpenLog? = nil,
        receiptBound: Duration = .seconds(3)
    ) async {
        guard case .ready(let coordinator) = phase, let client = connection?.client else { return }
        opens?.record(deviceID: coordinator.store.device.deviceID)
        navigation.recordOperatorNavigation()
        let arrival = navigation.linkArrived()
        switch link {
        case .inbox:
            navigation.showLink(arrival) { [weak self] in
                guard self?.isReady(coordinator) == true else { return }
                if !navigation.holdsCard(in: coordinator.unifiedList) { navigation.setPath([]) }
            }
        case .attentionItem(let itemID, let channel, let attempt):
            let (finished, signal) = AsyncStream.makeStream(of: Void.self)
            let receipt = Task {
                _ = try? await client.reportDeliveryOpened(
                    path: .init(item_id: itemID, channel: channel, attempt: attempt))
                signal.yield()
            }
            let deadline = Task {
                try? await Task.sleep(for: receiptBound)
                signal.yield()
            }
            var signals = finished.makeAsyncIterator()
            await signals.next()
            receipt.cancel()
            deadline.cancel()
            navigation.showLink(arrival) { [weak self] in
                guard self?.isReady(coordinator) == true else { return }
                if coordinator.store.snapshotsByID[itemID]?.item._type == .system_health {
                    navigation.openSystemHealth(finding: itemID)
                } else {
                    navigation.route(toLinkedItem: itemID)
                }
            }
        }
    }

    private func isReady(_ coordinator: SyncCoordinator) -> Bool {
        guard case .ready(let current) = phase else { return false }
        return current === coordinator
    }

    private init(
        localDaemonURL: URL?, cacheRoot: URL?,
        credentialStore: @escaping (URL) -> any DeviceCredentialStore,
        persistServerURL: @escaping (URL) -> Void,
        connectionRefusal: DaemonReadinessRefusal? = nil,
        pairingCodeSource: (any PairingCodeSource)?
    ) {
        connection = nil
        self.pairingCodeSource = pairingCodeSource
        self.connectionRefusal = connectionRefusal
        self.persistServerURL = persistServerURL
        self.localDaemonURL = localDaemonURL
        self.cacheRoot = cacheRoot
        self.credentialStore = credentialStore
        phase = .needsConnection
    }

    public func connect(serverURL: URL) {
        let selected = Self.live(
            serverURL: serverURL, localDaemonURL: localDaemonURL, cacheRoot: cacheRoot,
            credentialStore: credentialStore, persistServerURL: persistServerURL,
            pairingCodeSource: pairingCodeSource)
        connection = selected.connection
        phase = selected.phase
        connectionRefusal = nil
    }

    package func changeServer() {
        connection = nil
        phase = .needsConnection
    }

    public func applyReadiness(_ readiness: DaemonReadiness?) {
        lastReadiness = readiness
        guard
            let deploymentURL = connection?.deploymentURL,
            case .needsPairing(let model) = phase
        else { return }
        guard let readiness else {
            if let localDaemonURL,
                Self.deploymentKey(for: deploymentURL) == Self.deploymentKey(for: localDaemonURL)
            {
                model.clearPairingCodePrefill()
            }
            return
        }
        guard Self.deploymentKey(for: deploymentURL) == Self.deploymentKey(for: readiness.apiURL)
        else { return }
        model.prefillPairingCode(readiness.pairingCode)
    }

    private static func coordinator(
        client: any APIProtocol, cache: any CacheStore, submissionAttachments: any SubmissionAttachmentStore,
        credential: DeviceCredential, deploymentURL: URL?, cacheRoot: URL?
    ) -> SyncCoordinator {
        let deploymentID = deploymentURL.map { deploymentKey(for: $0) } ?? "mock"
        let directory = deploymentURL.flatMap { url in cacheRoot.map { cacheDirectory(for: url, in: $0) } }
        return SyncCoordinator(
            client: client,
            device: DeviceIdentity(deviceID: credential.deviceID),
            cache: cache,
            submissionDaemonID: deploymentID,
            promptHistory: TaskPromptHistory(
                deploymentID: deploymentID, deviceID: credential.deviceID, directory: directory),
            newTaskDraft: NewTaskDraftStore(
                deploymentID: deploymentID, deviceID: credential.deviceID, directory: directory),
            submissionAttachments: submissionAttachments
        )
    }

    enum LaunchMode: Equatable {
        case needsConnection
        case live(URL, pairingCode: String)
        case pairingDemo
        case mock
        case refused(DaemonReadinessRefusal)
    }

    static func launchMode(
        argumentServerURL: String?,
        pairingDemo: Bool,
        mockMode: Bool,
        readiness: DaemonReadinessOutcome,
        persistedServerURL: String?,
        localDaemonURL: URL?,
        hasCredential: (URL) -> Bool
    ) -> LaunchMode {
        if let argumentServerURL {
            guard let url = serverURL(from: argumentServerURL) else { return .needsConnection }
            return .live(url, pairingCode: "")
        }
        if pairingDemo {
            return .pairingDemo
        }
        if mockMode {
            return .mock
        }
        if case .refused(let refusal) = readiness {
            return .refused(refusal)
        }
        let persistedURL = persistedServerURL.flatMap { serverURL(from: $0) }
        if let readiness = readiness.readiness {
            let matchesLocalDaemon =
                localDaemonURL.map {
                    Self.deploymentKey(for: readiness.apiURL) == Self.deploymentKey(for: $0)
                } ?? true
            if matchesLocalDaemon {
                if !hasCredential(readiness.apiURL),
                    let persistedURL,
                    hasCredential(persistedURL)
                {
                    return .live(persistedURL, pairingCode: "")
                }
                return .live(readiness.apiURL, pairingCode: readiness.pairingCode)
            }
        }
        if let persistedURL {
            return .live(persistedURL, pairingCode: "")
        }
        if let localDaemonURL {
            return .live(localDaemonURL, pairingCode: "")
        }
        return .needsConnection
    }

    public enum LaunchError: Error, Equatable, CustomStringConvertible {
        case readinessDirectoryInSupervisedTier(FreesideEnvironment)
        case readinessDirectoryNotAbsolute(String)
        case readinessDirectoryUnderSupervisedRoot(String, FreesideEnvironment)

        public var description: String {
            switch self {
            case .readinessDirectoryInSupervisedTier(let environment):
                "-FreesideReadinessDir is only for an ephemeral app; this app is \(environment.rawValue)"
            case .readinessDirectoryNotAbsolute(let path):
                "-FreesideReadinessDir must be an absolute path, not \"\(path)\""
            case .readinessDirectoryUnderSupervisedRoot(let path, let environment):
                "-FreesideReadinessDir \"\(path)\" is inside the \(environment.rawValue) state root; an ephemeral app never reads a supervised daemon's readiness"
            }
        }
    }

    static func launchMode(
        environment: FreesideEnvironment,
        argumentServerURL: String?,
        pairingDemo: Bool,
        mockMode: Bool,
        readinessDirectory: String?,
        persistedServerURL: String?,
        readReadiness: (URL) -> DaemonReadinessOutcome,
        hasCredential: (URL) -> Bool,
        fileManager: FileManager = .default
    ) throws(LaunchError) -> LaunchMode {
        let readinessDirectoryURL: URL?
        if let readinessDirectory {
            guard !environment.isSupervised else {
                throw .readinessDirectoryInSupervisedTier(environment)
            }
            guard readinessDirectory.hasPrefix("/") else {
                throw .readinessDirectoryNotAbsolute(readinessDirectory)
            }
            let directory = URL(fileURLWithPath: readinessDirectory, isDirectory: true)
            if let owner = supervisedRootOwner(of: directory, fileManager: fileManager) {
                throw .readinessDirectoryUnderSupervisedRoot(readinessDirectory, owner)
            }
            readinessDirectoryURL = directory
        } else {
            readinessDirectoryURL = environment.daemonStateDirectory()
        }
        var readiness =
            readinessDirectoryURL.map {
                readReadiness(DaemonReadinessReader.fileURL(inStateDirectory: $0))
            } ?? .absent
        if readinessDirectory != nil, case .expired(let expired) = readiness {
            readiness = .ready(
                DaemonReadiness(
                    apiURL: expired.apiURL, pairingCode: "", environment: expired.environment,
                    runID: expired.runID, expiresAt: expired.expiresAt))
        }
        return launchMode(
            argumentServerURL: argumentServerURL,
            pairingDemo: pairingDemo,
            mockMode: mockMode,
            readiness: readiness,
            persistedServerURL: environment.isSupervised ? persistedServerURL : nil,
            localDaemonURL: environment.supervisedAPIURL,
            hasCredential: environment.isSupervised ? hasCredential : { _ in false })
    }

    private static func supervisedRootOwner(
        of directory: URL, fileManager: FileManager
    ) -> FreesideEnvironment? {
        let path = directory.resolvingSymlinksInPath().standardizedFileURL.path
        return FreesideEnvironment.allCases.first { environment in
            guard let root = environment.stateRoot(fileManager: fileManager) else { return false }
            let rootPath = root.resolvingSymlinksInPath().standardizedFileURL.path
            return path == rootPath || path.hasPrefix(rootPath + "/")
        }
    }

    package static func serverURL(from value: String) -> URL? {
        guard
            let components = URLComponents(string: value.trimmingCharacters(in: .whitespacesAndNewlines)),
            let scheme = components.scheme?.lowercased(),
            scheme == "http" || scheme == "https",
            components.host?.isEmpty == false,
            components.user == nil, components.password == nil,
            components.query == nil, components.fragment == nil
        else { return nil }
        if let port = components.port, !(1...65535).contains(port) { return nil }
        return components.url
    }

    package static func fromEnvironment(
        environment: FreesideEnvironment,
        keychainStore: @escaping (URL) -> any DeviceCredentialStore,
        pairingCodeSource: (any PairingCodeSource)? = nil
    ) throws(LaunchError) -> AppSession {
        let arguments = argumentDomain()
        let argumentServerURL = arguments["FreesideServerURL"] as? String
        let readinessDirectory = arguments["FreesideReadinessDir"] as? String
        let mode = try launchMode(
            environment: environment,
            argumentServerURL: argumentServerURL,
            pairingDemo: arguments["FreesidePairingDemo"] as? String == "YES",
            mockMode: arguments["FreesideMock"] as? String == "YES",
            readinessDirectory: readinessDirectory,
            persistedServerURL: persistedServerURL(),
            readReadiness: { DaemonReadinessReader().read(at: $0, expecting: environment) },
            hasCredential: { (try? keychainStore($0).load()) != nil })
        let persist: (URL) -> Void =
            environment.isSupervised ? { persistServerURLToDefaults($0) } : { _ in }
        let readinessRun = followedReadinessRun(
            readinessDirectory, argumentServerURL: argumentServerURL, mode: mode)
        let session = session(
            for: mode, localDaemonURL: environment.supervisedAPIURL,
            cacheRoot: environment.stateRoot(),
            credentialStore: credentialStore(
                for: environment, keychainStore: keychainStore, readinessRun: readinessRun),
            persistServerURL: persist, mockAlternates: arguments["FreesideAlternates"] as? String == "YES",
            pairingCodeSource: pairingCodeSource)
        session.readinessRun = readinessRun
        return session
    }

    struct ReadinessRun: Equatable {
        let directory: URL
        let deploymentURL: URL
    }

    static func followedReadinessRun(
        _ readinessDirectory: String?, argumentServerURL: String?, mode: LaunchMode
    ) -> ReadinessRun? {
        guard argumentServerURL == nil, let readinessDirectory, case .live(let url, _) = mode else {
            return nil
        }
        return ReadinessRun(
            directory: URL(fileURLWithPath: readinessDirectory, isDirectory: true), deploymentURL: url)
    }

    static func credentialStore(
        for environment: FreesideEnvironment,
        keychainStore: @escaping (URL) -> any DeviceCredentialStore,
        readinessRun: ReadinessRun? = nil
    ) -> (URL) -> any DeviceCredentialStore {
        if environment.isSupervised {
            return keychainStore
        }
        guard let readinessRun else { return { _ in InMemoryCredentialStore() } }
        let runKey = deploymentKey(for: readinessRun.deploymentURL)
        return { url in
            guard deploymentKey(for: url) == runKey else { return InMemoryCredentialStore() }
            return ReadinessDirectoryCredentialStore(directory: readinessRun.directory, deploymentURL: url)
        }
    }

    package static func fromEnvironment(
        keychainStore: @escaping (URL) -> any DeviceCredentialStore
    ) -> AppSession {
        let arguments = argumentDomain()
        let mode = launchMode(
            argumentServerURL: arguments["FreesideServerURL"] as? String,
            pairingDemo: arguments["FreesidePairingDemo"] as? String == "YES",
            mockMode: arguments["FreesideMock"] as? String == "YES",
            readiness: .absent,
            persistedServerURL: persistedServerURL(),
            localDaemonURL: nil,
            hasCredential: { (try? keychainStore($0).load()) != nil })
        return session(
            for: mode, localDaemonURL: nil, cacheRoot: defaultCacheRoot,
            credentialStore: keychainStore, persistServerURL: persistServerURLToDefaults,
            mockAlternates: arguments["FreesideAlternates"] as? String == "YES")
    }

    private static func argumentDomain() -> [String: Any] {
        UserDefaults.standard.volatileDomain(forName: UserDefaults.argumentDomain)
    }

    private static func persistedServerURL() -> String? {
        Bundle.main.bundleIdentifier.flatMap {
            UserDefaults.standard.persistentDomain(forName: $0)?["FreesideServerURL"] as? String
        }
    }

    static func session(
        for mode: LaunchMode, localDaemonURL: URL?, cacheRoot: URL?,
        credentialStore: @escaping (URL) -> any DeviceCredentialStore,
        persistServerURL: @escaping (URL) -> Void, mockAlternates: Bool = false,
        pairingCodeSource: (any PairingCodeSource)? = nil
    ) -> AppSession {
        switch mode {
        case .needsConnection:
            AppSession(
                localDaemonURL: localDaemonURL, cacheRoot: cacheRoot, credentialStore: credentialStore,
                persistServerURL: persistServerURL, pairingCodeSource: pairingCodeSource)
        case .live(let url, let pairingCode):
            live(
                serverURL: url, pairingCode: pairingCode, localDaemonURL: localDaemonURL,
                cacheRoot: cacheRoot, credentialStore: credentialStore, persistServerURL: persistServerURL,
                pairingCodeSource: pairingCodeSource)
        case .pairingDemo:
            pairingDemo()
        case .mock:
            mock(alternates: mockAlternates)
        case .refused(let refusal):
            AppSession(
                localDaemonURL: localDaemonURL, cacheRoot: cacheRoot, credentialStore: credentialStore,
                persistServerURL: persistServerURL, connectionRefusal: refusal,
                pairingCodeSource: pairingCodeSource)
        }
    }

    public nonisolated static func persistServerURLToDefaults(_ url: URL) {
        guard let bundleID = Bundle.main.bundleIdentifier else { return }
        let defaults = UserDefaults.standard
        var domain = defaults.persistentDomain(forName: bundleID) ?? [:]
        domain["FreesideServerURL"] = url.absoluteString
        defaults.setPersistentDomain(domain, forName: bundleID)
    }

    public static func live(
        serverURL: URL, pairingCode: String = "", localDaemonURL: URL? = nil,
        cacheRoot: URL? = AppSession.defaultCacheRoot,
        credentialStore: @escaping (URL) -> any DeviceCredentialStore,
        persistServerURL: @escaping (URL) -> Void = AppSession.persistServerURLToDefaults,
        pairingCodeSource: (any PairingCodeSource)? = nil
    ) -> AppSession {
        let credentials = credentialStore(serverURL)
        let directory = cacheRoot.map { cacheDirectory(for: serverURL, in: $0) }
        return AppSession(
            client: APIClientFactory.live(serverURL: serverURL) {
                (try? credentials.load())?.token
            },
            credentials: credentials,
            cache: directory.map { CoalescingCacheStore.disk(directory: $0) } ?? InMemoryCacheStore(),
            submissionAttachments: directory.map { DiskSubmissionAttachmentStore(directory: $0) }
                ?? InMemorySubmissionAttachmentStore(),
            pairingCode: pairingCode,
            deploymentURL: serverURL,
            localDaemonURL: localDaemonURL,
            cacheRoot: cacheRoot,
            credentialStore: credentialStore,
            persistServerURL: persistServerURL,
            pairingCodeSource: pairingCodeSource
        )
    }

    public nonisolated static func deploymentKey(for url: URL) -> String {
        let scheme = url.scheme?.lowercased() ?? "http"
        let host = url.host?.lowercased() ?? ""
        let port = url.port.map { ":\($0)" } ?? ""
        let encodedPath =
            URLComponents(url: url, resolvingAgainstBaseURL: false)?.percentEncodedPath ?? url.path
        let path = encodedPath == "/" ? "" : encodedPath
        return "\(scheme)://\(host)\(port)\(path)"
    }

    public static func cacheDirectory(for url: URL, in root: URL = defaultCacheRoot) -> URL {
        let digest = SHA256.hash(data: Data(deploymentKey(for: url).utf8))
            .map { String(format: "%02x", $0) }.joined().prefix(16)
        let host = (url.host?.lowercased() ?? "daemon")
            .replacingOccurrences(of: ":", with: "_")
        return root.appendingPathComponent("\(host)-\(digest)")
    }

    public static var defaultCacheRoot: URL {
        FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0]
            .appendingPathComponent("Freeside")
    }

    public static func mock(alternates: Bool = false) -> AppSession {
        let secretSegment = Data(repeating: 0, count: 32).base64EncodedString()
            .replacingOccurrences(of: "=", with: "")
        // swift-format-ignore: NeverForceUnwrap
        return AppSession(
            client: alternates ? APIClientFactory.mock(server: .alternates(now: Date())) : APIClientFactory.mock(),
            credentials: InMemoryCredentialStore(
                credential: DeviceCredential(
                    deviceID: DeviceIdentity.mock.deviceID,
                    token: "fsd1.ZGV2aWNlLW1vY2s.\(secretSegment)",
                    ntfySubscription: .mock)!),
            cache: InMemoryCacheStore()
        )
    }

    public static func pairingDemo() -> AppSession {
        var facts = MockServer.pairingFacts
        facts.code_expires_at = Date().addingTimeInterval(600)
        let server = MockServer(
            authMode: .enforcing,
            pairingCodes: ["483911": .valid],
            pairingFacts: facts,
            automaticallyCompletesAgentWork: true
        )
        let credentials = InMemoryCredentialStore()
        #if os(iOS)
            let displayName = "Review iPhone"
        #else
            let displayName = "Studio Mac"
        #endif
        return AppSession(
            client: APIClientFactory.mock(server: server) {
                (try? credentials.load())?.token
            },
            credentials: credentials,
            cache: InMemoryCacheStore(),
            displayName: displayName
        )
    }
}
