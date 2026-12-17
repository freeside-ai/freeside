import Foundation
import FreesideAPI

package struct ExecutionHostNames: Equatable, Sendable {
    private let hostsByID: [String: Components.Schemas.ExecutionHost]

    package init(_ hosts: [Components.Schemas.ExecutionHost] = []) {
        hostsByID = Dictionary(hosts.map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })
    }

    package var includesOtherHosts: Bool { hostsByID.keys.contains { $0 != ExecutionHostDisplay.daemonHostID } }

    package subscript(id: String) -> Components.Schemas.ExecutionHost? { hostsByID[id] }
}

package enum ExecutionHostDisplay {
    package typealias Condition = Components.Schemas.ExecutionHostCondition

    package static let daemonHostID = "daemon"

    package enum Reach: Equatable, Sendable {
        case everyLaunch
        case someLaunches
    }

    package enum State: Equatable, Sendable {
        case open
        case closed(Reach)
        case unrecognized

        package var label: String {
            switch self {
            case .open: "Open"
            case .closed(.everyLaunch): "Closed to every launch"
            case .closed(.someLaunches): "Closed to some launches"
            case .unrecognized: "May be closed"
            }
        }
    }

    package static func name(_ id: String, in names: ExecutionHostNames) -> String {
        if let host = names[id] { return name(of: host) }
        return id == daemonHostID ? daemonHostName : id
    }

    package static func name(of host: Components.Schemas.ExecutionHost) -> String {
        host.id == daemonHostID ? daemonHostName : host.name
    }

    private static let daemonHostName = "Daemon's host"

    package static func attemptHost(_ id: String?, in names: ExecutionHostNames) -> String? {
        guard let id, id != daemonHostID || names.includesOtherHosts else { return nil }
        return name(id, in: names)
    }

    package static func attemptHostPhrase(_ id: String?, in names: ExecutionHostNames) -> String? {
        attemptHost(id, in: names).map { id == daemonHostID ? $0 : "host \($0)" }
    }

    package static func runAccount(_ account: Components.Schemas.ExecutionHostRunAccount) -> String {
        guard let name = account.name else { return "Runs as the daemon owner's account" }
        return account.daemon_owner ? "Runs as \(name), the daemon owner's account" : "Runs as \(name)"
    }

    package static func state(_ conditions: [Condition]) -> State {
        let reaches = conditions.compactMap(reach)
        if reaches.contains(.everyLaunch) { return .closed(.everyLaunch) }
        if reaches.contains(.someLaunches) { return .closed(.someLaunches) }
        return conditions.isEmpty ? .open : .unrecognized
    }

    package static func label(_ condition: Condition) -> String {
        switch condition {
        case .no_desktop_session: "No desktop session"
        case .unreachable: "Can't be reached"
        case .proof_not_current: "Proof failed or lapsed"
        case .other_build: "Runs another build"
        case .lost: "Declared lost"
        case .cordoned_count_full: "Cordoned launch limit reached"
        case .memory_pressure: "Memory pressure"
        case .no_desktop_control: "Can't run desktop control"
        case .no_simulator: "Can't run the iOS Simulator"
        case .no_antigravity_sign_in: "Not signed in to Antigravity"
        case .unknown: "A reason this app doesn't recognize"
        }
    }

    package static func reach(_ condition: Condition) -> Reach? {
        switch condition {
        case .no_desktop_session, .unreachable, .proof_not_current, .other_build, .lost: .everyLaunch
        case .cordoned_count_full, .memory_pressure, .no_desktop_control, .no_simulator, .no_antigravity_sign_in:
            .someLaunches
        case .unknown: nil
        }
    }

    package static func reachLabel(_ condition: Condition) -> String? {
        switch reach(condition) {
        case .everyLaunch: "closes it to every launch"
        case .someLaunches: "closes it to some launches"
        case nil: nil
        }
    }
}
