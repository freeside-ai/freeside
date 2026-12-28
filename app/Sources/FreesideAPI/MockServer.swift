import Foundation
import HTTPTypes
import OpenAPIRuntime

public actor MockServer {
    public struct HealthUnavailableError: Error {}

    public typealias BeforeRespond = @Sendable (_ operationID: String) async throws -> Void
    public typealias CommandResultTransform =
        @Sendable (Components.Schemas.CommandResult) -> Components.Schemas.CommandResult
    public typealias ConversationTransform =
        @Sendable (Components.Schemas.ConversationSnapshot) -> Components.Schemas.ConversationSnapshot
    public typealias BootstrapTransform =
        @Sendable (Components.Schemas.BootstrapSnapshot) -> Components.Schemas.BootstrapSnapshot
    public typealias ServerRevisionTransform =
        @Sendable (Components.Schemas.ServerRevision) -> Components.Schemas.ServerRevision
    public typealias EffectProposalFactsTransform =
        @Sendable (Components.Schemas.EffectProposalFactsSnapshot) -> Components.Schemas.EffectProposalFactsSnapshot

    public struct ForcedStatus: Error, Sendable {
        public let code: Int
        public init(_ code: Int) { self.code = code }
    }

    public enum AuthMode: Sendable {
        case permissive
        case enforcing
    }

    public enum PairingCodeState: Sendable {
        case valid
        case expired
        case consumed
    }

    struct NormalizedCommand: Equatable {
        let commandID: String
        let deviceID: String
        let itemID: String
        let action: Components.Schemas.Action
        let itemVersion: Int
        let prHeadSHA: String
        let artifactDigests: [String]
        let message: String
        let attachments: [String]
        let questionAnswers: [Components.Schemas.QuestionAnswer]?

        init(
            _ command: Components.Schemas.ClientCommand,
            _ payload: Components.Schemas.DecisionPayload,
            message: String
        ) {
            commandID = command.command_id
            deviceID = command.device_id
            itemID = payload.item_id
            action = payload.action
            itemVersion = payload.item_version
            prHeadSHA = payload.pr_head_sha
            artifactDigests = Array(Set(payload.artifact_digests)).sorted()
            self.message = message
            attachments = payload.attachments ?? []
            questionAnswers = payload.question_answers.map(CommandResultTrust.recordedQuestionAnswers)
        }
    }

    private var itemsByID: [String: Components.Schemas.AttentionItemSnapshot] = [:]
    private var taskHistoryFixtures: [String: Components.Schemas.TaskTimeline] = [:]
    private var workHoursFixtures: [String: [Components.Schemas.WorkHoursDay]] = [:]
    private var workHoursHoldHistorySince = RunFixtures.screenshotInstant.addingTimeInterval(-30 * 86_400)
    private var executionHosts: [Components.Schemas.ExecutionHost] = [MockServer.daemonHost]
    private var conversationsByID: [String: Components.Schemas.ConversationSnapshot] = [:]
    private var commandsByID: [String: NormalizedCommand] = [:]
    private var resultsByCommandID: [String: Components.Schemas.CommandResult] = [:]
    private var submissionRequestsByID: [String: Components.Schemas.ClientCommand] = [:]
    private var pendingSpecificationReplacements: [String: Components.Schemas.AttentionItemSnapshot] = [:]
    private var pendingSpecificationComments: [String: String] = [:]
    private var proposalFactsByItemID: [String: Components.Schemas.TaskProposalFactsSnapshot] = [:]
    private var effectProposalFactsByItemID: [String: Components.Schemas.EffectProposalFactsSnapshot] = [:]
    private var proposalSnoozesByItemID: [String: Date] = [:]
    private var operatorStop: (commandID: String, since: Date)?
    private var updateDrain: (since: Date, forced: Bool)?
    private var restartBlockers: [Components.Schemas.RestartBlocker] = []
    private var currentTime = Date(timeIntervalSince1970: 1_786_502_645)
    private var revision: Int64 = 1 {
        didSet { if revision != oldValue { releaseRevisionWaiters() } }
    }
    private var syncEpoch = "mock-epoch" {
        didSet { if syncEpoch != oldValue { releaseRevisionWaiters() } }
    }
    private var revisionWaiters: [UUID: CheckedContinuation<Void, Never>] = [:]
    private var revisionWaiterArrivals: [(count: Int, waiter: CheckedContinuation<Void, Never>)] = []
    private var revisionWaitBound: Duration = .seconds(25)
    public private(set) var receivedRevisionAfters: [Int64?] = []
    private var epochGeneration = 1
    private var healthVersion = "mock"
    private var healthStartedAt = Date(timeIntervalSince1970: 1_725_184_800)
    private var healthCompatibilityLevel: Int? = APIContract.compatibilityLevel
    private var healthCompatibilityFloor: Int? = APIContract.compatibilityFloor
    private var healthContractDigest = APIContract.digest
    private var healthAvailable = true
    private var healthFeatures: [Components.Schemas.DaemonFeature]? = MockServer.servedFeatures
    private var backupHealthy = true
    private var beforeRespond: BeforeRespond?
    private var afterRespond: BeforeRespond?
    private var commandResultTransform: CommandResultTransform?
    private var conversationTransform: ConversationTransform?
    private var bootstrapTransform: BootstrapTransform?
    private var serverRevisionTransform: ServerRevisionTransform?
    private var effectProposalFactsTransform: EffectProposalFactsTransform?
    private let automaticallyCompletesAgentWork: Bool
    private let approvedRecipes: Set<String>
    private let authMode: AuthMode
    private var pairingCodes: [String: PairingCodeState] = [:]
    private let configuredPairingFacts: Components.Schemas.PairingFacts
    private var devicesByID: [String: Components.Schemas.DeviceSnapshot] = [:]
    private var deviceIDsByToken: [String: String] = [:]
    private var pairedDeviceCount = 0
    private var lastSeenByDeviceID: [String: Date] = [:]
    private var notificationsEnabledByDeviceID: [String: Bool] = [:]
    public enum TestNotificationAnswer: Equatable, Sendable {
        case outcome(Components.Schemas.DeviceTestNotification)
        case tooRecent(retryAfter: Int = 30)
    }
    private var testNotificationAnswer: TestNotificationAnswer = .outcome(
        .init(outcome: .accepted, provider_status: nil, transport_failure: nil))
    private let pairingNtfyServerURL: String
    private let pairingNtfyTopic: String?
    private let pairingDeviceToken: String?
    private var attachmentsByDigest: [String: Data]
    private var deliveriesByKey: [DeliveryKey: Components.Schemas.AttentionDeliverySnapshot] = [:]
    private var runsByID: [String: Components.Schemas.RunSnapshot] = [:]
    private var tasksByID: [String: Components.Schemas.TaskSnapshot] = [:]
    private var deletedTaskIDs: Set<String> = []
    private var schedulesByID: [String: Components.Schemas.ScheduleSnapshot] = [:]
    private var usagePoolsByID: [String: Components.Schemas.UsagePoolSnapshot] = [:]
    private var routingPolicy: Components.Schemas.RoutingPolicy?
    private var workflowPolicy: WorkflowPolicyLayers
    private var workflowProjects: [String]
    private var projectRepositories: [String: String]
    private var agentCatalog: Components.Schemas.AgentCatalog
    private var taskLineHeads: [String: (version: Int, id: String, line: Components.Schemas.TaskLine?)] = [:]
    private var taskLineEvents: [String: [Components.Schemas.TaskEvent]] = [:]
    private var runningTaskLineRoles: Set<String> = []
    private var timelinesByRunID: [String: Components.Schemas.RunTimeline] = [:]
    private var servesContentDigests = true
    private var runContentCounters: [String: Int] = [:]
    private var taskContentCounters: [String: Int] = [:]
    private var operatorMessagesByInvocation: [String: [Components.Schemas.OperatorMessage]] = [:]
    private var capabilityContractsByDevice: [String: Components.Schemas.ClientCapabilityContract] = [:]
    private var actionSurfacesByDigest: [String: Components.Schemas.DecisionActionSurface] = [:]
    private var comprehensionEventsByKey: [String: Components.Schemas.ComprehensionEvent] = [:]

    struct DeliveryKey: Hashable, Comparable {
        let itemID: String
        let deviceID: String
        let channel: String
        let attempt: Int

        init(_ delivery: Components.Schemas.AttentionDelivery) {
            switch delivery {
            case .submitted(let row):
                (itemID, deviceID, channel, attempt) = (row.item_id, row.device_id, row.channel, row.attempt)
            case .channel_accepted(let row):
                (itemID, deviceID, channel, attempt) = (row.item_id, row.device_id, row.channel, row.attempt)
            case .opened(let row):
                (itemID, deviceID, channel, attempt) = (row.item_id, row.device_id, row.channel, row.attempt)
            }
        }

        static func < (lhs: Self, rhs: Self) -> Bool {
            (lhs.itemID, lhs.deviceID, lhs.channel, lhs.attempt)
                < (rhs.itemID, rhs.deviceID, rhs.channel, rhs.attempt)
        }
    }

    public init(
        items: [Components.Schemas.AttentionItemSnapshot] = AttentionFixtures.defaultInbox(),
        conversations: [Components.Schemas.ConversationSnapshot] = AttentionFixtures.defaultConversations(),
        deliveries: [Components.Schemas.AttentionDeliverySnapshot] = [],
        runs: [Components.Schemas.RunSnapshot] = RunFixtures.defaultRuns(),
        tasks: [Components.Schemas.TaskSnapshot] = TaskFixtures.defaultTasks(),
        schedules: [Components.Schemas.ScheduleSnapshot] = RunFixtures.defaultSchedules(),
        timelines: [Components.Schemas.RunTimeline] = RunFixtures.defaultTimelines(),
        taskTimelines: [Components.Schemas.TaskTimeline] = [],
        usagePools: [Components.Schemas.UsagePoolSnapshot] = UsageFixtures.defaultUsagePools(),
        routingPolicy: Components.Schemas.RoutingPolicy? = UsageFixtures.defaultRoutingPolicy(),
        workflowPolicy: WorkflowPolicyLayers = WorkflowPolicyFixtures.defaultLayers(),
        workflowProjects: [String] = [WorkflowPolicyFixtures.projectID],
        projectRepositories: [String: String] = [:],
        agentCatalog: Components.Schemas.AgentCatalog = UsageFixtures.defaultAgentCatalog(),
        approvedRecipes: Set<String> = [AttentionFixtures.approvedRecipeDigest],
        authMode: AuthMode = .permissive,
        pairingCodes: [String: PairingCodeState] = [:],
        pairingFacts: Components.Schemas.PairingFacts = MockServer.pairingFacts,
        pairingNtfyServerURL: String = "https://ntfy.example",
        pairingNtfyTopic: String? = nil,
        pairingDeviceToken: String? = nil,
        attachments: [String: Data] = AttentionFixtures.defaultAttachments()
            .merging(RunFixtures.transcriptAttachments()) { inbox, _ in inbox },
        automaticallyCompletesAgentWork: Bool = false
    ) {
        for timeline in taskTimelines {
            taskHistoryFixtures[timeline.task_id] = timeline
        }
        for snapshot in items {
            itemsByID[snapshot.item.id] = snapshot
        }
        for snapshot in conversations {
            conversationsByID[snapshot.conversation.id] = snapshot
        }
        for snapshot in deliveries {
            deliveriesByKey[DeliveryKey(snapshot.delivery)] = snapshot
        }
        for snapshot in schedules {
            schedulesByID[snapshot.schedule.id] = snapshot
        }
        for timeline in timelines {
            timelinesByRunID[timeline.run_id] = timeline
        }
        for snapshot in runs {
            runsByID[snapshot.run.id] = RunFixtures.projectingObservationTimes(
                snapshot, from: timelinesByRunID[snapshot.run.id])
        }
        for snapshot in tasks {
            tasksByID[snapshot.task.id] = snapshot
            for line in snapshot.task.task_lines {
                taskLineHeads[Self.taskLineKey(line.task_id, line.role)] = (line.version, line.id, line)
            }
        }
        for snapshot in usagePools {
            usagePoolsByID[snapshot.pool.id] = snapshot
        }
        self.routingPolicy = routingPolicy
        self.workflowPolicy = workflowPolicy
        self.workflowProjects = Array(Set(workflowProjects)).sorted()
        self.projectRepositories = projectRepositories
        self.agentCatalog = agentCatalog
        revision = max(
            1, items.map(\.as_of_revision).max() ?? 1,
            conversations.map(\.as_of_revision).max() ?? 1,
            deliveries.map(\.as_of_revision).max() ?? 1,
            runs.map(\.as_of_revision).max() ?? 1,
            tasks.map(\.as_of_revision).max() ?? 1,
            schedules.map(\.as_of_revision).max() ?? 1,
            timelines.map(\.as_of_revision).max() ?? 1,
            usagePools.map(\.as_of_revision).max() ?? 1)
        let seedRevision = revision
        for itemID in Set(deliveriesByKey.keys.map(\.itemID)) {
            guard var snapshot = itemsByID[itemID] else { continue }
            if MockContractValidation.snapshotBreach(snapshot, approvedRecipes: approvedRecipes) != nil { continue }
            let rows =
                deliveriesByKey
                .filter { $0.key.itemID == itemID }
                .sorted { $0.key < $1.key }
                .map(\.value)
                .filter {
                    MockContractValidation.deliveryBreach(
                        $0, serverRevision: seedRevision, hasParentItem: true) == nil
                }
                .map(\.delivery)
            for prefixEnd in rows.indices {
                if let next = Self.withDerivedTiming(
                    snapshot, rows: Array(rows.prefix(prefixEnd + 1)), asOf: seedRevision)
                {
                    snapshot = next
                }
            }
            itemsByID[itemID] = snapshot
        }
        if case .permissive = authMode {
            for entry in DeviceFixtures.defaultDevices() {
                let id = Self.id(of: entry.device)
                devicesByID[id] = .init(
                    as_of_revision: entry.as_of_revision,
                    entity_version: entry.entity_version,
                    device: entry.device)
                lastSeenByDeviceID[id] = entry.last_seen_at
                notificationsEnabledByDeviceID[id] = entry.notifications_enabled
            }
        }
        self.approvedRecipes = approvedRecipes
        self.authMode = authMode
        self.pairingCodes = pairingCodes
        self.configuredPairingFacts = pairingFacts
        self.pairingNtfyServerURL = pairingNtfyServerURL
        self.pairingNtfyTopic = pairingNtfyTopic
        self.pairingDeviceToken = pairingDeviceToken
        self.automaticallyCompletesAgentWork = automaticallyCompletesAgentWork
        attachmentsByDigest = attachments
    }

    func attachmentBytes(digest: String) -> Data? {
        attachmentsByDigest[digest]
    }

    enum AttachmentUpload: Equatable {
        case created, converged, digestMismatch
    }

    func storeAttachment(digest: String, bytes: Data) -> AttachmentUpload {
        guard MockContractValidation.sha256Digest(of: bytes) == digest else { return .digestMismatch }
        guard attachmentsByDigest[digest] == nil else { return .converged }
        attachmentsByDigest[digest] = bytes
        return .created
    }

    public func setBeforeRespond(_ hook: BeforeRespond?) {
        beforeRespond = hook
    }

    public func setAfterRespond(_ hook: BeforeRespond?) {
        afterRespond = hook
    }

    public func setCommandResultTransform(_ transform: CommandResultTransform?) {
        commandResultTransform = transform
    }

    public func setConversationTransform(_ transform: ConversationTransform?) {
        conversationTransform = transform
    }

    public func setBootstrapTransform(_ transform: BootstrapTransform?) {
        bootstrapTransform = transform
    }

    public func setServerRevisionTransform(_ transform: ServerRevisionTransform?) {
        serverRevisionTransform = transform
    }

    public func setEffectProposalFactsTransform(_ transform: EffectProposalFactsTransform?) {
        effectProposalFactsTransform = transform
    }

    public func setHealthAvailable(_ available: Bool) {
        healthAvailable = available
    }

    public func setBackupHealthy(_ healthy: Bool) {
        backupHealthy = healthy
    }

    public func requestUpdateDrain(forced: Bool = false) {
        revision += 1
        updateDrain = (since: currentTime, forced: forced)
    }

    public func liftUpdateDrain() {
        revision += 1
        updateDrain = nil
    }

    public func setRestartBlockers(_ blockers: [Components.Schemas.RestartBlocker]) {
        restartBlockers = blockers
    }

    public func setTaskTimeline(_ timeline: Components.Schemas.TaskTimeline) {
        taskHistoryFixtures[timeline.task_id] = timeline
        taskContentCounters[timeline.task_id, default: 0] += 1
    }

    public func setServesContentDigests(_ serves: Bool) {
        servesContentDigests = serves
    }

    public func setWorkHours(
        project: String, days: [Components.Schemas.WorkHoursDay], holdHistorySince: Date? = nil
    ) {
        workHoursFixtures[project] = days
        if let holdHistorySince { workHoursHoldHistorySince = holdHistorySince }
    }

    public static let daemonHost = Components.Schemas.ExecutionHost(
        id: "daemon", name: "daemon", run_account: .init(daemon_owner: true), conditions: [])

    public func setExecutionHosts(_ hosts: [Components.Schemas.ExecutionHost]) {
        revision += 1
        executionHosts = hosts.sorted { $0.id < $1.id }
    }

    private func setCondition(_ condition: Components.Schemas.ExecutionHostCondition, onExecutionHost id: String) {
        guard let index = executionHosts.firstIndex(where: { $0.id == id }) else { return }
        let order = MockContractValidation.knownHostConditions
        executionHosts[index].conditions.append(.init(condition: condition, since: currentTime))
        executionHosts[index].conditions.sort {
            order.firstIndex(of: $0.condition) ?? 0 < order.firstIndex(of: $1.condition) ?? 0
        }
    }

    func listAutomations() -> Components.Schemas.AutomationStatus {
        let roles: [Components.Schemas.AutomationRole] = [.land_hyphen_approved_hyphen_prs, .merge_hyphen_cleanup]
        return .init(
            sync_epoch: syncEpoch, as_of_revision: revision, read_at: currentTime,
            roles: workflowProjects.flatMap { project in
                roles.map { role in
                    .init(
                        project_id: project, role: role, control_revision: 0, enabled: false, paused: false,
                        revoked: false, authority: .unavailable, available_controls: [], grants: [],
                        guidance: .init(
                            source_revoked: false, pending_status: .unavailable, freshness: .unavailable,
                            source_hold: .unavailable, rollback: .unavailable),
                        progress_freshness: .unavailable, activity: .unavailable, skips: .unavailable,
                        attention: [], history: [])
                }
            })
    }

    func listExecutionHosts() -> [Components.Schemas.ExecutionHost] {
        executionHosts
    }

    func settingsSnapshot() -> Components.Schemas.SettingsSnapshot {
        .init(
            as_of_revision: revision,
            instance: SettingsFixtures.defaultInstanceRecord(),
            projects: SettingsFixtures.defaultProjectRecords())
    }

    func workHours(_ request: MockWorkHours.Request) -> Components.Schemas.WorkHours? {
        if let project = request.projectID, workHoursFixtures[project] == nil, !workflowProjects.contains(project) {
            return nil
        }
        return MockWorkHours.response(
            request, fixtures: workHoursFixtures, holdHistorySince: workHoursHoldHistorySince,
            asOf: RunFixtures.screenshotInstant)
    }

    public func setAgentCatalog(_ catalog: Components.Schemas.AgentCatalog) {
        agentCatalog = catalog
    }

    public func setWorkflowProjects(_ projects: [String], repositories: [String: String]? = nil) {
        workflowProjects = Array(Set(projects)).sorted()
        if let repositories { projectRepositories = repositories }
    }

    public func setProjectRepository(_ repo: String?, for projectID: String) {
        projectRepositories[projectID] = repo
    }

    public func setRevisionWaitBound(_ bound: Duration) {
        revisionWaitBound = bound
    }

    public func waitForHeldRevisionRequests(_ count: Int) async {
        if revisionWaiters.count >= count { return }
        await withCheckedContinuation { revisionWaiterArrivals.append((count, $0)) }
    }

    public func setHealthCompatibility(level: Int?, floor: Int?) {
        healthCompatibilityLevel = level
        healthCompatibilityFloor = floor
    }

    public func setHealthContractDigest(_ digest: String) {
        healthContractDigest = digest
    }

    public static let servedFeatures = Components.Schemas.DaemonFeature.allCases.filter { $0 != .unknown }

    public func setHealthFeatures(_ features: [Components.Schemas.DaemonFeature]?) {
        healthFeatures = features
    }

    public func restart(version: String? = nil, startedAt: Date) {
        if let version {
            healthVersion = version
        }
        healthStartedAt = startedAt
        healthAvailable = true
    }

    public func advance(itemID: String) {
        guard var snapshot = itemsByID[itemID] else { return }
        revision += 1
        snapshot.entity_version += 1
        snapshot.as_of_revision = revision
        snapshot.item.item_version += 1
        itemsByID[itemID] = snapshot
    }

    public func advanceRun(id: String) {
        guard var snapshot = runsByID[id] else { return }
        revision += 1
        snapshot.as_of_revision = revision
        runsByID[id] = snapshot
        if var timeline = timelinesByRunID[id] {
            timeline.as_of_revision = revision
            timelinesByRunID[id] = timeline
        }
        runContentCounters[id, default: 0] += 1
    }

    public func advanceTask(id: String) {
        guard var snapshot = tasksByID[id] else { return }
        revision += 1
        snapshot.as_of_revision = revision
        tasksByID[id] = snapshot
        taskContentCounters[id, default: 0] += 1
    }

    public func setCurrentVerificationStep(runID: String, _ step: Components.Schemas.CurrentVerificationStep?) {
        guard var timeline = timelinesByRunID[runID] else { return }
        timeline.current_verification_step = step.map { .init(value1: $0) }
        timelinesByRunID[runID] = timeline
    }

    public func recordMilestone(runID: String, kind: Components.Schemas.RunMilestoneKind) {
        guard var timeline = timelinesByRunID[runID], var snapshot = runsByID[runID] else { return }
        revision += 1
        timeline.milestones.append(
            .init(
                run_id: runID,
                kind: kind,
                invocation_id: "inv-\(runID)-recorded-\(revision)",
                recorded_at: currentTime))
        timeline.as_of_revision = revision
        timelinesByRunID[runID] = timeline
        snapshot.as_of_revision = revision
        runsByID[runID] = snapshot
        runContentCounters[runID, default: 0] += 1
        taskContentCounters[snapshot.run.task_id, default: 0] += 1
    }

    public func advanceUsagePool(
        id: String, update: @Sendable (inout Components.Schemas.UsagePoolUsage) -> Void = { _ in }
    ) {
        guard var snapshot = usagePoolsByID[id] else { return }
        update(&snapshot.pool)
        revision += 1
        snapshot.as_of_revision = revision
        snapshot.entity_version += 1
        usagePoolsByID[id] = snapshot
    }

    public func advanceTime(to instant: Date) {
        currentTime = instant
        convergeProposalSnoozes()
    }

    public func snapshot(itemID: String) -> Components.Schemas.AttentionItemSnapshot? {
        itemsByID[itemID]
    }

    public func rotateEpoch(revision restored: Int64? = nil) {
        epochGeneration += 1
        syncEpoch = "mock-epoch-\(epochGeneration)"
        if let restored {
            revision = max(1, restored)
            for id in runsByID.keys {
                runsByID[id]?.as_of_revision = revision
            }
            for id in tasksByID.keys {
                tasksByID[id]?.as_of_revision = revision
            }
            for id in schedulesByID.keys {
                schedulesByID[id]?.as_of_revision = revision
            }
            for id in usagePoolsByID.keys {
                usagePoolsByID[id]?.as_of_revision = revision
            }
            for id in timelinesByRunID.keys {
                timelinesByRunID[id]?.as_of_revision = revision
            }
        }
    }

    public func restoreAttentionState(
        items: [Components.Schemas.AttentionItemSnapshot],
        conversations: [Components.Schemas.ConversationSnapshot] = [],
        revision restored: Int64
    ) {
        rotateEpoch(revision: restored)
        itemsByID = Dictionary(uniqueKeysWithValues: items.map { ($0.item.id, $0) })
        conversationsByID = Dictionary(
            uniqueKeysWithValues: conversations.map { ($0.conversation.id, $0) })
        commandsByID.removeAll()
        resultsByCommandID.removeAll()
        operatorStop = nil
        updateDrain = nil
        pendingSpecificationReplacements.removeAll()
        pendingSpecificationComments.removeAll()
        proposalFactsByItemID.removeAll()
        effectProposalFactsByItemID.removeAll()
        proposalSnoozesByItemID.removeAll()
    }

    public func seedPairingCode(_ code: String, state: PairingCodeState = .valid) {
        pairingCodes[code] = state
    }

    public func device(id: String) -> Components.Schemas.DeviceSnapshot? {
        devicesByID[id]
    }

    struct PairingRejectedError: Error {}

    private static let pairedInstant = Date(timeIntervalSince1970: 1_767_323_045)
    private static let revokedInstant = Date(timeIntervalSince1970: 1_767_326_645)
    private static let seenInstant = Date(timeIntervalSince1970: 1_767_323_105)
    private static let decidedInstant = Date(timeIntervalSince1970: 1_767_330_245)

    public static let pairingFacts = Components.Schemas.PairingFacts(
        host_display_name: "mock-daemon.local",
        code_expires_at: pairedInstant.addingTimeInterval(600),
        connection_mode: .loopback,
        granted_scope: ._operator
    )

    public static func alternates(now: Date) -> MockServer {
        let runID = RunFixtures.activeRunID
        var timelines = RunFixtures.defaultTimelines()
        let pools = UsageFixtures.alternatesUsagePools(now: now)
        guard let timelineIndex = timelines.firstIndex(where: { $0.run_id == runID }),
            var hold = timelines[timelineIndex].hold?.value1,
            let refusal = pools.first(where: { $0.pool.id == UsageFixtures.readingPoolID })?.pool
                .recorded_exhausted_marks.first(where: { $0.source == .provider_refusal }),
            let resetsAt = refusal.resets_at
        else { preconditionFailure("The retry run must carry a hold and its pool a recorded refusal with a reset") }
        hold.reason = .quota_window_exhausted
        hold.quota_window = .init(
            value1: .init(
                pool: UsageFixtures.readingPoolID, window: refusal.window, source: .provider_refusal,
                invocation_id: hold.invocation_id, resets_at: resetsAt, set_at: refusal.set_at,
                alternate_agents: UsageFixtures.alternateAgentOffers()))
        timelines[timelineIndex].hold = .init(value1: hold)
        let runs = RunFixtures.defaultRuns().map { snapshot in
            var snapshot = snapshot
            if snapshot.run.id == runID { snapshot.run.hold_reason = .init(value1: .quota_window_exhausted) }
            return snapshot
        }
        let tasks = TaskFixtures.defaultTasks().map { snapshot in
            var snapshot = snapshot
            if snapshot.task.current_position?.value1.run_id == runID {
                snapshot.task.current_position?.value1.hold_reason = .init(value1: .quota_window_exhausted)
            }
            return snapshot
        }
        guard let parked = tasks.first(where: { $0.task.current_position?.value1.run_id == runID }) else {
            preconditionFailure("The retry campaign's task must sit on its active run")
        }
        let history = TaskFixtures.timeline(
            for: parked.task, runs: runs.map(\.run),
            timelines: Dictionary(uniqueKeysWithValues: timelines.map { ($0.run_id, $0) }),
            revision: parked.as_of_revision, asOf: RunFixtures.screenshotInstant)
        return MockServer(
            items: AttentionFixtures.alternatesInbox(), runs: runs, tasks: tasks, timelines: timelines,
            taskTimelines: [history], usagePools: pools, agentCatalog: UsageFixtures.alternatesAgentCatalog(),
            automaticallyCompletesAgentWork: true)
    }

    func previewPairing(
        _ request: Components.Schemas.PairingPreviewRequest
    ) throws -> Components.Schemas.PairingFacts {
        guard pairingCodes[request.pairing_code] == .valid else {
            throw PairingRejectedError()
        }
        return configuredPairingFacts
    }

    func pairDevice(
        _ request: Components.Schemas.PairingRequest
    ) throws -> Components.Schemas.PairingGrant {
        guard pairingCodes[request.pairing_code] == .valid else {
            throw PairingRejectedError()
        }
        pairingCodes[request.pairing_code] = .consumed
        pairedDeviceCount += 1
        let deviceID = "device-\(pairedDeviceCount)"
        let idSegment = Data(deviceID.utf8).base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
        let secretSegment = Data(
            repeating: UInt8(truncatingIfNeeded: pairedDeviceCount), count: 32
        ).base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
        let token = pairingDeviceToken ?? "fsd1.\(idSegment).\(secretSegment)"
        revision += 1
        let snapshot = Components.Schemas.DeviceSnapshot(
            as_of_revision: revision,
            entity_version: 1,
            device: .active(
                .init(
                    id: deviceID,
                    display_name: request.display_name,
                    status: .active,
                    paired_at: Self.pairedInstant,
                    revoked_at: try .init(unvalidatedValue: nil),
                    scope: ._operator
                ))
        )
        devicesByID[deviceID] = snapshot
        deviceIDsByToken[token] = deviceID
        let subscription = Components.Schemas.NtfySubscription(
            server_url: pairingNtfyServerURL,
            topic: pairingNtfyTopic ?? String(format: "fs-%032x", pairedDeviceCount)
        )
        return .init(
            device_token: token,
            device: snapshot,
            ntfy_subscription: subscription,
            facts: configuredPairingFacts
        )
    }

    enum RevokeOutcome {
        case revoked(Components.Schemas.DeviceSnapshot)
        case unknown
    }

    func revokeDevice(id: String) -> RevokeOutcome {
        guard let current = devicesByID[id] else { return .unknown }
        switch current.device {
        case .revoked:
            return .revoked(current)
        case .active(let active):
            revision += 1
            let snapshot = Components.Schemas.DeviceSnapshot(
                as_of_revision: revision,
                entity_version: current.entity_version + 1,
                device: .revoked(
                    .init(
                        id: active.id,
                        display_name: active.display_name,
                        status: .revoked,
                        paired_at: active.paired_at,
                        revoked_at: Self.revokedInstant,
                        scope: active.scope
                    ))
            )
            devicesByID[id] = snapshot
            return .revoked(snapshot)
        }
    }

    func listDevices() -> [Components.Schemas.DeviceListEntry] {
        devicesByID.keys.sorted().compactMap(listEntry(id:))
    }

    private func listEntry(id: String) -> Components.Schemas.DeviceListEntry? {
        devicesByID[id].map {
            let active = if case .active = $0.device { true } else { false }
            return .init(
                as_of_revision: $0.as_of_revision,
                entity_version: $0.entity_version,
                device: $0.device,
                last_seen_at: lastSeenByDeviceID[id],
                notifications_enabled: active && (notificationsEnabledByDeviceID[id] ?? false))
        }
    }

    enum NotificationsOutcome {
        case set(Components.Schemas.DeviceListEntry)
        case unknown
    }

    func setDeviceNotifications(id: String, enabled: Bool) -> NotificationsOutcome {
        guard let current = devicesByID[id], case .active = current.device else { return .unknown }
        if (notificationsEnabledByDeviceID[id] ?? false) != enabled {
            revision += 1
            notificationsEnabledByDeviceID[id] = enabled
        }
        return listEntry(id: id).map { .set($0) } ?? .unknown
    }

    public func setTestNotificationAnswer(_ answer: TestNotificationAnswer) {
        testNotificationAnswer = answer
    }

    enum DeviceTestNotificationResult {
        case ok(Components.Schemas.DeviceTestNotification)
        case tooManyRequests(retryAfter: Int)
        case inactive
        case notFound
    }

    func sendDeviceTestNotification(id: String) -> DeviceTestNotificationResult {
        guard let current = devicesByID[id] else { return .notFound }
        guard case .active = current.device else { return .inactive }
        switch testNotificationAnswer {
        case .outcome(let body): return .ok(body)
        case .tooRecent(let retryAfter): return .tooManyRequests(retryAfter: retryAfter)
        }
    }

    private static func id(of device: Components.Schemas.Device) -> String {
        switch device {
        case .active(let active): active.id
        case .revoked(let revoked): revoked.id
        }
    }

    enum AuthOutcome {
        case anonymous
        case device(id: String)
        case revokedDevice(id: String)
        case unauthorized
    }

    func authenticate(authorization: String?) -> AuthOutcome {
        if case .permissive = authMode { return .anonymous }
        guard let authorization, authorization.hasPrefix("Bearer "),
            let deviceID = deviceIDsByToken[String(authorization.dropFirst("Bearer ".count))],
            let snapshot = devicesByID[deviceID]
        else { return .unauthorized }
        switch snapshot.device {
        case .active:
            lastSeenByDeviceID[deviceID] = Self.seenInstant
            return .device(id: deviceID)
        case .revoked: return .revokedDevice(id: deviceID)
        }
    }

    func recordedResultForRevokedRetry(
        _ command: Components.Schemas.ClientCommand, deviceID: String
    ) -> Components.Schemas.CommandResult? {
        switch command.payload {
        case .decision(let payload):
            guard let original = commandsByID[command.command_id],
                original == Self.normalizedReplayCommand(command, payload),
                original.deviceID == deviceID
            else { return nil }
            return resultsByCommandID[command.command_id]
        case .stop_task, .complete_task, .delete_task, .refresh_usage, .set_pool_limit, .reassign_collector,
            .change_task_line,
            .set_routing_policy, .move_parked_task, .set_workflow_policy, .send_writer_message, .control_automation:
            return nil
        case .submit_task:
            guard let recorded = resultsByCommandID[command.command_id],
                case .submit_task(let record) = recorded.record,
                record.device_id == deviceID
            else { return nil }
            return recorded
        }
    }

    enum SubmitOutcome {
        case ok(Components.Schemas.CommandResult)
        case stale(Components.Schemas.StaleVersionRejection)
        case staleTask(Components.Schemas.StaleTaskRejection)
        case taskLineRejected(Components.Schemas.TaskLineChangeRejection)
        case routingPolicyRejected(Components.Schemas.RoutingPolicyRejection)
        case workflowPolicyRejected(Components.Schemas.WorkflowPolicyRejection)
        case unservedKind
    }

    struct UnknownItemError: Error {
        let itemID: String
    }

    public struct ImmutableConflictError: Error {
        public let commandID: String
    }

    public struct ActionNotOfferedError: Error {
        public let commandID: String
        public let action: Components.Schemas.Action
        public let itemID: String
    }

    public struct UnsupportedActionError: Error {
        public let commandID: String
        public let action: Components.Schemas.Action
    }

    public struct MalformedCommandError: Error {
        public let commandID: String
        public let reason: String
    }

    public struct ProposalSnoozedError: Error {
        public let itemID: String
    }

    public struct InvalidProposalDecisionError: Error {
        public let reason: String
    }

    public struct InvalidFindingAdjudicationDecisionError: Error {
        public let reason: String
    }

    public struct ItemPolicyError: Error {
        public let itemID: String
        public let reason: String
    }

    public struct InvalidItemError: Error {
        public let itemID: String
        public let reason: String
    }

    func runBeforeRespond(_ operationID: String) async throws {
        try await beforeRespond?(operationID)
    }

    func runAfterRespond(_ operationID: String) async throws {
        try await afterRespond?(operationID)
    }

    func restartReadiness() -> Components.Schemas.RestartReadiness {
        .init(
            ready: updateDrain != nil && restartBlockers.isEmpty,
            drain: updateDrain.map { .init(value1: .init(since: $0.since, forced: $0.forced)) },
            blockers: restartBlockers, as_of: currentTime)
    }

    private func configuredProjects() -> [Components.Schemas.ConfiguredProject] {
        workflowProjects.map { projectID in
            let displayName: Components.Schemas.DisplayName =
                if let repo = projectRepositories[projectID] {
                    .init(text: repo, source: .name)
                } else {
                    .init(text: projectID, source: .identifier)
                }
            return .init(project_id: projectID, display_name: displayName, repo: projectRepositories[projectID])
        }
    }

    func serverRevision() -> Components.Schemas.ServerRevision {
        let value = Components.Schemas.ServerRevision(
            sync_epoch: syncEpoch, revision: revision,
            unattended_operation: unattendedOperationSnapshot(),
            lineup_revision: agentCatalog.lineup_revision.map { .init(value1: $0.value1) },
            projects: configuredProjects())
        return serverRevisionTransform?(value) ?? value
    }

    func serverRevision(after: Int64?) async -> Components.Schemas.ServerRevision {
        receivedRevisionAfters.append(after)
        guard let after, after == revision else { return serverRevision() }
        let id = UUID()
        let bound = revisionWaitBound
        let timeout = Task { [weak self] in
            try? await Task.sleep(for: bound)
            await self?.releaseRevisionWaiter(id)
        }
        await withTaskCancellationHandler {
            await withCheckedContinuation {
                revisionWaiters[id] = $0
                let held = revisionWaiters.count
                let arrived = revisionWaiterArrivals.filter { $0.count <= held }
                revisionWaiterArrivals.removeAll { $0.count <= held }
                for arrival in arrived { arrival.waiter.resume() }
            }
        } onCancel: {
            Task { await self.releaseRevisionWaiter(id) }
        }
        timeout.cancel()
        return serverRevision()
    }

    private func releaseRevisionWaiter(_ id: UUID) {
        revisionWaiters.removeValue(forKey: id)?.resume()
    }

    private func releaseRevisionWaiters() {
        let waiters = revisionWaiters.values
        revisionWaiters.removeAll()
        for waiter in waiters { waiter.resume() }
    }

    func healthStatus() throws -> Components.Schemas.HealthStatus {
        guard healthAvailable else { throw HealthUnavailableError() }
        return .init(
            status: .ok, contract_digest: healthContractDigest,
            compatibility_level: healthCompatibilityLevel, compatibility_floor: healthCompatibilityFloor,
            features: healthFeatures, version: healthVersion, started_at: healthStartedAt)
    }

    func bootstrapSnapshot() throws -> Components.Schemas.BootstrapSnapshot {
        let snapshot = Components.Schemas.BootstrapSnapshot(
            sync_epoch: syncEpoch,
            revision: revision,
            attention_items: try listAttentionItems(),
            attention_deliveries: try listAttentionDeliveries(),
            runs: try listRuns(),
            tasks: try listTasks(),
            conversations: conversationsByID.keys.sorted().compactMap { conversationsByID[$0] },
            schedules: listSchedules(),
            unattended_operation: unattendedOperationSnapshot(),
            usage_pools: listUsagePools(),
            routing_policy: routingPolicySnapshot().map { .init(value1: $0) },
            workflow_policy: workflowPolicy.snapshot(projects: workflowProjects, asOfRevision: revision),
            agent_catalog: agentCatalog,
            projects: configuredProjects()
        )
        return bootstrapTransform?(snapshot) ?? snapshot
    }

    func listUsagePools() -> [Components.Schemas.UsagePoolSnapshot] {
        usagePoolsByID.keys.sorted().compactMap { id in
            guard var snapshot = usagePoolsByID[id] else { return nil }
            if snapshot.entity_version == 0 { snapshot.as_of_revision = revision }
            return snapshot
        }
    }

    func routingPolicySnapshot() -> Components.Schemas.RoutingPolicySnapshot? {
        routingPolicy.map {
            .init(as_of_revision: revision, entity_version: Int64($0.revision), policy: $0)
        }
    }

    static let stoppedNoticeDiagnostic = "unattended_operation_stopped"

    func unattendedOperationSnapshot() -> Components.Schemas.UnattendedOperationSnapshot {
        let items: [Components.Schemas.AttentionItem] = itemsByID.keys.sorted().compactMap {
            itemsByID[$0]?.item
        }
        let blocking = items.filter { item in
            guard item.status == .open, item._type == .system_health else { return false }
            return item.posture?.value1 == .blocking
                && (item.blocking_supersession == nil || !backupHealthy)
        }
        var stops: [Components.Schemas.UnattendedStop] = []
        var noticeID: String?
        if let operatorStop {
            noticeID =
                blocking.first { item in
                    item.health_diagnostic?.value1.code == Self.stoppedNoticeDiagnostic
                        && item.requested_decision.contains(.resume_unattended)
                }?.id
            stops.append(
                .init(
                    kind: .operator_stop, item_id: noticeID,
                    command_id: operatorStop.commandID, since: operatorStop.since))
        }
        for item in blocking where item.id != noticeID {
            stops.append(
                .init(
                    kind: .blocking_system_health, item_id: item.id,
                    command_id: nil, since: item.created_at))
        }
        if let updateDrain {
            stops.append(.init(kind: .update_drain, item_id: nil, command_id: nil, since: updateDrain.since))
        }
        return .init(admission: stops.isEmpty ? .open : .stopped, stops: stops)
    }

    func conversation(id: String) -> Components.Schemas.ConversationSnapshot? {
        conversationsByID[id].map { conversationTransform?($0) ?? $0 }
    }

    private func stamped(_ snapshot: Components.Schemas.RunSnapshot) -> Components.Schemas.RunSnapshot {
        var snapshot = snapshot
        snapshot.content_digest =
            servesContentDigests
            ? MockContractValidation.sha256Digest(
                of: "run:\(snapshot.run.id):\(runContentCounters[snapshot.run.id, default: 0])")
            : nil
        return snapshot
    }

    private func stamped(_ snapshot: Components.Schemas.TaskSnapshot) -> Components.Schemas.TaskSnapshot {
        var snapshot = snapshot
        snapshot.content_digest =
            servesContentDigests
            ? MockContractValidation.sha256Digest(
                of: "task:\(snapshot.task.id):\(taskContentCounters[snapshot.task.id, default: 0])")
            : nil
        return snapshot
    }

    func listRuns() throws -> [Components.Schemas.RunSnapshot] {
        try runsByID.keys.sorted().compactMap { id in
            guard let snapshot = runsByID[id], !ownedByDeletedTask(snapshot) else { return nil }
            if let reason = MockContractValidation.runSnapshotBreach(snapshot, serverRevision: revision) {
                throw InvalidRunError(runID: id, reason: reason)
            }
            return stamped(snapshot)
        }
    }

    private func ownedByDeletedTask(_ snapshot: Components.Schemas.RunSnapshot) -> Bool {
        deletedTaskIDs.contains(snapshot.run.task_id)
    }

    func run(id: String) throws -> Components.Schemas.RunSnapshot? {
        guard let snapshot = runsByID[id], !ownedByDeletedTask(snapshot) else { return nil }
        if let reason = MockContractValidation.runSnapshotBreach(snapshot, serverRevision: revision) {
            throw InvalidRunError(runID: id, reason: reason)
        }
        return stamped(snapshot)
    }

    func listTasks() throws -> [Components.Schemas.TaskSnapshot] {
        try tasksByID.keys.sorted().compactMap { try task(id: $0) }
    }

    func task(id: String) throws -> Components.Schemas.TaskSnapshot? {
        guard var snapshot = tasksByID[id], !deletedTaskIDs.contains(id) else { return nil }
        if let reason = MockContractValidation.taskSnapshotBreach(
            snapshot, serverRevision: revision, servedDigests: Set(attachmentsByDigest.keys))
        {
            throw InvalidTaskError(taskID: id, reason: reason)
        }
        snapshot.entity_version = revision
        snapshot.as_of_revision = revision
        return stamped(snapshot)
    }

    struct InvalidTaskError: Error {
        let taskID: String
        let reason: String
    }

    func runTimeline(id: String) -> Components.Schemas.RunTimeline? {
        guard var timeline = timelinesByRunID[id], !(runsByID[id].map(ownedByDeletedTask) ?? false) else {
            return nil
        }
        timeline.hold_history = MockRunTime.holdHistory(timeline)
        timeline.clocks = MockRunTime.clocks(
            timeline.milestones, finished: runsByID[id]?.run.lifecycle == .finished, asOf: timeline.as_of
        ).map { .init(value1: $0) }
        return timeline
    }

    func taskTimeline(id: String) throws -> Components.Schemas.TaskTimeline? {
        guard let snapshot = try task(id: id) else { return nil }
        if let history = taskHistoryFixtures[id] { return history }
        let snapshots: [Components.Schemas.RunSnapshot] = try runsByID.keys.sorted().compactMap { runID in
            guard runsByID[runID]?.run.task_id == id else { return nil }
            return try run(id: runID)
        }
        guard Set(snapshots.map(\.run.id)) == Set(snapshot.task.run_ids),
            snapshots.allSatisfy({ $0.run.project_id == snapshot.task.project_id })
        else {
            throw InvalidTaskError(taskID: id, reason: "Task history disagrees with its run membership")
        }
        let snapshotsByID = Dictionary(uniqueKeysWithValues: snapshots.map { ($0.run.id, $0) })
        var campaigns: [String] = []
        for runID in snapshot.task.run_ids {
            if let campaign = snapshotsByID[runID]?.run.campaign_id, !campaigns.contains(campaign) {
                campaigns.append(campaign)
            }
        }
        guard campaigns == snapshot.task.campaign_ids else {
            throw InvalidTaskError(taskID: id, reason: "Task campaign order disagrees with its run history")
        }
        for snapshot in snapshots {
            let timeline = timelinesByRunID[snapshot.run.id]
            if let timeline,
                let breach = MockContractValidation.taskTimelineObservationsBreach(timeline)
                    ?? runTimeline(id: snapshot.run.id).flatMap(MockContractValidation.runTimeBreach)
            {
                throw InvalidRunError(runID: snapshot.run.id, reason: breach)
            }
            if snapshot.run.campaign_id != nil,
                timeline?.milestones.contains(where: { $0.kind == .run_submitted }) != true
            {
                throw InvalidRunError(runID: snapshot.run.id, reason: "Campaign run has no submission evidence")
            }
        }
        let runs = snapshots.map {
            RunFixtures.projectingObservationTimes($0, from: timelinesByRunID[$0.run.id]).run
        }
        return TaskFixtures.timeline(
            for: snapshot.task, runs: runs, timelines: timelinesByRunID,
            revision: revision, asOf: currentTime, lineEvents: taskLineEvents[id] ?? [])
    }

    func listSchedules() -> [Components.Schemas.ScheduleSnapshot] {
        schedulesByID.keys.sorted().compactMap { schedulesByID[$0] }
    }

    struct InvalidDeliveryError: Error {
        let itemID: String
        let reason: String
    }

    struct InvalidRunError: Error {
        let runID: String
        let reason: String
    }

    private func validated(
        _ snapshot: Components.Schemas.AttentionDeliverySnapshot
    ) throws -> Components.Schemas.AttentionDeliverySnapshot {
        let key = DeliveryKey(snapshot.delivery)
        if let breach = MockContractValidation.deliveryBreach(
            snapshot, serverRevision: revision, hasParentItem: itemsByID[key.itemID] != nil)
        {
            throw InvalidDeliveryError(itemID: key.itemID, reason: breach)
        }
        return snapshot
    }

    func listAttentionDeliveries() throws -> [Components.Schemas.AttentionDeliverySnapshot] {
        try deliveriesByKey.sorted { $0.key < $1.key }.map { try validated($0.value) }
    }

    func listAttentionItemDeliveries(
        itemID: String
    ) throws -> [Components.Schemas.AttentionDeliverySnapshot] {
        guard try servedSnapshot(itemID: itemID) != nil else {
            throw UnknownItemError(itemID: itemID)
        }
        for delivery in deliveriesByKey.values {
            _ = try validated(delivery)
        }
        return deliveriesByKey.filter { $0.key.itemID == itemID }
            .sorted { $0.key < $1.key }
            .map { $0.value }
    }

    enum ReceiptOutcome {
        case ok(Components.Schemas.AttentionDeliverySnapshot)
        case unknown
    }

    func reportDeliveryOpened(
        itemID: String, channel: String, attempt: Int, deviceID: String?
    ) throws -> ReceiptOutcome {
        guard
            let key = deliveriesByKey.keys.sorted().first(where: {
                $0.itemID == itemID && $0.channel == channel && $0.attempt == attempt
                    && (deviceID == nil || $0.deviceID == deviceID)
            }), var snapshot = deliveriesByKey[key]
        else { return .unknown }
        for delivery in deliveriesByKey.values {
            _ = try validated(delivery)
        }
        guard try servedSnapshot(itemID: key.itemID) != nil else { return .unknown }
        let opened: Components.Schemas.AttentionDeliveryOpened
        switch snapshot.delivery {
        case .opened:
            return .ok(snapshot)
        case .submitted(let row):
            opened = .init(
                item_id: row.item_id, device_id: row.device_id,
                channel: row.channel, attempt: row.attempt,
                submitted_at: row.submitted_at,
                opened_at: row.submitted_at.addingTimeInterval(60),
                delivery_status: .opened
            )
        case .channel_accepted(let row):
            opened = .init(
                item_id: row.item_id, device_id: row.device_id,
                channel: row.channel, attempt: row.attempt,
                submitted_at: row.submitted_at,
                channel_accepted_at: row.channel_accepted_at,
                opened_at: row.channel_accepted_at.addingTimeInterval(60),
                delivery_status: .opened
            )
        }
        revision += 1
        snapshot.delivery = .opened(opened)
        snapshot.entity_version += 1
        snapshot.as_of_revision = revision
        deliveriesByKey[key] = snapshot
        recomputeItemTiming(itemID: key.itemID)
        return .ok(snapshot)
    }

    struct CapabilityInvalidError: Error { let reason: String }
    struct ActionSurfaceMismatchError: Error { let commandID: String }
    struct InvalidComprehensionEventError: Error {
        let eventID: String
        let reason: String
    }

    enum ActionSurfaceOutcome {
        case ok(Components.Schemas.DecisionActionSurface)
        case noContract
        case unknownItem
    }

    enum ComprehensionEventOutcome {
        case ok(Components.Schemas.ComprehensionEvent)
        case unknownItem
    }

    func registerCapabilityContract(
        deviceID: String, actions: [Components.Schemas.Action]
    ) throws -> Components.Schemas.ClientCapabilityContract {
        let canonical = Array(Set(actions)).sorted { $0.rawValue < $1.rawValue }
        guard !canonical.isEmpty else {
            throw CapabilityInvalidError(reason: "actions must be non-empty")
        }
        let digest = MockContractValidation.sha256Digest(
            of: "capability:" + canonical.map(\.rawValue).joined(separator: ","))
        let contract = Components.Schemas.ClientCapabilityContract(
            device_id: deviceID, actions: canonical, digest: digest)
        capabilityContractsByDevice[deviceID] = contract
        return contract
    }

    func getActionSurface(deviceID: String, itemID: String) throws -> ActionSurfaceOutcome {
        guard let current = try servedSnapshot(itemID: itemID) else { return .unknownItem }
        guard let contract = capabilityContractsByDevice[deviceID] else { return .noContract }
        let contractSet = Set(contract.actions)
        let offered = current.item.requested_decision.filter { contractSet.contains($0) }
        let canonical = Array(Set(offered)).sorted { $0.rawValue < $1.rawValue }
        let itemSurfaceDigest = current.item.decision_surface.digest
        let digest = MockContractValidation.sha256Digest(
            of: "surface:" + deviceID + "|" + itemSurfaceDigest + "|" + contract.digest
                + "|" + canonical.map(\.rawValue).joined(separator: ","))
        let surface = Components.Schemas.DecisionActionSurface(
            device_id: deviceID, item_id: itemID,
            item_decision_surface_digest: itemSurfaceDigest,
            client_capability_digest: contract.digest,
            actions: canonical, digest: digest)
        actionSurfacesByDigest[digest] = surface
        return .ok(surface)
    }

    func recordComprehensionEvent(
        deviceID: String, eventID: String, input: Components.Schemas.ComprehensionEventInput
    ) throws -> ComprehensionEventOutcome {
        let key = deviceID + "|" + eventID
        if let existing = comprehensionEventsByKey[key] {
            return .ok(existing)
        }
        guard try servedSnapshot(itemID: input.item_id) != nil else { return .unknownItem }
        let actionBearing = input.kind == .action_taken || input.kind == .recommendation_override
        if actionBearing {
            guard let commandID = input.command_id, !commandID.isEmpty,
                let surfaceDigest = input.decision_action_surface_digest,
                let recorded = resultsByCommandID[commandID],
                case .decision(let record) = recorded.record,
                record.device_id == deviceID,
                record.item_id == input.item_id,
                let evidence = record.decision_evidence,
                evidence.value1.action_surface_digest == surfaceDigest
            else {
                throw InvalidComprehensionEventError(
                    eventID: eventID, reason: "no matching accepted command")
            }
        } else if input.decision_action_surface_digest != nil
            || (input.command_id?.isEmpty == false)
        {
            throw InvalidComprehensionEventError(
                eventID: eventID, reason: "kind carries a command or surface reference")
        }
        let event = Components.Schemas.ComprehensionEvent(
            device_id: deviceID, event_id: eventID, item_id: input.item_id,
            kind: input.kind, item_decision_surface_digest: input.item_decision_surface_digest,
            decision_action_surface_digest: input.decision_action_surface_digest,
            command_id: input.command_id ?? "", occurred_at: input.occurred_at,
            sequence: input.sequence, received_at: currentTime)
        comprehensionEventsByKey[key] = event
        if input.kind == .card_opened, var snapshot = itemsByID[input.item_id],
            snapshot.item.decision_surface.digest == input.item_decision_surface_digest,
            snapshot.item.surface_first_opened_at == nil
        {
            revision += 1
            snapshot.item.surface_first_opened_at = currentTime
            snapshot.as_of_revision = revision
            itemsByID[input.item_id] = snapshot
        }
        return .ok(event)
    }

    private func stampedDecisionEvidence(
        for command: Components.Schemas.ClientCommand,
        item current: Components.Schemas.AttentionItemSnapshot
    ) throws -> Components.Schemas.CommandDecisionEvidence? {
        guard case .decision(let payload) = command.payload else { return nil }
        var recommendedAction: Components.Schemas.Action?
        var recommendationSource: Components.Schemas.RecommendationSource?
        if let rec = current.item.recommendation {
            recommendedAction = rec.value1.action
            recommendationSource = rec.value1.source
        }
        var surfaceDigest = ""
        if let digest = payload.decision_action_surface_digest {
            guard let surface = actionSurfacesByDigest[digest],
                surface.device_id == command.device_id,
                surface.item_id == payload.item_id,
                surface.item_decision_surface_digest == current.item.decision_surface.digest,
                let contract = capabilityContractsByDevice[command.device_id],
                surface.client_capability_digest == contract.digest,
                surface.actions.contains(payload.action)
            else {
                throw ActionSurfaceMismatchError(commandID: command.command_id)
            }
            surfaceDigest = digest
        }
        if surfaceDigest.isEmpty && recommendedAction == nil && recommendationSource == nil {
            return nil
        }
        return .init(
            action_surface_digest: surfaceDigest,
            recommended_action: recommendedAction.map { .init(value1: $0) },
            recommendation_source: recommendationSource.map { .init(value1: $0) })
    }

    private func recomputeItemTiming(itemID: String) {
        guard let snapshot = itemsByID[itemID],
            let next = Self.withDerivedTiming(
                snapshot,
                rows: deliveriesByKey.filter { $0.key.itemID == itemID }.map(\.value.delivery),
                asOf: revision)
        else { return }
        itemsByID[itemID] = next
    }

    private static func withDerivedTiming(
        _ snapshot: Components.Schemas.AttentionItemSnapshot,
        rows: [Components.Schemas.AttentionDelivery],
        asOf revision: Int64
    ) -> Components.Schemas.AttentionItemSnapshot? {
        let derived = derivedTiming(from: rows)
        guard snapshot.item.timing != derived else { return nil }
        var next = snapshot
        next.item.timing = derived
        next.entity_version += 1
        next.as_of_revision = revision
        return next
    }

    private static func derivedTiming(
        from rows: [Components.Schemas.AttentionDelivery]
    ) -> Components.Schemas.TimingSummary {
        var submitted: [Date] = []
        var accepted: [Date] = []
        var opened: [Date] = []
        for row in rows {
            switch row {
            case .submitted(let row):
                submitted.append(MockContractValidation.wireDate(row.submitted_at))
            case .channel_accepted(let row):
                submitted.append(MockContractValidation.wireDate(row.submitted_at))
                accepted.append(MockContractValidation.wireDate(row.channel_accepted_at))
            case .opened(let row):
                submitted.append(MockContractValidation.wireDate(row.submitted_at))
                if let acceptedAt = row.channel_accepted_at {
                    accepted.append(MockContractValidation.wireDate(acceptedAt))
                }
                opened.append(MockContractValidation.wireDate(row.opened_at))
            }
        }
        let firstSubmitted = submitted.min()
        let firstOpened = opened.min()
        return .init(
            delivery_count: submitted.count,
            first_submitted_at: firstSubmitted,
            first_accepted_at: accepted.min(),
            first_opened_at: firstOpened,
            submit_to_first_open: firstSubmitted.flatMap { start in
                firstOpened.map { MockContractValidation.durationNanoseconds(from: start, to: $0) }
            }
        )
    }

    func listAttentionItems() throws -> [Components.Schemas.AttentionItemSnapshot] {
        convergeProposalSnoozes()
        let snapshots = itemsByID.keys.sorted().compactMap { id in
            proposalSnoozesByItemID[id] == nil ? itemsByID[id] : nil
        }
        for snapshot in snapshots {
            if let breach = snapshotBreach(snapshot) {
                throw InvalidItemError(itemID: snapshot.item.id, reason: breach)
            }
        }
        return snapshots.map(projectingEvidenceAvailability)
    }

    func servedSnapshot(
        itemID: String
    ) throws -> Components.Schemas.AttentionItemSnapshot? {
        guard proposalSnoozesByItemID[itemID] == nil else { return nil }
        guard let snapshot = itemsByID[itemID] else { return nil }
        if let breach = snapshotBreach(snapshot) {
            throw InvalidItemError(itemID: itemID, reason: breach)
        }
        return projectingEvidenceAvailability(snapshot)
    }

    func taskProposalFacts(
        itemID: String
    ) throws -> Components.Schemas.TaskProposalFactsSnapshot? {
        guard let snapshot = try servedSnapshot(itemID: itemID), snapshot.item._type == .task_proposal,
            let digest = snapshot.item.evidence_snapshot.first?.digest
        else { return nil }
        if var facts = proposalFactsByItemID[itemID] {
            facts.as_of_revision = snapshot.as_of_revision
            return facts
        }
        return .init(
            as_of_revision: snapshot.as_of_revision,
            entity_version: snapshot.entity_version,
            item_version: snapshot.item.item_version,
            proposal_digest: digest,
            supersedes: nil,
            intent: .implement_subject,
            expected_cost_units: 12,
            scope: .init(
                component_count: 1, declared_path_count: 3,
                touches_control_plane: false))
    }

    func effectProposalFacts(
        itemID: String
    ) throws -> Components.Schemas.EffectProposalFactsSnapshot? {
        guard let snapshot = try servedSnapshot(itemID: itemID), snapshot.item._type == .effect_proposal
        else { return nil }
        if var facts = effectProposalFactsByItemID[itemID] {
            facts.as_of_revision = snapshot.as_of_revision
            return facts
        }
        return AttentionFixtures.effectProposalFacts(for: snapshot)
    }

    func effectProposalFactsResponse(
        itemID: String
    ) throws -> Components.Schemas.EffectProposalFactsSnapshot? {
        try effectProposalFacts(itemID: itemID).map { effectProposalFactsTransform?($0) ?? $0 }
    }

    func snapshotBreach(
        _ snapshot: Components.Schemas.AttentionItemSnapshot
    ) -> String? {
        MockContractValidation.snapshotBreach(snapshot, approvedRecipes: approvedRecipes)
    }

    func projectingEvidenceAvailability(
        _ snapshot: Components.Schemas.AttentionItemSnapshot
    ) -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = snapshot
        func availability(of digest: String) -> Components.Schemas.EvidenceAvailability {
            attachmentBytes(digest: digest) != nil ? .available : .bytes_absent
        }
        for index in snapshot.item.evidence_snapshot.indices {
            snapshot.item.evidence_snapshot[index].metadata.availability =
                availability(of: snapshot.item.evidence_snapshot[index].digest)
        }
        for index in snapshot.item.agent_claims.indices {
            let claim = snapshot.item.agent_claims[index]
            snapshot.item.agent_claims[index].metadata.availability =
                claim.text != nil ? .available : availability(of: claim.digest)
        }
        return snapshot
    }

    static func feature(
        of payload: Components.Schemas.ClientCommand.payloadPayload
    )
        -> Components.Schemas.DaemonFeature?
    {
        switch payload {
        case .move_parked_task: .parked_task_move
        case .delete_task: .task_delete
        case .control_automation: .automations
        case .stop_task, .complete_task, .submit_task, .decision, .refresh_usage, .set_pool_limit, .reassign_collector,
            .change_task_line, .set_routing_policy, .set_workflow_policy, .send_writer_message:
            nil
        }
    }

    func submitCommand(_ command: Components.Schemas.ClientCommand) throws -> SubmitOutcome {
        if let feature = Self.feature(of: command.payload), !(healthFeatures ?? []).contains(feature) {
            return .unservedKind
        }
        if case .decision(let payload) = command.payload, payload.question_answers != nil,
            !(healthFeatures ?? []).contains(.question_option_answers)
        {
            throw MalformedCommandError(commandID: command.command_id, reason: "unknown member question_answers")
        }
        convergeProposalSnoozes()
        try MockContractValidation.validateStructure(command)
        switch command.payload {
        case .stop_task(let payload):
            return try submitStopTaskCommand(command, payload)
        case .complete_task(let payload):
            return try submitCompleteTaskCommand(command, payload)
        case .delete_task(let payload):
            return try submitDeleteTaskCommand(command, payload)
        case .submit_task(let payload):
            return try submitTaskCommand(command, payload)
        case .decision(let payload):
            return try submitDecisionCommand(command, payload)
        case .refresh_usage(let payload):
            return try submitRefreshUsageCommand(command, payload)
        case .set_pool_limit(let payload):
            return try submitPoolLimits(command, payload)
        case .reassign_collector(let payload):
            return try submitReassignCollectorCommand(command, payload)
        case .change_task_line(let payload):
            return try submitChangeTaskLineCommand(command, payload)
        case .set_routing_policy(let payload):
            return try submitSetRoutingPolicyCommand(command, payload)
        case .control_automation:
            throw MalformedCommandError(commandID: command.command_id, reason: "automation control refused")
        case .set_workflow_policy(let payload):
            return try submitSetWorkflowPolicyCommand(command, payload)
        case .move_parked_task(let payload):
            return try submitMoveParkedTaskCommand(command, payload)
        case .send_writer_message(let payload):
            return try submitSendWriterMessageCommand(command, payload)
        }
    }

    private func submitDecisionCommand(
        _ command: Components.Schemas.ClientCommand,
        _ payload: Components.Schemas.DecisionPayload
    ) throws -> SubmitOutcome {
        if let original = commandsByID[command.command_id] {
            guard original == Self.normalizedReplayCommand(command, payload),
                let recorded = resultsByCommandID[command.command_id]
            else {
                throw ImmutableConflictError(commandID: command.command_id)
            }
            return .ok(commandResultTransform?(recorded) ?? recorded)
        }
        if resultsByCommandID[command.command_id] != nil {
            throw ImmutableConflictError(commandID: command.command_id)
        }
        guard let current = itemsByID[payload.item_id] else {
            throw UnknownItemError(itemID: payload.item_id)
        }
        if let breach = snapshotBreach(current) {
            throw InvalidItemError(itemID: payload.item_id, reason: breach)
        }
        if let breach = MockContractValidation.itemPolicyBreach(current.item) {
            throw ItemPolicyError(itemID: payload.item_id, reason: breach)
        }
        if proposalSnoozesByItemID[payload.item_id] != nil {
            throw ProposalSnoozedError(itemID: payload.item_id)
        }
        if case .pending = ActionOutcome.of(payload.action) {
            throw UnsupportedActionError(
                commandID: command.command_id, action: payload.action)
        }
        try MockContractValidation.validateActionInput(command)
        if payload.action == .discuss,
            let missingDigest = payload.attachments?.first(where: {
                attachmentsByDigest[$0] == nil
            })
        {
            throw MalformedCommandError(
                commandID: command.command_id,
                reason: "attachment \(missingDigest) is not stored")
        }
        guard current.item.status == .open else {
            return .stale(
                .init(
                    message: "the item's lifecycle has concluded",
                    replacement_item: projectingEvidenceAvailability(current)
                ))
        }
        let stale =
            command.expected_entity_version != current.entity_version
            || payload.item_version != current.item.item_version
            || payload.pr_head_sha != current.item.pr_head_sha
            || Array(Set(payload.artifact_digests)).sorted() != current.item.artifact_digests
        if stale {
            return .stale(
                .init(
                    message: "the item changed after the decision was rendered",
                    replacement_item: projectingEvidenceAvailability(current)
                ))
        }
        guard current.item.requested_decision.contains(payload.action) else {
            throw ActionNotOfferedError(
                commandID: command.command_id, action: payload.action, itemID: payload.item_id)
        }
        let stampedEvidence = try stampedDecisionEvidence(for: command, item: current)
        if payload.action == .retry_with_capabilities {
            guard let digest = payload.capability_manifest_digest?.value1,
                current.item.execution_failure?.value1.offered_manifests?.contains(where: {
                    $0.digest == digest
                }) == true
            else {
                throw MalformedCommandError(
                    commandID: command.command_id,
                    reason: "capability manifest was not offered")
            }
        }
        if payload.action == .retry_with_alternate_agent {
            guard let choice = payload.alternate_agent_choice?.value1,
                current.item.alternate_agents?.contains(where: { $0.enrollment == choice.enrollment_id }) == true
            else {
                throw MalformedCommandError(
                    commandID: command.command_id,
                    reason: "alternate agent was not offered")
            }
            _ = try chosenSelection(choice, commandID: command.command_id)
        }
        if payload.action == .declare_host_lost {
            guard let hostID = current.item.host_loss_binding?.value1.host_id,
                let conditions = executionHosts.first(where: { $0.id == hostID })?.conditions.map(\.condition),
                conditions.contains(.unreachable) || conditions.contains(.other_build),
                !conditions.contains(.lost)
            else {
                throw MalformedCommandError(
                    commandID: command.command_id,
                    reason: "the host loss this item offers no longer matches the host")
            }
        }
        let routedAnswer =
            payload.action == .answer_and_retry && current.item._type == .agent_question
            && current.item.agent_question?.value1.stage == .implementation
        if routedAnswer {
            if payload.answer_route?.value1 == nil {
                throw MalformedCommandError(
                    commandID: command.command_id,
                    reason: "answer_and_retry on an implementation-stage question requires answer_route")
            }
        } else if payload.answer_route != nil {
            throw MalformedCommandError(
                commandID: command.command_id, reason: "answer_route is not allowed for this command")
        }
        if let answers = payload.question_answers {
            guard current.item._type == .agent_question, let question = current.item.agent_question?.value1 else {
                throw MalformedCommandError(
                    commandID: command.command_id, reason: "question_answers are not allowed for this item")
            }
            if let fault = Components.Schemas.QuestionAnswer.questionFault(answers, decisions: question.decisions) {
                throw MalformedCommandError(commandID: command.command_id, reason: fault)
            }
        }
        switch ActionOutcome.of(payload.action) {
        case .discusses:
            if let conversationID = current.item.conversation_id,
                conversationsByID[conversationID]?.conversation.status == .awaiting_agent
            {
                return .stale(
                    .init(
                        message: "the agent's reply is still pending",
                        replacement_item: projectingEvidenceAvailability(current)))
            }
        case .revisesProposal where current.item._type == .effect_proposal:
            guard let closure = payload.effect_proposal_revision?.value1.source_issue_closure else {
                throw MalformedCommandError(
                    commandID: command.command_id, reason: "missing effect_proposal_revision")
            }
            guard let facts = try effectProposalFacts(itemID: payload.item_id),
                facts.source_issue_closure?.value1.resolves != closure.resolves
            else {
                throw InvalidProposalDecisionError(reason: "effect_proposal_revision is unchanged")
            }
        case .revisesProposal:
            guard let revised = payload.task_proposal_revision?.value1 else {
                throw MalformedCommandError(
                    commandID: command.command_id, reason: "missing task_proposal_revision")
            }
            guard let facts = try taskProposalFacts(itemID: payload.item_id),
                !Self.isSameProposal(revised, facts)
            else {
                throw InvalidProposalDecisionError(reason: "task_proposal_revision is unchanged")
            }
        case .snoozesProposal:
            guard let until = payload.snooze_until, until > currentTime else {
                throw MalformedCommandError(
                    commandID: command.command_id, reason: "snooze_until is not in the future")
            }
        case .concludes(_) where payload.action == .adjudicate_findings:
            guard let findings = current.item.review_dispute?.value1.findings,
                let choices = payload.finding_routes,
                choices.allSatisfy({ choice in
                    findings.contains { $0.finding_id == choice.finding_id && $0.offered_routes.contains(choice.route) }
                }),
                findings.allSatisfy({ finding in
                    finding.settled_route != nil || choices.contains { $0.finding_id == finding.finding_id }
                })
            else {
                throw InvalidFindingAdjudicationDecisionError(reason: "finding routes are incomplete or not offered")
            }
            for choice in choices {
                let external = findings.first { $0.finding_id == choice.finding_id }?.external != nil
                let repliesExternally = external && (choice.route == .decline || choice.route == ._defer)
                guard repliesExternally == !(choice.reason ?? "").isEmpty else {
                    throw InvalidFindingAdjudicationDecisionError(
                        reason: "finding route reason is missing, not allowed, or invalid")
                }
            }
        case .concludes(_) where payload.action == .choose_alternative_route:
            guard let binding = current.item.finding_adjudication?.value1,
                let choices = payload.alternative_choices
            else {
                throw InvalidFindingAdjudicationDecisionError(
                    reason: "finding adjudication binding or choices are unavailable")
            }
            for choice in choices {
                guard
                    let proposal = binding.proposals.first(where: {
                        $0.finding_id == choice.finding_id
                    }), proposal.offered_alternatives.contains(where: { $0.route == choice.route })
                else {
                    throw InvalidFindingAdjudicationDecisionError(
                        reason: "choice was not offered for finding \(choice.finding_id)")
                }
            }
        default:
            break
        }
        revision += 1
        switch ActionOutcome.of(payload.action) {
        case .concludes(let status):
            itemsByID[payload.item_id] = concluded(current, as: status, by: command, payload)
            if payload.action == .declare_host_lost, let hostID = current.item.host_loss_binding?.value1.host_id {
                setCondition(.lost, onExecutionHost: hostID)
            }
            if payload.action == .request_changes {
                pendingSpecificationReplacements[command.command_id] = current
                pendingSpecificationComments[command.command_id] = payload.message
            }
            if payload.action == .answer_and_retry
                && payload.answer_route?.value1 == .revise_specification,
                let provenance = current.item.agent_claims.first?.provenance
            {
                let baselineBody = "# Specification\n\nThe blocked implementation's approved specification."
                var baseline = current
                baseline.item._type = .spec_approval
                baseline.item.agent_question = nil
                baseline.item.spec_revision = nil
                baseline.item.agent_claims = [
                    AttentionFixtures.agentClaim(
                        label: "Specification",
                        artifactID: "spec-revision-baseline-\(command.command_id)",
                        digest: MockContractValidation.sha256Digest(of: baselineBody),
                        provenance: provenance,
                        text: .init(media_type: .text_sol_markdown, content: baselineBody))
                ]
                pendingSpecificationReplacements[command.command_id] = baseline
                pendingSpecificationComments[command.command_id] = payload.message
            }
        case .discusses:
            let conversationID = current.item.conversation_id ?? "conv-\(payload.item_id)"
            var conversation =
                conversationsByID[conversationID]
                ?? .init(
                    as_of_revision: revision,
                    entity_version: 0,
                    conversation: .init(id: conversationID, status: .idle, messages: []))
            conversation.as_of_revision = revision
            conversation.entity_version += 1
            conversation.conversation.status = .awaiting_agent
            conversation.conversation.messages.append(
                .init(
                    id: "msg-user-\(command.command_id)",
                    conversation_id: conversationID,
                    sequence: conversation.conversation.messages.count + 1,
                    author: .user,
                    body: payload.message ?? "",
                    attachments: payload.attachments ?? [],
                    created_at: currentTime))
            conversationsByID[conversationID] = conversation
            var discussing = current
            discussing.as_of_revision = revision
            discussing.entity_version += 1
            discussing.item.item_version += 1
            discussing.item.conversation_id = conversationID
            itemsByID[payload.item_id] = discussing
        case .stopsUnattended:
            itemsByID[payload.item_id] = concluded(current, as: .resolved, by: command, payload)
            operatorStop = (commandID: command.command_id, since: currentTime)
            let alreadyOffered = itemsByID.values.contains {
                $0.item.status == .open && $0.item._type == .system_health
                    && $0.item.requested_decision.contains(.resume_unattended)
            }
            if !alreadyOffered {
                let noticeID = "system-health-unattended-stopped-\(command.command_id)"
                itemsByID[noticeID] = .init(
                    as_of_revision: revision, entity_version: 1,
                    item: .init(
                        id: noticeID,
                        project_id: current.item.project_id,
                        subject: .system(
                            .init(subject_type: .system, subject_id: "daemon", run_id: nil)),
                        _type: .system_health,
                        priority: .high,
                        reason: "Unattended operation is stopped by operator decision "
                            + "(item \(payload.item_id)). No new unattended work is admitted "
                            + "until resume_unattended is accepted.",
                        requested_decision: [.resume_unattended, .acknowledge],
                        recommendation: nil,
                        decision_surface: .init(
                            epoch: 1,
                            digest: MockContractValidation.sha256Digest(
                                of: "decision-surface-\(noticeID)-1")),
                        evidence_snapshot: [],
                        agent_claims: [],
                        artifact_digests: [],
                        pr_head_sha: "",
                        commit_plan_notice: nil,
                        review_recovery_binding: nil,
                        codex_reenrollment_recovery_binding: nil,
                        review_configuration_recovery: nil,
                        health_diagnostic: .init(
                            value1: .init(
                                code: Self.stoppedNoticeDiagnostic,
                                impairs: .unattended_admission)),
                        item_version: 1,
                        interruption_class: .exceptional,
                        conversation_id: nil,
                        timing: .init(
                            delivery_count: 0,
                            first_submitted_at: nil,
                            first_accepted_at: nil,
                            first_opened_at: nil,
                            submit_to_first_open: nil
                        ),
                        created_at: currentTime,
                        expires_when: nil,
                        decided_at: nil,
                        posture: .init(value1: .blocking),
                        blocking_supersession: nil,
                        status: .open
                    ))
            }
        case .resumesUnattended:
            itemsByID[payload.item_id] = concluded(current, as: .resolved, by: command, payload)
            operatorStop = nil
        case .recoversReview:
            itemsByID[payload.item_id] = concluded(current, as: .resolved, by: command, payload)
        case .adoptsReviewConfiguration:
            itemsByID[payload.item_id] = concluded(current, as: .resolved, by: command, payload)
        case .resolvesReenrollment:
            itemsByID[payload.item_id] = concluded(current, as: .resolved, by: command, payload)
        case .revisesProposal where current.item._type == .effect_proposal:
            guard let closure = payload.effect_proposal_revision?.value1.source_issue_closure,
                payload.task_proposal_revision == nil, payload.snooze_until == nil,
                (payload.message ?? "").isEmpty, (payload.attachments ?? []).isEmpty
            else {
                throw MalformedCommandError(
                    commandID: command.command_id,
                    reason: "approve_with_changes requires only effect_proposal_revision")
            }
            guard let priorFacts = try effectProposalFacts(itemID: payload.item_id),
                let priorClosure = priorFacts.source_issue_closure?.value1,
                var artifact = current.item.evidence_snapshot.first
            else {
                throw MalformedCommandError(
                    commandID: command.command_id, reason: "effect proposal facts are unavailable")
            }
            let revisedDigest = Self.closureProposalDigest(
                prior: priorFacts.proposal_digest, resolves: closure.resolves)
            var superseded = current
            superseded.entity_version += 1
            superseded.as_of_revision = revision
            superseded.item.item_version += 1
            superseded.item.status = .superseded
            superseded.item.conclusion = Self.daemonConclusion(
                .superseded, at: currentTime,
                reason: "Superseded by the revised proposal this decision made.",
                successor: payload.item_id + "/revision/" + command.command_id)
            itemsByID[payload.item_id] = superseded

            artifact.id += "-revision-\(command.command_id)"
            artifact.digest = revisedDigest
            let replacementID = payload.item_id + "/revision/" + command.command_id
            var replacement = current
            replacement.as_of_revision = revision
            replacement.entity_version = 1
            replacement.item.id = replacementID
            replacement.item.surface_first_opened_at = nil
            replacement.item.reason = "Approve the revised source-issue-closure proposal"
            replacement.item.evidence_snapshot = [artifact]
            replacement.item.agent_claims = []
            replacement.item.artifact_digests = [revisedDigest]
            replacement.item.decision_surface = .init(
                epoch: 1,
                digest: MockContractValidation.sha256Digest(
                    of: "decision-surface-\(replacementID)-1"))
            replacement.item.item_version += 1
            replacement.item.status = .resolved
            replacement.item.created_at = currentTime
            replacement.item.decided_at = currentTime
            replacement.item.conclusion = decisionConclusion(command, payload, at: currentTime)
            itemsByID[replacementID] = replacement
            effectProposalFactsByItemID[replacementID] = .init(
                as_of_revision: revision, entity_version: 1,
                item_version: replacement.item.item_version,
                proposal_digest: revisedDigest,
                effect_kind: .source_issue_closure,
                supersedes: .init(
                    value1: .init(
                        proposal_digest: priorFacts.proposal_digest,
                        source_issue_closure: .init(resolves: priorClosure.resolves))),
                source_issue_closure: .init(
                    value1: .init(
                        target: priorClosure.target,
                        resolves: closure.resolves,
                        provenance: priorClosure.provenance,
                        origin: priorClosure.origin,
                        merge: priorClosure.merge)))
        case .revisesProposal:
            guard let revised = payload.task_proposal_revision?.value1, payload.snooze_until == nil,
                (payload.message ?? "").isEmpty, (payload.attachments ?? []).isEmpty
            else {
                throw MalformedCommandError(
                    commandID: command.command_id,
                    reason: "start_with_changes requires only task_proposal_revision")
            }
            guard let priorFacts = try taskProposalFacts(itemID: payload.item_id),
                var artifact = current.item.evidence_snapshot.first
            else {
                throw MalformedCommandError(
                    commandID: command.command_id, reason: "proposal facts are unavailable")
            }
            let revisedDigest = Self.proposalDigest(revised)
            var superseded = current
            superseded.entity_version += 1
            superseded.as_of_revision = revision
            superseded.item.item_version += 1
            superseded.item.status = .superseded
            superseded.item.conclusion = Self.daemonConclusion(
                .superseded, at: currentTime,
                reason: "Superseded by the revised proposal this decision made.",
                successor: payload.item_id + "/revision/" + command.command_id)
            itemsByID[payload.item_id] = superseded

            artifact.id += "-revision-\(command.command_id)"
            artifact.digest = revisedDigest
            let replacementID = payload.item_id + "/revision/" + command.command_id
            var replacement = current
            replacement.as_of_revision = revision
            replacement.entity_version = 1
            replacement.item.id = replacementID
            replacement.item.surface_first_opened_at = nil
            replacement.item.reason = "Start the revised daemon-enumerated work subject"
            replacement.item.evidence_snapshot = [artifact]
            replacement.item.agent_claims = []
            replacement.item.artifact_digests = [revisedDigest]
            replacement.item.decision_surface = .init(
                epoch: 1,
                digest: MockContractValidation.sha256Digest(
                    of: "decision-surface-\(replacementID)-1"))
            replacement.item.item_version += 1
            replacement.item.status = .resolved
            replacement.item.created_at = currentTime
            replacement.item.decided_at = currentTime
            replacement.item.conclusion = decisionConclusion(command, payload, at: currentTime)
            itemsByID[replacementID] = replacement
            proposalFactsByItemID[replacementID] = .init(
                as_of_revision: revision, entity_version: 1,
                item_version: replacement.item.item_version,
                proposal_digest: revisedDigest,
                supersedes: .init(
                    value1: .init(
                        proposal_digest: priorFacts.proposal_digest,
                        intent: priorFacts.intent,
                        expected_cost_units: priorFacts.expected_cost_units,
                        scope: priorFacts.scope)),
                intent: revised.intent,
                expected_cost_units: revised.expected_cost_units,
                scope: revised.scope)
        case .snoozesProposal:
            guard let until = payload.snooze_until,
                payload.task_proposal_revision == nil, (payload.message ?? "").isEmpty,
                (payload.attachments ?? []).isEmpty
            else {
                throw MalformedCommandError(
                    commandID: command.command_id,
                    reason: "snooze requires only a future snooze_until")
            }
            var snoozed = current
            snoozed.entity_version += 1
            snoozed.as_of_revision = revision
            snoozed.item.item_version += 1
            itemsByID[payload.item_id] = snoozed
            proposalSnoozesByItemID[payload.item_id] = until
        case .records:
            break
        case .pending:
            throw UnsupportedActionError(
                commandID: command.command_id, action: payload.action)
        }
        let recordedMessage = try CommandResultTrust.recordedMessage(payload)
        let result = Components.Schemas.CommandResult(
            record: .decision(
                .init(
                    kind: .decision,
                    command_id: command.command_id,
                    device_id: command.device_id,
                    item_id: payload.item_id,
                    item_version: payload.item_version,
                    pr_head_sha: payload.pr_head_sha,
                    artifact_digests: Array(Set(payload.artifact_digests)).sorted(),
                    action: payload.action,
                    message: recordedMessage,
                    attachments: payload.attachments ?? [],
                    answer_route: payload.answer_route.map { .init(value1: $0.value1) },
                    question_answers: payload.question_answers.map(CommandResultTrust.recordedQuestionAnswers),
                    decision_evidence: stampedEvidence.map { .init(value1: $0) }
                )),
            revision: revision
        )
        commandsByID[command.command_id] = NormalizedCommand(
            command, payload, message: recordedMessage)
        resultsByCommandID[command.command_id] = result
        scheduleAutomaticAgentCompletionIfNeeded(for: payload.action)
        return .ok(commandResultTransform?(result) ?? result)
    }

    struct InactiveStopDeviceError: Error {}

    private func submitStopTaskCommand(
        _ command: Components.Schemas.ClientCommand,
        _ payload: Components.Schemas.StopTaskPayload
    ) throws -> SubmitOutcome {
        if case .enforcing = authMode {
            guard let device = devicesByID[command.device_id], case .active = device.device else {
                throw InactiveStopDeviceError()
            }
        }
        if let recorded = resultsByCommandID[command.command_id] {
            guard CommandResultTrust.accepts(recorded, for: command) else {
                throw ImmutableConflictError(commandID: command.command_id)
            }
            return .ok(commandResultTransform?(recorded) ?? recorded)
        }
        guard var snapshot = try task(id: payload.task_id), snapshot.task.project_id == payload.project_id else {
            throw UnknownItemError(itemID: payload.task_id)
        }
        guard let expectedVersion = command.expected_entity_version, payload.expected_sync_epoch == syncEpoch,
            expectedVersion >= 1, expectedVersion <= revision
        else {
            return .staleTask(
                .init(message: "task cancellation binding changed", replacement_task: snapshot, sync_epoch: syncEpoch))
        }
        let cancellation = try requestCancellation(of: &snapshot)
        tasksByID[payload.task_id] = snapshot
        taskContentCounters[payload.task_id, default: 0] += 1
        let record = Components.Schemas.StopTaskRecord(
            kind: .stop_task, command_id: command.command_id,
            device_id: command.device_id, task_id: payload.task_id, project_id: payload.project_id,
            expected_sync_epoch: payload.expected_sync_epoch, expected_entity_version: expectedVersion,
            cancellation: cancellation)
        let result = Components.Schemas.CommandResult(record: .stop_task(record), revision: revision)
        resultsByCommandID[command.command_id] = result
        return .ok(commandResultTransform?(result) ?? result)
    }

    private func submitDeleteTaskCommand(
        _ command: Components.Schemas.ClientCommand,
        _ payload: Components.Schemas.DeleteTaskPayload
    ) throws -> SubmitOutcome {
        if case .enforcing = authMode {
            guard let device = devicesByID[command.device_id], case .active = device.device else {
                throw InactiveStopDeviceError()
            }
        }
        if let recorded = resultsByCommandID[command.command_id] {
            guard CommandResultTrust.accepts(recorded, for: command) else {
                throw ImmutableConflictError(commandID: command.command_id)
            }
            return .ok(commandResultTransform?(recorded) ?? recorded)
        }
        guard var snapshot = try task(id: payload.task_id), snapshot.task.project_id == payload.project_id else {
            throw UnknownItemError(itemID: payload.task_id)
        }
        guard let expectedVersion = command.expected_entity_version, payload.expected_sync_epoch == syncEpoch,
            expectedVersion >= 1, expectedVersion <= revision
        else {
            return .staleTask(
                .init(message: "task delete binding changed", replacement_task: snapshot, sync_epoch: syncEpoch))
        }
        let cancellationRequestID: String?
        if snapshot.task.wip {
            let cancellation = try requestCancellation(of: &snapshot)
            snapshot.task.lifecycle = .deleting
            tasksByID[payload.task_id] = snapshot
            taskContentCounters[payload.task_id, default: 0] += 1
            cancellationRequestID = cancellation.request_id
        } else {
            revision += 1
            deletedTaskIDs.insert(payload.task_id)
            cancellationRequestID = nil
        }
        let record = Components.Schemas.DeleteTaskRecord(
            kind: .delete_task, command_id: command.command_id,
            device_id: command.device_id, task_id: payload.task_id, project_id: payload.project_id,
            expected_sync_epoch: payload.expected_sync_epoch, expected_entity_version: expectedVersion,
            cancellation_request_id: cancellationRequestID)
        let result = Components.Schemas.CommandResult(record: .delete_task(record), revision: revision)
        resultsByCommandID[command.command_id] = result
        return .ok(commandResultTransform?(result) ?? result)
    }

    public func confirmPendingDelete(taskID: String) {
        guard !deletedTaskIDs.contains(taskID), tasksByID[taskID]?.task.lifecycle == .deleting else { return }
        revision += 1
        deletedTaskIDs.insert(taskID)
    }

    public func confirmPendingCompletion(taskID: String) {
        guard !deletedTaskIDs.contains(taskID), var snapshot = tasksByID[taskID],
            snapshot.task.lifecycle == .completing,
            var cancellation = snapshot.task.cancellation?.value1,
            cancellation.state == .requested,
            let start = snapshot.task.lifecycle_facts.last(where: { $0.kind == .started })
        else { return }
        revision += 1
        let recordedAt = max(currentTime, cancellation.requested_at)
        cancellation.state = .confirmed
        cancellation.acknowledgement = .init(
            value1: .init(
                id: "ack-\(snapshot.task.id)", request_id: cancellation.request_id,
                target_digest: cancellation.target_digest, state: .confirmed,
                evidence_digest: cancellation.target_digest, recorded_at: recordedAt))
        snapshot.task.cancellation = .init(value1: cancellation)
        snapshot.task.lifecycle_facts.append(
            .init(kind: .operator_completed, run_id: start.run_id, recorded_at: currentTime))
        snapshot.task.lifecycle = .finished
        snapshot.task.wip = false
        snapshot.entity_version = revision
        snapshot.as_of_revision = revision
        tasksByID[taskID] = snapshot
    }

    private func requestCancellation(
        of snapshot: inout Components.Schemas.TaskSnapshot
    ) throws -> Components.Schemas.TaskCancellation {
        let payload = (task_id: snapshot.task.id, project_id: snapshot.task.project_id)
        let target = Components.Schemas.TaskCancellationTarget(
            task_id: payload.task_id, project_id: payload.project_id,
            episode_ordinal: snapshot.task.lifecycle_facts.lastIndex(where: { $0.kind == .started }).map { $0 + 1 }
                ?? 0,
            runs: try snapshot.task.run_ids.map { id in
                guard let run = runsByID[id]?.run, run.task_id == payload.task_id, run.project_id == payload.project_id
                else {
                    throw InvalidTaskError(taskID: payload.task_id, reason: "foreign cancellation run")
                }
                return .init(run_id: id, campaign_id: run.campaign_id)
            })
        let digest = MockContractValidation.cancellationTargetDigest(target, epoch: syncEpoch)
        revision += 1
        let cancellation: Components.Schemas.TaskCancellation
        if let old = snapshot.task.cancellation?.value1, old.target_digest == digest {
            cancellation = old
        } else {
            cancellation = .init(
                request_id: "cancel-\(UUID().uuidString.lowercased())", target: target,
                target_digest: digest, sync_epoch: syncEpoch, fence_revision: revision,
                requested_at: currentTime, state: .requested, acknowledgement: nil)
        }
        snapshot.task.cancellation = .init(value1: cancellation)
        snapshot.entity_version = revision
        snapshot.as_of_revision = revision
        return cancellation
    }

    private func submitCompleteTaskCommand(
        _ command: Components.Schemas.ClientCommand,
        _ payload: Components.Schemas.CompleteTaskPayload
    ) throws -> SubmitOutcome {
        if case .enforcing = authMode {
            guard let device = devicesByID[command.device_id], case .active = device.device else {
                throw InactiveStopDeviceError()
            }
        }
        if let recorded = resultsByCommandID[command.command_id] {
            guard CommandResultTrust.accepts(recorded, for: command) else {
                throw ImmutableConflictError(commandID: command.command_id)
            }
            return .ok(commandResultTransform?(recorded) ?? recorded)
        }
        guard var snapshot = try task(id: payload.task_id), snapshot.task.project_id == payload.project_id else {
            throw UnknownItemError(itemID: payload.task_id)
        }
        guard let expectedVersion = command.expected_entity_version, payload.expected_sync_epoch == syncEpoch,
            expectedVersion >= 1, expectedVersion <= revision
        else {
            return .staleTask(
                .init(message: "task completion binding changed", replacement_task: snapshot, sync_epoch: syncEpoch))
        }
        guard let startIndex = snapshot.task.lifecycle_facts.lastIndex(where: { $0.kind == .started }) else {
            throw OperatorCommandRejectedError(commandID: command.command_id, reason: "task has not started")
        }
        let start = snapshot.task.lifecycle_facts[startIndex]
        let episodeOrdinal = startIndex + 1
        var cancellation: Components.Schemas.TaskCancellation?
        if snapshot.task.wip {
            let target = Components.Schemas.TaskCancellationTarget(
                task_id: payload.task_id, project_id: payload.project_id, episode_ordinal: episodeOrdinal,
                runs: try snapshot.task.run_ids.map { id in
                    guard let run = runsByID[id]?.run, run.task_id == payload.task_id,
                        run.project_id == payload.project_id
                    else {
                        throw InvalidTaskError(taskID: payload.task_id, reason: "foreign cancellation run")
                    }
                    return .init(run_id: id, campaign_id: run.campaign_id)
                })
            let digest = MockContractValidation.cancellationTargetDigest(target, epoch: syncEpoch)
            revision += 1
            if let old = snapshot.task.cancellation?.value1, old.target_digest == digest {
                cancellation = old
            } else {
                cancellation = .init(
                    request_id: "cancel-\(UUID().uuidString.lowercased())", target: target,
                    target_digest: digest, sync_epoch: syncEpoch, fence_revision: revision,
                    requested_at: currentTime, state: .requested, acknowledgement: nil)
            }
            snapshot.task.cancellation = cancellation.map { .init(value1: $0) }
            snapshot.task.lifecycle = .completing
        } else {
            revision += 1
            snapshot.task.lifecycle_facts.append(
                .init(kind: .operator_completed, run_id: start.run_id, recorded_at: currentTime))
            snapshot.task.lifecycle = .finished
            snapshot.task.wip = false
        }
        snapshot.entity_version = revision
        snapshot.as_of_revision = revision
        tasksByID[payload.task_id] = snapshot
        taskContentCounters[payload.task_id, default: 0] += 1
        let record = Components.Schemas.CompleteTaskRecord(
            kind: .complete_task, command_id: command.command_id,
            device_id: command.device_id, task_id: payload.task_id, project_id: payload.project_id,
            expected_sync_epoch: payload.expected_sync_epoch, expected_entity_version: expectedVersion,
            episode_ordinal: episodeOrdinal, accepted_at: currentTime,
            cancellation: cancellation.map { .init(value1: $0) })
        let result = Components.Schemas.CommandResult(record: .complete_task(record), revision: revision)
        resultsByCommandID[command.command_id] = result
        return .ok(commandResultTransform?(result) ?? result)
    }

    public struct OperatorCommandRejectedError: Error {
        public let commandID: String
        public let reason: String
    }

    public struct OperatorSettingUnavailableError: Error {}

    public func setTaskLineRoleRunning(taskID: String, role: Components.Schemas.TaskLineRole, running: Bool) {
        if running {
            runningTaskLineRoles.insert(Self.taskLineKey(taskID, role))
        } else {
            runningTaskLineRoles.remove(Self.taskLineKey(taskID, role))
        }
    }

    private static func taskLineKey(_ taskID: String, _ role: Components.Schemas.TaskLineRole) -> String {
        "\(taskID)/\(role.rawValue)"
    }

    private func replayOperatorCommand(_ command: Components.Schemas.ClientCommand) throws -> SubmitOutcome? {
        guard let recorded = resultsByCommandID[command.command_id] else { return nil }
        guard CommandResultTrust.accepts(recorded, for: command) else {
            throw ImmutableConflictError(commandID: command.command_id)
        }
        return .ok(commandResultTransform?(recorded) ?? recorded)
    }

    private func recordOperatorResult(
        _ command: Components.Schemas.ClientCommand, _ record: Components.Schemas.CommandResult.recordPayload
    ) -> SubmitOutcome {
        let result = Components.Schemas.CommandResult(record: record, revision: revision)
        resultsByCommandID[command.command_id] = result
        return .ok(commandResultTransform?(result) ?? result)
    }

    private func submitRefreshUsageCommand(
        _ command: Components.Schemas.ClientCommand, _ payload: Components.Schemas.RefreshUsagePayload
    ) throws -> SubmitOutcome {
        if let replay = try replayOperatorCommand(command) { return replay }
        guard usagePoolsByID[payload.pool] != nil else { throw UnknownItemError(itemID: payload.pool) }
        revision += 1
        return recordOperatorResult(
            command,
            .refresh_usage(
                .init(
                    kind: .refresh_usage, command_id: command.command_id, device_id: command.device_id,
                    pool: payload.pool, requested_at: currentTime)))
    }

    private func submitPoolLimits(
        _ command: Components.Schemas.ClientCommand, _ payload: Components.Schemas.SetPoolLimitPayload
    ) throws -> SubmitOutcome {
        if let replay = try replayOperatorCommand(command) { return replay }
        guard var snapshot = usagePoolsByID[payload.pool] else { throw UnknownItemError(itemID: payload.pool) }
        let before = snapshot.pool
        snapshot.pool.max_parallel_executions = payload.max_parallel_executions ?? before.max_parallel_executions
        snapshot.pool.max_calls_per_site = payload.max_calls_per_site ?? before.max_calls_per_site
        revision += 1
        usagePoolsByID[payload.pool] = snapshot
        return recordOperatorResult(
            command,
            .set_pool_limit(
                .init(
                    kind: .set_pool_limit, command_id: command.command_id, device_id: command.device_id,
                    pool: payload.pool,
                    requested_max_parallel_executions: payload.max_parallel_executions,
                    requested_max_calls_per_site: payload.max_calls_per_site,
                    previous_max_parallel_executions: before.max_parallel_executions,
                    max_parallel_executions: snapshot.pool.max_parallel_executions,
                    previous_max_calls_per_site: before.max_calls_per_site,
                    max_calls_per_site: snapshot.pool.max_calls_per_site,
                    recorded: before != snapshot.pool, recorded_at: currentTime)))
    }

    private func submitReassignCollectorCommand(
        _ command: Components.Schemas.ClientCommand, _ payload: Components.Schemas.ReassignCollectorPayload
    ) throws -> SubmitOutcome {
        if let replay = try replayOperatorCommand(command) { return replay }
        guard var snapshot = usagePoolsByID[payload.pool] else { throw UnknownItemError(itemID: payload.pool) }
        guard snapshot.pool.enrollments.contains(where: { $0.enrollment_id == payload.enrollment_id }) else {
            throw OperatorCommandRejectedError(
                commandID: command.command_id, reason: "enrollment is not on pool \(payload.pool)")
        }
        revision += 1
        if snapshot.pool.collector != payload.enrollment_id {
            snapshot.pool.collector = payload.enrollment_id
            snapshot.pool.plan = nil
            snapshot.pool.last_attempt = nil
            snapshot.pool.model_windows = []
            snapshot.pool.windows = []
            snapshot.pool.recorded_exhausted_marks.removeAll { $0.source == .usage_reading }
            snapshot.as_of_revision = revision
            snapshot.entity_version += 1
            usagePoolsByID[payload.pool] = snapshot
        }
        return recordOperatorResult(
            command,
            .reassign_collector(
                .init(
                    kind: .reassign_collector, command_id: command.command_id, device_id: command.device_id,
                    pool: payload.pool, collector: payload.enrollment_id, recorded_at: currentTime)))
    }

    private func submitChangeTaskLineCommand(
        _ command: Components.Schemas.ClientCommand, _ payload: Components.Schemas.ChangeTaskLinePayload
    ) throws -> SubmitOutcome {
        if let replay = try replayOperatorCommand(command) { return replay }
        guard var snapshot = try task(id: payload.task_id) else { throw UnknownItemError(itemID: payload.task_id) }
        let selection = payload.selection?.value1
        let key = Self.taskLineKey(payload.task_id, payload.role)
        let head = taskLineHeads[key]
        let same = selection == head?.line?.selection?.value1 && head?.line?.agent == nil
        if let selection {
            try validateLineSelection(selection, field: "selection", commandID: command.command_id)
        }
        guard same || !runningTaskLineRoles.contains(key) else {
            return .taskLineRejected(
                .init(
                    message: "an attempt of the role is running", reason: .role_running,
                    replacement_task: snapshot, sync_epoch: syncEpoch))
        }
        revision += 1
        if !same {
            let version = (head?.version ?? 0) + 1
            let setBy = MockContractValidation.sha256Digest(of: "client_line_change/\(command.command_id)")
            let id = MockContractValidation.sha256Digest(
                of: [
                    payload.task_id, payload.role.rawValue, selection.map(Self.selectionText) ?? "", String(version),
                    head?.id ?? "", setBy,
                ]
                .joined(separator: "/"))
            let line = selection.map { selection in
                Components.Schemas.TaskLine(
                    id: id, task_id: payload.task_id, role: payload.role, selection: .init(value1: selection),
                    version: version, predecessor_id: head.map { .init(value1: $0.id) }, source: .client_line_change,
                    set_by: setBy, set_at: currentTime, provenance: nil)
            }
            recordTaskLineEvent(
                taskID: payload.task_id, lineID: id, role: payload.role, selection: selection, version: version,
                source: .client_line_change, superseded: head?.line)
            taskLineHeads[key] = (version, id, line)
            snapshot.task.task_lines = Components.Schemas.TaskLineRole.allCases.compactMap {
                taskLineHeads[Self.taskLineKey(payload.task_id, $0)]?.line
            }
            snapshot.entity_version = revision
            snapshot.as_of_revision = revision
            tasksByID[payload.task_id] = snapshot
            taskContentCounters[payload.task_id, default: 0] += 1
        }
        return recordOperatorResult(
            command,
            .change_task_line(
                .init(
                    kind: .change_task_line, command_id: command.command_id, device_id: command.device_id,
                    task_id: payload.task_id, role: payload.role, agent: nil,
                    selection: selection.map { .init(value1: $0) }, recorded: !same,
                    line: taskLineHeads[key]?.line.map { .init(value1: $0) })))
    }

    private func submitMoveParkedTaskCommand(
        _ command: Components.Schemas.ClientCommand, _ payload: Components.Schemas.MoveParkedTaskPayload
    ) throws -> SubmitOutcome {
        if let replay = try replayOperatorCommand(command) { return replay }
        guard var snapshot = try task(id: payload.task_id) else { throw UnknownItemError(itemID: payload.task_id) }
        guard let runID = snapshot.task.current_position?.value1.run_id,
            var history = taskHistoryFixtures[payload.task_id],
            let hold = history.sections.flatMap(\.runs).first(where: { $0.run_id == runID })?.hold?.value1,
            let window = hold.quota_window?.value1, let invocationID = window.invocation_id
        else {
            throw OperatorCommandRejectedError(commandID: command.command_id, reason: "task is not parked")
        }
        guard let offer = window.alternate_agents?.first(where: { $0.enrollment == payload.choice.enrollment_id })
        else {
            throw OperatorCommandRejectedError(
                commandID: command.command_id, reason: "alternate agent no longer qualifies")
        }
        let selection = try chosenSelection(payload.choice, commandID: command.command_id)
        revision += 1
        let retry = Components.Schemas.AlternateAgentRetry(
            id: MockContractValidation.sha256Digest(
                of: [
                    "alternate_agent_retry", payload.task_id, invocationID, command.command_id,
                    Self.selectionText(selection),
                ]
                .joined(separator: "/")),
            task_id: payload.task_id, role: .implementer, failed_invocation_id: invocationID, item_id: "",
            command_id: command.command_id, selection: selection, pool: offer.pool,
            qualification: offer.qualification, recorded_at: currentTime)
        let key = Self.taskLineKey(payload.task_id, .implementer)
        let head = taskLineHeads[key]
        let version = (head?.version ?? 0) + 1
        let id = MockContractValidation.sha256Digest(
            of: [
                payload.task_id, "implementer", Self.selectionText(selection), String(version), head?.id ?? "",
                retry.id,
            ]
            .joined(separator: "/"))
        let leftEnrollment = head?.line.flatMap { $0.selection?.value1.enrollment_id }
        let left = leftEnrollment.flatMap { enrollment -> String? in
            let ordered = routingPolicy?.roles.contains { ($0.enrollments ?? []).contains(enrollment) }
            return ordered == true ? enrollment : nil
        }
        let line = Components.Schemas.TaskLine(
            id: id, task_id: payload.task_id, role: .implementer, selection: .init(value1: selection), version: version,
            predecessor_id: head.map { .init(value1: $0.id) }, source: .alternate_agent_move, set_by: retry.id,
            set_at: currentTime,
            provenance: .init(
                value1: .init(
                    policy_revision: routingPolicy?.revision ?? 1, tier: .policy_order, pool: offer.pool,
                    ranked_by: [],
                    passed_over: left.map {
                        .init(
                            value1: .init(
                                agent: nil, enrollment: $0, pool: window.pool, window: window.window,
                                source: window.source,
                                marked_at: window.set_at, resets_at: window.resets_at))
                    })))
        recordTaskLineEvent(
            taskID: payload.task_id, lineID: id, role: .implementer, selection: selection, version: version,
            source: .alternate_agent_move, superseded: head?.line)
        taskLineHeads[key] = (version, id, line)
        snapshot.task.task_lines = Components.Schemas.TaskLineRole.allCases.compactMap {
            taskLineHeads[Self.taskLineKey(payload.task_id, $0)]?.line
        }
        snapshot.entity_version = revision
        snapshot.as_of_revision = revision
        tasksByID[payload.task_id] = snapshot
        taskContentCounters[payload.task_id, default: 0] += 1
        for section in history.sections.indices {
            for run in history.sections[section].runs.indices where history.sections[section].runs[run].run_id == runID
            {
                history.sections[section].runs[run].hold = nil
            }
        }
        taskHistoryFixtures[payload.task_id] = history
        return recordOperatorResult(
            command,
            .move_parked_task(
                .init(
                    kind: .move_parked_task, command_id: command.command_id, device_id: command.device_id,
                    task_id: payload.task_id, choice: payload.choice, retry: retry, lines: [line])))
    }

    private func chosenSelection(
        _ choice: Components.Schemas.AlternateAgentChoice, commandID: String
    ) throws -> Components.Schemas.TaskLineSelection {
        guard let line = agentCatalog.lineup.first(where: { $0.role == .implementer })?.selection else {
            throw OperatorCommandRejectedError(commandID: commandID, reason: "alternate agent no longer qualifies")
        }
        let selection = Components.Schemas.TaskLineSelection(
            enrollment_id: choice.enrollment_id, model_id: choice.model_id ?? line.model_id,
            effort: choice.effort ?? line.effort)
        try validateLineSelection(selection, field: "choice", commandID: commandID)
        let catalogued =
            agentCatalog.enrollments.first(where: { $0.enrollment_id == choice.enrollment_id })?.discovery != nil
        if !catalogued, selection.model_id != line.model_id || selection.effort != line.effort {
            let field = selection.model_id != line.model_id ? "model_id" : "effort"
            throw MalformedCommandError(
                commandID: commandID, reason: "choice.\(field): not the lineup's on an enrollment with no catalog")
        }
        return selection
    }

    private func recordTaskLineEvent(
        taskID: String, lineID: String, role: Components.Schemas.TaskLineRole,
        selection: Components.Schemas.TaskLineSelection?, version: Int,
        source: Components.Schemas.TaskLineSource, superseded: Components.Schemas.TaskLine?
    ) {
        taskLineEvents[taskID, default: []].append(
            .init(
                line: .init(
                    value1: .init(
                        line_id: lineID, role: role, selection: selection.map { .init(value1: $0) },
                        version: version, source: source, superseded_agent: superseded?.agent,
                        superseded_selection: superseded?.selection.map { .init(value1: $0.value1) },
                        provenance: nil)),
                kind: .task_line_set, recorded_at: currentTime))
    }

    private static func selectionText(_ selection: Components.Schemas.TaskLineSelection) -> String {
        [selection.enrollment_id, selection.model_id, selection.effort].joined(separator: "/")
    }

    private func validateLineSelection(
        _ selection: Components.Schemas.TaskLineSelection, field: String, commandID: String
    ) throws {
        func unserved(_ leg: String, _ reason: String) -> MalformedCommandError {
            MalformedCommandError(commandID: commandID, reason: "\(field).\(leg): \(reason)")
        }
        guard let enrollment = agentCatalog.enrollments.first(where: { $0.enrollment_id == selection.enrollment_id })
        else {
            throw unserved("enrollment_id", "no enrollment the daemon holds")
        }
        guard selection.model_id != "claude-code-native-default", let discovery = enrollment.discovery?.value1 else {
            return
        }
        let byID = discovery.models.filter { $0.id == selection.model_id }
        let entries = byID.isEmpty ? discovery.models.filter { $0.resolved_model == selection.model_id } : byID
        guard !entries.isEmpty else {
            throw unserved("model_id", "not a model the enrollment's discovered catalog lists")
        }
        guard
            selection.effort == "harness_default"
                || entries.contains(where: { $0.effort_levels.contains(selection.effort) })
        else {
            throw unserved("effort", "not an effort the model's discovered catalog entry lists")
        }
    }

    private func submitSetRoutingPolicyCommand(
        _ command: Components.Schemas.ClientCommand, _ payload: Components.Schemas.SetRoutingPolicyPayload
    ) throws -> SubmitOutcome {
        func rejected(_ reason: String) -> OperatorCommandRejectedError {
            OperatorCommandRejectedError(commandID: command.command_id, reason: reason)
        }
        let roles: [Components.Schemas.RoutingPolicyRole]
        do {
            roles = try MockContractValidation.canonicalRoutingPolicyRoles(payload.roles)
        } catch let shape as MockContractValidation.RoutingPolicyShapeError {
            throw rejected(shape.reason)
        }
        if let replay = try replayOperatorCommand(command) { return replay }
        guard payload.expected_revision == routingPolicy?.revision else {
            return .routingPolicyRejected(
                .init(message: "the routing policy changed", current_policy: routingPolicy.map { .init(value1: $0) }))
        }
        guard let lineupRevision = agentCatalog.lineup_revision?.value1 else { throw OperatorSettingUnavailableError() }
        let held = Set(agentCatalog.enrollments.map(\.enrollment_id))
        for role in roles {
            if let position = role.enrollments?.firstIndex(where: { !held.contains($0) }) {
                throw rejected(
                    "routing policy role \(role.role.rawValue) enrollment \(position + 1): "
                        + "routing policy enrollment is not one the store holds")
            }
        }
        if let account = payload.drain_first_account {
            let ordered = Set(roles.flatMap { $0.enrollments ?? [] })
            guard
                let pool = usagePoolsByID[account],
                pool.pool.enrollments.contains(where: { ordered.contains($0.enrollment_id) })
            else {
                throw rejected("routing policy drain-first account is no ordered enrollment's usage pool")
            }
        }
        let recorded =
            routingPolicy?.roles != roles || routingPolicy?.drain_first_account != payload.drain_first_account
        revision += 1
        if recorded {
            routingPolicy = .init(
                revision: (routingPolicy?.revision ?? 0) + 1, roles: roles, source: .client_routing_set,
                set_by: "device:\(command.device_id)", set_at: currentTime,
                lineup_revision: lineupRevision, drain_first_account: payload.drain_first_account)
        }
        guard let policy = routingPolicy else { throw rejected("no routing policy") }
        return recordOperatorResult(
            command,
            .set_routing_policy(
                .init(
                    kind: .set_routing_policy, command_id: command.command_id, device_id: command.device_id,
                    expected_revision: payload.expected_revision, recorded: recorded, policy: policy)))
    }

    private func submitSetWorkflowPolicyCommand(
        _ command: Components.Schemas.ClientCommand, _ payload: Components.Schemas.SetWorkflowPolicyPayload
    ) throws -> SubmitOutcome {
        if let replay = try replayOperatorCommand(command) { return replay }
        if let project = payload.project_id, !workflowProjects.contains(project) {
            throw OperatorCommandRejectedError(
                commandID: command.command_id, reason: "workflow policy project is not one the daemon serves")
        }
        guard (payload.expected_revision ?? 0) == workflowPolicy.revision else {
            return .workflowPolicyRejected(
                .init(
                    message: "the workflow policy changed",
                    current_workflow_policy: workflowPolicy.snapshot(projects: workflowProjects, asOfRevision: revision)
                ))
        }
        let layer = WorkflowPolicyLayers.Layer(projectID: payload.project_id, key: payload.key)
        let recorded = workflowPolicy.entries[layer]?.value != payload.value
        revision += 1
        if recorded {
            workflowPolicy.revision += 1
            workflowPolicy.entries[layer] = payload.value.map {
                .init(value: $0, setBy: "device:\(command.device_id)", setAt: currentTime)
            }
        }
        return recordOperatorResult(
            command,
            .set_workflow_policy(
                .init(
                    kind: .set_workflow_policy, command_id: command.command_id, device_id: command.device_id,
                    scope: payload.scope, project_id: payload.project_id, key: payload.key, value: payload.value,
                    expected_revision: payload.expected_revision, recorded: recorded,
                    revision: workflowPolicy.revision)))
    }

    public static let maxWriterMessageBytes = 8 << 10

    private func submitSendWriterMessageCommand(
        _ command: Components.Schemas.ClientCommand, _ payload: Components.Schemas.SendWriterMessagePayload
    ) throws -> SubmitOutcome {
        let text = payload.text
        guard !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
            text.utf8.count <= Self.maxWriterMessageBytes
        else {
            throw OperatorCommandRejectedError(
                commandID: command.command_id,
                reason: "operator message text must be UTF-8 text of 1 to \(Self.maxWriterMessageBytes) bytes")
        }
        if let replay = try replayOperatorCommand(command) { return replay }
        guard let snapshot = runsByID[payload.run_id], let timeline = timelinesByRunID[payload.run_id],
            let admission = timeline.admissions.first(where: {
                $0.invocation_id == payload.invocation_id && $0.kind == .execution
            })
        else {
            throw UnknownItemError(itemID: payload.invocation_id)
        }
        let recordedWriter = snapshot.run.stages.contains { stage in
            (stage.name == "implementation" || stage.name == "implement")
                && stage.attempts.contains { $0.invocation_id == payload.invocation_id }
        }
        guard recordedWriter, admission.isolation_class == "cordoned_host_process" else {
            throw OperatorCommandRejectedError(
                commandID: command.command_id, reason: "invocation is not a cordoned writer of the run")
        }
        let key = Self.operatorMessageKey(payload.run_id, payload.invocation_id)
        let running = timeline.invocations.contains {
            $0.invocation_id == payload.invocation_id && $0.live && $0.status == .running
        }
        let message = Components.Schemas.OperatorMessage(
            command_id: command.command_id, sender: "device:\(command.device_id)", run_id: payload.run_id,
            invocation_id: payload.invocation_id, text: text,
            ordinal: Int64((operatorMessagesByInvocation[key]?.count ?? 0) + 1), recorded_at: currentTime,
            state: running ? .delivered : .refused, settled_at: currentTime,
            refusal: running ? nil : .init(value1: .run_ended))
        operatorMessagesByInvocation[key, default: []].append(message)
        return recordOperatorResult(
            command,
            .send_writer_message(
                .init(
                    kind: .send_writer_message, command_id: message.command_id, sender: message.sender,
                    run_id: message.run_id, invocation_id: message.invocation_id, text: message.text,
                    ordinal: message.ordinal, recorded_at: message.recorded_at, state: message.state,
                    settled_at: message.settled_at, refusal: message.refusal.map { .init(value1: $0.value1) })))
    }

    public func operatorMessages(runID: String, invocationID: String) -> [Components.Schemas.OperatorMessage] {
        operatorMessagesByInvocation[Self.operatorMessageKey(runID, invocationID)] ?? []
    }

    private static func operatorMessageKey(_ runID: String, _ invocationID: String) -> String {
        "\(runID)/\(invocationID)"
    }

    private func submitTaskCommand(
        _ command: Components.Schemas.ClientCommand,
        _ payload: Components.Schemas.SubmitTaskPayload
    ) throws -> SubmitOutcome {
        var payload = payload
        let requestedLines = payload.task_lines
        payload.task_lines = try Self.canonicalTaskLines(payload.task_lines, commandID: command.command_id)
        let attachments = try resolveTaskAttachments(payload.attachments, commandID: command.command_id)
        var request = command
        request.payload = .submit_task(payload)
        let digest = MockContractValidation.sha256Digest(of: payload.source)
        if let recorded = resultsByCommandID[command.command_id] {
            guard case .submit_task(let record) = recorded.record,
                record.device_id == command.device_id,
                record.project_id == payload.project_id,
                record.source_digest.value1 == digest,
                submissionRequestsByID[command.command_id] == request,
                Self.attachmentNameBytes(submissionRequestsByID[command.command_id])
                    == Self.attachmentNameBytes(request)
            else {
                throw ImmutableConflictError(commandID: command.command_id)
            }
            return .ok(commandResultTransform?(recorded) ?? recorded)
        }
        for (index, line) in (requestedLines ?? []).enumerated() {
            try validateLineSelection(
                line.selection, field: "task_lines[\(index)].selection", commandID: command.command_id)
        }
        let key = command.command_id
        let suffix = String(
            MockContractValidation.sha256Digest(of: key).dropFirst("sha256:".count).suffix(12))
        let taskID = "task-submitted-\(suffix)"
        let runID = "run-submitted-\(suffix)"
        let name = Self.submittedTaskName(operatorName: payload.name, source: payload.source, fallback: taskID)
        attachmentsByDigest[digest] = Data(payload.source.utf8)
        revision += 1
        materializeSubmittedTask(
            taskID: taskID, runID: runID, campaignID: "campaign-submitted-\(suffix)",
            artifactID: "artifact-submitted-\(suffix)",
            projectID: payload.project_id, name: name, sourceDigest: digest,
            lines: payload.task_lines ?? [], attachments: attachments, commandID: command.command_id)
        revision += 1
        let record = Components.Schemas.TaskSubmissionRecord(
            kind: .submit_task, command_id: command.command_id, origin: .device,
            device_id: command.device_id,
            project_id: payload.project_id, source_digest: .init(value1: digest),
            task_id: taskID, specification_run_id: runID, name: .init(value1: name),
            task_lines: payload.task_lines?.map { .init(role: $0.role, selection: .init(value1: $0.selection)) })
        let result = Components.Schemas.CommandResult(record: .submit_task(record), revision: revision)
        resultsByCommandID[command.command_id] = result
        submissionRequestsByID[command.command_id] = request
        return .ok(commandResultTransform?(result) ?? result)
    }

    private static func canonicalTaskLines(
        _ lines: [Components.Schemas.TaskLineInput]?, commandID: String
    ) throws -> [Components.Schemas.TaskLineInput]? {
        guard let lines else { return nil }
        func malformed(_ reason: String) -> MalformedCommandError {
            MalformedCommandError(commandID: commandID, reason: reason)
        }
        guard !lines.isEmpty else { throw malformed("task_lines must name at least one role when present") }
        guard Set(lines.map(\.role)).count == lines.count else { throw malformed("task_lines names a role twice") }
        guard lines.allSatisfy({ MockContractValidation.validLineSelection($0.selection) }) else {
            throw malformed("task_lines carries a malformed selection")
        }
        return Components.Schemas.TaskLineRole.allCases.compactMap { role in lines.first { $0.role == role } }
    }

    private func resolveTaskAttachments(
        _ inputs: [Components.Schemas.TaskAttachmentInput]?, commandID: String
    ) throws -> [Components.Schemas.TaskAttachment] {
        guard let inputs else { return [] }
        func malformed(_ reason: String) -> MalformedCommandError {
            MalformedCommandError(commandID: commandID, reason: reason)
        }
        guard !inputs.isEmpty else { throw malformed("attachments must name at least one file when present") }
        guard inputs.count <= TaskAttachmentLimits.maxCount else { throw malformed("too many attachments") }
        for (index, input) in inputs.enumerated() {
            guard TaskAttachmentLimits.validDigest(input.digest) else {
                throw malformed("attachment \(index) has a malformed digest")
            }
            guard TaskAttachmentLimits.validName(input.name) else {
                throw malformed("attachment \(index) has an invalid name")
            }
            guard TaskAttachmentLimits.validClaim(input.media_type) else {
                throw malformed("attachment \(index) has a malformed claimed media type")
            }
        }
        var total = 0
        let resolved = try inputs.enumerated().map { index, input in
            guard let bytes = attachmentsByDigest[input.digest] else {
                throw malformed("attachment \(index) is not stored")
            }
            let mediaType = TaskAttachmentLimits.sniff(bytes)
            let limit =
                mediaType == .application_sol_octet_hyphen_stream
                ? TaskAttachmentLimits.maxFileBytes : TaskAttachmentLimits.maxImageBytes
            guard bytes.count <= limit else { throw malformed("attachment \(index) exceeds its size limit") }
            total += bytes.count
            return Components.Schemas.TaskAttachment(
                digest: input.digest, name: input.name, media_type: mediaType,
                claimed_media_type: input.media_type, size_bytes: Int64(bytes.count))
        }
        guard total <= TaskAttachmentLimits.maxTotalBytes else { throw malformed("attachments exceed the task budget") }
        guard !TaskAttachmentLimits.namesConflict(resolved.map(\.name)) else {
            throw malformed("attachment names repeat, or one is a directory of another")
        }
        return resolved
    }

    private static func attachmentNameBytes(_ command: Components.Schemas.ClientCommand?) -> [[UInt8]]? {
        guard case .submit_task(let payload)? = command?.payload else { return nil }
        return payload.attachments?.map { Array($0.name.utf8) }
    }

    private static func submittedTaskName(
        operatorName: String?, source: String, fallback: String
    ) -> Components.Schemas.DisplayName {
        if let operatorName {
            let trimmed = operatorName.trimmingCharacters(in: .whitespacesAndNewlines)
            if !trimmed.isEmpty {
                return .init(text: trimmed, source: ._operator)
            }
        }
        for rawLine in source.split(separator: "\n", omittingEmptySubsequences: false) {
            let line = rawLine.trimmingCharacters(in: .whitespaces)
            if line.isEmpty { continue }
            guard line.hasPrefix("#") else { break }
            let title = line.drop(while: { $0 == "#" }).trimmingCharacters(in: .whitespaces)
            if !title.isEmpty {
                return .init(text: title, source: ._operator)
            }
            break
        }
        return .init(text: fallback, source: .identifier)
    }

    private func materializeSubmittedTask(
        taskID: String, runID: String, campaignID: String, artifactID: String,
        projectID: String, name: Components.Schemas.DisplayName, sourceDigest: String,
        lines: [Components.Schemas.TaskLineInput], attachments: [Components.Schemas.TaskAttachment],
        commandID: String
    ) {
        let displayNames = Components.Schemas.DisplayNames(
            project: .init(text: projectID, source: .identifier), task: name)
        if var template = RunFixtures.defaultRuns().first?.run {
            template.id = runID
            template.project_id = projectID
            template.task_id = taskID
            template.campaign_id = campaignID
            template.attempt_number = 1
            template.attempt_reason = nil
            template.parent_run_id = nil
            template.spec_digest = sourceDigest
            template.display_names = .init(value1: displayNames)
            template.created_at = currentTime
            template.last_activity_at = currentTime
            template.stages = []
            runsByID[runID] = .init(as_of_revision: revision, entity_version: 1, run: template)
        }
        timelinesByRunID[runID] = .init(
            as_of_revision: revision, as_of: currentTime, run_id: runID,
            milestones: [
                .init(
                    run_id: runID, kind: .run_submitted,
                    invocation_id: "inv-\(runID)-1", recorded_at: currentTime)
            ],
            invocations: [], admissions: [], verifications: [], outcomes: RunFixtures.noOutcomes)
        let taskLines = lines.map { line in
            let id = MockContractValidation.sha256Digest(
                of: [taskID, line.role.rawValue, Self.selectionText(line.selection), "1", "", commandID]
                    .joined(separator: "/"))
            let recorded = Components.Schemas.TaskLine(
                id: id, task_id: taskID, role: line.role, selection: .init(value1: line.selection), version: 1,
                predecessor_id: nil, source: .submit_task, set_by: commandID, set_at: currentTime, provenance: nil)
            taskLineHeads[Self.taskLineKey(taskID, line.role)] = (1, id, recorded)
            recordTaskLineEvent(
                taskID: taskID, lineID: id, role: line.role, selection: line.selection, version: 1,
                source: .submit_task, superseded: nil)
            return recorded
        }
        let task = Components.Schemas.Task(
            id: taskID, project_id: projectID, display_names: displayNames,
            source: .init(
                value1: .work_item_artifact(
                    .init(
                        kind: .work_item_artifact, work_item_artifact_id: artifactID,
                        work_item_artifact_digest: .init(value1: sourceDigest)))),
            created_at: currentTime, last_activity_at: currentTime,
            lifecycle: .active,
            current_position: .init(value1: .init(run_id: runID)),
            campaign_ids: [campaignID], run_ids: [runID], wip: true,
            lifecycle_facts: [.init(kind: .started, run_id: runID, recorded_at: currentTime)],
            task_lines: taskLines, attachments: attachments)
        tasksByID[taskID] = .init(as_of_revision: revision, entity_version: 1, task: task)
    }

    public func completePendingAgentWork() {
        for commandID in pendingSpecificationReplacements.keys.sorted() {
            guard var replacement = pendingSpecificationReplacements.removeValue(forKey: commandID)
            else { continue }
            let priorItemID = replacement.item.id
            let comment = pendingSpecificationComments.removeValue(forKey: commandID) ?? ""
            let priorRevision = replacement.item.spec_revision?.value1
            let iteration = (priorRevision?.iteration ?? 1) + 1
            let commentID = commandID
            let response = "Updated the specification to address this comment."
            let addressals = [
                Components.Schemas.SpecAddressalClaim(
                    comment_id: commentID, response: response)
            ]
            let addressalsDigest = MockContractValidation.addressalsDigest(addressals)
            guard
                let specificationIndex = replacement.item.agent_claims.firstIndex(where: {
                    $0.label == "Specification"
                }),
                let priorSpecification = replacement.item.agent_claims[specificationIndex].text?
                    .content
            else { continue }
            let priorSpecClaim = replacement.item.agent_claims[specificationIndex]
            let revisionLine = "Revision response: \(response)"
            let revisedSpecification = priorSpecification + "\n" + revisionLine
            let priorLineCount = priorSpecification.split(
                separator: "\n", omittingEmptySubsequences: false
            ).count
            let unifiedDiff =
                "@@ -1,\(priorLineCount) +1,\(priorLineCount + 1) @@\n"
                + priorSpecification.split(separator: "\n", omittingEmptySubsequences: false)
                .map { " \($0)" }.joined(separator: "\n")
                + "\n+\(revisionLine)"
            var comments = priorRevision?.prior_comments ?? []
            comments.append(
                .init(
                    comment_id: commentID,
                    artifact_id: "spec-feedback-\(commentID)",
                    digest: MockContractValidation.sha256Digest(of: comment),
                    raised_on_item_id: priorItemID,
                    iteration: iteration - 1,
                    body: comment))
            revision += 1
            replacement.as_of_revision = revision
            replacement.entity_version = 1
            replacement.item.id = Self.specificationReplacementID(
                for: replacement, commandID: commandID)
            replacement.item.item_version = 1
            replacement.item.reason = "The revised specification is ready for approval"
            replacement.item.status = .open
            replacement.item.decided_at = nil
            replacement.item.conclusion = nil
            replacement.item.created_at = currentTime
            replacement.item.conversation_id = nil
            replacement.item.spec_revision = .init(
                value1: .init(
                    iteration: iteration,
                    prior_item_id: priorItemID,
                    prior_spec_artifact_id: priorSpecClaim.artifact_id,
                    prior_spec_digest: priorSpecClaim.digest,
                    diff: .init(
                        lines_added: 1,
                        lines_removed: 0,
                        unified: unifiedDiff,
                        truncated: false),
                    prior_comments: comments,
                    claimed_addressals: addressals,
                    addressals_digest: addressalsDigest))
            let specificationClaim = AttentionFixtures.agentClaim(
                label: "Specification",
                artifactID: "spec-mock-\(iteration)",
                digest: MockContractValidation.sha256Digest(of: revisedSpecification),
                provenance: priorSpecClaim.provenance,
                text: .init(media_type: .text_sol_markdown, content: revisedSpecification))
            let summary = replacement.item.reason
            let summaryClaim = AttentionFixtures.agentClaim(
                label: "freeside.summary",
                artifactID: "spec-summary-mock-\(iteration)",
                digest: MockContractValidation.sha256Digest(of: summary),
                provenance: priorSpecClaim.provenance,
                text: .init(media_type: .text_sol_markdown, content: summary))
            let addressalsClaim = AttentionFixtures.agentClaim(
                label: "Addressals",
                artifactID: "spec-addressals-mock-\(iteration)",
                digest: addressalsDigest,
                provenance: priorSpecClaim.provenance)
            replacement.item.agent_claims = [
                specificationClaim,
                summaryClaim,
                addressalsClaim,
            ]
            replacement.item.artifact_digests = Array(
                Set(
                    replacement.item.evidence_snapshot.map(\.digest)
                        + replacement.item.agent_claims.map(\.digest))
            ).sorted()
            itemsByID[replacement.item.id] = replacement
        }
        for id in conversationsByID.keys.sorted() {
            guard var snapshot = conversationsByID[id],
                snapshot.conversation.status == .awaiting_agent,
                let userMessage = snapshot.conversation.messages.last,
                userMessage.author == .user
            else { continue }
            revision += 1
            snapshot.as_of_revision = revision
            snapshot.entity_version += 1
            snapshot.conversation.status = .idle
            let commandID =
                userMessage.id.hasPrefix("msg-user-")
                ? String(userMessage.id.dropFirst("msg-user-".count)) : userMessage.id
            snapshot.conversation.messages.append(
                .init(
                    id: "msg-agent-\(commandID)",
                    conversation_id: id,
                    sequence: snapshot.conversation.messages.count + 1,
                    author: .agent,
                    body: "I reviewed your message and updated the work.",
                    attachments: [],
                    created_at: currentTime.addingTimeInterval(30)))
            conversationsByID[id] = snapshot
            if let itemID = itemsByID.keys.sorted().first(where: {
                itemsByID[$0]?.item.conversation_id == id
            }), var item = itemsByID[itemID], item.item.status == .open {
                item.as_of_revision = revision
                item.entity_version += 1
                item.item.item_version += 1
                itemsByID[itemID] = item
            }
        }
    }

    private func scheduleAutomaticAgentCompletionIfNeeded(
        for action: Components.Schemas.Action
    ) {
        guard automaticallyCompletesAgentWork,
            action == .discuss || action == .request_changes
        else { return }
        Task {
            try? await Task.sleep(for: .seconds(1))
            completePendingAgentWork()
        }
    }

    private static func normalizedReplayCommand(
        _ command: Components.Schemas.ClientCommand,
        _ payload: Components.Schemas.DecisionPayload
    ) -> NormalizedCommand {
        let message: String
        do {
            try MockContractValidation.validateActionInput(command)
            message = try CommandResultTrust.recordedMessage(payload)
        } catch {
            message = payload.message ?? ""
        }
        return NormalizedCommand(command, payload, message: message)
    }

    private func convergeProposalSnoozes() {
        let expired = proposalSnoozesByItemID.filter { $0.value <= currentTime }.map(\.key)
        for itemID in expired {
            proposalSnoozesByItemID.removeValue(forKey: itemID)
            guard var snapshot = itemsByID[itemID] else { continue }
            revision += 1
            snapshot.as_of_revision = revision
            snapshot.entity_version += 1
            snapshot.item.item_version += 1
            itemsByID[itemID] = snapshot
        }
    }

    private static func proposalDigest(
        _ revision: Components.Schemas.TaskProposalRevisionInput
    ) -> String {
        MockContractValidation.sha256Digest(
            of: "\(revision.intent.rawValue)|\(revision.expected_cost_units)|"
                + "\(revision.scope.component_count)|\(revision.scope.declared_path_count)|"
                + "\(revision.scope.touches_control_plane)")
    }

    private static func closureProposalDigest(prior: String, resolves: Bool) -> String {
        MockContractValidation.sha256Digest(of: "\(prior)|resolves:\(resolves)")
    }

    private static func specificationReplacementID(
        for snapshot: Components.Schemas.AttentionItemSnapshot,
        commandID: String
    ) -> String {
        let runID: String?
        switch snapshot.item.subject {
        case .run(let run), .proposal_batch(let run): runID = run.run_id
        case .task, .project, .system: runID = nil
        }
        if let runID {
            let prefix = "spec-approval-\(runID)-"
            if snapshot.item.id.hasPrefix(prefix),
                let iteration = Int(snapshot.item.id.dropFirst(prefix.count))
            {
                return "\(prefix)\(iteration + 1)"
            }
            return "\(prefix)2"
        }
        return snapshot.item.id + "/revision/" + commandID
    }

    private static func isSameProposal(
        _ revision: Components.Schemas.TaskProposalRevisionInput,
        _ facts: Components.Schemas.TaskProposalFactsSnapshot
    ) -> Bool {
        revision.intent == facts.intent
            && revision.expected_cost_units == facts.expected_cost_units
            && revision.scope.component_count == facts.scope.component_count
            && revision.scope.declared_path_count == facts.scope.declared_path_count
            && revision.scope.touches_control_plane == facts.scope.touches_control_plane
    }

    private func concluded(
        _ snapshot: Components.Schemas.AttentionItemSnapshot,
        as status: Components.Schemas.ItemStatus,
        by command: Components.Schemas.ClientCommand,
        _ payload: Components.Schemas.DecisionPayload
    ) -> Components.Schemas.AttentionItemSnapshot {
        var applied = snapshot
        applied.entity_version += 1
        applied.as_of_revision = revision
        applied.item.item_version += 1
        applied.item.status = status
        applied.item.decided_at = Self.decidedInstant
        applied.item.conclusion = decisionConclusion(command, payload, at: Self.decidedInstant)
        return applied
    }

    private func decisionConclusion(
        _ command: Components.Schemas.ClientCommand,
        _ payload: Components.Schemas.DecisionPayload,
        at instant: Date
    ) -> Components.Schemas.AttentionItem.conclusionPayload {
        let routes: [Components.Schemas.AlternativeChoice]? =
            switch payload.action {
            case .adjudicate_findings:
                payload.finding_routes?.map { .init(finding_id: $0.finding_id, route: $0.route) }
            case .choose_alternative_route: payload.alternative_choices
            default: nil
            }
        let deviceName: String =
            switch devicesByID[command.device_id]?.device {
            case .active(let active): active.display_name
            case .revoked(let revoked): revoked.display_name
            case nil: command.device_id
            }
        return .init(
            value1: .init(
                cause: .decision, concluded_at: instant, reason: "", successor_item_id: nil,
                decision: .init(
                    value1: .init(
                        command_id: command.command_id, action: payload.action,
                        device_id: command.device_id, device_display_name: deviceName,
                        finding_routes: routes?.sorted { $0.finding_id < $1.finding_id },
                        answer_route: payload.answer_route.map { .init(value1: $0.value1) }))))
    }

    static func daemonConclusion(
        _ cause: Components.Schemas.ConclusionCause, at instant: Date, reason: String,
        successor: String? = nil
    ) -> Components.Schemas.AttentionItem.conclusionPayload {
        .init(
            value1: .init(
                cause: cause, concluded_at: instant, reason: reason, successor_item_id: successor,
                decision: nil))
    }

}
