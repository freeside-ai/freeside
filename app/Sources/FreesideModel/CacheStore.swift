import Foundation
import FreesideAPI

public struct SyncCursors: Codable, Equatable, Sendable {
    public var syncEpoch: String
    public var lastFullSnapshotRevision: Int64
    public var highestObservedServerRevision: Int64

    public init(
        syncEpoch: String,
        lastFullSnapshotRevision: Int64,
        highestObservedServerRevision: Int64
    ) {
        self.syncEpoch = syncEpoch
        self.lastFullSnapshotRevision = lastFullSnapshotRevision
        self.highestObservedServerRevision = highestObservedServerRevision
    }
}

public struct CachedState: Codable, Equatable, Sendable {
    public var pendingTaskStops: [String: PendingTaskStop]?
    public var stopDaemonID: String?
    public var pendingRoutingPolicyChange: PendingRoutingPolicyChange?
    public var routingDaemonID: String?
    public var pendingWorkflowPolicyChange: PendingWorkflowPolicyChange?
    public var workflowDaemonID: String?
    public var pendingUsageCommand: PendingUsageCommand?
    public var usageDaemonID: String?
    public var pendingParkedTaskMove: PendingParkedTaskMove?
    public var moveDaemonID: String?
    public var pendingTaskLineChange: PendingTaskLineChange?
    public var lineChangeDaemonID: String?
    public var pendingTaskSubmissions: [String: Components.Schemas.ClientCommand]?
    public var submissionDaemonID: String?
    public var cursors: SyncCursors?
    public var attentionItems: [Components.Schemas.AttentionItemSnapshot]
    public var conversations: [Components.Schemas.ConversationSnapshot]
    public var runs: [Components.Schemas.RunSnapshot]
    public var schedules: [Components.Schemas.ScheduleSnapshot]
    public var unattendedOperation: Components.Schemas.UnattendedOperationSnapshot?
    public var agentCatalog: Components.Schemas.AgentCatalog?
    public var configuredProjects: [Components.Schemas.ConfiguredProject]?
    public var routingPolicy: Components.Schemas.RoutingPolicySnapshot?
    public var workflowPolicy: Components.Schemas.WorkflowPolicySnapshot?
    public var usagePools: [Components.Schemas.UsagePoolSnapshot]
    public var runTimelines: [Components.Schemas.RunTimeline]
    public var tasks: [Components.Schemas.TaskSnapshot]
    public var taskTimelines: [Components.Schemas.TaskTimeline]
    public var pendingCommands: [String: InboxStore.PendingCommandEntry]?
    public var comprehensionQueue: [InboxStore.QueuedComprehensionEvent]?
    public var comprehensionSequence: Int?
    public var registeredCapabilityFingerprint: String?
    public var comprehensionDeviceID: String?

