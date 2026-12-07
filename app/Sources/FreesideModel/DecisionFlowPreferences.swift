import Foundation
import Observation

@MainActor
@Observable
public final class DecisionFlowPreferences {
    private enum Key {
        static let advancesToNextItem = "FreesideDecisionAdvancesAutomatically"
    }

    private let defaults: UserDefaults

    public var advancesToNextItem: Bool {
        didSet {
            defaults.set(advancesToNextItem, forKey: Key.advancesToNextItem)
        }
    }

    public init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
        advancesToNextItem = defaults.bool(forKey: Key.advancesToNextItem)
    }
}
