import Foundation
import Observation

@MainActor
@Observable
public final class PairDeviceModel {
    public enum State: Equatable {
        case idle
        case minting
        case minted(MintedPairingCode, PhoneAddress)
        case failed(PairingCodeFailure)
    }

    public private(set) var state: State = .idle

    private let source: any PairingCodeSource
    private let phoneAddress: (URL) -> PhoneAddress
    private var generation = 0

    public init(source: any PairingCodeSource, phoneAddress: @escaping (URL) -> PhoneAddress) {
        self.source = source
        self.phoneAddress = phoneAddress
    }

    public func mint() async {
        generation += 1
        let request = generation
        state = .minting
        let outcome: State
        do {
            let minted = try await source.mint(scope: .fullOperator)
            outcome = .minted(minted, phoneAddress(minted.apiURL))
        } catch {
            outcome = .failed(error)
        }
        guard request == generation else { return }
        state = outcome
    }

    public func clear() {
        generation += 1
        state = .idle
    }
}