    public init(
        cursors: SyncCursors?,
        attentionItems: [Components.Schemas.AttentionItemSnapshot],
        conversations: [Components.Schemas.ConversationSnapshot] = [],
        runs: [Components.Schemas.RunSnapshot] = [],
        schedules: [Components.Schemas.ScheduleSnapshot] = [],
        unattendedOperation: Components.Schemas.UnattendedOperationSnapshot? = nil,
        agentCatalog: Components.Schemas.AgentCatalog? = nil,
        configuredProjects: [Components.Schemas.ConfiguredProject]? = nil,
        routingPolicy: Components.Schemas.RoutingPolicySnapshot? = nil,
        workflowPolicy: Components.Schemas.WorkflowPolicySnapshot? = nil,
        usagePools: [Components.Schemas.UsagePoolSnapshot] = [],
        runTimelines: [Components.Schemas.RunTimeline] = [],
        tasks: [Components.Schemas.TaskSnapshot] = [],
        taskTimelines: [Components.Schemas.TaskTimeline] = [],
        pendingCommands: [String: InboxStore.PendingCommandEntry]? = nil,
        pendingTaskSubmissions: [String: Components.Schemas.ClientCommand]? = nil,
        submissionDaemonID: String? = nil,
        pendingTaskStops: [String: PendingTaskStop]? = nil,
        stopDaemonID: String? = nil,
        pendingRoutingPolicyChange: PendingRoutingPolicyChange? = nil,
        routingDaemonID: String? = nil,
        pendingWorkflowPolicyChange: PendingWorkflowPolicyChange? = nil,
        workflowDaemonID: String? = nil,
        pendingUsageCommand: PendingUsageCommand? = nil,
        usageDaemonID: String? = nil,
        pendingParkedTaskMove: PendingParkedTaskMove? = nil,
        moveDaemonID: String? = nil,
        pendingTaskLineChange: PendingTaskLineChange? = nil,
        lineChangeDaemonID: String? = nil,
        comprehensionQueue: [InboxStore.QueuedComprehensionEvent]? = nil,
        comprehensionSequence: Int? = nil,
        registeredCapabilityFingerprint: String? = nil,
        comprehensionDeviceID: String? = nil
    ) {
        self.cursors = cursors
        self.attentionItems = attentionItems
        self.conversations = conversations
        self.runs = runs
        self.schedules = schedules
        self.unattendedOperation = unattendedOperation
        self.agentCatalog = agentCatalog
        self.configuredProjects = configuredProjects
        self.routingPolicy = routingPolicy
        self.workflowPolicy = workflowPolicy
        self.usagePools = usagePools
        self.runTimelines = runTimelines
        self.tasks = tasks
        self.taskTimelines = taskTimelines
        self.pendingCommands = pendingCommands
        self.pendingTaskSubmissions = pendingTaskSubmissions
        self.submissionDaemonID = submissionDaemonID
        self.pendingTaskStops = pendingTaskStops
        self.stopDaemonID = stopDaemonID
        self.pendingRoutingPolicyChange = pendingRoutingPolicyChange
        self.routingDaemonID = routingDaemonID
        self.pendingWorkflowPolicyChange = pendingWorkflowPolicyChange
        self.workflowDaemonID = workflowDaemonID
        self.pendingUsageCommand = pendingUsageCommand
        self.usageDaemonID = usageDaemonID
        self.pendingParkedTaskMove = pendingParkedTaskMove
        self.moveDaemonID = moveDaemonID
        self.pendingTaskLineChange = pendingTaskLineChange
        self.lineChangeDaemonID = lineChangeDaemonID
        self.comprehensionQueue = comprehensionQueue
        self.comprehensionSequence = comprehensionSequence
        self.registeredCapabilityFingerprint = registeredCapabilityFingerprint
        self.comprehensionDeviceID = comprehensionDeviceID
    }

    static let ledgerOnly: CodingUserInfoKey = {
        guard let key = CodingUserInfoKey(rawValue: "freeside.cache.ledgerOnly") else {
            preconditionFailure("a non-empty raw value always makes a key")
        }
        return key
    }()

