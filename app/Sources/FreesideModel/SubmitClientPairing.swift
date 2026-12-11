import Foundation
import FreesideAPI

public enum SubmitClientStoreFailure: Error, Equatable, Sendable {
    case keychainLocked
    case keychainFailed
    case readBackMismatch
    case configWriteFailed

    public var message: String {
        switch self {
        case .keychainLocked:
            "The login keychain is locked, so the token wasn't stored. Unlock it, then try again."
        case .keychainFailed:
            "The login keychain didn't store the token."
        case .readBackMismatch:
            "The login keychain didn't return the token just stored."
        case .configWriteFailed:
            "The token is in the login keychain, but freeside-submit's config file couldn't be written."
        }
    }
}

public protocol SubmitClientCredentialStore: Sendable {
    var configPath: String { get }
    func pairedDeviceID() -> String?
    func store(token: String, deviceID: String, baseURL: String) async throws(SubmitClientStoreFailure)
}

public struct SubmitClientGrant: Equatable, Sendable, CustomStringConvertible, CustomDebugStringConvertible {
    public let token: String
    public let deviceID: String

    public var description: String { "SubmitClientGrant(deviceID: \(deviceID))" }
    public var debugDescription: String { description }

    public enum Refusal: Error, Equatable, Sendable {
        case notSubmitOnly(deviceID: String?)
        case unusableGrant(deviceID: String?)
    }

    public static func accept(_ grant: Components.Schemas.PairingGrant) -> Result<SubmitClientGrant, Refusal> {
        let deviceID = usableDeviceID(of: grant.device.device)
        guard grant.facts.granted_scope == .submit_only else { return .failure(.notSubmitOnly(deviceID: deviceID)) }
        guard let deviceID, isUsableToken(grant.device_token) else {
            return .failure(.unusableGrant(deviceID: deviceID))
        }
        return .success(SubmitClientGrant(token: grant.device_token, deviceID: deviceID))
    }

    public static func isUsableDeviceID(_ value: String) -> Bool {
        value.wholeMatch(of: /[A-Za-z0-9._-]+/) != nil
    }

    static func isUsableToken(_ value: String) -> Bool {
        value.wholeMatch(of: /fsd1\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+/) != nil
    }

    private static func usableDeviceID(of device: Components.Schemas.Device) -> String? {
        let id =
            switch device {
            case .active(let active): active.id
            case .revoked(let revoked): revoked.id
            }
        return isUsableDeviceID(id) ? id : nil
    }

    public static func baseURL(of apiURL: URL) -> String {
        let value = apiURL.absoluteString
        return value.hasSuffix("/") ? String(value.dropLast()) : value
    }
}
