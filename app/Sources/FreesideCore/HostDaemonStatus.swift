import Foundation
import SwiftUI

public struct HostDaemonStatus: Equatable, Sendable {
    public let headline: String
    public let failure: DaemonStartFailure?

    public init(headline: String, failure: DaemonStartFailure? = nil) {
        self.headline = headline
        self.failure = failure
    }
}

extension EnvironmentValues {
    @Entry public var hostDaemonStatus: HostDaemonStatus? = nil
}

#if os(macOS)
    extension HostDaemonStatus {
        public init?(state: DaemonMenuState, startFailure: DaemonStartFailure?) {
            let headline: String
            let failure: DaemonStartFailure?
            switch state {
            case .stopped:
                headline = "The daemon is stopped"
                failure = startFailure
            case .needsApproval:
                headline = "The daemon is waiting for Login Items approval"
                failure = nil
            case .unavailable:
                headline = "The daemon's LaunchAgent is unavailable"
                failure = nil
            case .unreachable:
                headline = "The daemon isn't answering"
                failure = startFailure
            case .running, .checking, .unsupervised:
                return nil
            }
            self.init(headline: headline, failure: failure)
        }

        public static func forConnectedDeployment(
            state: DaemonMenuState,
            startFailure: DaemonStartFailure?,
            connectedURL: URL?,
            localDaemonURL: URL
        ) -> HostDaemonStatus? {
            guard let connectedURL,
                AppSession.deploymentKey(for: connectedURL)
                    == AppSession.deploymentKey(for: localDaemonURL)
            else {
                return nil
            }
            return HostDaemonStatus(state: state, startFailure: startFailure)
        }
    }
#endif