    public init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        let ledgerOnly = decoder.userInfo[Self.ledgerOnly] as? Bool == true
        cursors = ledgerOnly ? nil : try container.decodeIfPresent(SyncCursors.self, forKey: .cursors)
        attentionItems =
            ledgerOnly
            ? []
            : try container.decode(
                [Components.Schemas.AttentionItemSnapshot].self, forKey: .attentionItems)
        func snapshots<T: Decodable>(_ type: [T].Type, _ key: CodingKeys) throws -> [T] {
            ledgerOnly ? [] : try container.decodeIfPresent(type, forKey: key) ?? []
        }
        func snapshot<T: Decodable>(_ type: T.Type, _ key: CodingKeys) throws -> T? {
            ledgerOnly ? nil : try container.decodeIfPresent(type, forKey: key)
        }
        conversations = try snapshots([Components.Schemas.ConversationSnapshot].self, .conversations)
        runs = try snapshots([Components.Schemas.RunSnapshot].self, .runs)
        schedules = try snapshots([Components.Schemas.ScheduleSnapshot].self, .schedules)
        unattendedOperation = try snapshot(
            Components.Schemas.UnattendedOperationSnapshot.self, .unattendedOperation)
        agentCatalog = try snapshot(Components.Schemas.AgentCatalog.self, .agentCatalog)
        configuredProjects = try snapshot([Components.Schemas.ConfiguredProject].self, .configuredProjects)
        routingPolicy = try snapshot(Components.Schemas.RoutingPolicySnapshot.self, .routingPolicy)
        workflowPolicy = try snapshot(Components.Schemas.WorkflowPolicySnapshot.self, .workflowPolicy)
        usagePools = try snapshots([Components.Schemas.UsagePoolSnapshot].self, .usagePools)
        runTimelines = try snapshots([Components.Schemas.RunTimeline].self, .runTimelines)
        tasks = try snapshots([Components.Schemas.TaskSnapshot].self, .tasks)
        taskTimelines = try snapshots([Components.Schemas.TaskTimeline].self, .taskTimelines)
        pendingCommands = try? container.decodeIfPresent(
            [String: InboxStore.PendingCommandEntry].self, forKey: .pendingCommands)
        pendingTaskSubmissions = try? container.decodeIfPresent(
            [String: Components.Schemas.ClientCommand].self, forKey: .pendingTaskSubmissions)
        submissionDaemonID = try? container.decodeIfPresent(String.self, forKey: .submissionDaemonID)
        pendingTaskStops = try? container.decodeIfPresent([String: PendingTaskStop].self, forKey: .pendingTaskStops)
        stopDaemonID = try? container.decodeIfPresent(String.self, forKey: .stopDaemonID)
        pendingRoutingPolicyChange = try? container.decodeIfPresent(
            PendingRoutingPolicyChange.self, forKey: .pendingRoutingPolicyChange)
        routingDaemonID = try? container.decodeIfPresent(String.self, forKey: .routingDaemonID)
        pendingWorkflowPolicyChange = try? container.decodeIfPresent(
            PendingWorkflowPolicyChange.self, forKey: .pendingWorkflowPolicyChange)
        workflowDaemonID = try? container.decodeIfPresent(String.self, forKey: .workflowDaemonID)
        pendingUsageCommand = try? container.decodeIfPresent(
            PendingUsageCommand.self, forKey: .pendingUsageCommand)
        usageDaemonID = try? container.decodeIfPresent(String.self, forKey: .usageDaemonID)
        pendingParkedTaskMove = try? container.decodeIfPresent(
            PendingParkedTaskMove.self, forKey: .pendingParkedTaskMove)
        moveDaemonID = try? container.decodeIfPresent(String.self, forKey: .moveDaemonID)
        pendingTaskLineChange = try? container.decodeIfPresent(
            PendingTaskLineChange.self, forKey: .pendingTaskLineChange)
        lineChangeDaemonID = try? container.decodeIfPresent(String.self, forKey: .lineChangeDaemonID)
        comprehensionQueue = try? container.decodeIfPresent(
            [InboxStore.QueuedComprehensionEvent].self, forKey: .comprehensionQueue)
        comprehensionSequence = try? container.decodeIfPresent(
            Int.self, forKey: .comprehensionSequence)
        registeredCapabilityFingerprint = try? container.decodeIfPresent(
            String.self, forKey: .registeredCapabilityFingerprint)
        comprehensionDeviceID = try? container.decodeIfPresent(
            String.self, forKey: .comprehensionDeviceID)
    }
}

public protocol CacheStore: Sendable {
    func load() -> CachedState?
    func save(_ state: CachedState) throws
    func discard()
}

public struct DiskCacheStore: CacheStore {
    static let format = 13

    private struct CacheHeader: Decodable {
        var format: Int
        var contract: String?
    }

    private struct CacheFile: Codable {
        var format: Int
        var contract: String?
        var state: CachedState
    }

    private let fileURL: URL

    public init(directory: URL) {
        fileURL = directory.appendingPathComponent("cache.json")
    }

    public func load() -> CachedState? {
        guard let raw = try? Data(contentsOf: fileURL) else { return nil }
        let data = Self.migratingLegacyEncodings(raw)
        guard let header = try? Self.decoder.decode(CacheHeader.self, from: data) else { return nil }
        let current = header.format == Self.format && header.contract == APIContract.digest
        guard let file = try? (current ? Self.decoder : Self.ledgerDecoder).decode(CacheFile.self, from: data)
        else { return nil }
        switch file.format {
        case Self.format where file.contract == APIContract.digest:
            return file.state
        case 2...Self.format:
            return CachedState(
                cursors: nil,
                attentionItems: [],
                pendingCommands: file.state.pendingCommands,
                pendingTaskSubmissions: file.state.pendingTaskSubmissions,
                submissionDaemonID: file.state.submissionDaemonID,
                pendingTaskStops: file.state.pendingTaskStops,
                stopDaemonID: file.state.stopDaemonID,
                pendingRoutingPolicyChange: file.state.pendingRoutingPolicyChange,
                routingDaemonID: file.state.routingDaemonID,
                pendingWorkflowPolicyChange: file.state.pendingWorkflowPolicyChange,
                workflowDaemonID: file.state.workflowDaemonID,
                pendingUsageCommand: file.state.pendingUsageCommand,
                usageDaemonID: file.state.usageDaemonID,
                pendingParkedTaskMove: file.state.pendingParkedTaskMove,
                moveDaemonID: file.state.moveDaemonID,
                pendingTaskLineChange: file.state.pendingTaskLineChange,
                lineChangeDaemonID: file.state.lineChangeDaemonID,
                comprehensionQueue: file.state.comprehensionQueue,
                comprehensionSequence: file.state.comprehensionSequence,
                registeredCapabilityFingerprint: file.state.registeredCapabilityFingerprint,
                comprehensionDeviceID: file.state.comprehensionDeviceID
            )
        default:
            return nil
        }
    }

