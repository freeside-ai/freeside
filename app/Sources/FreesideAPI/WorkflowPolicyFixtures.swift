import Foundation

public struct WorkflowPolicyLayers: Sendable, Hashable {
    public struct Layer: Sendable, Hashable {
        public var projectID: String?
        public var key: Components.Schemas.WorkflowPolicyKey

        public init(projectID: String?, key: Components.Schemas.WorkflowPolicyKey) {
            self.projectID = projectID
            self.key = key
        }
    }

    public struct Entry: Sendable, Hashable {
        public var value: String
        public var setBy: String
        public var setAt: Date

        public init(value: String, setBy: String, setAt: Date) {
            self.value = value
            self.setBy = setBy
            self.setAt = setAt
        }
    }

    public var revision: Int
    public var entries: [Layer: Entry]

    public init(revision: Int = 0, entries: [Layer: Entry] = [:]) {
        self.revision = revision
        self.entries = entries
    }

    public func snapshot(projects: [String], asOfRevision: Int64) -> Components.Schemas.WorkflowPolicySnapshot {
        .init(
            as_of_revision: asOfRevision, revision: revision,
            general: WorkflowPolicyFixtures.paneKeys.map { setting($0, projectID: nil) },
            projects: projects.map { project in
                .init(
                    project_id: project,
                    settings: WorkflowPolicyFixtures.paneKeys.map { setting($0, projectID: project) })
            })
    }

    private func setting(
        _ key: Components.Schemas.WorkflowPolicyKey, projectID: String?
    ) -> Components.Schemas.WorkflowPolicySetting {
        if let projectID, let entry = entries[.init(projectID: projectID, key: key)] {
            return .init(key: key, value: entry.value, origin: .project, set_by: entry.setBy, set_at: entry.setAt)
        }
        if let entry = entries[.init(projectID: nil, key: key)] {
            return .init(key: key, value: entry.value, origin: .general, set_by: entry.setBy, set_at: entry.setAt)
        }
        return .init(
            key: key, value: WorkflowPolicyFixtures.defaultValue(key), origin: ._default, set_by: nil, set_at: nil)
    }
}

public enum WorkflowPolicyFixtures {
    public static let projectID = "freeside"

    public static let paneKeys: [Components.Schemas.WorkflowPolicyKey] = [
        .gates_period_follow_up_filing, .gates_period_issue_comment, .gates_period_source_issue_closure,
        .follow_up_filing_period_max_per_day, .follow_up_filing_period_max_per_run,
        .follow_up_filing_period_max_depth,
    ]

    public static func defaultValue(_ key: Components.Schemas.WorkflowPolicyKey) -> String {
        switch key {
        case .gates_period_follow_up_filing, .gates_period_issue_comment, .gates_period_source_issue_closure:
            "false"
        case .follow_up_filing_period_max_per_day: "10"
        case .follow_up_filing_period_max_per_run: "5"
        case .follow_up_filing_period_max_depth: "2"
        case .unknown: ""
        }
    }

    public static func defaultLayers() -> WorkflowPolicyLayers {
        .init(
            revision: 2,
            entries: [
                .init(projectID: nil, key: .gates_period_source_issue_closure): .init(
                    value: "true", setBy: "device:\(DeviceFixtures.otherDeviceID)", setAt: date(1_300)),
                .init(projectID: projectID, key: .follow_up_filing_period_max_per_day): .init(
                    value: "3", setBy: "device:\(DeviceFixtures.otherDeviceID)", setAt: date(1_400)),
            ])
    }

    private static func date(_ offset: TimeInterval) -> Date {
        Date(timeIntervalSince1970: 1_786_502_400 + offset)
    }
}
