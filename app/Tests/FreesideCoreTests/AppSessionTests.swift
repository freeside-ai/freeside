import Foundation
import FreesideAPI
import FreesideTestSupport
import HTTPTypes
import OpenAPIRuntime
import Testing

@testable import FreesideCore
@testable import FreesideModel

private struct PreviewTransportOutage: Error {}

private final class ScriptedPreviewTransport: ClientTransport, @unchecked Sendable {
    enum Behavior: Sendable {
        case failInTransit
        case respond(status: HTTPResponse.Status, contentType: String?, body: String)
        case forward(MockServerTransport)
    }

    private let lock = NSLock()
    private var behavior: Behavior

    init(_ behavior: Behavior) {
        self.behavior = behavior
    }

    func set(_ behavior: Behavior) {
        lock.withLock { self.behavior = behavior }
    }

    func send(
        _ request: HTTPRequest,
        body: HTTPBody?,
        baseURL: URL,
        operationID: String
    ) async throws -> (HTTPResponse, HTTPBody?) {
        let current = lock.withLock { behavior }
        switch current {
        case .failInTransit:
            throw PreviewTransportOutage()
        case .respond(let status, let contentType, let text):
            var fields = HTTPFields()
            if let contentType {
                fields[.contentType] = contentType
            }
            return (HTTPResponse(status: status, headerFields: fields), HTTPBody(text))
        case .forward(let mock):
            return try await mock.send(
                request, body: body, baseURL: baseURL, operationID: operationID)
        }
    }
}

private struct HookOnPreviewTransport: ClientTransport {
    let base: MockServerTransport
    let onInFlight: @Sendable () async -> Void

    func send(
        _ request: HTTPRequest,
        body: HTTPBody?,
        baseURL: URL,
        operationID: String
    ) async throws -> (HTTPResponse, HTTPBody?) {
        if operationID == "previewPairing" {
            await onInFlight()
        }
        return try await base.send(
            request, body: body, baseURL: baseURL, operationID: operationID)
    }
}

@MainActor
private final class PreviewModelBox {
    var model: PairingModel?
    var observedInFlight: [PairingModel.PreviewState] = []
    var replaceCodeInFlight: String?
}

private final class HeldFirstPreviewTransport: ClientTransport, @unchecked Sendable {
    private let base: MockServerTransport
    private let firstAnswer: ScriptedPreviewTransport.Behavior
    private let lock = NSLock()
    private var heldFirst = false
    private let arrivedStream: AsyncStream<Void>
    private let arrivedContinuation: AsyncStream<Void>.Continuation
    private let releaseStream: AsyncStream<Void>
    private let releaseContinuation: AsyncStream<Void>.Continuation

    init(base: MockServerTransport, firstAnswer: ScriptedPreviewTransport.Behavior) {
        self.base = base
        self.firstAnswer = firstAnswer
        (self.arrivedStream, self.arrivedContinuation) = AsyncStream.makeStream(of: Void.self)
        (self.releaseStream, self.releaseContinuation) = AsyncStream.makeStream(of: Void.self)
    }

    func waitUntilFirstArrived() async {
        for await _ in arrivedStream {
            return
        }
    }

    func releaseFirst() {
        releaseContinuation.yield()
        releaseContinuation.finish()
    }

    func send(
        _ request: HTTPRequest,
        body: HTTPBody?,
        baseURL: URL,
        operationID: String
    ) async throws -> (HTTPResponse, HTTPBody?) {
        let shouldHold =
            operationID == "previewPairing"
            && lock.withLock {
                if heldFirst { return false }
                heldFirst = true
                return true
            }
        if shouldHold {
            arrivedContinuation.yield()
            arrivedContinuation.finish()
            for await _ in releaseStream {
                break
            }
            return try await ScriptedPreviewTransport(firstAnswer).send(
                request, body: body, baseURL: baseURL, operationID: operationID)
        }
        return try await base.send(
            request, body: body, baseURL: baseURL, operationID: operationID)
    }
}

#if os(macOS)
    private final class RecordingForwardingTransport: ClientTransport, @unchecked Sendable {
        private let base: MockServerTransport
        private let lock = NSLock()
        private var storedURLs: [URL] = []

        init(server: MockServer) {
            self.base = MockServerTransport(server: server)
        }

        var baseURLs: [URL] {
            lock.withLock { storedURLs }
        }

        func send(
            _ request: HTTPRequest,
            body: HTTPBody?,
            baseURL: URL,
            operationID: String
        ) async throws -> (HTTPResponse, HTTPBody?) {
            lock.withLock { storedURLs.append(baseURL) }
            return try await base.send(
                request, body: body, baseURL: baseURL, operationID: operationID)
        }
    }
#endif

private struct StoreRefused: Error {}

private struct FailingCredentialStore: DeviceCredentialStore {
    func load() throws -> DeviceCredential? { nil }
    func save(_ credential: DeviceCredential) throws { throw StoreRefused() }
    func delete() throws {}
}

private final class DeleteRefusingCredentialStore: DeviceCredentialStore, @unchecked Sendable {
    private let lock = NSLock()
    private var credential: DeviceCredential?

    init(credential: DeviceCredential?) { self.credential = credential }

    func load() throws -> DeviceCredential? { lock.withLock { credential } }
    func save(_ credential: DeviceCredential) throws {
        lock.withLock { self.credential = credential }
    }
    func delete() throws { throw StoreRefused() }
}

private final class PartialDeleteCredentialStore: DeviceCredentialStore, @unchecked Sendable {
    private let lock = NSLock()
    private var credential: DeviceCredential?

    init(credential: DeviceCredential?) { self.credential = credential }

    func load() throws -> DeviceCredential? { lock.withLock { credential } }
    func save(_ credential: DeviceCredential) throws {
        lock.withLock { self.credential = credential }
    }
    func delete() throws {
        lock.withLock { credential = nil }
        throw StoreRefused()
    }
}

private struct LoadRefused: Error {}

private final class ReloadFailingAfterDeleteCredentialStore: DeviceCredentialStore, @unchecked Sendable {
    private let lock = NSLock()
    private var credential: DeviceCredential?
    private var deleteAttempted = false

    init(credential: DeviceCredential?) { self.credential = credential }

    func load() throws -> DeviceCredential? {
        try lock.withLock {
            if deleteAttempted { throw LoadRefused() }
            return credential
        }
    }
    func save(_ credential: DeviceCredential) throws {
        lock.withLock { self.credential = credential }
    }
    func delete() throws {
        lock.withLock { deleteAttempted = true }
        throw StoreRefused()
    }
}

@Suite @MainActor struct PairingModelTests {
    @Test func previewFactsFollowTheCodeAndClearOnRejection() async throws {
        let server = MockServer(
            authMode: .enforcing, pairingCodes: ["483911": .valid, "USEDUP": .consumed])
        let model = PairingModel(
            client: APIClientFactory.mock(server: server), credentials: InMemoryCredentialStore())
        await model.refreshFacts()
        #expect(model.facts == nil)

        model.pairingCode = "4839-11"
        await model.refreshFacts()
        let facts = try #require(model.facts)
        #expect(facts == MockServer.pairingFacts)
        #expect(PairingModel.connectionLabel(facts.connection_mode) == "Local")
        #expect(
            PairingModel.scopeLabel(facts.granted_scope)
                == "Full operator control, revocable from the host")

        #expect(model.preview == .idle)

        model.pairingCode = "USEDUP"
        #expect(model.facts == nil)
        await model.refreshFacts()
        #expect(model.facts == nil)
        #expect(model.preview == .refused)
        let refusedNotice = try #require(PairingView.previewFailureNotice(for: model.preview))
        #expect(refusedNotice.keyword == "Code Unavailable")
        #expect(!refusedNotice.offersCheckAgain)
        model.pairingCode = "483912"
        #expect(model.preview == .idle)