    private static func migratingLegacyEncodings(_ data: Data) -> Data {
        guard var root = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any],
            var state = root["state"] as? [String: Any]
        else { return data }
        var changed = false

        if var pending = state["pendingCommands"] as? [String: Any] {
            var pendingChanged = false
            for (itemID, entryValue) in pending {
                guard var entry = entryValue as? [String: Any],
                    var command = entry["command"] as? [String: Any],
                    var payload = command["payload"] as? [String: Any]
                else { continue }
                var payloadChanged = false
                if payload["kind"] == nil {
                    payload["kind"] = "decision"
                    payloadChanged = true
                }
                if let revision = payload.removeValue(forKey: "run_proposal_revision") {
                    payload["task_proposal_revision"] = revision
                    payloadChanged = true
                }
                guard payloadChanged else { continue }
                command["payload"] = payload
                entry["command"] = command
                pending[itemID] = entry
                pendingChanged = true
            }
            if pendingChanged {
                state["pendingCommands"] = pending
                changed = true
            }
        }

        if var snapshots = state["attentionItems"] as? [[String: Any]] {
            var snapshotsChanged = false
            for index in snapshots.indices {
                guard var item = snapshots[index]["item"] as? [String: Any],
                    item["type"] as? String == "run_proposal"
                else { continue }
                item["type"] = "task_proposal"
                snapshots[index]["item"] = item
                snapshotsChanged = true
            }
            if snapshotsChanged {
                state["attentionItems"] = snapshots
                changed = true
            }
        }

        if var timelines = state["runTimelines"] as? [[String: Any]] {
            var timelinesChanged = false
            let current = timelines.filter { $0["admissions"] != nil }
            if current.count != timelines.count {
                timelines = current
                timelinesChanged = true
            }
            for index in timelines.indices {
                guard var hold = timelines[index]["hold"] as? [String: Any],
                    droppingRetiredHoldDetail(&hold)
                else { continue }
                timelines[index]["hold"] = hold
                timelinesChanged = true
            }
            if timelinesChanged {
                state["runTimelines"] = timelines
                changed = true
            }
        }

        if var timelines = state["taskTimelines"] as? [[String: Any]] {
            var timelinesChanged = false
            for timelineIndex in timelines.indices {
                guard var sections = timelines[timelineIndex]["sections"] as? [[String: Any]]
                else { continue }
                var sectionsChanged = false
                for sectionIndex in sections.indices {
                    guard var runs = sections[sectionIndex]["runs"] as? [[String: Any]] else { continue }
                    var runsChanged = false
                    for runIndex in runs.indices {
                        guard var hold = runs[runIndex]["hold"] as? [String: Any],
                            droppingRetiredHoldDetail(&hold)
                        else { continue }
                        runs[runIndex]["hold"] = hold
                        runsChanged = true
                    }
                    guard runsChanged else { continue }
                    sections[sectionIndex]["runs"] = runs
                    sectionsChanged = true
                }
                guard sectionsChanged else { continue }
                timelines[timelineIndex]["sections"] = sections
                timelinesChanged = true
            }
            if timelinesChanged {
                state["taskTimelines"] = timelines
                changed = true
            }
        }

        if let tasks = state["tasks"] as? [[String: Any]] {
            let current = tasks.filter { snapshot in
                guard let task = snapshot["task"] as? [String: Any],
                    let source = task["source"] as? [String: Any],
                    source["kind"] as? String == "work_item_artifact"
                else { return true }
                return source["work_item_artifact_digest"] != nil
            }
            if current.count != tasks.count {
                state["tasks"] = current
                changed = true
            }
        }

        if let schedules = state["schedules"] as? [[String: Any]] {
            let current = schedules.filter { snapshot in
                (snapshot["schedule"] as? [String: Any])?["kind"] as? String != "base_advance_watch"
            }
            if current.count != schedules.count {
                state["schedules"] = current
                changed = true
            }
        }

