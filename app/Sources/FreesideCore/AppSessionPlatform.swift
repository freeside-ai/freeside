import Foundation

extension AppSession {
    public static func fromEnvironment(
        environment: FreesideEnvironment
    ) throws(LaunchError) -> AppSession {
        #if os(macOS)
            let pairingCodeSource: (any PairingCodeSource)? = BundledPairingCodeSource(environment: environment)
        #else
            let pairingCodeSource: (any PairingCodeSource)? = nil
        #endif
        return try fromEnvironment(
            environment: environment, keychainStore: keychainCredentialStore,
            pairingCodeSource: pairingCodeSource)
    }

    public static func fromEnvironment() -> AppSession {
        fromEnvironment(keychainStore: keychainCredentialStore)
    }

    public nonisolated static func keychainCredentialStore(for url: URL) -> any DeviceCredentialStore {
        KeychainCredentialStore(service: "ai.freeside.device-credential/\(deploymentKey(for: url))")
    }
}
