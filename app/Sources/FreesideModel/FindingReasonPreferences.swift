import Foundation
import Observation

@MainActor
@Observable
package final class FindingReasonPreferences {
    package static let shared = FindingReasonPreferences()

    private static let key = "FreesideFindingReasonsExpanded"
    private let defaults: UserDefaults?
    private var expandedByItem: [String: Set<String>] {
        didSet { defaults?.set(expandedByItem.mapValues { $0.sorted() }, forKey: Self.key) }
    }

    package init(defaults: UserDefaults? = .standard) {
        self.defaults = defaults
        let stored = defaults?.dictionary(forKey: Self.key) as? [String: [String]] ?? [:]
        expandedByItem = stored.mapValues(Set.init)
    }

    package func isExpanded(findingID: String, itemID: String) -> Bool {
        expandedByItem[itemID]?.contains(findingID) ?? false
    }

    package func setExpanded(_ expanded: Bool, findingID: String, itemID: String) {
        var findings = expandedByItem[itemID] ?? []
        if expanded {
            findings.insert(findingID)
        } else {
            findings.remove(findingID)
        }
        expandedByItem[itemID] = findings.isEmpty ? nil : findings
    }
}