        if let catalog = state["agentCatalog"] as? [String: Any],
            catalog["enrollments"] == nil || catalog["agents"] != nil
        {
            state.removeValue(forKey: "agentCatalog")
            changed = true
        }
        for section in ["pendingCommands", "pendingTaskSubmissions"] {
            guard let entries = state[section] as? [String: Any] else { continue }
            let current = entries.filter { !namesAnAgentLine($0.value) && !namesAnAlternateAgent($0.value) }
            if current.count != entries.count {
                state[section] = current
                changed = true
            }
        }
        if let move = state["pendingParkedTaskMove"], namesAnAlternateAgent(move) {
            state.removeValue(forKey: "pendingParkedTaskMove")
            changed = true
        }
        for section in ["attentionItems", "runs", "runTimelines", "tasks", "taskTimelines"] {
            guard var snapshots = state[section], nullingAgentOffers(&snapshots) else { continue }
            state[section] = snapshots
            changed = true
        }

        guard changed else { return data }
        root["state"] = state
        return (try? JSONSerialization.data(withJSONObject: root)) ?? data
    }

    private static func namesAnAgentLine(_ value: Any) -> Bool {
        guard let object = value as? [String: Any] else { return false }
        let command = object["command"] as? [String: Any] ?? object
        guard let payload = command["payload"] as? [String: Any] else { return false }
        if payload["kind"] as? String == "change_task_line" {
            return payload["agent"] is String && payload["selection"] == nil
        }
        guard let lines = payload["task_lines"] as? [[String: Any]] else { return false }
        return lines.contains { $0["agent"] != nil && $0["selection"] == nil }
    }

    private static func namesAnAlternateAgent(_ value: Any) -> Bool {
        guard let object = value as? [String: Any] else { return false }
        let command = object["command"] as? [String: Any] ?? object
        guard let payload = command["payload"] as? [String: Any] else { return false }
        return payload["alternate_agent"] != nil
            || payload["kind"] as? String == "move_parked_task" && payload["agent"] != nil
    }

    private static func nullingAgentOffers(_ value: inout Any) -> Bool {
        var changed = false
        if var object = value as? [String: Any] {
            for (key, child) in object {
                if key == "alternate_agents", let offers = child as? [[String: Any]],
                    offers.contains(where: { $0["agent"] != nil })
                {
                    object[key] = NSNull()
                    changed = true
                    continue
                }
                var child = child
                if nullingAgentOffers(&child) {
                    object[key] = child
                    changed = true
                }
            }
            if changed { value = object }
        } else if var array = value as? [Any] {
            for index in array.indices {
                if nullingAgentOffers(&array[index]) { changed = true }
            }
            if changed { value = array }
        }
        return changed
    }

    private static func droppingRetiredHoldDetail(_ hold: inout [String: Any]) -> Bool {
        guard let detail = hold["detail"] as? [String: Any],
            detail["check"] as? String == "agent_attended_mark"
        else { return false }
        hold.removeValue(forKey: "detail")
        return true
    }

    public func save(_ state: CachedState) throws {
        let data = try Self.encoder.encode(
            CacheFile(format: Self.format, contract: APIContract.digest, state: state))
        try FileManager.default.createDirectory(
            at: fileURL.deletingLastPathComponent(),
            withIntermediateDirectories: true
        )
        var options: Data.WritingOptions = [.atomic]
        #if os(iOS)
            options.insert(.completeFileProtectionUntilFirstUserAuthentication)
        #endif
        try data.write(to: fileURL, options: options)
    }

    public func discard() {
        try? FileManager.default.removeItem(at: fileURL)
    }

    private static let encoder: JSONEncoder = {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .iso8601
        return encoder
    }()

    private static let decoder: JSONDecoder = {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        return decoder
    }()

    private static let ledgerDecoder: JSONDecoder = {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        decoder.userInfo[CachedState.ledgerOnly] = true
        return decoder
    }()
}

public final class InMemoryCacheStore: CacheStore, @unchecked Sendable {
    private let lock = NSLock()
    private var state: CachedState?

    public init() {}

    public func load() -> CachedState? {
        lock.withLock { state }
    }

    public func save(_ state: CachedState) throws {
        lock.withLock { self.state = state }
    }

    public func discard() {
        lock.withLock { state = nil }
    }
}
