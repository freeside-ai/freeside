import Foundation
import FreesideAPI
import Observation
import OpenAPIRuntime

#if os(iOS)
    import UIKit
#endif

@MainActor
@Observable
public final class PairingModel {
    public enum PhaseState: Equatable {
        case idle
        case pairing
        case failed(String)
    }

    public enum PreviewState: Equatable, Sendable {
        case idle
        case checking
        case refused
        case unreachable
        case unexpectedAnswer(statusCode: Int?)
    }

    public var pairingCode: String {
        didSet {
            if !isApplyingPairingCodePrefill {
                pairingCodeWasEdited = true
            }
            if Self.canonicalPairingCode(pairingCode) != Self.canonicalPairingCode(oldValue) {
                previewGeneration &+= 1
                facts = nil
                preview = .idle
            }
        }
    }
    public var displayName: String
    public private(set) var phase: PhaseState = .idle
    public private(set) var facts: Components.Schemas.PairingFacts?
    public private(set) var preview: PreviewState = .idle
    public private(set) var codeRequest: CodeRequestState = .idle

    public enum CodeRequestState: Equatable {
        case idle
        case requesting
        case failed(String)
    }

    private let client: any APIProtocol
    private let codeSource: (any PairingCodeSource)?
    private let credentials: any DeviceCredentialStore
    private var isApplyingPairingCodePrefill = false
    private var pairingCodeWasEdited = false
    private var previewGeneration = 0

    public init(
        client: any APIProtocol,
        credentials: any DeviceCredentialStore,
        pairingCode: String = "",
        displayName: String? = nil,
        codeSource: (any PairingCodeSource)? = nil
    ) {
        self.client = client
        self.credentials = credentials
        self.codeSource = codeSource
        self.pairingCode = Self.canonicalPairingCode(pairingCode)
        self.displayName = displayName ?? Self.systemDeviceName()
    }

    public var canSubmit: Bool {
        !Self.canonicalPairingCode(pairingCode).isEmpty && !displayName.isEmpty
            && phase != .pairing && facts?.granted_scope == ._operator
    }

    public func prefillPairingCode(_ code: String) {
        guard !pairingCodeWasEdited else { return }
        isApplyingPairingCodePrefill = true
        defer { isApplyingPairingCodePrefill = false }
        pairingCode = Self.canonicalPairingCode(code)
    }

    public func clearPairingCodePrefill() {
        prefillPairingCode("")
    }

    public var formattedPairingCode: String {
        Self.groupPairingCode(Self.canonicalPairingCode(pairingCode))
    }

    public func applyPairingCodeInput(_ code: String) {
        pairingCode = Self.canonicalPairingCode(code)
    }

    public var canGetCode: Bool { codeSource != nil }

    public func getCode() async {
        guard let codeSource, codeRequest != .requesting else { return }
        codeRequest = .requesting
        let codeBefore = pairingCode
        do {
            let minted = try await codeSource.mint(scope: .fullOperator)
            if pairingCode == codeBefore { applyPairingCodeInput(minted.code) }
            codeRequest = .idle
        } catch {
            codeRequest = .failed(error.message)
        }
    }

    public func refreshFacts() async {
        previewGeneration &+= 1
        let generation = previewGeneration
        let code = Self.canonicalPairingCode(pairingCode)
        guard !code.isEmpty else {
            facts = nil
            preview = .idle
            return
        }
        preview = .checking
        let previewed: Components.Schemas.PairingFacts?
        let outcome: PreviewState
        do {
            switch try await client.previewPairing(body: .json(.init(pairing_code: code))) {
            case .ok(let ok):
                do {
                    previewed = try ok.body.json
                    outcome = .idle
                } catch {
                    previewed = nil
                    outcome = .unexpectedAnswer(statusCode: 200)
                }
            case .forbidden:
                previewed = nil
                outcome = .refused
            case .undocumented(let status, _):
                previewed = nil
                outcome = .unexpectedAnswer(statusCode: status)
            }
        } catch {
            if error is CancellationError
                || (error as? ClientError)?.underlyingError is CancellationError
                || Task.isCancelled
            {
                return
            }
            previewed = nil
            if let clientError = error as? ClientError, let response = clientError.response {
                outcome = .unexpectedAnswer(statusCode: response.status.code)
            } else {
                outcome = .unreachable
            }
        }
        guard !Task.isCancelled, generation == previewGeneration,
            Self.canonicalPairingCode(pairingCode) == code
        else { return }
        facts = previewed
        preview = outcome
    }

