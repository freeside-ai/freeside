import Foundation
import FreesideAPI

/// The execution hosts this client knows, by id, for the surfaces that name a
/// host by it: a run, a hold, a card. Empty until the list has loaded.
package struct ExecutionHostNames: Equatable, Sendable {
    private let hostsByID: [String: Components.Schemas.ExecutionHost]

    package init(_ hosts: [Components.Schemas.ExecutionHost] = []) {
        hostsByID = Dictionary(hosts.map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })
    }

    /// Whether any host but the daemon's own is known.
    package var includesOtherHosts: Bool { hostsByID.keys.contains { $0 != ExecutionHostDisplay.daemonHostID } }

    package subscript(id: String) -> Components.Schemas.ExecutionHost? { hostsByID[id] }
}

/// An execution host in words (plan §5.7), one place for the hosts list, a
/// run's host, a hold's hosts, and a loss.
package enum ExecutionHostDisplay {
    package typealias Condition = Components.Schemas.ExecutionHostCondition

    /// The daemon's own host, whose id is fixed and which the daemon always
    /// lists.
    package static let daemonHostID = "daemon"

    /// What a condition closes the host to. Nil for one this app doesn't
    /// recognize, whose reach it can't tell.
    package enum Reach: Equatable, Sendable {
        case everyLaunch
        case someLaunches
    }

    /// A host's state as the list reads it.
    package enum State: Equatable, Sendable {
        case open
        case closed(Reach)
        /// Only reasons this app doesn't recognize.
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

    /// The host under its name; a host the client doesn't know, removed or
    /// not loaded yet, under its id.
    package static func name(_ id: String, in names: ExecutionHostNames) -> String {
        if let host = names[id] { return name(of: host) }
        return id == daemonHostID ? daemonHostName : id
    }

    package static func name(of host: Components.Schemas.ExecutionHost) -> String {
        host.id == daemonHostID ? daemonHostName : host.name
    }

    private static let daemonHostName = "Daemon's host"

    /// The host an attempt names without being asked: the daemon's own only
    /// once another host is known, so a one-host deployment shows none.
    package static func attemptHost(_ id: String?, in names: ExecutionHostNames) -> String? {
        guard let id, id != daemonHostID || names.includesOtherHosts else { return nil }
        return name(id, in: names)
    }

    /// `attemptHost` inside a line of other facts, where a bare host name
    /// wouldn't say what it is.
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
        case .unknown: "A reason this app doesn't recognize"
        }
    }

    package static func reach(_ condition: Condition) -> Reach? {
        switch condition {
        case .no_desktop_session, .unreachable, .proof_not_current, .other_build, .lost: .everyLaunch
        case .cordoned_count_full, .memory_pressure, .no_desktop_control, .no_simulator: .someLaunches
        case .unknown: nil
        }
    }

    /// The words that say what a condition in the list closes.
    package static func reachLabel(_ condition: Condition) -> String? {
        switch reach(condition) {
        case .everyLaunch: "closes it to every launch"
        case .someLaunches: "closes it to some launches"
        case nil: nil
        }
    }
}
