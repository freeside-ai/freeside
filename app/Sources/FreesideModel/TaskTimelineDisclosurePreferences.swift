import Foundation
import Observation

@MainActor
@Observable
package final class TaskTimelineDisclosurePreferences {
    package enum Section: Hashable {
        case campaign(String?)
        case run(String)
        case runRow(String)
        case runDetails(String)
        case roundFacts(String)
        case priorRounds(String)
        case identifiers
        case stageTimes
        case attachments
        case conversation(String)
        case explanation(String)

        var id: String {
            switch self {
            case .campaign(let campaignID): campaignID.map { "campaign:\($0)" } ?? "outside-campaign"
            case .run(let runID): "run:\(runID)"
            case .runRow(let runID): "run-row:\(runID)"
            case .runDetails(let runID): "details:\(runID)"
            case .roundFacts(let invocationID): "facts:\(invocationID)"
            case .priorRounds(let runID): "rounds:\(runID)"
            case .identifiers: "identifiers"
            case .stageTimes: "stageTimes"
            case .attachments: "attachments"
            case .conversation(let conversationID): "conversation:\(conversationID)"
            case .explanation(let key): "explanation:\(key)"
            }
        }
    }

    package static let shared = TaskTimelineDisclosurePreferences()

    private static let key = "FreesideTaskTimelineExpandedSections"
    private let defaults: UserDefaults?
    private var expandedByTask: [String: Set<String>] {
        didSet { defaults?.set(expandedByTask.mapValues { $0.sorted() }, forKey: Self.key) }
    }

    package init(defaults: UserDefaults? = .standard) {
        self.defaults = defaults
        let stored = defaults?.dictionary(forKey: Self.key) as? [String: [String]] ?? [:]
        expandedByTask = stored.mapValues(Set.init)
    }

    package func isExpanded(_ section: Section, taskID: String) -> Bool {
        expandedByTask[taskID]?.contains(section.id) ?? false
    }

    package func setExpanded(_ expanded: Bool, _ section: Section, taskID: String) {
        var sections = expandedByTask[taskID] ?? []
        if expanded {
            sections.insert(section.id)
        } else {
            sections.remove(section.id)
        }
        expandedByTask[taskID] = sections.isEmpty ? nil : sections
    }
}