    public static func connectionLabel(_ mode: Components.Schemas.ConnectionMode) -> String {
        switch mode {
        case .loopback: "Local"
        case .tailscale: "Tailscale"
        case .unknown: "Unknown connection"
        }
    }

    public static func scopeLabel(_ scope: Components.Schemas.DeviceScope) -> String {
        switch scope {
        case ._operator: "Full operator control, revocable from the host"
        case .submit_only: "Submits tasks only; this app needs an operator code"
        case .unknown: "A scope this app doesn't know; this app needs an operator code"
        }
    }

    public func pair() async -> DeviceCredential? {
        guard canSubmit else { return nil }
        let canonicalPairingCode = Self.canonicalPairingCode(pairingCode)
        if pairingCode != canonicalPairingCode {
            pairingCode = canonicalPairingCode
        }
        phase = .pairing
        do {
            let output = try await client.pairDevice(
                body: .json(.init(pairing_code: canonicalPairingCode, display_name: displayName)))
            switch output {
            case .created(let created):
                let grant = try created.body.json
                let deviceID = Self.deviceID(of: grant.device.device)
                guard
                    let subscription = DeviceNtfySubscription(
                        serverURL: grant.ntfy_subscription.server_url,
                        topic: grant.ntfy_subscription.topic
                    ),
                    let credential = DeviceCredential(
                        deviceID: deviceID,
                        token: grant.device_token,
                        ntfySubscription: subscription
                    )
                else {
                    phase = .failed(
                        "Paired, but the private grant was invalid; revoke this device on the daemon host and pair again."
                    )
                    return nil
                }
                do {
                    try credentials.save(credential)
                } catch {
                    phase = .failed(
                        "Paired, but the credential could not be stored; revoke this device on the daemon host and pair again."
                    )
                    return nil
                }
                phase = .idle
                return credential
            case .forbidden:
                phase = .failed("The code was not accepted: invalid, expired, or already used.")
                return nil
            case .undocumented(let statusCode, _):
                phase = .failed("The daemon answered \(statusCode).")
                return nil
            }
        } catch {
            phase = .failed("Couldn't reach the daemon.")
            return nil
        }
    }

    private static func deviceID(of device: Components.Schemas.Device) -> String {
        switch device {
        case .active(let active): return active.id
        case .revoked(let revoked): return revoked.id
        }
    }

    nonisolated static func canonicalPairingCode(_ typed: String) -> String {
        let trimmed = typed.trimmingCharacters(in: .whitespacesAndNewlines)
        return String(
            trimmed.uppercased().compactMap { character in
                switch character {
                case "-", " ": nil
                case "O": "0"
                case "I", "L": "1"
                default: character
                }
            })
    }

    nonisolated static func groupPairingCode(_ canonical: String) -> String {
        guard !canonical.isEmpty else { return "" }
        var groups: [String] = []
        var start = canonical.startIndex
        while start < canonical.endIndex {
            let end =
                canonical.index(start, offsetBy: 4, limitedBy: canonical.endIndex)
                ?? canonical.endIndex
            groups.append(String(canonical[start..<end]))
            start = end
        }
        return groups.joined(separator: "-")
    }

    private static func systemDeviceName() -> String {
        #if os(iOS)
            let name = UIDevice.current.name.trimmingCharacters(in: .whitespacesAndNewlines)
            return name.isEmpty ? UIDevice.current.model : name
        #elseif os(macOS)
            let name = Host.current().localizedName?
                .trimmingCharacters(in: .whitespacesAndNewlines)
            if let name, !name.isEmpty {
                return name
            }
            return ProcessInfo.processInfo.hostName
        #else
            return ProcessInfo.processInfo.hostName
        #endif
    }
}
