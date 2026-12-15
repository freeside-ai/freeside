import Foundation
import FreesideAPI
import Testing

@testable import FreesideModel

private actor ScriptedPairingCodeSource: PairingCodeSource {
    private var answers: [Result<MintedPairingCode, PairingCodeFailure>]
    private var gate: CheckedContinuation<Void, Never>?
    private var holds: Bool
    private(set) var mintCount = 0
    private(set) var scopes: [PairingCodeScope] = []

    init(_ answers: [Result<MintedPairingCode, PairingCodeFailure>], holds: Bool = false) {
        self.answers = answers
        self.holds = holds
    }

    func mint(scope: PairingCodeScope) async throws(PairingCodeFailure) -> MintedPairingCode {
        mintCount += 1
        scopes.append(scope)
        let answer = answers.removeFirst()
        if holds && mintCount == 1 {
            await withCheckedContinuation { gate = $0 }
        }
        return try answer.get()
    }

    func release() {
        holds = false
        gate?.resume()
        gate = nil
    }

    var isHolding: Bool { gate != nil }
}

private struct StoredSubmitCredential: Equatable {
    let token: String
    let deviceID: String
    let baseURL: String
}

private actor SubmitCredentialRecorder {
    private(set) var stored: [StoredSubmitCredential] = []

    func record(_ credential: StoredSubmitCredential) { stored.append(credential) }
}

private struct FakeSubmitClientStore: SubmitClientCredentialStore {
    var previousDeviceID: String?
    var failure: SubmitClientStoreFailure?
    let recorder = SubmitCredentialRecorder()

    let configPath = "~/.config/freeside-submit/config.json"

    func pairedDeviceID() -> String? { previousDeviceID }

    func store(token: String, deviceID: String, baseURL: String) async throws(SubmitClientStoreFailure) {
        if let failure { throw failure }
        await recorder.record(.init(token: token, deviceID: deviceID, baseURL: baseURL))
    }
}

private func mintedCode(_ code: String, at apiURL: String = "http://127.0.0.1:7331") -> MintedPairingCode {
    MintedPairingCode(
        code: code, expiresAt: Date(timeIntervalSince1970: 1_794_872_116), apiURL: URL(string: apiURL)!)
}

@Suite @MainActor struct PairDeviceModelTests {
    private static let phone = URL(string: "http://100.101.102.103:7331")!

    private func model(_ source: ScriptedPairingCodeSource) -> PairDeviceModel {
        PairDeviceModel(source: source, phoneAddress: { _ in .forwarded(Self.phone) })
    }

    @Test func aMintShowsTheCodeAndThePhonesAddress() async {
        let model = model(ScriptedPairingCodeSource([.success(mintedCode("AAAA1111"))]))
        #expect(model.state == .idle)

        await model.mint()

        #expect(model.state == .minted(mintedCode("AAAA1111"), .forwarded(Self.phone), .fullOperator))
    }

    @Test func aNewCodeReplacesTheOld() async {
        let model = PairDeviceModel(
            source: ScriptedPairingCodeSource([
                .success(mintedCode("AAAA1111")), .success(mintedCode("BBBB2222", at: "http://100.101.102.103:7331")),
            ]),
            phoneAddress: { $0.host == "127.0.0.1" ? .thisMacOnly($0) : .forwarded($0) })

        await model.mint()
        #expect(
            model.state
                == .minted(mintedCode("AAAA1111"), .thisMacOnly(URL(string: "http://127.0.0.1:7331")!), .fullOperator))

