import Foundation
import Observation

@MainActor
@Observable
public final class NotificationOpenLog {
    private static let key = "FreesideNotificationOpenedAt"
    private let defaults: UserDefaults?
    private var openedAtByDevice: [String: Date] {
        didSet { defaults?.set(openedAtByDevice, forKey: Self.key) }
    }

    public init(defaults: UserDefaults? = .standard) {
        self.defaults = defaults
        openedAtByDevice = defaults?.dictionary(forKey: Self.key) as? [String: Date] ?? [:]
    }

    public func openedAt(deviceID: String) -> Date? {
        openedAtByDevice[deviceID]
    }

    public func record(deviceID: String, at date: Date = .now) {
        openedAtByDevice[deviceID] = date
    }
}
