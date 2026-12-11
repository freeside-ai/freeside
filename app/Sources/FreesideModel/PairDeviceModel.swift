import Foundation
import FreesideAPI
import Observation
import OpenAPIRuntime

@MainActor
@Observable
public final class PairDeviceModel {
    public enum State: Equatable {
        case idle
        case minting
        case minted(MintedPairingCode, PhoneAddress, PairingCodeScope)
        case failed(PairingCodeFailure)
    }

    public enum ThisMacPairing: Equatable {
        case idle
        case pairing
        case paired(deviceID: String, previousDeviceID: String?, configPath: String)
        case failed(String)
    }

    public private(set) var state: State = .idle
    public private(set) var scope: PairingCodeScope = .fullOperator
    public private(set) var thisMac: ThisMacPairing = .idle

    private let source: any PairingCodeSource
    private let phoneAddress: (URL) -> PhoneAddress
    private let submitClientStore: (any SubmitClientCredentialStore)?
    private let makeClient: @Sendable (URL) -> any APIProtocol
    private let hostName: () -> String
    private var generation = 0

    public init(
        source: any PairingCodeSource,
        phoneAddress: @escaping (URL) -> PhoneAddress,
        submitClientStore: (any SubmitClientCredentialStore)? = nil,
        makeClient: @escaping @Sendable (URL) -> any APIProtocol = { APIClientFactory.live(serverURL: $0) },
        hostName: @escaping () -> String = { PairDeviceModel.systemHostName() }
    ) {
        self.source = source
        self.phoneAddress = phoneAddress
        self.submitClientStore = submitClientStore
        self.makeClient = makeClient
        self.hostName = hostName
    }

    public var canPairThisMac: Bool { submitClientStore != nil }

    public func mint() async {
        generation += 1
        let request = generation
        let requestedScope = scope
        state = .minting
        let outcome: State
        do {
            let minted = try await source.mint(scope: requestedScope)
            outcome = .minted(minted, phoneAddress(minted.apiURL), requestedScope)
        } catch {
            outcome = .failed(error)
        }
        guard request == generation else { return }
        state = outcome
    }

    public func select(_ newScope: PairingCodeScope) async {
        guard newScope != scope else { return }
        scope = newScope
        await mint()
    }

    public func clear() {
        generation += 1
        state = .idle
        if thisMac != .pairing { thisMac = .idle }
    }

    public func pairThisMac() async {
        guard let submitClientStore, thisMac != .pairing else { return }
        thisMac = .pairing
        thisMac = await Self.pairSubmitClient(
            source: source, store: submitClientStore, makeClient: makeClient,
            displayName: "freeside-submit on \(hostName())")
    }

    public nonisolated static func systemHostName() -> String {
        var buffer = [CChar](repeating: 0, count: 256)
        guard gethostname(&buffer, buffer.count - 1) == 0 else { return "unknown host" }
        let name = String(decoding: buffer.prefix { $0 != 0 }.map { UInt8(bitPattern: $0) }, as: UTF8.self)
        return name.isEmpty ? "unknown host" : name
    }

    private static func pairSubmitClient(
        source: any PairingCodeSource, store: any SubmitClientCredentialStore,
        makeClient: @Sendable (URL) -> any APIProtocol, displayName: String
    ) async -> ThisMacPairing {
        let minted: MintedPairingCode
        do {
            minted = try await source.mint(scope: .submitOnly)
        } catch {
            return .failed(error.message)
        }
        let output: Operations.pairDevice.Output
        do {
            output = try await makeClient(minted.apiURL).pairDevice(
                body: .json(
                    .init(
                        pairing_code: PairingModel.canonicalPairingCode(minted.code),
                        display_name: displayName)))
        } catch {
            guard (error as? ClientError)?.response != nil else { return .failed("Couldn't reach the daemon.") }
            return .failed(
                "The daemon's answer couldn't be read, so nothing was stored. If Settings → Devices lists a new "
                    + "freeside-submit device, revoke it.")
        }
        let grant: Components.Schemas.PairingGrant
        switch output {
        case .created(let created):
            switch created.body {
            case .json(let body): grant = body
            }
        case .forbidden:
            return .failed("The daemon didn't accept the code it just gave. Try again.")
        case .undocumented(let statusCode, _):
            return .failed("The daemon answered \(statusCode).")
        }
        let accepted: SubmitClientGrant
        switch SubmitClientGrant.accept(grant) {
        case .success(let value):
            accepted = value
        case .failure(.notSubmitOnly(let deviceID)):
            return .failed(
                "The daemon granted more than submit only, so nothing was stored. " + revokeAdvice(deviceID))
        case .failure(.unusableGrant(let deviceID)):
            return .failed(
                "The daemon's grant lacks a usable device id or token, so nothing was stored. "
                    + revokeAdvice(deviceID))
        }
        let previousDeviceID = store.pairedDeviceID().flatMap { $0 == accepted.deviceID ? nil : $0 }
        do {
            try await store.store(
                token: accepted.token, deviceID: accepted.deviceID,
                baseURL: SubmitClientGrant.baseURL(of: minted.apiURL))
        } catch {
            return .failed(
                error.message + " The daemon already enrolled device \(accepted.deviceID); "
                    + "revoke it in Settings → Devices before you pair again.")
        }
        return .paired(
            deviceID: accepted.deviceID, previousDeviceID: previousDeviceID, configPath: store.configPath)
    }

    private static func revokeAdvice(_ deviceID: String?) -> String {
        guard let deviceID else { return "Revoke the new freeside-submit device in Settings → Devices." }
        return "Revoke device \(deviceID) in Settings → Devices."
    }
}