        model.pairingCode = "483911"
        model.displayName = "Ben's iPhone"
        await model.refreshFacts()
        #expect(model.facts != nil)
        #expect(await model.pair() != nil)
    }

    #if os(macOS)
        @Test func pairingPreviewAndPairDialLoopbackForThisMacsTailscaleAddress() async throws {
            let server = MockServer(authMode: .enforcing, pairingCodes: ["483911": .valid])
            let recorder = RecordingForwardingTransport(server: server)
            let credentials = InMemoryCredentialStore()
            let tailnetURL = try #require(URL(string: "http://100.64.0.7:8677"))
            let loopbackURL = try #require(URL(string: "http://127.0.0.1:8677"))
            let client = APIClientFactory.live(
                serverURL: tailnetURL,
                transport: recorder,
                localAddresses: { ["100.64.0.7"] }
            )
            let model = PairingModel(client: client, credentials: credentials)
            model.pairingCode = "483911"
            model.displayName = "Studio Mac"

            await model.refreshFacts()
            #expect(model.facts == MockServer.pairingFacts)
            #expect(model.preview == .idle)

            let credential = try #require(await model.pair())
            #expect(try credentials.load() == credential)
            #expect(recorder.baseURLs == [loopbackURL, loopbackURL])
        }
    #endif

    @Test func previewSurfacesUnreachableAndUnexpectedAnswersAndRecoversOnCheckAgain() async throws {
        let server = MockServer(authMode: .enforcing, pairingCodes: ["483911": .valid])
        let transport = ScriptedPreviewTransport(.failInTransit)
        let client = APIClientFactory.live(
            serverURL: try #require(URL(string: "http://127.0.0.1:8677")),
            transport: transport
        )
        let model = PairingModel(client: client, credentials: InMemoryCredentialStore())

        model.pairingCode = "483911"
        await model.refreshFacts()
        #expect(model.facts == nil)
        #expect(model.preview == .unreachable)
        let unreachableNotice = try #require(PairingView.previewFailureNotice(for: model.preview))
        #expect(unreachableNotice.keyword == "Couldn't Reach the Daemon")
        #expect(unreachableNotice.offersCheckAgain)

        transport.set(.respond(status: .badGateway, contentType: "text/plain", body: "bad gateway"))
        await model.refreshFacts()
        #expect(model.facts == nil)
        #expect(model.preview == .unexpectedAnswer(statusCode: 502))
        let statusNotice = try #require(PairingView.previewFailureNotice(for: model.preview))
        #expect(statusNotice.keyword == "Unexpected Answer")
        #expect(statusNotice.offersCheckAgain)
        #expect(statusNotice.sentence.contains("HTTP 502"))

        transport.set(.respond(status: .ok, contentType: "application/json", body: "not-json"))
        await model.refreshFacts()
        #expect(model.facts == nil)
        #expect(model.preview == .unexpectedAnswer(statusCode: 200))
        let decodeNotice = try #require(PairingView.previewFailureNotice(for: model.preview))
        #expect(decodeNotice.sentence.contains("HTTP 200"))
        let nilStatusNotice = try #require(
            PairingView.previewFailureNotice(for: .unexpectedAnswer(statusCode: nil)))
        #expect(!nilStatusNotice.sentence.contains("HTTP"))

        model.pairingCode = "483912"
        #expect(model.preview == .idle)

        model.pairingCode = "483911"
        transport.set(.failInTransit)
        await model.refreshFacts()
        #expect(model.preview == .unreachable)
        transport.set(.forward(MockServerTransport(server: server)))
        await model.refreshFacts()
        #expect(model.facts == MockServer.pairingFacts)
        #expect(model.preview == .idle)
    }

    @Test func previewReportsCheckingInFlightAndDropsStaleAnswers() async throws {
        let server = MockServer(
            authMode: .enforcing, pairingCodes: ["483911": .valid, "USEDUP": .consumed])
        let box = PreviewModelBox()
        let transport = HookOnPreviewTransport(base: MockServerTransport(server: server)) {
            await MainActor.run {
                if let model = box.model {
                    box.observedInFlight.append(model.preview)
                    if let replacement = box.replaceCodeInFlight {
                        model.pairingCode = replacement
                    }
                }
            }
        }
        let client = APIClientFactory.live(
            serverURL: try #require(URL(string: "http://127.0.0.1:8677")),
            transport: transport
        )
        let model = PairingModel(client: client, credentials: InMemoryCredentialStore())
        box.model = model

        model.pairingCode = "483911"
        await model.refreshFacts()
        #expect(box.observedInFlight == [.checking])
        #expect(model.facts == MockServer.pairingFacts)
        #expect(model.preview == .idle)

        box.observedInFlight = []
        box.replaceCodeInFlight = "483911"
        model.pairingCode = "USEDUP"
        await model.refreshFacts()
        #expect(box.observedInFlight == [.checking])
        #expect(model.pairingCode == "483911")
        #expect(model.facts == nil)
        #expect(model.preview == .idle)
    }

    @Test func previewDropsStaleSameCodeAnswerAfterNewerRefreshSettles() async throws {
        let server = MockServer(authMode: .enforcing, pairingCodes: ["483911": .valid])
        let transport = HeldFirstPreviewTransport(
            base: MockServerTransport(server: server),
            firstAnswer: .failInTransit
        )
        let client = APIClientFactory.live(
            serverURL: try #require(URL(string: "http://127.0.0.1:8677")),
            transport: transport
        )
        let model = PairingModel(client: client, credentials: InMemoryCredentialStore())
        model.pairingCode = "483911"

        let staleRefresh = Task { await model.refreshFacts() }
        await transport.waitUntilFirstArrived()
        #expect(model.preview == .checking)

        await model.refreshFacts()
        #expect(model.facts == MockServer.pairingFacts)
        #expect(model.preview == .idle)

        transport.releaseFirst()
        await staleRefresh.value

        #expect(model.facts == MockServer.pairingFacts)
        #expect(model.preview == .idle)
    }

    @Test func pairingStoresTheCredentialAndReturnsIt() async throws {
        let server = MockServer(authMode: .enforcing, pairingCodes: ["483911": .valid])
        let credentials = InMemoryCredentialStore()
        let model = PairingModel(
            client: APIClientFactory.mock(server: server), credentials: credentials)
        #expect(!model.canSubmit)
        model.pairingCode = "483911"
        model.displayName = "Ben's iPhone"
        #expect(!model.canSubmit)
        await model.refreshFacts()
        #expect(model.canSubmit)

        let credential = try #require(await model.pair())

        #expect(model.phase == .idle)
        #expect(credential.token.hasPrefix("fsd1."))
        #expect(credential.ntfySubscription.serverURL == "https://ntfy.example")
        #expect(credential.ntfySubscription.topic == "fs-00000000000000000000000000000001")
        #expect(try credentials.load() == credential)
    }

    @Test func separatorFormattedCodeSubmitsCanonically() async throws {
        let server = MockServer(authMode: .enforcing, pairingCodes: ["AB011XYZ": .valid])
        let model = PairingModel(
            client: APIClientFactory.mock(server: server),
            credentials: InMemoryCredentialStore(),
            displayName: "Studio Mac")

        model.applyPairingCodeInput("  ab-oil xyz\n")

        #expect(model.pairingCode == "AB011XYZ")
        #expect(model.formattedPairingCode == "AB01-1XYZ")
        await model.refreshFacts()
        #expect(await model.pair() != nil)
    }

    @Test func rejectedPreviewLeavesPairDisabled() async {
        let server = MockServer(authMode: .enforcing, pairingCodes: ["483911": .valid])
        let model = PairingModel(
            client: APIClientFactory.mock(server: server),
            credentials: InMemoryCredentialStore(),
            displayName: "Studio Mac")

        model.pairingCode = "000000"
        await model.refreshFacts()

        #expect(model.facts == nil)
        #expect(!model.canSubmit)
        #expect(await model.pair() == nil)

        model.pairingCode = "483911"
        await model.refreshFacts()
        #expect(model.facts != nil)
        #expect(model.canSubmit)
    }

    @Test(arguments: [Components.Schemas.DeviceScope.submit_only, .unknown])
    func nonOperatorCodeLeavesPairDisabled(scope: Components.Schemas.DeviceScope) async {
        var facts = MockServer.pairingFacts
        facts.granted_scope = scope
        let server = MockServer(
            authMode: .enforcing, pairingCodes: ["483911": .valid], pairingFacts: facts)
        let model = PairingModel(
            client: APIClientFactory.mock(server: server),
            credentials: InMemoryCredentialStore(),
            pairingCode: "483911",
            displayName: "Studio Mac")

        await model.refreshFacts()

        #expect(model.facts?.granted_scope == scope)
        #expect(!model.canSubmit)
        #expect(await model.pair() == nil)
        #expect(PairingModel.scopeLabel(scope).hasSuffix("this app needs an operator code"))
        #expect(PairingView.scopeNotice(for: scope)?.keyword == "Operator Code Required")
        #expect(PairingView.scopeNotice(for: ._operator) == nil)
    }

    @Test func deviceNamePrefillRemainsEditable() {
        let model = PairingModel(
            client: APIClientFactory.mock(),
            credentials: InMemoryCredentialStore(),
            displayName: "Studio Mac")

        #expect(model.displayName == "Studio Mac")
        model.displayName = "Review iPhone"
        #expect(model.displayName == "Review iPhone")
    }

    @Test func failedPrefilledAttemptRemainsReplaceable() async {
        let model = PairingModel(
            client: APIClientFactory.mock(server: MockServer(authMode: .enforcing)),
            credentials: InMemoryCredentialStore(),
            displayName: "Studio Mac")
        model.prefillPairingCode("stale-code")

        #expect(await model.pair() == nil)
        model.prefillPairingCode("fresh-code")

        #expect(model.pairingCode == "FRESHC0DE")
    }

    @Test func malformedSubscriptionNeverBecomesDurableAuthority() async throws {
        for (serverURL, topic) in [
            ("https://publisher-value@ntfy.example", "fs-00000000000000000000000000000001"),
            ("http://ntfy.example", "fs-00000000000000000000000000000001"),
            ("http://+127.0.0.1", "fs-00000000000000000000000000000001"),
            ("http://0127.0.0.1", "fs-00000000000000000000000000000001"),
            ("http://[::ffff:0127.0.0.1]", "fs-00000000000000000000000000000001"),
            ("http://[::ffff:10.0.0.1]", "fs-00000000000000000000000000000001"),
            ("http://[::1%25does-not-exist]", "fs-00000000000000000000000000000001"),
            ("https://ntfy.example:99999", "fs-00000000000000000000000000000001"),
            ("https://ntfy.example:0", "fs-00000000000000000000000000000001"),
            ("https://ntfy.example%3A99999", "fs-00000000000000000000000000000001"),
            ("https://ntfy.example%40evil.com", "fs-00000000000000000000000000000001"),
            ("https://ntfy.example%2Fevil", "fs-00000000000000000000000000000001"),
            ("https://[not-an-ip]", "fs-00000000000000000000000000000001"),
            ("https://[::gg]", "fs-00000000000000000000000000000001"),
            ("https://[fe80::1::2]", "fs-00000000000000000000000000000001"),
            ("https://[%3A%3A1]", "fs-00000000000000000000000000000001"),
            ("https://[fe80::1%25en0%0Aevil]", "fs-00000000000000000000000000000001"),
            ("https://[fe80::1%25en0%0Aevil]:443", "fs-00000000000000000000000000000001"),
            ("https://[fe80::1%25en0%2Fevil]", "fs-00000000000000000000000000000001"),
            ("https://[fe80::1%25en0%ZZ]", "fs-00000000000000000000000000000001"),
            ("https://[not-an-ip]:443", "fs-00000000000000000000000000000001"),
            ("https://ntfy.example%40evil:443", "fs-00000000000000000000000000000001"),
            ("https://ntfy.example?shared=true", "fs-00000000000000000000000000000001"),
            ("https://ntfy.example", "not-a-private-topic"),
        ] {
            let server = MockServer(
                authMode: .enforcing,
                pairingCodes: ["483911": .valid],
                pairingNtfyServerURL: serverURL,
                pairingNtfyTopic: topic
            )
            let credentials = InMemoryCredentialStore()
            let model = PairingModel(
                client: APIClientFactory.mock(server: server), credentials: credentials)
            model.pairingCode = "483911"
            model.displayName = "Malformed grant"
            await model.refreshFacts()

            #expect(await model.pair() == nil)
            #expect(try credentials.load() == nil)
            guard case .failed(let message) = model.phase else {
                Issue.record("expected malformed subscription failure, got \(model.phase)")
                continue
            }
            #expect(message.contains("private grant"))
            #expect(message.contains("revoke"))
        }
    }

    @Test func daemonAcceptedSubscriptionURLFormsRemainUsable() async throws {
        for serverURL in [
            "http://[::1]",
            "http://[0:0:0:0:0:0:0:1]",
            "http://[::ffff:127.0.0.1]",
            "http://[0:0:0:0:0:ffff:7f00:1]",
            "https://m%C3%BCnich.example",
            "https://[fe80::1%25en0]",
            "https://[fe80::1%25en0%20space]",
            "https://[fe80::1%25en0%25suffix]",
            "https://ntfy.example:443",
            "https://[::1]:443",
            "https://[fe80::1%25en0]:443",
        ] {
            let server = MockServer(
                authMode: .enforcing,
                pairingCodes: ["483911": .valid],
                pairingNtfyServerURL: serverURL
            )
            let model = PairingModel(
                client: APIClientFactory.mock(server: server),
                credentials: InMemoryCredentialStore())
            model.pairingCode = "483911"
            model.displayName = "Loopback grant"
            await model.refreshFacts()

            let credential = try #require(await model.pair())
            #expect(credential.ntfySubscription.serverURL == serverURL)
        }
    }

    @Test func malformedTokensNeverBecomeDurableAuthority() async throws {
        for token in [
            testDeviceToken(for: "device-9"),
            "fsd1.ZGV2aWNlLTE.eA",
        ] {
            let server = MockServer(
                authMode: .enforcing,
                pairingCodes: ["483911": .valid],
                pairingDeviceToken: token
            )
            let credentials = InMemoryCredentialStore()
            let model = PairingModel(
                client: APIClientFactory.mock(server: server), credentials: credentials)
            model.pairingCode = "483911"
            model.displayName = "Malformed grant"
            await model.refreshFacts()

            #expect(await model.pair() == nil)
            #expect(try credentials.load() == nil)
            guard case .failed(let message) = model.phase else {
                Issue.record("expected invalid grant failure, got \(model.phase)")
                continue
            }
            #expect(message.contains("private grant"))
            #expect(message.contains("revoke"))
        }
    }

    @Test func rejectionSurfacesOneUndifferentiatedMessage() async throws {
        let credentials = InMemoryCredentialStore()

        var failures: Set<String> = []
        for deadState in [MockServer.PairingCodeState.consumed, .expired] {
            let server = MockServer(
                authMode: .enforcing, pairingCodes: ["483911": .valid])
            let model = PairingModel(
                client: APIClientFactory.mock(server: server), credentials: credentials)
            model.displayName = "probe"
            model.pairingCode = "483911"
            await model.refreshFacts()
            #expect(model.canSubmit)

            await server.seedPairingCode("483911", state: deadState)
            #expect(await model.pair() == nil)
            guard case .failed(let message) = model.phase else {
                Issue.record("expected a rejection for \(deadState), got \(model.phase)")
                continue
            }
            failures.insert(message)
        }
        #expect(failures.count == 1)
        #expect(try credentials.load() == nil)
    }

    @Test func aGrantWhoseCredentialCannotBeStoredFailsLoud() async throws {
        let server = MockServer(authMode: .enforcing, pairingCodes: ["483911": .valid])
        let model = PairingModel(
            client: APIClientFactory.mock(server: server),
            credentials: FailingCredentialStore())
        model.pairingCode = "483911"
        model.displayName = "Ben's iPhone"
        await model.refreshFacts()

        #expect(await model.pair() == nil)

        guard case .failed(let message) = model.phase else {
            Issue.record("expected a loud failure, got \(model.phase)")
            return
        }
        #expect(message.contains("revoke"))
    }
}