        await model.mint()
        #expect(
            model.state
                == .minted(
                    mintedCode("BBBB2222", at: "http://100.101.102.103:7331"), .forwarded(Self.phone), .fullOperator))
    }

    @Test func aFailureShowsNoCodeAndANewCodeRetries() async {
        let model = model(
            ScriptedPairingCodeSource([.failure(.refused(exitStatus: 1)), .success(mintedCode("AAAA1111"))]))

        await model.mint()
        #expect(model.state == .failed(.refused(exitStatus: 1)))

        await model.mint()
        #expect(model.state == .minted(mintedCode("AAAA1111"), .forwarded(Self.phone), .fullOperator))
    }

    @Test func clearDropsTheCode() async {
        let model = model(ScriptedPairingCodeSource([.success(mintedCode("AAAA1111"))]))
        await model.mint()

        model.clear()

        #expect(model.state == .idle)
    }

    @Test func aLateCodeForTheOldScopeNeverShowsUnderTheNewOne() async {
        let source = ScriptedPairingCodeSource(
            [.success(mintedCode("AAAA1111")), .success(mintedCode("SSSS2222"))], holds: true)
        let model = model(source)

        let operatorMint = Task { await model.mint() }
        while await !source.isHolding { await Task.yield() }
        await model.select(.submitOnly)
        await source.release()
        await operatorMint.value

        #expect(model.scope == .submitOnly)
        #expect(model.state == .minted(mintedCode("SSSS2222"), .forwarded(Self.phone), .submitOnly))
        #expect(await source.scopes == [.fullOperator, .submitOnly])
    }

    @Test func anAnswerAfterTheWindowClosedIsDropped() async {
        let source = ScriptedPairingCodeSource([.success(mintedCode("AAAA1111"))], holds: true)
        let model = model(source)

        let minting = Task { await model.mint() }
        while await !source.isHolding { await Task.yield() }
        #expect(model.state == .minting)
        model.clear()
        await source.release()
        await minting.value

        #expect(model.state == .idle)
    }

    private nonisolated static let submitToken = "fsd1.ZGV2aWNlLTE.c2VjcmV0LXNlZ21lbnQ"

    private func submitFacts(_ scope: Components.Schemas.DeviceScope) -> Components.Schemas.PairingFacts {
        var facts = MockServer.pairingFacts
        facts.granted_scope = scope
        return facts
    }

    private func thisMacModel(
        server: MockServer, store: FakeSubmitClientStore, source: ScriptedPairingCodeSource
    ) -> PairDeviceModel {
        PairDeviceModel(
            source: source, phoneAddress: { _ in .forwarded(Self.phone) }, submitClientStore: store,
            makeClient: { _ in APIClientFactory.mock(server: server) }, hostName: { "studio" })
    }

    @Test func pairThisMacStoresASubmitOnlyGrant() async throws {
        let server = MockServer(
            pairingCodes: ["SSSS2222": .valid], pairingFacts: submitFacts(.submit_only),
            pairingDeviceToken: Self.submitToken)
        let source = ScriptedPairingCodeSource([.success(mintedCode("ssss-2222", at: "http://127.0.0.1:7331/"))])
        let store = FakeSubmitClientStore(previousDeviceID: "device-0")
        let model = thisMacModel(server: server, store: store, source: source)

        await model.pairThisMac()

        #expect(
            model.thisMac
                == .paired(deviceID: "device-1", previousDeviceID: "device-0", configPath: store.configPath))
        #expect(model.state == .idle)
        #expect(await source.scopes == [.submitOnly])
        #expect(
            await store.recorder.stored == [
                .init(token: Self.submitToken, deviceID: "device-1", baseURL: "http://127.0.0.1:7331")
            ])
        let device = try #require(await server.device(id: "device-1"))
        guard case .active(let active) = device.device else {
            Issue.record("expected an active device")
            return
        }
        #expect(active.display_name == "freeside-submit on studio")
    }

    @Test func aScopeChangeDuringPairThisMacKeepsItsOutcomeAndStartsNoSecondPairing() async {
        let server = MockServer(
            pairingCodes: ["SSSS2222": .valid], pairingFacts: submitFacts(.submit_only),
            pairingDeviceToken: Self.submitToken)
        let source = ScriptedPairingCodeSource(
            [.success(mintedCode("SSSS2222")), .success(mintedCode("SSSS3333")), .success(mintedCode("AAAA1111"))],
            holds: true)
        let store = FakeSubmitClientStore()
        let model = thisMacModel(server: server, store: store, source: source)

        let pairing = Task { await model.pairThisMac() }
        while await !source.isHolding { await Task.yield() }
        await model.select(.submitOnly)
        await model.select(.fullOperator)
        await model.pairThisMac()
        model.clear()
        await source.release()
        await pairing.value

        #expect(
            model.thisMac
                == .paired(deviceID: "device-1", previousDeviceID: nil, configPath: store.configPath))
        #expect(await store.recorder.stored.count == 1)
        #expect(await source.scopes == [.submitOnly, .submitOnly, .fullOperator])
    }

    @Test(arguments: [
        (Components.Schemas.DeviceScope._operator, submitToken, "more than submit only"),
        (.submit_only, "fsd1.not a token", "lacks a usable device id or token"),
    ])
    func pairThisMacRefusesAGrantItCantUse(
        _ scope: Components.Schemas.DeviceScope, _ token: String, _ reason: String
    ) async {
        let server = MockServer(
            pairingCodes: ["SSSS2222": .valid], pairingFacts: submitFacts(scope), pairingDeviceToken: token)
        let store = FakeSubmitClientStore()
        let model = thisMacModel(
            server: server, store: store, source: ScriptedPairingCodeSource([.success(mintedCode("SSSS2222"))]))

        await model.pairThisMac()

        guard case .failed(let message) = model.thisMac else {
            Issue.record("expected a failure, got \(model.thisMac)")
            return
        }
        #expect(message.contains(reason))
        #expect(message.contains("device-1"))
        #expect(!message.contains(token))
        #expect(await store.recorder.stored.isEmpty)
    }

    @Test func aStoreFailureAfterPairingNamesTheDeviceToRevoke() async {
        let server = MockServer(
            pairingCodes: ["SSSS2222": .valid], pairingFacts: submitFacts(.submit_only),
            pairingDeviceToken: Self.submitToken)
        let model = thisMacModel(
            server: server, store: FakeSubmitClientStore(failure: .keychainLocked),
            source: ScriptedPairingCodeSource([.success(mintedCode("SSSS2222"))]))

        await model.pairThisMac()

        guard case .failed(let message) = model.thisMac else {
            Issue.record("expected a failure, got \(model.thisMac)")
            return
        }
        #expect(message.hasPrefix(SubmitClientStoreFailure.keychainLocked.message))
        #expect(message.contains("device-1"))
        #expect(!message.contains(Self.submitToken))
    }
}