@Suite @MainActor struct AppSessionTests {
    @Test func freshDeviceRequiresConnectionUnlessDemoIsExplicit() {
        for (mock, pairingDemo, expected) in [
            (false, false, AppSession.LaunchMode.needsConnection),
            (true, false, .mock),
            (false, true, .pairingDemo),
        ] {
            #expect(
                AppSession.launchMode(
                    argumentServerURL: nil, pairingDemo: pairingDemo, mockMode: mock,
                    readiness: .absent, persistedServerURL: nil, localDaemonURL: nil,
                    hasCredential: { _ in
                        Issue.record("An unconfigured launch must not look up credentials")
                        return false
                    }) == expected)
        }
    }

    @Test func invalidExplicitServerRequiresConnectionInsteadOfDemoOrFallback() {
        #expect(
            AppSession.launchMode(
                argumentServerURL: "not-a-server", pairingDemo: true, mockMode: true,
                readiness: .absent, persistedServerURL: "https://daemon.example",
                localDaemonURL: prodDaemonURL,
                hasCredential: { _ in false }) == .needsConnection)
    }

    @Test func connectionAddressAcceptsOnlyUsableDaemonURLs() {
        #expect(AppSession.serverURL(from: " http://100.64.0.1:7331 \n")?.absoluteString == "http://100.64.0.1:7331")
        #expect(AppSession.serverURL(from: "https://daemon.example/freeside") != nil)
        for value in [
            "", "not-a-server", "file:///tmp/server", "http://host:65536", "http://host:0",
            "https://user:password@host", "https://host?token=value", "https://host#fragment",
        ] {
            #expect(AppSession.serverURL(from: value) == nil)
        }
    }

    @Test func launchResolutionUsesExplicitModesThenReadinessThenPersisted() {
        let local = DaemonReadiness(
            apiURL: URL(string: "http://127.0.0.1:7331")!, pairingCode: "483911", environment: .prod, runID: "test-run")

        #expect(
            AppSession.launchMode(
                argumentServerURL: "http://127.0.0.1:9000",
                pairingDemo: false,
                mockMode: true,
                readiness: .ready(local),
                persistedServerURL: "https://daemon.example",
                localDaemonURL: prodDaemonURL,
                hasCredential: { _ in false })
                == .live(URL(string: "http://127.0.0.1:9000")!, pairingCode: ""))
        #expect(
            AppSession.launchMode(
                argumentServerURL: nil,
                pairingDemo: true,
                mockMode: true,
                readiness: .ready(local),
                persistedServerURL: "https://daemon.example",
                localDaemonURL: prodDaemonURL,
                hasCredential: { _ in false }) == .pairingDemo)
        #expect(
            AppSession.launchMode(
                argumentServerURL: nil,
                pairingDemo: false,
                mockMode: true,
                readiness: .ready(local),
                persistedServerURL: "https://daemon.example",
                localDaemonURL: prodDaemonURL,
                hasCredential: { _ in false }) == .mock)
        #expect(
            AppSession.launchMode(
                argumentServerURL: nil,
                pairingDemo: false,
                mockMode: false,
                readiness: .ready(local),
                persistedServerURL: "https://daemon.example",
                localDaemonURL: prodDaemonURL,
                hasCredential: { _ in false })
                == .live(local.apiURL, pairingCode: "483911"))
        let staleLocal = DaemonReadiness(
            apiURL: URL(string: "http://127.0.0.1:49152")!, pairingCode: "stale-code", environment: .prod,
            runID: "test-run")
        #expect(
            AppSession.launchMode(
                argumentServerURL: nil,
                pairingDemo: false,
                mockMode: false,
                readiness: .ready(staleLocal),
                persistedServerURL: nil,
                localDaemonURL: prodDaemonURL,
                hasCredential: { _ in false })
                == .live(prodDaemonURL, pairingCode: ""))
        #expect(
            AppSession.launchMode(
                argumentServerURL: nil,
                pairingDemo: false,
                mockMode: false,
                readiness: .absent,
                persistedServerURL: "https://daemon.example",
                localDaemonURL: prodDaemonURL,
                hasCredential: { _ in false })
                == .live(URL(string: "https://daemon.example")!, pairingCode: ""))
        #expect(
            AppSession.launchMode(
                argumentServerURL: nil,
                pairingDemo: false,
                mockMode: false,
                readiness: .absent,
                persistedServerURL: nil,
                localDaemonURL: prodDaemonURL,
                hasCredential: { _ in false })
                == .live(prodDaemonURL, pairingCode: ""))
    }

    @Test func launchResolutionPrefersTheDeploymentWithACredential() {
        let readinessURL = URL(string: "http://127.0.0.1:7331")!
        let persistedURL = URL(string: "http://127.0.0.1:8677")!
        let readiness = DaemonReadiness(
            apiURL: readinessURL, pairingCode: "483911", environment: .prod, runID: "test-run")

        #expect(
            AppSession.launchMode(
                argumentServerURL: nil,
                pairingDemo: false,
                mockMode: false,
                readiness: .ready(readiness),
                persistedServerURL: persistedURL.absoluteString,
                localDaemonURL: readinessURL,
                hasCredential: { $0 == persistedURL })
                == .live(persistedURL, pairingCode: ""))
        #expect(
            AppSession.launchMode(
                argumentServerURL: nil,
                pairingDemo: false,
                mockMode: false,
                readiness: .ready(readiness),
                persistedServerURL: persistedURL.absoluteString,
                localDaemonURL: readinessURL,
                hasCredential: { _ in false })
                == .live(readinessURL, pairingCode: "483911"))
        #expect(
            AppSession.launchMode(
                argumentServerURL: nil,
                pairingDemo: false,
                mockMode: false,
                readiness: .ready(readiness),
                persistedServerURL: persistedURL.absoluteString,
                localDaemonURL: readinessURL,
                hasCredential: { $0 == readinessURL || $0 == persistedURL })
                == .live(readinessURL, pairingCode: "483911"))
        #expect(
            AppSession.launchMode(
                argumentServerURL: "http://127.0.0.1:9000",
                pairingDemo: false,
                mockMode: false,
                readiness: .ready(readiness),
                persistedServerURL: persistedURL.absoluteString,
                localDaemonURL: readinessURL,
                hasCredential: { $0 == persistedURL })
                == .live(URL(string: "http://127.0.0.1:9000")!, pairingCode: ""))
        for malformedURL in ["%", "http://daemon.example:65536"] {
            var probedURLs: [URL] = []
            #expect(
                AppSession.launchMode(
                    argumentServerURL: nil,
                    pairingDemo: false,
                    mockMode: false,
                    readiness: .ready(readiness),
                    persistedServerURL: malformedURL,
                    localDaemonURL: readinessURL,
                    hasCredential: {
                        probedURLs.append($0)
                        return $0 != readinessURL
                    })
                    == .live(readinessURL, pairingCode: "483911"))
            #expect(probedURLs == [readinessURL])
        }
    }

    private func tierLaunchMode(
        _ environment: FreesideEnvironment,
        readinessDirectory: String? = nil,
        persistedServerURL: String? = nil,
        readiness: DaemonReadinessOutcome = .absent,
        fileManager: FileManager = .default,
        hasCredential: (URL) -> Bool = { _ in false },
        readPaths: inout [String]
    ) throws(AppSession.LaunchError) -> AppSession.LaunchMode {
        var paths: [String] = []
        defer { readPaths = paths }
        return try AppSession.launchMode(
            environment: environment,
            argumentServerURL: nil,
            pairingDemo: false,
            mockMode: false,
            readinessDirectory: readinessDirectory,
            persistedServerURL: persistedServerURL,
            readReadiness: {
                paths.append($0.path)
                return readiness
            },
            hasCredential: hasCredential,
            fileManager: fileManager)
    }

    @Test func supervisedTiersReadTheirOwnReadinessAndFallBackToTheirOwnPort() throws {
        for (environment, root, port) in [
            (FreesideEnvironment.prod, "/Freeside/daemon/readiness.json", 7331),
            (.dev, "/Freeside Dev/daemon/readiness.json", 7332),
        ] {
            var readPaths: [String] = []
            let url = try #require(URL(string: "http://127.0.0.1:\(port)"))
            #expect(try tierLaunchMode(environment, readPaths: &readPaths) == .live(url, pairingCode: ""))
            #expect(readPaths.count == 1)
            #expect(readPaths.first?.hasSuffix("/Application Support\(root)") == true)

            let readiness = DaemonReadiness(
                apiURL: url, pairingCode: "483911", environment: environment, runID: "test-run")
            #expect(
                try tierLaunchMode(environment, readiness: .ready(readiness), readPaths: &readPaths)
                    == .live(url, pairingCode: "483911"))
            let foreign = DaemonReadiness(
                apiURL: try #require(URL(string: "http://127.0.0.1:\(port == 7331 ? 7332 : 7331)")),
                pairingCode: "foreign", environment: environment, runID: "test-run")
            #expect(
                try tierLaunchMode(environment, readiness: .ready(foreign), readPaths: &readPaths)
                    == .live(url, pairingCode: ""))
            #expect(
                try tierLaunchMode(
                    environment, persistedServerURL: "https://daemon.example", readPaths: &readPaths)
                    == .live(try #require(URL(string: "https://daemon.example")), pairingCode: ""))
            #expect(
                try tierLaunchMode(
                    environment, persistedServerURL: "https://daemon.example", readiness: .expired(readiness),
                    readPaths: &readPaths)
                    == .live(try #require(URL(string: "https://daemon.example")), pairingCode: ""))
        }
    }

    @Test func ephemeralWithoutArgumentsAsksForAConnection() throws {
        var readPaths: [String] = []
        #expect(
            try tierLaunchMode(.ephemeral, persistedServerURL: prodDaemonURL.absoluteString, readPaths: &readPaths)
                == .needsConnection)
        #expect(readPaths.isEmpty)
        #expect(
            try tierLaunchMode(
                .ephemeral, persistedServerURL: "https://daemon.example", readPaths: &readPaths)
                == .needsConnection)
    }

    @Test func ephemeralFollowsTheNamedReadinessDirectory() throws {
        let runURL = try #require(URL(string: "http://127.0.0.1:52811"))
        var readPaths: [String] = []
        #expect(
            try tierLaunchMode(
                .ephemeral, readinessDirectory: "/tmp/run-1",
                persistedServerURL: prodDaemonURL.absoluteString,
                readiness: .ready(
                    DaemonReadiness(apiURL: runURL, pairingCode: "483911", environment: .ephemeral, runID: "test-run")),
                readPaths: &readPaths)
                == .live(runURL, pairingCode: "483911"))
        #expect(readPaths == ["/tmp/run-1/readiness.json"])
        #expect(
            try tierLaunchMode(
                .ephemeral, readinessDirectory: "/tmp/run-1",
                persistedServerURL: prodDaemonURL.absoluteString,
                readiness: .expired(
                    DaemonReadiness(apiURL: runURL, pairingCode: "483911", environment: .ephemeral, runID: "test-run")),
                readPaths: &readPaths)
                == .live(runURL, pairingCode: ""))
        #expect(
            try tierLaunchMode(
                .ephemeral, readinessDirectory: "/tmp/run-1",
                persistedServerURL: prodDaemonURL.absoluteString, readPaths: &readPaths)
                == .needsConnection)
    }

    @Test func ephemeralNeverProbesStoredCredentials() throws {
        let runURL = try #require(URL(string: "http://127.0.0.1:52811"))
        var probed: [URL] = []
        var readPaths: [String] = []
        #expect(
            try tierLaunchMode(
                .ephemeral, readinessDirectory: "/tmp/run-1",
                persistedServerURL: prodDaemonURL.absoluteString,
                readiness: .ready(
                    DaemonReadiness(apiURL: runURL, pairingCode: "483911", environment: .ephemeral, runID: "test-run")),
                hasCredential: {
                    probed.append($0)
                    return true
                },
                readPaths: &readPaths)
                == .live(runURL, pairingCode: "483911"))
        #expect(probed.isEmpty)
    }

    @Test func readinessDirectoryIsRefusedOutsideEphemeralOrWhenRelative() {
        var readPaths: [String] = []
        for environment in [FreesideEnvironment.prod, .dev] {
            #expect(throws: AppSession.LaunchError.readinessDirectoryInSupervisedTier(environment)) {
                try tierLaunchMode(environment, readinessDirectory: "/tmp/run-1", readPaths: &readPaths)
            }
        }
        #expect(throws: AppSession.LaunchError.readinessDirectoryNotAbsolute("run-1")) {
            try tierLaunchMode(.ephemeral, readinessDirectory: "run-1", readPaths: &readPaths)
        }
        #expect(readPaths.isEmpty)
    }

    @Test func ephemeralRefusesAReadinessDirectoryInsideASupervisedRoot() throws {
        let sandbox = FileManager.default.temporaryDirectory
            .appendingPathComponent("tier-roots-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: sandbox) }
        let applicationSupport = sandbox.appendingPathComponent("Application Support", isDirectory: true)
        let prodRoot = applicationSupport.appendingPathComponent("Freeside", isDirectory: true)
        try FileManager.default.createDirectory(
            at: prodRoot.appendingPathComponent("daemon"), withIntermediateDirectories: true)
        let alias = sandbox.appendingPathComponent("alias")
        try FileManager.default.createSymbolicLink(at: alias, withDestinationURL: prodRoot)
        let fileManager = ApplicationSupportOverride(applicationSupport)

        var readPaths: [String] = []
        for (path, owner) in [
            (prodRoot.path, FreesideEnvironment.prod),
            (prodRoot.appendingPathComponent("daemon").path, .prod),
            (applicationSupport.appendingPathComponent("Freeside Dev/daemon").path, .dev),
            (alias.appendingPathComponent("daemon").path, .prod),
        ] {
            #expect(throws: AppSession.LaunchError.readinessDirectoryUnderSupervisedRoot(path, owner)) {
                try tierLaunchMode(
                    .ephemeral, readinessDirectory: path, fileManager: fileManager, readPaths: &readPaths)
            }
        }
        #expect(readPaths.isEmpty)

        let sibling = applicationSupport.appendingPathComponent("Freeside Devious/daemon").path
        #expect(
            try tierLaunchMode(
                .ephemeral, readinessDirectory: sibling, fileManager: fileManager, readPaths: &readPaths)
                == .needsConnection)
        #expect(readPaths == [sibling + "/readiness.json"])
    }

    @Test func explicitLaunchModesStillWinInEveryTier() throws {
        let explicitURL = try #require(URL(string: "http://127.0.0.1:9000"))
        for environment in FreesideEnvironment.allCases {
            let refused = DaemonReadinessOutcome.refused(.daemonTooOld(app: environment))
            let readinessDirectory = environment.isSupervised ? nil : "/tmp/run-1"
            let resolve = { (argumentServerURL: String?, pairingDemo: Bool, mockMode: Bool) throws in
                try AppSession.launchMode(
                    environment: environment, argumentServerURL: argumentServerURL,
                    pairingDemo: pairingDemo, mockMode: mockMode,
                    readinessDirectory: readinessDirectory, persistedServerURL: nil,
                    readReadiness: { _ in refused }, hasCredential: { _ in false })
            }
            #expect(try resolve(nil, false, true) == .mock)
            #expect(try resolve(nil, true, false) == .pairingDemo)
            #expect(try resolve(explicitURL.absoluteString, false, false) == .live(explicitURL, pairingCode: ""))
            #expect(try resolve(nil, false, false) == .refused(.daemonTooOld(app: environment)))
        }
    }

    @Test func aRefusedReadinessFileBeatsPersistedURLAndFixedPortInEveryTier() throws {
        for (environment, other) in [
            (FreesideEnvironment.prod, FreesideEnvironment.dev), (.dev, .prod), (.ephemeral, .dev),
        ] {
            let mismatch = DaemonReadinessRefusal.environmentMismatch(app: environment, daemon: other)
            var readPaths: [String] = []
            #expect(
                try tierLaunchMode(
                    environment,
                    readinessDirectory: environment.isSupervised ? nil : "/tmp/run-1",
                    persistedServerURL: "https://daemon.example",
                    readiness: .refused(mismatch),
                    hasCredential: { _ in true },
                    readPaths: &readPaths)
                    == .refused(mismatch))
            #expect(readPaths.count == 1)
            #expect(
                try tierLaunchMode(
                    environment,
                    readinessDirectory: environment.isSupervised ? nil : "/tmp/run-1",
                    readiness: .refused(.daemonTooOld(app: environment)),
                    readPaths: &readPaths)
                    == .refused(.daemonTooOld(app: environment)))
        }
    }

    @Test func aRefusedLaunchShowsTheRefusalUntilAnAddressIsTyped() throws {
        let refusal = DaemonReadinessRefusal.environmentMismatch(app: .prod, daemon: .dev)
        let session = AppSession.session(
            for: .refused(refusal), localDaemonURL: prodDaemonURL, cacheRoot: nil,
            credentialStore: { _ in InMemoryCredentialStore() }, persistServerURL: { _ in })
        guard case .needsConnection = session.phase else {
            Issue.record("expected the connect screen")
            return
        }
        #expect(session.connectionRefusal == refusal)

        session.connect(serverURL: try #require(URL(string: "http://127.0.0.1:9000")))
        #expect(session.connectionRefusal == nil)
    }

    @Test func aSessionWithoutALocalDaemonKeepsItsPrefillWhenReadinessDisappears() {
        let session = AppSession(
            client: APIClientFactory.mock(),
            credentials: InMemoryCredentialStore(),
            cache: InMemoryCacheStore(),
            pairingCode: "run-code",
            deploymentURL: prodDaemonURL)
        guard case .needsPairing(let model) = session.phase else {
            Issue.record("expected pairing")
            return
        }
        session.applyReadiness(nil)
        #expect(model.pairingCode == "RUNC0DE")
    }

    @Test func readinessPrefillsPairingWithoutChangingManualFallback() {
        let empty = AppSession(
            client: APIClientFactory.mock(),
            credentials: InMemoryCredentialStore(),
            cache: InMemoryCacheStore())
        guard case .needsPairing(let emptyModel) = empty.phase else {
            Issue.record("expected the manual pairing fallback")
            return
        }
        #expect(emptyModel.pairingCode.isEmpty)

        let prefilled = AppSession(
            client: APIClientFactory.mock(),
            credentials: InMemoryCredentialStore(),
            cache: InMemoryCacheStore(),
            pairingCode: "483911")
        guard case .needsPairing(let prefilledModel) = prefilled.phase else {
            Issue.record("expected readiness-backed pairing")
            return
        }
        #expect(prefilledModel.pairingCode == "483911")

        let stale = AppSession(
            client: APIClientFactory.mock(),
            credentials: InMemoryCredentialStore(),
            cache: InMemoryCacheStore(),
            pairingCode: "stale-code",
            deploymentURL: prodDaemonURL,
            localDaemonURL: prodDaemonURL)
        guard case .needsPairing(let staleModel) = stale.phase else {
            Issue.record("expected stale readiness-backed pairing")
            return
        }
        stale.applyReadiness(
            DaemonReadiness(
                apiURL: prodDaemonURL, pairingCode: "fresh-code", environment: .prod, runID: "test-run"))
        #expect(staleModel.pairingCode == "FRESHC0DE")
        stale.applyReadiness(nil)
        #expect(staleModel.pairingCode.isEmpty)
        stale.applyReadiness(
            DaemonReadiness(
                apiURL: prodDaemonURL, pairingCode: "replacement-code", environment: .prod, runID: "test-run"))
        #expect(staleModel.pairingCode == "REP1ACEMENTC0DE")
        staleModel.pairingCode = ""
        stale.applyReadiness(
            DaemonReadiness(
                apiURL: prodDaemonURL, pairingCode: "newer-code", environment: .prod, runID: "test-run"))
        #expect(staleModel.pairingCode.isEmpty)
        staleModel.pairingCode = "operator-input"
        stale.applyReadiness(
            DaemonReadiness(
                apiURL: prodDaemonURL, pairingCode: "newest-code", environment: .prod, runID: "test-run"))
        #expect(staleModel.pairingCode == "operator-input")

        empty.applyReadiness(
            DaemonReadiness(
                apiURL: prodDaemonURL, pairingCode: "later-code", environment: .prod, runID: "test-run"))
        #expect(emptyModel.pairingCode.isEmpty)

        let local = AppSession(
            client: APIClientFactory.mock(),
            credentials: InMemoryCredentialStore(),
            cache: InMemoryCacheStore(),
            deploymentURL: prodDaemonURL,
            localDaemonURL: prodDaemonURL)
        guard case .needsPairing(let localModel) = local.phase else {
            Issue.record("expected local manual pairing")
            return
        }
        local.applyReadiness(
            DaemonReadiness(
                apiURL: prodDaemonURL, pairingCode: "later-code", environment: .prod, runID: "test-run"))
        #expect(localModel.pairingCode == "1ATERC0DE")
        localModel.pairingCode = "operator-input"
        local.applyReadiness(nil)
        #expect(localModel.pairingCode == "operator-input")
        local.applyReadiness(
            DaemonReadiness(
                apiURL: prodDaemonURL, pairingCode: "newer-code", environment: .prod, runID: "test-run"))
        #expect(localModel.pairingCode == "operator-input")

        let editedBeforeReadiness = AppSession(
            client: APIClientFactory.mock(),
            credentials: InMemoryCredentialStore(),
            cache: InMemoryCacheStore(),
            deploymentURL: prodDaemonURL,
            localDaemonURL: prodDaemonURL)
        guard case .needsPairing(let editedModel) = editedBeforeReadiness.phase else {
            Issue.record("expected local manual pairing before readiness")
            return
        }
        editedModel.pairingCode = "manual-code"
        editedModel.pairingCode = ""
        editedBeforeReadiness.applyReadiness(
            DaemonReadiness(
                apiURL: prodDaemonURL, pairingCode: "late-code", environment: .prod, runID: "test-run"))
        #expect(editedModel.pairingCode.isEmpty)
    }

    @Test func aSessionWithoutACredentialNeedsPairingAndCompletes() async throws {
        let server = MockServer(authMode: .enforcing, pairingCodes: ["483911": .valid])
        let credentials = InMemoryCredentialStore()
        let session = AppSession(
            client: APIClientFactory.mock(server: server) { (try? credentials.load())?.token },
            credentials: credentials,
            cache: InMemoryCacheStore()
        )
        guard case .needsPairing(let model) = session.phase else {
            Issue.record("expected the pairing gate, got \(session.phase)")
            return
        }

        model.pairingCode = "483911"
        model.displayName = "Ben's iPhone"
        await model.refreshFacts()
        let credential = try #require(await model.pair())
        session.completePairing(credential)

        guard case .ready(let coordinator) = session.phase else {
            Issue.record("expected a ready session, got \(session.phase)")
            return
        }
        #expect(coordinator.store.device.deviceID == credential.deviceID)
        await coordinator.bootstrap()
        #expect(coordinator.store.freshness == .fresh)
        #expect(!coordinator.store.rows.isEmpty)
    }

    @Test func credentialsAndCacheAreScopedToTheDaemonDeployment() throws {
        let a = URL(string: "https://Daemon.Example:8443/")!
        let sameAsA = URL(string: "https://daemon.example:8443")!
        let otherPort = URL(string: "https://daemon.example:9000")!
        let otherHost = URL(string: "https://other.example:8443")!

        #expect(AppSession.deploymentKey(for: a) == AppSession.deploymentKey(for: sameAsA))
        #expect(AppSession.deploymentKey(for: a) != AppSession.deploymentKey(for: otherPort))
        #expect(AppSession.deploymentKey(for: a) != AppSession.deploymentKey(for: otherHost))
        #expect(AppSession.cacheDirectory(for: a) == AppSession.cacheDirectory(for: sameAsA))
        #expect(AppSession.cacheDirectory(for: a) != AppSession.cacheDirectory(for: otherPort))

        let colonPath = URL(string: "https://daemon.example/a:b")!
        let slashPath = URL(string: "https://daemon.example/a/b")!
        let encodedSlashPath = URL(string: "https://daemon.example/a%2Fb")!
        #expect(
            AppSession.deploymentKey(for: colonPath) != AppSession.deploymentKey(for: slashPath))
        #expect(
            AppSession.cacheDirectory(for: colonPath)
                != AppSession.cacheDirectory(for: slashPath))
        #expect(
            AppSession.deploymentKey(for: encodedSlashPath)
                != AppSession.deploymentKey(for: slashPath))
        #expect(
            AppSession.cacheDirectory(for: encodedSlashPath)
                != AppSession.cacheDirectory(for: slashPath))
    }

    @Test func completePairingPersistsTheLiveDeploymentURLForRelaunch() async throws {
        let deploymentURL = URL(string: "http://100.64.0.1:7331")!
        let server = MockServer(authMode: .enforcing, pairingCodes: ["483911": .valid])
        let credentials = InMemoryCredentialStore()
        var persisted: [URL] = []
        let session = AppSession(
            client: APIClientFactory.mock(server: server) { (try? credentials.load())?.token },
            credentials: credentials,
            cache: InMemoryCacheStore(),
            deploymentURL: deploymentURL,
            persistServerURL: { persisted.append($0) }
        )
        guard case .needsPairing(let model) = session.phase else {
            Issue.record("expected the pairing gate, got \(session.phase)")
            return
        }
        model.pairingCode = "483911"
        model.displayName = "Ben's iPhone"
        await model.refreshFacts()
        let credential = try #require(await model.pair())
        session.completePairing(credential)

        #expect(persisted == [deploymentURL])
        #expect(
            AppSession.launchMode(
                argumentServerURL: nil,
                pairingDemo: false,
                mockMode: false,
                readiness: .absent,
                persistedServerURL: persisted.first?.absoluteString,
                localDaemonURL: nil,
                hasCredential: { _ in true })
                == .live(deploymentURL, pairingCode: ""))
    }

    @Test func completePairingPersistsNothingWithoutALiveDeployment() async throws {
        let server = MockServer(authMode: .enforcing, pairingCodes: ["483911": .valid])
        let credentials = InMemoryCredentialStore()
        var persisted: [URL] = []
        let session = AppSession(
            client: APIClientFactory.mock(server: server) { (try? credentials.load())?.token },
            credentials: credentials,
            cache: InMemoryCacheStore(),
            persistServerURL: { persisted.append($0) }
        )
        guard case .needsPairing(let model) = session.phase else {
            Issue.record("expected the pairing gate, got \(session.phase)")
            return
        }
        model.pairingCode = "483911"
        model.displayName = "Ben's iPhone"
        await model.refreshFacts()
        let credential = try #require(await model.pair())
        session.completePairing(credential)

        #expect(persisted.isEmpty)
    }

    @Test func aSessionWithACredentialIsReadyImmediately() async throws {
        let credentials = InMemoryCredentialStore(
            credential: DeviceCredential(
                deviceID: "device-7", token: testDeviceToken(for: "device-7"),
                ntfySubscription: .mock)!)
        let session = AppSession(
            client: APIClientFactory.mock(),
            credentials: credentials,
            cache: InMemoryCacheStore()
        )
        guard case .ready(let coordinator) = session.phase else {
            Issue.record("expected a ready session, got \(session.phase)")
            return
        }
        #expect(coordinator.store.device.deviceID == "device-7")
    }

    @Test func aSessionReportsItsNtfySubscriptionOnlyWhilePaired() throws {
        let subscription = try #require(
            DeviceNtfySubscription(
                serverURL: "https://ntfy.example", topic: "fs-00000000000000000000000000000007"))
        let paired = AppSession(
            client: APIClientFactory.mock(),
            credentials: InMemoryCredentialStore(
                credential: try #require(
                    DeviceCredential(
                        deviceID: "device-7", token: testDeviceToken(for: "device-7"),
                        ntfySubscription: subscription))),
            cache: InMemoryCacheStore())
        #expect(paired.ntfySubscription == subscription)

        let unpaired = AppSession(
            client: APIClientFactory.mock(), credentials: InMemoryCredentialStore(credential: nil),
            cache: InMemoryCacheStore())
        #expect(unpaired.ntfySubscription == nil)
    }

    @Test func changingServerPreservesSavedCredentialsAndDeployment() throws {
        let deploymentURL = URL(string: "http://100.64.0.1:7331")!
        let credential = DeviceCredential(
            deviceID: "device-change", token: testDeviceToken(for: "device-change"),
            ntfySubscription: .mock)!
        let credentials = InMemoryCredentialStore(credential: credential)
        var persisted: [URL] = []
        let session = AppSession(
            client: APIClientFactory.mock(), credentials: credentials,
            cache: InMemoryCacheStore(), deploymentURL: deploymentURL,
            persistServerURL: { persisted.append($0) })

        session.changeServer()

        guard case .needsConnection = session.phase else {
            Issue.record("expected address entry, got \(session.phase)")
            return
        }
        #expect(try credentials.load() == credential)
        #expect(persisted == [deploymentURL])
    }

    @Test func serverURLFollowsTheSelectedDeployment() {
        let launchURL = URL(string: "http://127.0.0.1:7331")!
        let typedURL = URL(string: "http://127.0.0.1:49152")!
        let session = AppSession(
            client: APIClientFactory.mock(), credentials: InMemoryCredentialStore(),
            cache: InMemoryCacheStore(), deploymentURL: launchURL, cacheRoot: nil,
            credentialStore: { _ in InMemoryCredentialStore() }, persistServerURL: { _ in })
        #expect(session.serverURL == launchURL)

        session.changeServer()
        #expect(session.serverURL == nil)

        session.connect(serverURL: typedURL)
        #expect(session.serverURL == typedURL)
    }

    @Test func readinessRunIsFollowedOnlyWhenTheReadinessFileChoseTheDeployment() {
        let path = "/tmp/wt/.dev-instance.abc123/daemon"
        let runURL = URL(string: "http://127.0.0.1:49152")!
        #expect(
            AppSession.followedReadinessRun(
                path, argumentServerURL: nil, mode: .live(runURL, pairingCode: "123456"))
                == AppSession.ReadinessRun(
                    directory: URL(fileURLWithPath: path, isDirectory: true), deploymentURL: runURL))
        #expect(
            AppSession.followedReadinessRun(
                nil, argumentServerURL: nil, mode: .live(runURL, pairingCode: "")) == nil)
        #expect(
            AppSession.followedReadinessRun(
                path, argumentServerURL: runURL.absoluteString, mode: .live(runURL, pairingCode: ""))
                == nil)
        for mode: AppSession.LaunchMode in [.needsConnection, .pairingDemo, .mock] {
            #expect(AppSession.followedReadinessRun(path, argumentServerURL: nil, mode: mode) == nil)
        }
    }

    @Test func readinessDirectoryLastsOnlyWhileTheSessionShowsThatRun() {
        let runURL = URL(string: "http://127.0.0.1:49152")!
        let directory = URL(fileURLWithPath: "/tmp/wt/.dev-instance.abc123/daemon", isDirectory: true)
        let session = AppSession(
            client: APIClientFactory.mock(), credentials: InMemoryCredentialStore(),
            cache: InMemoryCacheStore(), deploymentURL: runURL, cacheRoot: nil,
            credentialStore: { _ in InMemoryCredentialStore() }, persistServerURL: { _ in })
        session.readinessRun = AppSession.ReadinessRun(directory: directory, deploymentURL: runURL)
        #expect(session.readinessDirectory == directory)

        session.changeServer()
        #expect(session.readinessDirectory == nil)

        session.connect(serverURL: URL(string: "http://127.0.0.1:49153")!)
        #expect(session.readinessDirectory == nil)

        session.connect(serverURL: runURL)
        #expect(session.readinessDirectory == directory)
    }

    @Test func ephemeralKeepsDeviceCredentialsOutOfTheKeychain() {
        let url = URL(string: "http://127.0.0.1:7400")!
        let keychain = InMemoryCredentialStore()
        func store(_ environment: FreesideEnvironment) -> InMemoryCredentialStore? {
            AppSession.credentialStore(for: environment, keychainStore: { _ in keychain })(url)
                as? InMemoryCredentialStore
        }
        #expect(store(.ephemeral).map { $0 !== keychain } == true)
        #expect(store(.prod) === keychain)
        #expect(store(.dev) === keychain)
        #expect(AppSession.keychainCredentialStore(for: url) is KeychainCredentialStore)

        let directory = URL(fileURLWithPath: "/tmp/roots/exit/daemon", isDirectory: true)
        let followed = AppSession.credentialStore(
            for: .ephemeral, keychainStore: { _ in keychain },
            readinessRun: AppSession.ReadinessRun(directory: directory, deploymentURL: url))
        let runStore = followed(URL(string: "http://127.0.0.1:7400/")!) as? ReadinessDirectoryCredentialStore
        #expect(runStore?.fileURL == directory.appendingPathComponent(ReadinessDirectoryCredentialStore.fileName))
        #expect(followed(URL(string: "http://127.0.0.1:7401")!) is InMemoryCredentialStore)
        let supervised = AppSession.credentialStore(
            for: .dev, keychainStore: { _ in keychain },
            readinessRun: AppSession.ReadinessRun(directory: directory, deploymentURL: url))
        #expect(supervised(url) as? InMemoryCredentialStore === keychain)
    }

    @Test func ephemeralPairingLastsAsLongAsTheRoot() throws {
        let runURL = try #require(URL(string: "http://127.0.0.1:52811"))
        let root = FileManager.default.temporaryDirectory
            .appendingPathComponent(UUID().uuidString, isDirectory: true)
        let otherRoot = root.appendingPathComponent("other", isDirectory: true)
        try FileManager.default.createDirectory(at: otherRoot, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }
        func launch(_ directory: URL) -> AppSession {
            AppSession.session(
                for: .live(runURL, pairingCode: ""), localDaemonURL: nil, cacheRoot: nil,
                credentialStore: AppSession.credentialStore(
                    for: .ephemeral,
                    keychainStore: { _ in
                        Issue.record("an ephemeral launch must not reach the Keychain")
                        return InMemoryCredentialStore()
                    },
                    readinessRun: AppSession.ReadinessRun(directory: directory, deploymentURL: runURL)),
                persistServerURL: { _ in })
        }
        try ReadinessDirectoryCredentialStore(directory: root, deploymentURL: runURL).save(
            DeviceCredential(
                deviceID: "device-7", token: testDeviceToken(for: "device-7"), ntfySubscription: .mock)!)

        let relaunched = launch(root)
        guard case .ready(let coordinator) = relaunched.phase else {
            Issue.record("expected a relaunch on the same root to open paired, got \(relaunched.phase)")
            return
        }
        #expect(coordinator.store.device.deviceID == "device-7")

        guard case .needsPairing = launch(otherRoot).phase else {
            Issue.record("expected a new root to pair afresh")
            return
        }

        coordinator.store.publish(.unauthenticated)
        try relaunched.rePair()
        guard case .needsPairing = relaunched.phase else {
            Issue.record("expected pairing after re-pair, got \(relaunched.phase)")
            return
        }
        #expect(try ReadinessDirectoryCredentialStore(directory: root, deploymentURL: runURL).load() == nil)
        guard case .needsPairing = launch(root).phase else {
            Issue.record("expected the next launch after a re-pair to pair")
            return
        }
    }

    @Test func aTypedServerUsesTheSessionsCredentialStore() {
        let typedURL = URL(string: "http://127.0.0.1:7400")!
        var requested: [URL] = []
        let session = AppSession(
            client: APIClientFactory.mock(), credentials: InMemoryCredentialStore(),
            cache: InMemoryCacheStore(), cacheRoot: nil,
            credentialStore: { url in
                requested.append(url)
                return InMemoryCredentialStore()
            },
            persistServerURL: { _ in })

        session.changeServer()
        session.connect(serverURL: typedURL)

        #expect(requested == [typedURL])
        guard case .needsPairing = session.phase else {
            Issue.record("expected pairing, got \(session.phase)")
            return
        }
    }

    @Test func aCredentialReadyLiveSessionPersistsItsDeploymentURL() async throws {
        let deploymentURL = URL(string: "http://100.64.0.1:7331")!
        let credentials = InMemoryCredentialStore(
            credential: DeviceCredential(
                deviceID: "device-8", token: testDeviceToken(for: "device-8"),
                ntfySubscription: .mock)!)
        var persisted: [URL] = []
        let session = AppSession(
            client: APIClientFactory.mock(),
            credentials: credentials,
            cache: InMemoryCacheStore(),
            deploymentURL: deploymentURL,
            persistServerURL: { persisted.append($0) }
        )
        guard case .ready = session.phase else {
            Issue.record("expected a ready session, got \(session.phase)")
            return
        }
        #expect(persisted == [deploymentURL])
        #expect(
            AppSession.launchMode(
                argumentServerURL: nil,
                pairingDemo: false,
                mockMode: false,
                readiness: .absent,
                persistedServerURL: persisted.first?.absoluteString,
                localDaemonURL: nil,
                hasCredential: { _ in true })
                == .live(deploymentURL, pairingCode: ""))
    }

    @Test func aCredentialReadySessionWithoutALiveDeploymentPersistsNothing() async throws {
        let credentials = InMemoryCredentialStore(
            credential: DeviceCredential(
                deviceID: "device-9", token: testDeviceToken(for: "device-9"),
                ntfySubscription: .mock)!)
        var persisted: [URL] = []
        let session = AppSession(
            client: APIClientFactory.mock(),
            credentials: credentials,
            cache: InMemoryCacheStore(),
            persistServerURL: { persisted.append($0) }
        )
        guard case .ready = session.phase else {
            Issue.record("expected a ready session, got \(session.phase)")
            return
        }
        #expect(persisted.isEmpty)
    }

    @Test func rePairDeletesTheCredentialAndReturnsToPairing() throws {
        let credentials = InMemoryCredentialStore(
            credential: DeviceCredential(
                deviceID: "device-old", token: testDeviceToken(for: "device-old"),
                ntfySubscription: .mock)!)
        let session = AppSession(
            client: APIClientFactory.mock(),
            credentials: credentials,
            cache: InMemoryCacheStore())
        guard case .ready = session.phase else {
            Issue.record("expected a ready session, got \(session.phase)")
            return
        }

        try session.rePair()

        guard case .needsPairing = session.phase else {
            Issue.record("expected pairing after re-pair, got \(session.phase)")
            return
        }
        #expect(try credentials.load() == nil)
    }

    @Test func rePairThatCannotDeleteStaysReadyAndKeepsTheCredential() throws {
        let credential = DeviceCredential(
            deviceID: "device-stuck", token: testDeviceToken(for: "device-stuck"),
            ntfySubscription: .mock)!
        let credentials = DeleteRefusingCredentialStore(credential: credential)
        let session = AppSession(
            client: APIClientFactory.mock(),
            credentials: credentials,
            cache: InMemoryCacheStore())
        guard case .ready = session.phase else {
            Issue.record("expected a ready session, got \(session.phase)")
            return
        }

        #expect(throws: StoreRefused.self) { try session.rePair() }

        guard case .ready = session.phase else {
            Issue.record("expected the session to stay ready, got \(session.phase)")
            return
        }
        #expect(try credentials.load() == credential)
    }

    @Test func rePairReturnsToPairingWhenDeleteRemovedTheCredentialThenThrew() throws {
        let credentials = PartialDeleteCredentialStore(
            credential: DeviceCredential(
                deviceID: "device-old", token: testDeviceToken(for: "device-old"),
                ntfySubscription: .mock)!)
        let session = AppSession(
            client: APIClientFactory.mock(),
            credentials: credentials,
            cache: InMemoryCacheStore())
        guard case .ready = session.phase else {
            Issue.record("expected a ready session, got \(session.phase)")
            return
        }

        try session.rePair()

        guard case .needsPairing = session.phase else {
            Issue.record("expected pairing after a delete that removed the credential, got \(session.phase)")
            return
        }
        #expect(try credentials.load() == nil)
    }

    @Test func rePairStaysReadyWhenAFailedDeleteCannotBeConfirmedByReload() throws {
        let credentials = ReloadFailingAfterDeleteCredentialStore(
            credential: DeviceCredential(
                deviceID: "device-stuck", token: testDeviceToken(for: "device-stuck"),
                ntfySubscription: .mock)!)
        let session = AppSession(
            client: APIClientFactory.mock(),
            credentials: credentials,
            cache: InMemoryCacheStore())
        guard case .ready = session.phase else {
            Issue.record("expected a ready session, got \(session.phase)")
            return
        }

        #expect(throws: StoreRefused.self) { try session.rePair() }

        guard case .ready = session.phase else {
            Issue.record("expected the session to stay ready on an indeterminate delete, got \(session.phase)")
            return
        }
    }

    @Test func rePairThenPairingReturnsToReadyWithoutChangingTheDeployment() async throws {
        let deploymentURL = URL(string: "http://100.64.0.1:7331")!
        let server = MockServer(authMode: .enforcing, pairingCodes: ["483911": .valid])
        let credentials = InMemoryCredentialStore(
            credential: DeviceCredential(
                deviceID: "device-old", token: testDeviceToken(for: "device-old"),
                ntfySubscription: .mock)!)
        var persisted: [URL] = []
        let session = AppSession(
            client: APIClientFactory.mock(server: server) { (try? credentials.load())?.token },
            credentials: credentials,
            cache: InMemoryCacheStore(),
            deploymentURL: deploymentURL,
            persistServerURL: { persisted.append($0) })
        guard case .ready = session.phase else {
            Issue.record("expected a ready session, got \(session.phase)")
            return
        }
        #expect(persisted == [deploymentURL])

        try session.rePair()
        guard case .needsPairing(let model) = session.phase else {
            Issue.record("expected pairing after re-pair, got \(session.phase)")
            return
        }
        model.pairingCode = "483911"
        model.displayName = "Ben's iPhone"
        await model.refreshFacts()
        let credential = try #require(await model.pair())
        session.completePairing(credential)

        guard case .ready(let coordinator) = session.phase else {
            Issue.record("expected a ready session after pairing, got \(session.phase)")
            return
        }
        #expect(coordinator.store.device.deviceID == credential.deviceID)
        #expect(credential.deviceID != "device-old")
        #expect(persisted == [deploymentURL, deploymentURL])
    }

    @Test func endingASupersededPairingLeavesTheNewCredentialAlone() async throws {
        let server = MockServer(authMode: .enforcing, pairingCodes: ["483911": .valid])
        let credentials = InMemoryCredentialStore(
            credential: DeviceCredential(
                deviceID: "device-old", token: testDeviceToken(for: "device-old"),
                ntfySubscription: .mock)!)
        let session = AppSession(
            client: APIClientFactory.mock(server: server) { (try? credentials.load())?.token },
            credentials: credentials,
            cache: InMemoryCacheStore(),
            deploymentURL: URL(string: "http://100.64.0.1:7331")!,
            persistServerURL: { _ in })
        guard case .ready(let revoked) = session.phase else {
            Issue.record("expected a ready session, got \(session.phase)")
            return
        }
        try session.rePair()
        guard case .needsPairing(let model) = session.phase else {
            Issue.record("expected pairing after re-pair, got \(session.phase)")
            return
        }
        model.pairingCode = "483911"
        model.displayName = "Ben's iPhone"
        await model.refreshFacts()
        let credential = try #require(await model.pair())
        session.completePairing(credential)

        try session.rePair(endingPairingOf: revoked)

        guard case .ready(let current) = session.phase else {
            Issue.record("a superseded pairing's sign-out left ready, got \(session.phase)")
            return
        }
        #expect(try credentials.load()?.deviceID == credential.deviceID)

        try session.rePair(endingPairingOf: current)
        guard case .needsPairing = session.phase else {
            Issue.record("expected pairing after ending the current pairing, got \(session.phase)")
            return
        }
        #expect(try credentials.load() == nil)
    }

    @Test func aRelaunchAfterRePairLandsOnPairing() throws {
        let credentials = InMemoryCredentialStore(
            credential: DeviceCredential(
                deviceID: "device-old", token: testDeviceToken(for: "device-old"),
                ntfySubscription: .mock)!)
        let session = AppSession(
            client: APIClientFactory.mock(),
            credentials: credentials,
            cache: InMemoryCacheStore())
        try session.rePair()

        let relaunched = AppSession(
            client: APIClientFactory.mock(),
            credentials: credentials,
            cache: InMemoryCacheStore())

        guard case .needsPairing = relaunched.phase else {
            Issue.record("expected a relaunch to land on pairing, got \(relaunched.phase)")
            return
        }
    }

    @Test func rePairPrefillsFromTheLastReadinessAndKeepsOperatorInput() throws {
        let deploymentURL = prodDaemonURL
        let credentials = InMemoryCredentialStore(
            credential: DeviceCredential(
                deviceID: "device-old", token: testDeviceToken(for: "device-old"),
                ntfySubscription: .mock)!)
        let session = AppSession(
            client: APIClientFactory.mock(),
            credentials: credentials,
            cache: InMemoryCacheStore(),
            deploymentURL: deploymentURL)
        session.applyReadiness(
            DaemonReadiness(apiURL: deploymentURL, pairingCode: "fresh-code", environment: .prod, runID: "test-run"))
        guard case .ready = session.phase else {
            Issue.record("expected a ready session, got \(session.phase)")
            return
        }

        try session.rePair()
        guard case .needsPairing(let model) = session.phase else {
            Issue.record("expected pairing after re-pair, got \(session.phase)")
            return
        }
        #expect(model.pairingCode == "FRESHC0DE")

        model.pairingCode = "operator-input"
        session.applyReadiness(
            DaemonReadiness(apiURL: deploymentURL, pairingCode: "newer-code", environment: .prod, runID: "test-run"))
        #expect(model.pairingCode == "operator-input")
    }
}

private final class ApplicationSupportOverride: FileManager, @unchecked Sendable {
    private let applicationSupport: URL

    init(_ applicationSupport: URL) {
        self.applicationSupport = applicationSupport
        super.init()
    }

    override func urls(
        for directory: FileManager.SearchPathDirectory, in domainMask: FileManager.SearchPathDomainMask
    ) -> [URL] {
        directory == .applicationSupportDirectory && domainMask == .userDomainMask
            ? [applicationSupport] : super.urls(for: directory, in: domainMask)
    }
}
