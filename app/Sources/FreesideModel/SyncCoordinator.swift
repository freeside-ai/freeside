import Foundation
import FreesideAPI
import Observation
import OpenAPIRuntime

public enum UpdateDrainProgress: Equatable, Sendable {
    case workRunning
    case noWorkReported

    init?(
        _ readiness: Components.Schemas.RestartReadiness, matching stop: Components.Schemas.UnattendedStop
    ) {
        guard let since = stop.since, readiness.drain?.value1.since == since else { return nil }
        switch (readiness.ready, readiness.blockers.isEmpty) {
        case (false, false): self = .workRunning
        case (true, true): self = .noWorkReported
        case (true, false), (false, true): return nil
        }
    }
}

@MainActor
@Observable
public final class SyncCoordinator {
    public static let stalenessThreshold: TimeInterval = 60
    public static let heartbeatInterval: Duration = .seconds(15)

    public enum TimelineLoadState: Equatable, Sendable {
        case idle
        case loading
        case loaded
        case unavailable
    }

    public let store: InboxStore
    public private(set) var pendingTaskSubmissions: [String: Components.Schemas.ClientCommand] = [:]
    public private(set) var pendingTaskStops: [String: PendingTaskStop] = [:]
    @ObservationIgnored package lazy var taskStop = TaskStopModel(coordinator: self)
    public private(set) var pendingTaskCompletions: [String: PendingTaskCompletion] = [:]
    @ObservationIgnored package lazy var taskCompletion = TaskCompletionModel(coordinator: self)
    public private(set) var pendingTaskDeletions: [String: PendingTaskDeletion] = [:]
    @ObservationIgnored package lazy var taskDeletion = TaskDeletionModel(coordinator: self)
    public private(set) var pendingRoutingPolicyChange: PendingRoutingPolicyChange?
    public private(set) var confirmedRoutingPolicyChange: Components.Schemas.RoutingPolicyChangeRecord?
    package internal(set) var routingPolicySending = false
    package internal(set) var routingPolicyFailure: RoutingPolicyFailure?
    public private(set) var pendingWorkflowPolicyChange: PendingWorkflowPolicyChange?
    public private(set) var confirmedWorkflowPolicyChange: Components.Schemas.WorkflowPolicyChangeRecord?
    package internal(set) var workflowPolicySending = false
    package internal(set) var workflowPolicyFailure: WorkflowPolicyFailure?
    public private(set) var pendingUsageCommand: PendingUsageCommand?
    public private(set) var settledUsageCommand: Components.Schemas.CommandResult?
    package internal(set) var usageCommandSending = false
    package internal(set) var usageCommandFailure: String?
    var rejectedRefreshPool: String?
    var usageRefreshes: [String: UsageRefresh] = [:]
    var usageRetries: [Int64: UsageRefresh] = [:]
    public private(set) var pendingParkedTaskMove: PendingParkedTaskMove?
    package internal(set) var parkedTaskMoveSending = false
    package internal(set) var parkedTaskMoveFailure: ParkedTaskMoveFailure?
    @ObservationIgnored package lazy var parkedTaskMove = ParkedTaskMoveModel(coordinator: self)
    public private(set) var pendingTaskLineChange: PendingTaskLineChange?
    package internal(set) var taskLineChangeSending = false
    package internal(set) var taskLineChangeFailure: TaskLineChangeFailure?
    @ObservationIgnored package lazy var taskLineChange = TaskLineChangeModel(coordinator: self)
    @ObservationIgnored package lazy var executionHosts = ExecutionHostsModel(coordinator: self)
    @ObservationIgnored package lazy var automations = AutomationsModel(coordinator: self, now: now)
    package private(set) var automationCommands: [Components.Schemas.ClientCommand] = []
    private let submissionDaemonID: String
    private let now: () -> Date
    public let promptHistory: TaskPromptHistory
    public let newTaskDraft: NewTaskDraftStore
    public private(set) var cursors: SyncCursors?
    public private(set) var runs: [Components.Schemas.RunSnapshot] = [] {
        didSet { if runs != oldValue { listInputsVersion &+= 1 } }
    }
    public private(set) var schedules: [Components.Schemas.ScheduleSnapshot] = []
    public private(set) var unattendedOperation: Components.Schemas.UnattendedOperationSnapshot? {
        didSet { if unattendedOperation != oldValue { updateDrainProgress = nil } }
    }
    public private(set) var updateDrainProgress: UpdateDrainProgress?
    @ObservationIgnored private(set) var updateDrainRead: Task<Void, Never>?
    public private(set) var agentCatalog: Components.Schemas.AgentCatalog?
    public private(set) var configuredProjects: [Components.Schemas.ConfiguredProject]? {
        didSet { if configuredProjects != oldValue { listInputsVersion &+= 1 } }
    }
    public private(set) var routingPolicy: Components.Schemas.RoutingPolicySnapshot?
    public private(set) var workflowPolicy: Components.Schemas.WorkflowPolicySnapshot?
    public private(set) var usagePools: [Components.Schemas.UsagePoolSnapshot] = []
    public private(set) var timelinesByRunID: [String: Components.Schemas.RunTimeline] = [:]
    public private(set) var timelineLoadStates: [String: TimelineLoadState] = [:]
    public private(set) var tasks: [Components.Schemas.TaskSnapshot] = [] {
        didSet { if tasks != oldValue { listInputsVersion &+= 1 } }
    }
    public private(set) var taskTimelinesByTaskID: [String: Components.Schemas.TaskTimeline] = [:] {
        didSet { if taskTimelinesByTaskID != oldValue { listInputsVersion &+= 1 } }
    }
    @ObservationIgnored package private(set) var rowHistoryLoad: Task<Void, Never>?
    public private(set) var taskTimelineLoadStates: [String: TimelineLoadState] = [:]
    public private(set) var answeredRunTimelineIDs: Set<String> = []
    public private(set) var answeredTaskTimelineIDs: Set<String> = []
    public private(set) var lastUpdatedAt: Date?
    public private(set) var lastAttemptAt: Date?
    public internal(set) var daemonFeatures: Set<Components.Schemas.DaemonFeature> = []
    var appCompatibilityLevel = APIContract.compatibilityLevel

    let cache: CacheStore
    private let submissionAttachments: any SubmissionAttachmentStore
    private var syncGeneration = 0
    package private(set) var cacheGeneration = 0
    package private(set) var cacheDiscardGeneration = 0
    package private(set) var taskTimelineRetries: [String: Int] = [:]
    package private(set) var runTimelineRetries: [String: Int] = [:]
    private(set) var listInputsVersion = 0
    @ObservationIgnored var unifiedListCache: (key: UnifiedListKey, list: UnifiedList)?
    private var syncEpochGeneration = 0
    private var runListGeneration = 0
    private var adoptedSnapshotCount = 0
    private var timelineGenerations: [String: Int] = [:]
    private var taskTimelineGenerations: [String: Int] = [:]
    private func runTimelineMarker(_ runID: String) -> TimelineMarker {
        if let snapshot = runs.first(where: { $0.run.id == runID }) {
            return TimelineMarker(snapshot)
        }
        return .unlisted(adoption: cacheGeneration)
    }

    private func taskTimelineMarker(_ taskID: String) -> TimelineMarker {
        if let snapshot = tasks.first(where: { $0.task.id == taskID }) {
            return TimelineMarker(snapshot)
        }
        return .unlisted(adoption: cacheGeneration)
    }

    private struct TaskHistoryKey: Equatable {
        let taskID: String
        let marker: TimelineMarker
        let epoch: String?
        let discardGeneration: Int
    }
    private struct TaskHistoryRequest {
        let key: TaskHistoryKey
        let token: UUID
        let operation: Task<Void, Never>
    }
    private var taskHistoryRequests: [String: TaskHistoryRequest] = [:]

    private func taskHistoryKey(_ taskID: String) -> TaskHistoryKey {
        .init(
            taskID: taskID, marker: taskTimelineMarker(taskID),
            epoch: cursors?.syncEpoch, discardGeneration: cacheDiscardGeneration)
    }
    private struct RunReviewKey: Equatable {
        let runID: String
        let marker: TimelineMarker
        let epoch: String
        let discardGeneration: Int
    }
    private struct TaskReviewRequest {
        let key: RunReviewKey
        let token: UUID
        let operation: Task<Void, Never>
    }
    private var taskReviewRequests: [String: TaskReviewRequest] = [:]

    private static let taskReviewFetchLimit = 4
    private static let rowHistoryFetchLimit = 4
    private var refusedRowHistories: [TaskHistoryKey] = []

    package struct TaskReviewRequestKey: Hashable, Sendable {
        package struct RunEntry: Hashable, Sendable {
            let runID: String
            let marker: TimelineMarker
            let retry: Int?
        }

        let taskID: String
        let taskMarker: TimelineMarker
        let epoch: String
        let discardGeneration: Int
        let runs: [RunEntry]

        package var runIDs: [String] { runs.map(\.runID) }
    }

    package func taskReviewRequestKey(for taskID: String) -> TaskReviewRequestKey? {
        guard let history = taskTimelinesByTaskID[taskID], let cursors else { return nil }
        let currentRunID = tasks.first { $0.task.id == taskID }?.task.current_position?.value1.run_id
        var seen = Set<String>()
        let selected = history.sections.flatMap(\.runs).filter {
            ($0.role == nil || $0.role?.value1 == .implementation || $0.run_id == currentRunID)
                && seen.insert($0.run_id).inserted
        }.map {
            TaskReviewRequestKey.RunEntry(
                runID: $0.run_id, marker: runTimelineMarker($0.run_id), retry: runTimelineRetries[$0.run_id])
        }
        return .init(
            taskID: taskID, taskMarker: taskTimelineMarker(taskID),
            epoch: cursors.syncEpoch, discardGeneration: cacheDiscardGeneration, runs: selected)
    }

    package func refreshTaskReviews(for taskID: String) async {
        guard let key = taskReviewRequestKey(for: taskID) else { return }
        await withTaskGroup(of: Void.self) { group in
            for (index, entry) in key.runs.enumerated() {
                if index >= Self.taskReviewFetchLimit {
                    _ = await group.next()
                }
                guard !Task.isCancelled,
                    key == taskReviewRequestKey(for: taskID)
                else { break }
                let runKey = RunReviewKey(
                    runID: entry.runID, marker: entry.marker,
                    epoch: key.epoch, discardGeneration: key.discardGeneration)
                group.addTask {
                    await self.refreshTaskReview(for: entry.runID, runKey: runKey, key: key, taskID: taskID)
                }
            }
        }
    }

    private func refreshTaskReview(
        for runID: String, runKey: RunReviewKey, key: TaskReviewRequestKey, taskID: String
    ) async {
        guard !Task.isCancelled,
            key == taskReviewRequestKey(for: taskID)
        else { return }
        while let existing = taskReviewRequests[runID], existing.key == runKey {
            await existing.operation.value
            guard !Task.isCancelled,
                key == taskReviewRequestKey(for: taskID)
            else { return }
            if timelineLoadStates[runID] == .loaded { return }
            if taskReviewRequests[runID]?.token == existing.token {
                taskReviewRequests[runID] = nil
            }
        }
        let operation = Task { await refreshTimeline(for: runID) }
        let token = UUID()
        taskReviewRequests[runID] = .init(key: runKey, token: token, operation: operation)
        await withTaskCancellationHandler {
            await operation.value
        } onCancel: {
            operation.cancel()
        }
        if taskReviewRequests[runID]?.token == token,
            timelineLoadStates[runID] != .loaded
                || runKey.discardGeneration != cacheDiscardGeneration
                || runKey.marker != runTimelineMarker(runID)
        {
            taskReviewRequests[runID] = nil
        }
    }
    private var heartbeatTask: Task<Void, Never>?
    private var heartbeatToken: UUID?
    private var refreshTask: Task<Bool, Never>?
    private var refreshToken: UUID?
    private var stopReachability: (() -> Void)?
    private var lastReachabilitySatisfied: Bool?

    public init(
        client: any APIProtocol,
        device: DeviceIdentity = .mock,
        cache: CacheStore,
        submissionDaemonID: String = "mock",
        promptHistory: TaskPromptHistory? = nil,
        newTaskDraft: NewTaskDraftStore? = nil,
        submissionAttachments: any SubmissionAttachmentStore = InMemorySubmissionAttachmentStore(),
        now: @escaping () -> Date = { .now },
    ) {
        store = InboxStore(client: client, device: device)
        self.cache = cache
        self.submissionAttachments = submissionAttachments
        self.submissionDaemonID = submissionDaemonID
        self.now = now
        self.promptHistory =
            promptHistory ?? TaskPromptHistory(deploymentID: submissionDaemonID, deviceID: device.deviceID)
        self.newTaskDraft =
            newTaskDraft ?? NewTaskDraftStore(deploymentID: submissionDaemonID, deviceID: device.deviceID)
        if let cached = cache.load() {
            if cached.automationDaemonID?.utf8.elementsEqual(submissionDaemonID.utf8) == true {
                automationCommands = AutomationsModel.restored(cached.automationCommands ?? [], device: device)
            }
            if cached.stopDaemonID == submissionDaemonID {
                pendingTaskStops = (cached.pendingTaskStops ?? [:]).filter { id, entry in
                    entry.isValid(commandID: id, deviceID: device.deviceID)
                }
            }
            if cached.completionDaemonID == submissionDaemonID {
                pendingTaskCompletions = (cached.pendingTaskCompletions ?? [:]).filter { id, entry in
                    entry.isValid(commandID: id, deviceID: device.deviceID)
                }
            }
            if cached.deletionDaemonID == submissionDaemonID {
                pendingTaskDeletions = (cached.pendingTaskDeletions ?? [:]).filter { id, entry in
                    entry.isValid(commandID: id, deviceID: device.deviceID)
                }
            }
            if cached.routingDaemonID == submissionDaemonID,
                let entry = cached.pendingRoutingPolicyChange,
                entry.isValid(deviceID: device.deviceID)
            {
                pendingRoutingPolicyChange = entry
            }
            if cached.workflowDaemonID == submissionDaemonID,
                let entry = cached.pendingWorkflowPolicyChange,
                entry.isValid(deviceID: device.deviceID)
            {
                pendingWorkflowPolicyChange = entry
            }
            if cached.usageDaemonID == submissionDaemonID, let entry = cached.pendingUsageCommand,
                entry.isValid(deviceID: device.deviceID)
            {
                pendingUsageCommand = entry
            }
            if cached.moveDaemonID == submissionDaemonID, let entry = cached.pendingParkedTaskMove,
                entry.isValid(deviceID: device.deviceID)
            {
                pendingParkedTaskMove = entry
            }
            if cached.lineChangeDaemonID == submissionDaemonID, let entry = cached.pendingTaskLineChange,
                entry.isValid(deviceID: device.deviceID)
            {
                pendingTaskLineChange = entry
            }
            if cached.submissionDaemonID == submissionDaemonID {
                pendingTaskSubmissions = (cached.pendingTaskSubmissions ?? [:]).filter { id, command in
                    guard case .submit_task(let payload) = command.payload else { return false }
                    return id == command.command_id && !id.isEmpty && command.device_id == device.deviceID
                        && !payload.project_id.isEmpty && !payload.source.isEmpty
                        && command.expected_entity_version == nil && command.expected_bindings == nil
                }
            }
            if let cursors = cached.cursors,
                (try? ConversationContractValidation.validate(
                    cached.conversations,
                    maximumRevision: cursors.highestObservedServerRevision)) != nil
            {
                self.cursors = cursors
                store.replaceAll(with: cached.attentionItems)
                store.replaceAllConversations(with: cached.conversations)
                runs = cached.runs
                schedules = cached.schedules
                unattendedOperation = cached.unattendedOperation
                agentCatalog = cached.agentCatalog
                configuredProjects = cached.configuredProjects
                routingPolicy = cached.routingPolicy
                workflowPolicy = cached.workflowPolicy
                usagePools = cached.usagePools
                timelinesByRunID = cached.runTimelines.reduce(into: [:]) { timelines, timeline in
                    timelines[timeline.run_id] = timeline
                }
                tasks = cached.tasks
                taskTimelinesByTaskID = cached.taskTimelines.reduce(into: [:]) { timelines, timeline in
                    timelines[timeline.task_id] = timeline
                }
            }
            if let pending = cached.pendingCommands {
                store.restorePendingCommands(pending)
            }
            store.restoreComprehension(
                queue: cached.comprehensionQueue ?? [],
                sequence: cached.comprehensionSequence ?? 0,
                fingerprint: cached.registeredCapabilityFingerprint,
                owningDeviceID: cached.comprehensionDeviceID)
            releaseSubmissionAttachments(submissionAttachments.storedDigests())
        }
        store.revisionObserver = { [weak self] revision in
            self?.observe(revision: revision)
        }
        store.syncCursorsProvider = { [weak self] in self?.cursors }
        store.taskProjectsProvider = { [weak self] in
            guard let self else { return [] }
            return self.tasks.map(\.task.project_id) + (self.configuredProjects?.map(\.project_id) ?? [])
                + self.automations.projects
        }
        store.snapshotObserver = { [weak self] revision in
            self?.observe(snapshotRevision: revision)
        }
        store.pendingCommandsObserver = { [weak self] in
            self?.persist() ?? false
        }
        store.pendingCommandAttachments = .init(
            save: { [weak self] in self?.saveSubmissionAttachments($0) ?? false },
            load: { [weak self] in self?.submissionAttachments.load(digest: $0) },
            release: { [weak self] in self?.releaseSubmissionAttachments($0) })
        store.comprehensionObserver = { [weak self] in self?.persistSnapshot() }
    }

    private func postRoundHousekeeping() async {
        let actions = ClientCapability.presentableActions
        let fingerprint = ClientCapability.fingerprint(of: actions)
        if store.registeredCapabilityFingerprint != fingerprint {
            do {
                _ = try await store.client.registerCapabilityContract(
                    path: .init(device_id: store.device.deviceID),
                    body: .json(.init(actions: actions))
                ).ok
                store.registeredCapabilityFingerprint = fingerprint
                persistSnapshot()
            } catch {
            }
        }
        await store.drainComprehensionEvents()
    }

    public func bootstrap() async {
        syncGeneration += 1
        let generation = syncGeneration
        do {
            let output = try await FreesideSignposts.sync.asyncInterval("bootstrap.fetch") {
                try await store.client.getSyncBootstrap()
            }
            guard generation == syncGeneration else { return }
            switch output {
            case .ok(let ok):
                let snapshot = try ok.body.json
                try FreesideSignposts.sync.interval("bootstrap.validate") {
                    try ConversationContractValidation.validate(
                        snapshot.conversations, maximumRevision: snapshot.revision)
                }
                let adopted = FreesideSignposts.sync.interval("bootstrap.adopt") {
                    adopt(snapshot)
                }
                if adopted {
                    refusedRowHistories = []
                    loadRowHistories()
                    await postRoundHousekeeping()
                } else {
                    await bootstrap()
                }
            case .forbidden:
                automations.discard()
                let diagnosed = failureFreshness(status: 403)
                guard generation == syncGeneration else { return }
                publish(diagnosed)
            case .undocumented(let statusCode, _):
                let diagnosed = failureFreshness(status: statusCode)
                guard generation == syncGeneration else { return }
                publish(diagnosed)
            }
        } catch {
            guard generation == syncGeneration else { return }
            let diagnosed: InboxStore.Freshness =
                error is ConversationContractValidation.InvalidConversation
                ? .syncFailing : freshnessForReadError(error)
            guard generation == syncGeneration else { return }
            publish(diagnosed)
        }
    }

    public func heartbeat() async {
        await heartbeat(announced: nil)
    }

    private func heartbeat(announced: Components.Schemas.ServerRevision?) async {
        if let heartbeatTask {
            await heartbeatTask.value
            return
        }

        let token = UUID()
        let task = Task { @MainActor [weak self] in
            guard let self else { return }
            await performHeartbeat(announced: announced)
        }
        heartbeatToken = token
        heartbeatTask = task
        await task.value
        if heartbeatToken == token {
            heartbeatTask = nil
            heartbeatToken = nil
        }
    }

    private func performHeartbeat(announced: Components.Schemas.ServerRevision? = nil) async {
        let signpost = FreesideSignposts.sync.begin("heartbeat")
        defer { FreesideSignposts.sync.end("heartbeat", signpost) }
        syncGeneration += 1
        let generation = syncGeneration
        if let announced {
            await applyHeartbeat(announced)
            return
        }
        do {
            let output = try await store.client.getSyncRevision()
            guard generation == syncGeneration else { return }
            switch output {
            case .ok(let ok):
                let server = try ok.body.json
                await applyHeartbeat(server)
            case .badRequest:
                let diagnosed = failureFreshness(status: 400)
                guard generation == syncGeneration else { return }
                publish(diagnosed)
            case .forbidden:
                automations.discard()
                let diagnosed = failureFreshness(status: 403)
                guard generation == syncGeneration else { return }
                publish(diagnosed)
            case .undocumented(let statusCode, _):
                let diagnosed = failureFreshness(status: statusCode)
                guard generation == syncGeneration else { return }
                publish(diagnosed)
            }
        } catch {
            guard generation == syncGeneration else { return }
            let diagnosed = freshnessForReadError(error)
            guard generation == syncGeneration else { return }
            publish(diagnosed)
        }
    }

    private func applyHeartbeat(_ server: Components.Schemas.ServerRevision) async {
        guard let cursors else {
            await bootstrap()
            return
        }
        if server.sync_epoch != cursors.syncEpoch {
            discardCache()
            await bootstrap()
        } else {
            observe(revision: server.revision)
            guard let current = self.cursors else {
                await bootstrap()
                return
            }
            if current.highestObservedServerRevision > current.lastFullSnapshotRevision {
                await bootstrap()
            } else if server.unattended_operation != unattendedOperation {
                await bootstrap()
            } else if server.lineup_revision?.value1 != agentCatalog?.lineup_revision?.value1 {
                await bootstrap()
            } else if let serverProjects = server.projects, serverProjects != configuredProjects {
                await bootstrap()
            } else {
                publish(.fresh)
                lastUpdatedAt = now()
                loadRowHistories()
                settleTaskStops()
                settleTaskCompletions()
                settleTaskDeletions()
                settleRoutingPolicyChange()
                settleWorkflowPolicyChange()
                settleUsageCommand()
                settleParkedTaskMove()
                settleTaskLineChange()
                refreshUpdateDrainProgress()
            }
        }
    }

    private func refreshUpdateDrainProgress() {
        if let unanswered = updateDrainRead {
            unanswered.cancel()
            updateDrainRead = nil
            updateDrainProgress = nil
        }
        guard let drain = unattendedOperation?.stops.first(where: { $0.kind == .update_drain }) else { return }
        let round = syncGeneration
        updateDrainRead = Task { [weak self, client = store.client] in
            let readiness = try? await client.getRestartReadiness().ok.body.json
            guard !Task.isCancelled, let self else { return }
            updateDrainRead = nil
            let isLatestRound = round == syncGeneration
            updateDrainProgress =
                isLatestRound ? readiness.flatMap { UpdateDrainProgress($0, matching: drain) } : nil
        }
    }

    public func heartbeatLoop(
        every interval: Duration, waitLimit: Duration = .seconds(35), changeFloor: Duration = .seconds(1),
        clock: some Clock<Duration> = ContinuousClock()
    ) async {
        var announced: Components.Schemas.ServerRevision?
        while !Task.isCancelled {
            let pending = announced
            announced = nil
            await periodicRefresh(announced: pending)
            if store.freshness == .fresh, let cursors {
                announced = await awaitRevisionChange(
                    after: cursors.highestObservedServerRevision, epoch: cursors.syncEpoch,
                    limit: waitLimit, changeFloor: changeFloor, unchangedFloor: interval, clock: clock)
            } else {
                try? await clock.sleep(for: interval)
            }
        }
    }

    private func awaitRevisionChange(
        after: Int64, epoch: String, limit: Duration, changeFloor: Duration, unchangedFloor: Duration,
        clock: some Clock<Duration>
    ) async -> Components.Schemas.ServerRevision? {
        let start = clock.now
        let client = store.client
        let announced: Components.Schemas.ServerRevision? = await withTaskGroup(
            of: Components.Schemas.ServerRevision?.self
        ) { group in
            group.addTask {
                guard let output = try? await client.getSyncRevision(query: .init(after: after)),
                    case .ok(let ok) = output, let server = try? ok.body.json,
                    server.revision != after || server.sync_epoch != epoch
                else { return nil }
                return server
            }
            group.addTask {
                try? await clock.sleep(for: limit)
                return nil
            }
            let first = await group.next() ?? nil
            group.cancelAll()
            return first
        }
        try? await Task.sleep(until: start.advanced(by: announced != nil ? changeFloor : unchangedFloor), clock: clock)
        return announced
    }

    func periodicRefresh(announced: Components.Schemas.ServerRevision? = nil) async {
        await refresh(announced: announced)
    }

    public func refresh() async {
        await refresh(announced: nil)
    }

    private func refresh(announced: Components.Schemas.ServerRevision?) async {
        if let refreshTask {
            _ = await refreshTask.value
            return
        }
        await startRefreshRound(announced: announced)
    }

    @discardableResult
    public func refreshAfterCommit() async -> Bool {
        let entryToken = refreshToken
        if let refreshTask {
            _ = await refreshTask.value
        }
        if let refreshTask, refreshToken != entryToken {
            return await refreshTask.value
        }
        return await startRefreshRound(announced: nil)
    }

    @discardableResult
    private func startRefreshRound(announced: Components.Schemas.ServerRevision?) async -> Bool {
        let token = UUID()
        let task = Task { @MainActor [weak self] in
            guard let self else { return false }
            defer { self.lastAttemptAt = self.now() }
            let health = await Self.readHealth(store.client)
            if let health {
                if let incompatibility = DaemonIncompatibility.verdict(for: health, appLevel: appCompatibilityLevel) {
                    automations.discard()
                    store.freshness = .incompatible(incompatibility)
                    return false
                }
                if case .incompatible = store.freshness { store.freshness = .unvalidated }
                daemonFeatures = Set(health.features ?? [])
                if !automations.served { automations.discard() }
            } else if case .incompatible = store.freshness {
                return false
            }
            await readSyncState(announced: health != nil ? announced : nil)
            if health != nil, store.freshness == .unreachable {
                await readSyncState(announced: nil)
            }
            automations.refreshIfVisible()
            return store.freshness == .fresh
        }
        refreshToken = token
        refreshTask = task
        let endedFresh = await task.value
        if refreshToken == token {
            refreshTask = nil
            refreshToken = nil
        }
        return endedFresh
    }

    private func readSyncState(announced: Components.Schemas.ServerRevision?) async {
        let adoptionsBeforeHeartbeat = adoptedSnapshotCount
        await heartbeat(announced: announced)
        let observedBeforeRuns = cursors?.highestObservedServerRevision
        let heartbeatEndedFresh =
            store.freshness == .fresh
            && cursors.map { $0.highestObservedServerRevision == $0.lastFullSnapshotRevision } == true
        if adoptedSnapshotCount == adoptionsBeforeHeartbeat, !heartbeatEndedFresh {
            await refreshRuns()
        }
        if let cursors,
            cursors.highestObservedServerRevision > cursors.lastFullSnapshotRevision,
            store.freshness == .unvalidated
                || cursors.highestObservedServerRevision != observedBeforeRuns
        {
            await heartbeat(announced: nil)
        }
    }

    public func automaticRefresh() async {
        await refresh()
    }

    public func isStale(at now: Date = .now) -> Bool {
        guard let lastUpdatedAt else { return true }
        return now.timeIntervalSince(lastUpdatedAt) >= Self.stalenessThreshold
    }

    package func startReachabilityMonitoring(
        source: (@escaping @Sendable (Bool) -> Void) -> () -> Void
    ) {
        guard stopReachability == nil else { return }
        stopReachability = source { [weak self] isSatisfied in
            Task { @MainActor [weak self] in
                self?.observeReachability(isSatisfied)
            }
        }
    }

    public func stopReachabilityMonitoring() {
        stopReachability?()
        stopReachability = nil
        lastReachabilitySatisfied = nil
    }

    func observeReachability(_ isSatisfied: Bool) {
        defer { lastReachabilitySatisfied = isSatisfied }
        guard lastReachabilitySatisfied == false, isSatisfied else { return }
        Task { await automaticRefresh() }
    }

    public func observe(revision: Int64) {
        guard advanceObservedRevision(to: revision) else { return }
        persistSnapshot()
    }

    private func observe(snapshotRevision revision: Int64) {
        guard cursors != nil else { return }
        _ = advanceObservedRevision(to: revision)
        persistSnapshot()
    }

    @discardableResult
    private func advanceObservedRevision(to revision: Int64) -> Bool {
        guard var cursors, revision > cursors.highestObservedServerRevision else { return false }
        cursors.highestObservedServerRevision = revision
        self.cursors = cursors
        if revision > cursors.lastFullSnapshotRevision, !store.freshness.isFailing {
            store.freshness = .unvalidated
        }
        return true
    }

    public func refreshRuns() async {
        runListGeneration += 1
        let requestGeneration = runListGeneration
        let requestCacheGeneration = cacheGeneration
        do {
            let output = try await store.client.listRuns()
            guard requestGeneration == runListGeneration,
                requestCacheGeneration == cacheGeneration
            else {
                return
            }
            switch output {
            case .ok(let ok):
                let snapshots = try ok.body.json
                runs = snapshots
                if let revision = snapshots.map(\.as_of_revision).max() {
                    observe(revision: revision)
                } else {
                    await performHeartbeat()
                }
                persistSnapshot()
            case .forbidden:
                let diagnosed = failureFreshness(status: 403)
                guard requestGeneration == runListGeneration,
                    requestCacheGeneration == cacheGeneration
                else { return }
                publish(diagnosed)
            case .undocumented(let statusCode, _):
                let diagnosed = failureFreshness(status: statusCode)
                guard requestGeneration == runListGeneration,
                    requestCacheGeneration == cacheGeneration
                else { return }
                publish(diagnosed)
            }
        } catch {
            guard requestGeneration == runListGeneration,
                requestCacheGeneration == cacheGeneration
            else { return }
            if error is CancellationError || Task.isCancelled { return }
            let diagnosed = freshnessForReadError(error)
            guard requestGeneration == runListGeneration,
                requestCacheGeneration == cacheGeneration
            else { return }
            publish(diagnosed)
        }
    }

    enum ReviewEvidenceReadError: Error { case unavailable, bindingMismatch }

    public func reviewEvidence(
        for runID: String, round: Components.Schemas.RunReviewRound
    ) async throws -> Components.Schemas.ReviewEvidence {
        let generation = cacheGeneration
        let output = try await store.client.getReviewEvidence(path: .init(run_id: runID, round: round.round))
        try Task.checkCancellation()
        guard generation == cacheGeneration else { throw CancellationError() }
        switch output {
        case .ok(let ok):
            let evidence = try ok.body.json
            guard evidence.run_id == runID, evidence.round == round.round,
                evidence.invocation_id == round.invocation_id,
                evidence.source_head_sha == round.head_sha,
                evidence.source == round.source, !evidence.publish_eligible
            else { throw ReviewEvidenceReadError.bindingMismatch }
            return evidence
        case .notFound, .forbidden, .undocumented:
            throw ReviewEvidenceReadError.unavailable
        }
    }

    public enum InvocationTranscriptReadError: Error {
        case unavailable
        case failed
        case bindingMismatch
        case offsetRefused
    }

    public func invocationTranscript(
        runID: String, invocationID: String, after: Int64 = 0
    ) async throws -> Components.Schemas.InvocationTranscript {
        let epochGeneration = syncEpochGeneration
        let output = try await store.client.getInvocationTranscript(
            path: .init(run_id: runID, invocation_id: invocationID),
            query: .init(after: after == 0 ? nil : after, omit_prompt: after > 0 ? true : nil))
        try Task.checkCancellation()
        guard epochGeneration == syncEpochGeneration else { throw CancellationError() }
        switch output {
        case .ok(let ok):
            let transcript = try ok.body.json
            guard transcript.run_id == runID, transcript.invocation_id == invocationID else {
                throw InvocationTranscriptReadError.bindingMismatch
            }
            if let claim = transcript.transcript?.value1 {
                let producer: String
                switch claim.provenance {
                case .head_bound(let provenance): producer = provenance.producer_invocation_id
                case .head_independent(let provenance): producer = provenance.producer_invocation_id
                }
                guard producer == invocationID, claim.label == AgentClaimLabels.agentTranscript else {
                    throw InvocationTranscriptReadError.bindingMismatch
                }
            }
            guard Self.liveRangeContinues(transcript, after: after) else {
                throw InvocationTranscriptReadError.bindingMismatch
            }
            return transcript
        case .badRequest:
            throw InvocationTranscriptReadError.offsetRefused
        case .notFound:
            throw InvocationTranscriptReadError.unavailable
        case .forbidden, .undocumented:
            throw InvocationTranscriptReadError.failed
        }
    }

    static func liveRangeContinues(_ transcript: Components.Schemas.InvocationTranscript, after: Int64) -> Bool {
        guard transcript.availability == .live else { return transcript.live == nil }
        guard let live = transcript.live?.value1 else { return false }
        return live.start <= live.end && (live.start == after || (live.start > after && live.omitted_before))
    }

    public func refreshTimeline(for runID: String) async {
        await refreshComputedTimeline(
            id: runID,
            generations: \.timelineGenerations,
            loadStates: \.timelineLoadStates,
            answered: \.answeredRunTimelineIDs,
            marker: { runTimelineMarker(runID) },
            read: {
                switch try await store.client.getRunTimeline(path: .init(run_id: runID)) {
                case .ok(let ok): .ok(try ok.body.json)
                case .notFound: .notFound
                case .forbidden: .undocumented(status: 403)
                case .undocumented(let statusCode, _): .undocumented(status: statusCode)
                }
            },
            binds: { $0.run_id == runID },
            adopt: { timelinesByRunID[runID] = $0 },
            drop: { timelinesByRunID[runID] = nil },
            revision: \.as_of_revision,
            onFailure: showReadFailure)
    }

    public func pollTimeline(for runID: String) async {
        let generation = timelineGenerations[runID]
        let requestCacheGeneration = cacheGeneration
        guard let output = try? await store.client.getRunTimeline(path: .init(run_id: runID)),
            !Task.isCancelled,
            timelineGenerations[runID] == generation, requestCacheGeneration == cacheGeneration
        else { return }
        if case .notFound = output, timelineLoadStates[runID] != .unavailable {
            await settleMissingTimeline(
                id: runID, generations: \.timelineGenerations, loadStates: \.timelineLoadStates,
                answered: \.answeredRunTimelineIDs, drop: { timelinesByRunID[runID] = nil })
            return
        }
        guard case .ok(let ok) = output, let timeline = try? ok.body.json,
            timeline.run_id == runID,
            timeline.as_of_revision >= timelinesByRunID[runID]?.as_of_revision ?? .min
        else { return }
        timelinesByRunID[runID] = timeline
        observe(revision: timeline.as_of_revision)
    }

    public func refreshTaskTimeline(for taskID: String) async {
        await refreshTaskTimeline(for: taskID, onFailure: showReadFailure)
    }

    private func refreshTaskTimeline(
        for taskID: String, onFailure: @escaping (InboxStore.Freshness) async -> Void
    ) async {
        let key = taskHistoryKey(taskID)
        while let existing = taskHistoryRequests[taskID], existing.key == key {
            await existing.operation.value
            guard !Task.isCancelled, key == taskHistoryKey(taskID) else { return }
            if taskTimelineLoadStates[taskID] == .loaded { return }
            if taskHistoryRequests[taskID]?.token == existing.token { taskHistoryRequests[taskID] = nil }
        }
        guard !Task.isCancelled else { return }
        let token = UUID()
        let operation = Task { await loadTaskTimeline(for: taskID, onFailure: onFailure) }
        taskHistoryRequests[taskID] = .init(key: key, token: token, operation: operation)
        await withTaskCancellationHandler {
            await operation.value
        } onCancel: {
            operation.cancel()
        }
        if taskHistoryRequests[taskID]?.token == token,
            taskTimelineLoadStates[taskID] != .loaded || key != taskHistoryKey(taskID)
        {
            taskHistoryRequests[taskID] = nil
        }
    }

    private func loadRowHistories() {
        guard rowHistoryLoad == nil else { return }
        rowHistoryLoad = Task { [weak self] in await self?.loadWantedRowHistories() }
    }

    private func loadWantedRowHistories() async {
        defer { rowHistoryLoad = nil }
        var attempted: [TaskHistoryKey] = []
        var isReachable = true
        while isReachable {
            let evidence = RowTimeEvidence(
                items: (store.openSnapshots + store.closedSnapshots).map(\.item), runs: runs,
                timelines: taskTimelinesByTaskID)
            let wanted = TaskDisplay.sortedTasks(tasks).map(\.task).filter(evidence.needsHistory)
                .sorted { TaskDisplay.isActive($0) && !TaskDisplay.isActive($1) }
                .map { taskHistoryKey($0.id) }
                .filter { !attempted.contains($0) && !refusedRowHistories.contains($0) }
            guard !wanted.isEmpty else { return }
            attempted += wanted
            isReachable = await withTaskGroup(of: Bool.self) { group in
                for (index, key) in wanted.enumerated() {
                    if index >= Self.rowHistoryFetchLimit, await group.next() == false { return false }
                    group.addTask { await self.readRowHistory(key) }
                }
                for await reached in group where !reached { return false }
                return true
            }
        }
    }

    private func readRowHistory(_ key: TaskHistoryKey) async -> Bool {
        guard key == taskHistoryKey(key.taskID) else { return true }
        var isReachable = true
        await refreshTaskTimeline(for: key.taskID) { diagnosed in
            if diagnosed == .unreachable {
                isReachable = false
            } else {
                self.refusedRowHistories.append(key)
            }
        }
        return isReachable
    }

    private func showReadFailure(_ diagnosed: InboxStore.Freshness) async {
        if diagnosed == .unreachable {
            await refresh()
        } else {
            publish(diagnosed)
        }
    }

    private func loadTaskTimeline(
        for taskID: String, onFailure: (InboxStore.Freshness) async -> Void
    ) async {
        await refreshComputedTimeline(
            id: taskID,
            generations: \.taskTimelineGenerations,
            loadStates: \.taskTimelineLoadStates,
            answered: \.answeredTaskTimelineIDs,
            marker: { taskTimelineMarker(taskID) },
            read: {
                switch try await store.client.getTaskTimeline(path: .init(task_id: taskID)) {
                case .ok(let ok): .ok(try ok.body.json)
                case .notFound: .notFound
                case .forbidden: .undocumented(status: 403)
                case .undocumented(let statusCode, _): .undocumented(status: statusCode)
                }
            },
            binds: { history in
                history.task_id == taskID
                    && tasks.first(where: { $0.task.id == taskID }).map {
                        $0.task.project_id == history.project_id
                    } != false
            },
            adopt: { taskTimelinesByTaskID[taskID] = $0 },
            drop: { taskTimelinesByTaskID[taskID] = nil },
            revision: \.as_of_revision,
            onFailure: onFailure)
    }

    private enum TimelineRead<Timeline> {
        case ok(Timeline)
        case notFound
        case undocumented(status: Int)
    }

    private func refreshComputedTimeline<Timeline>(
        id: String,
        generations: ReferenceWritableKeyPath<SyncCoordinator, [String: Int]>,
        loadStates: ReferenceWritableKeyPath<SyncCoordinator, [String: TimelineLoadState]>,
        answered: ReferenceWritableKeyPath<SyncCoordinator, Set<String>>,
        marker: () -> TimelineMarker,
        read: () async throws -> TimelineRead<Timeline>,
        binds: (Timeline) -> Bool,
        adopt: (Timeline) -> Void,
        drop: () -> Void,
        revision: KeyPath<Timeline, Int64>,
        onFailure: (InboxStore.Freshness) async -> Void
    ) async {
        let requestGeneration = (self[keyPath: generations][id] ?? 0) + 1
        self[keyPath: generations][id] = requestGeneration
        let requestMarker = marker()
        let requestDiscardGeneration = cacheDiscardGeneration
        func isCurrent() -> Bool {
            requestDiscardGeneration == cacheDiscardGeneration && marker() == requestMarker
        }
        self[keyPath: loadStates][id] = .loading
        func fail() {
            self[keyPath: loadStates][id] = .unavailable
            self[keyPath: answered].remove(id)
        }
        do {
            let output = try await read()
            try Task.checkCancellation()
            guard self[keyPath: generations][id] == requestGeneration else { return }
            guard isCurrent() else {
                self[keyPath: loadStates][id] = .idle
                return
            }
            switch output {
            case .ok(let timeline):
                guard binds(timeline) else {
                    fail()
                    await onFailure(.syncFailing)
                    return
                }
                adopt(timeline)
                self[keyPath: loadStates][id] = .loaded
                self[keyPath: answered].insert(id)
                observe(revision: timeline[keyPath: revision])
                persistSnapshot()
            case .notFound:
                await settleMissingTimeline(
                    id: id, generations: generations, loadStates: loadStates, answered: answered, drop: drop)
            case .undocumented(let statusCode):
                fail()
                let diagnosed = failureFreshness(status: statusCode)
                guard self[keyPath: generations][id] == requestGeneration, isCurrent() else { return }
                await onFailure(diagnosed)
            }
        } catch {
            guard self[keyPath: generations][id] == requestGeneration else { return }
            guard isCurrent() else {
                self[keyPath: loadStates][id] = .idle
                return
            }
            if error is CancellationError || Task.isCancelled {
                self[keyPath: loadStates][id] = .idle
                return
            }
            fail()
            let diagnosed = freshnessForReadError(error)
            guard self[keyPath: generations][id] == requestGeneration, isCurrent() else { return }
            await onFailure(diagnosed)
        }
    }

    private func settleMissingTimeline(
        id: String,
        generations: ReferenceWritableKeyPath<SyncCoordinator, [String: Int]>,
        loadStates: ReferenceWritableKeyPath<SyncCoordinator, [String: TimelineLoadState]>,
        answered: ReferenceWritableKeyPath<SyncCoordinator, Set<String>>,
        drop: () -> Void
    ) async {
        let generation = (self[keyPath: generations][id] ?? 0) + 1
        self[keyPath: generations][id] = generation
        drop()
        self[keyPath: answered].remove(id)
        self[keyPath: loadStates][id] = .loading
        persistSnapshot()
        await refreshAfterCommit()
        guard self[keyPath: generations][id] == generation, self[keyPath: loadStates][id] == .loading else { return }
        self[keyPath: loadStates][id] = .unavailable
    }

    private func adopt(_ snapshot: Components.Schemas.BootstrapSnapshot) -> Bool {
        if let cursors,
            cursors.syncEpoch == snapshot.sync_epoch,
            cursors.highestObservedServerRevision > snapshot.revision
        {
            if !store.freshness.isFailing { store.freshness = .unvalidated }
            return false
        }
        if let cursors, cursors.syncEpoch != snapshot.sync_epoch {
            discardCache()
        }
        cacheGeneration += 1
        adoptedSnapshotCount += 1
        configuredProjects = snapshot.projects
        tasks = snapshot.tasks
        store.replaceAll(with: snapshot.attention_items)
        store.replaceAllConversations(with: snapshot.conversations)
        runs = snapshot.runs
        schedules = snapshot.schedules
        unattendedOperation = snapshot.unattended_operation
        agentCatalog = snapshot.agent_catalog
        routingPolicy = snapshot.routing_policy?.value1
        workflowPolicy = snapshot.workflow_policy
        usagePools = snapshot.usage_pools
        usageRefreshes = usageRefreshes.filter { id, refresh in
            usagePools.contains { $0.pool.id == id && $0.pool.collector == refresh.collector }
        }
        if let id = pendingUsageCommand?.pool {
            let collector = usagePools.first { $0.pool.id == id }?.pool.collector
            usageRetries = usageRetries.filter { $0.value.collector == collector }
        }
        let listedRunIDs = Set(snapshot.runs.map(\.run.id))
        timelinesByRunID = timelinesByRunID.filter { listedRunIDs.contains($0.key) }
        timelineLoadStates = timelineLoadStates.filter { listedRunIDs.contains($0.key) }
        var nextRunRetries = runTimelineRetries.filter { listedRunIDs.contains($0.key) }
        for id in listedRunIDs where timelineLoadStates[id] == .unavailable {
            nextRunRetries[id] = cacheGeneration
        }
        if nextRunRetries != runTimelineRetries {
            runTimelineRetries = nextRunRetries
        }
        answeredRunTimelineIDs = answeredRunTimelineIDs.intersection(listedRunIDs)
        taskReviewRequests = taskReviewRequests.filter { listedRunIDs.contains($0.key) }
        let listedTaskIDs = Set(snapshot.tasks.map(\.task.id))
        taskTimelinesByTaskID = taskTimelinesByTaskID.filter { listedTaskIDs.contains($0.key) }
        taskTimelineLoadStates = taskTimelineLoadStates.filter { listedTaskIDs.contains($0.key) }
        var nextTaskRetries = taskTimelineRetries.filter { listedTaskIDs.contains($0.key) }
        for id in listedTaskIDs where taskTimelineLoadStates[id] == .unavailable {
            nextTaskRetries[id] = cacheGeneration
        }
        if nextTaskRetries != taskTimelineRetries {
            taskTimelineRetries = nextTaskRetries
        }
        answeredTaskTimelineIDs = answeredTaskTimelineIDs.intersection(listedTaskIDs)
        taskHistoryRequests = taskHistoryRequests.filter { listedTaskIDs.contains($0.key) }
        cursors = SyncCursors(
            syncEpoch: snapshot.sync_epoch,
            lastFullSnapshotRevision: snapshot.revision,
            highestObservedServerRevision: max(
                cursors?.highestObservedServerRevision ?? 0, snapshot.revision)
        )
        publish(.fresh)
        lastUpdatedAt = now()
        settleTaskStops()
        settleTaskCompletions()
        settleTaskDeletions()
        settleRoutingPolicyChange()
        settleWorkflowPolicyChange()
        settleUsageCommand()
        settleParkedTaskMove()
        settleTaskLineChange()
        refreshUpdateDrainProgress()
        persistSnapshot()
        return true
    }

    private func failureFreshness(status: Int) -> InboxStore.Freshness {
        status == 401 ? .unauthenticated : .syncFailing
    }

    private func publish(_ freshness: InboxStore.Freshness) {
        if freshness == .unauthenticated { automations.discard() }
        if freshness != store.freshness { updateDrainProgress = nil }
        store.publish(freshness)
    }

    private nonisolated static func readHealth(_ client: any APIProtocol) async -> Components.Schemas.HealthStatus? {
        await withTaskGroup(of: Components.Schemas.HealthStatus?.self) { group in
            group.addTask {
                guard let output = try? await client.getHealth(), case .ok(let ok) = output else { return nil }
                return try? ok.body.json
            }
            group.addTask {
                try? await Task.sleep(for: .seconds(3))
                return nil
            }
            defer { group.cancelAll() }
            return await group.next() ?? nil
        }
    }

    private func freshnessForReadError(_ error: any Error) -> InboxStore.Freshness {
        (error as? ClientError)?.response != nil ? .syncFailing : .unreachable
    }

    private func discardCache() {
        cacheGeneration += 1
        cacheDiscardGeneration += 1
        syncEpochGeneration += 1
        store.discardSnapshots()
        runs = []
        schedules = []
        unattendedOperation = nil
        agentCatalog = nil
        configuredProjects = nil
        routingPolicy = nil
        workflowPolicy = nil
        usagePools = []
        usageRefreshes = [:]
        usageRetries = [:]
        timelinesByRunID = [:]
        timelineLoadStates = [:]
        runTimelineRetries = [:]
        answeredRunTimelineIDs = []
        taskReviewRequests = [:]
        tasks = []
        taskTimelinesByTaskID = [:]
        taskTimelineLoadStates = [:]
        taskTimelineRetries = [:]
        answeredTaskTimelineIDs = []
        taskHistoryRequests = [:]
        cursors = nil
        executionHosts.discard()
        automations.discard()
        automationCommands = []
        persist()
    }

    static func withoutLiveState(_ timeline: Components.Schemas.RunTimeline) -> Components.Schemas.RunTimeline {
        var cached = timeline
        cached.current_verification_step = nil
        return cached
    }

    private func cachedState() -> CachedState? {
        let pending = store.pendingCommandsByItemID
        let comprehensionQueue = store.comprehensionQueue
        let fingerprint = store.registeredCapabilityFingerprint
        guard
            cursors != nil || !pending.isEmpty || !pendingTaskSubmissions.isEmpty || !pendingTaskStops.isEmpty
                || !pendingTaskCompletions.isEmpty
                || !pendingTaskDeletions.isEmpty
                || pendingRoutingPolicyChange != nil || pendingWorkflowPolicyChange != nil
                || pendingUsageCommand != nil || !automationCommands.isEmpty
                || pendingParkedTaskMove != nil || pendingTaskLineChange != nil
                || !comprehensionQueue.isEmpty
                || fingerprint != nil
        else {
            return nil
        }
        return CachedState(
            cursors: cursors,
            attentionItems: cursors == nil ? [] : store.orderedSnapshots,
            conversations: cursors == nil ? [] : store.orderedConversations,
            runs: cursors == nil ? [] : runs,
            schedules: cursors == nil ? [] : schedules,
            unattendedOperation: cursors == nil ? nil : unattendedOperation,
            agentCatalog: cursors == nil ? nil : agentCatalog,
            configuredProjects: cursors == nil ? nil : configuredProjects,
            routingPolicy: cursors == nil ? nil : routingPolicy,
            workflowPolicy: cursors == nil ? nil : workflowPolicy,
            usagePools: cursors == nil ? [] : usagePools,
            runTimelines: cursors == nil
                ? []
                : timelinesByRunID.keys.sorted().compactMap { timelinesByRunID[$0] }
                    .map(Self.withoutLiveState),
            tasks: cursors == nil ? [] : tasks,
            taskTimelines: cursors == nil
                ? [] : taskTimelinesByTaskID.keys.sorted().compactMap { taskTimelinesByTaskID[$0] },
            pendingCommands: pending,
            pendingTaskSubmissions: pendingTaskSubmissions,
            submissionDaemonID: submissionDaemonID,
            pendingTaskStops: pendingTaskStops,
            stopDaemonID: submissionDaemonID,
            pendingTaskCompletions: pendingTaskCompletions,
            completionDaemonID: submissionDaemonID,
            pendingTaskDeletions: pendingTaskDeletions,
            deletionDaemonID: submissionDaemonID,
            pendingRoutingPolicyChange: pendingRoutingPolicyChange,
            routingDaemonID: submissionDaemonID,
            pendingWorkflowPolicyChange: pendingWorkflowPolicyChange,
            workflowDaemonID: submissionDaemonID,
            pendingUsageCommand: pendingUsageCommand,
            usageDaemonID: submissionDaemonID,
            automationCommands: automationCommands,
            automationDaemonID: submissionDaemonID,
            pendingParkedTaskMove: pendingParkedTaskMove,
            moveDaemonID: submissionDaemonID,
            pendingTaskLineChange: pendingTaskLineChange,
            lineChangeDaemonID: submissionDaemonID,
            comprehensionQueue: comprehensionQueue,
            comprehensionSequence: store.comprehensionSequence,
            registeredCapabilityFingerprint: fingerprint,
            comprehensionDeviceID: comprehensionQueue.isEmpty && fingerprint == nil
                ? nil : store.device.deviceID
        )
    }

    @discardableResult
    private func persist() -> Bool {
        guard let state = cachedState() else {
            cache.discard()
            return true
        }
        do {
            try cache.save(state)
            return true
        } catch {
            return false
        }
    }

    func saveAutomationCommands(_ commands: [Components.Schemas.ClientCommand]) -> Bool {
        let previous = automationCommands
        automationCommands = commands
        guard persist() else {
            automationCommands = previous
            return false
        }
        return true
    }

    private func persistSnapshot() {
        guard let state = cachedState() else {
            cache.discard()
            return
        }
        cache.saveSnapshot(state)
    }

    func retainTaskSubmission(
        _ command: Components.Schemas.ClientCommand, attachmentBytes: [String: Data] = [:]
    ) -> Bool {
        guard command.device_id == store.device.deviceID,
            case .submit_task = command.payload
        else { return false }
        let previous = pendingTaskSubmissions[command.command_id]
        guard previous == nil || previous == command,
            saveSubmissionAttachments(attachmentBytes)
        else { return false }
        pendingTaskSubmissions[command.command_id] = command
        guard persist() else {
            pendingTaskSubmissions[command.command_id] = previous
            releaseSubmissionAttachments(Set(attachmentBytes.keys))
            return false
        }
        return true
    }

    func finishTaskSubmission(_ commandID: String) {
        let finished = pendingTaskSubmissions.removeValue(forKey: commandID)
        guard persist() else { return }
        releaseSubmissionAttachments(finished?.attachmentDigests ?? [])
    }

    func submissionAttachmentBytes(digest: String) -> Data? {
        submissionAttachments.load(digest: digest)
    }

    private func saveSubmissionAttachments(_ bytesByDigest: [String: Data]) -> Bool {
        do {
            for (digest, bytes) in bytesByDigest {
                try submissionAttachments.save(digest: digest, bytes: bytes)
            }
            return true
        } catch {
            releaseSubmissionAttachments(Set(bytesByDigest.keys))
            return false
        }
    }

    private func releaseSubmissionAttachments(_ digests: Set<String>) {
        let commands = Array(pendingTaskSubmissions.values) + store.pendingCommandsByItemID.values.map(\.command)
        let named = commands.reduce(into: Set<String>()) { $0.formUnion($1.attachmentDigests) }
        for digest in digests.subtracting(named) {
            submissionAttachments.delete(digest: digest)
        }
    }

    func retainTaskStop(_ entry: PendingTaskStop) -> Bool {
        let id = entry.command.command_id
        guard entry.isValid(commandID: id, deviceID: store.device.deviceID),
            !pendingTaskStops.values.contains(where: { $0.taskID == entry.taskID && $0.command.command_id != id }),
            pendingTaskStops[id] == nil || pendingTaskStops[id]?.command == entry.command
        else { return false }
        let previous = pendingTaskStops[id]
        pendingTaskStops[id] = entry
        guard persist() else {
            pendingTaskStops[id] = previous
            return false
        }
        return true
    }

    func finishTaskStop(_ commandID: String) {
        let previous = pendingTaskStops.removeValue(forKey: commandID)
        if !persist() { pendingTaskStops[commandID] = previous }
    }

    func settleTaskStops() {
        guard store.freshness == .fresh, let cursors else { return }
        for entry in pendingTaskStops.values {
            guard let task = tasks.first(where: { $0.task.id == entry.taskID }) else {
                finishTaskStop(entry.command.command_id)
                continue
            }
            guard let receipt = entry.receipt, case .stop_task(let payload) = entry.command.payload else {
                continue
            }
            if cursors.syncEpoch != payload.expected_sync_epoch
                || (task.as_of_revision >= receipt.revision && task.task.cancellation != nil)
            {
                finishTaskStop(entry.command.command_id)
            }
        }
    }

    func retainTaskCompletion(_ entry: PendingTaskCompletion) -> Bool {
        let id = entry.command.command_id
        guard entry.isValid(commandID: id, deviceID: store.device.deviceID),
            !pendingTaskCompletions.values.contains(where: { $0.taskID == entry.taskID && $0.command.command_id != id }
            ),
            pendingTaskCompletions[id] == nil || pendingTaskCompletions[id]?.command == entry.command
        else { return false }
        let previous = pendingTaskCompletions[id]
        pendingTaskCompletions[id] = entry
        guard persist() else {
            pendingTaskCompletions[id] = previous
            return false
        }
        return true
    }

    func finishTaskCompletion(_ commandID: String) {
        let previous = pendingTaskCompletions.removeValue(forKey: commandID)
        if !persist() { pendingTaskCompletions[commandID] = previous }
    }

    func settleTaskCompletions() {
        guard store.freshness == .fresh, let cursors else { return }
        for entry in pendingTaskCompletions.values {
            guard let task = tasks.first(where: { $0.task.id == entry.taskID }) else {
                finishTaskCompletion(entry.command.command_id)
                continue
            }
            guard let receipt = entry.receipt, case .complete_task(let payload) = entry.command.payload else {
                continue
            }
            if cursors.syncEpoch != payload.expected_sync_epoch || task.as_of_revision >= receipt.revision {
                finishTaskCompletion(entry.command.command_id)
            }
        }
    }

    func retainTaskDeletion(_ entry: PendingTaskDeletion) -> Bool {
        let id = entry.command.command_id
        guard entry.isValid(commandID: id, deviceID: store.device.deviceID),
            !pendingTaskDeletions.values.contains(where: { $0.taskID == entry.taskID && $0.command.command_id != id }
            ),
            pendingTaskDeletions[id] == nil || pendingTaskDeletions[id]?.command == entry.command
        else { return false }
        let previous = pendingTaskDeletions[id]
        pendingTaskDeletions[id] = entry
        guard persist() else {
            pendingTaskDeletions[id] = previous
            return false
        }
        return true
    }

    func finishTaskDeletion(_ commandID: String) {
        let previous = pendingTaskDeletions.removeValue(forKey: commandID)
        if !persist() { pendingTaskDeletions[commandID] = previous }
    }

    func settleTaskDeletions() {
        guard store.freshness == .fresh, let cursors else { return }
        for entry in pendingTaskDeletions.values {
            guard let task = tasks.first(where: { $0.task.id == entry.taskID }) else {
                finishTaskDeletion(entry.command.command_id)
                continue
            }
            guard let receipt = entry.receipt, case .delete_task(let payload) = entry.command.payload else {
                continue
            }
            if cursors.syncEpoch != payload.expected_sync_epoch || task.as_of_revision >= receipt.revision {
                finishTaskDeletion(entry.command.command_id)
            }
        }
    }

    func retainRoutingPolicyChange(_ entry: PendingRoutingPolicyChange) -> Bool {
        guard entry.isValid(deviceID: store.device.deviceID),
            pendingRoutingPolicyChange == nil || pendingRoutingPolicyChange?.command == entry.command
        else { return false }
        let previous = pendingRoutingPolicyChange
        pendingRoutingPolicyChange = entry
        guard persist() else {
            pendingRoutingPolicyChange = previous
            return false
        }
        return true
    }

    func finishRoutingPolicyChange() {
        let previous = pendingRoutingPolicyChange
        pendingRoutingPolicyChange = nil
        if !persist() { pendingRoutingPolicyChange = previous }
    }

    func clearConfirmedRoutingPolicyChange() { confirmedRoutingPolicyChange = nil }

    func settleRoutingPolicyChange() {
        guard store.freshness == .fresh, let cursors, let entry = pendingRoutingPolicyChange else { return }
        if cursors.syncEpoch != entry.syncEpoch {
            finishRoutingPolicyChange()
            return
        }
        guard case .set_routing_policy(let record) = entry.receipt?.record else { return }
        if let current = routingPolicy?.policy.revision, current >= record.policy.revision {
            finishRoutingPolicyChange()
            if pendingRoutingPolicyChange == nil { confirmedRoutingPolicyChange = record }
        }
    }

    func retainWorkflowPolicyChange(_ entry: PendingWorkflowPolicyChange) -> Bool {
        guard entry.isValid(deviceID: store.device.deviceID),
            pendingWorkflowPolicyChange == nil || pendingWorkflowPolicyChange?.command == entry.command
        else { return false }
        let previous = pendingWorkflowPolicyChange
        pendingWorkflowPolicyChange = entry
        guard persist() else {
            pendingWorkflowPolicyChange = previous
            return false
        }
        return true
    }

    func finishWorkflowPolicyChange() {
        let previous = pendingWorkflowPolicyChange
        pendingWorkflowPolicyChange = nil
        if !persist() { pendingWorkflowPolicyChange = previous }
    }

    func clearConfirmedWorkflowPolicyChange() { confirmedWorkflowPolicyChange = nil }

    func settleWorkflowPolicyChange() {
        guard store.freshness == .fresh, let cursors, let entry = pendingWorkflowPolicyChange else { return }
        if cursors.syncEpoch != entry.syncEpoch {
            finishWorkflowPolicyChange()
            return
        }
        guard case .set_workflow_policy(let record) = entry.receipt?.record else { return }
        if let current = workflowPolicy?.revision, current >= record.revision {
            finishWorkflowPolicyChange()
            if pendingWorkflowPolicyChange == nil { confirmedWorkflowPolicyChange = record }
        }
    }

    func retainUsageCommand(_ entry: PendingUsageCommand) -> Bool {
        guard entry.isValid(deviceID: store.device.deviceID),
            pendingUsageCommand == nil || pendingUsageCommand?.command == entry.command
        else { return false }
        let previous = pendingUsageCommand
        pendingUsageCommand = entry
        guard persist() else {
            pendingUsageCommand = previous
            return false
        }
        return true
    }

    func finishUsageCommand() {
        let previous = pendingUsageCommand
        pendingUsageCommand = nil
        if persist() {
            usageRetries = [:]
        } else {
            pendingUsageCommand = previous
        }
    }

    func clearSettledUsageCommand() { settledUsageCommand = nil }

    func settleUsageCommand() {
        guard let entry = pendingUsageCommand else { return }
        if let receipt = entry.receipt, case .refresh_usage(let record) = receipt.record {
            finishUsageCommand()
            if pendingUsageCommand == nil {
                settledUsageCommand = receipt
                if usageRefreshes[record.pool] == nil, entry.syncEpoch == cursors?.syncEpoch,
                    let collector = usagePools.first(where: { $0.pool.id == record.pool })?.pool.collector,
                    entry.collectorChangedAtRevision.map({ receipt.revision > $0 }) ?? true,
                    entry.refreshCollector == nil || entry.refreshCollector == collector
                {
                    usageRefreshes[record.pool] = UsageRefresh(
                        commandID: record.command_id, collector: collector,
                        sentAt: entry.refreshCollector == nil ? .distantPast : record.requested_at, baseline: nil)
                }
                if usageRefreshes[record.pool]?.commandID == record.command_id {
                    usageRefreshes[record.pool]?.state = .accepted
                }
            }
            return
        }
        guard store.freshness == .fresh, let cursors else { return }
        if cursors.syncEpoch != entry.syncEpoch {
            finishUsageCommand()
            return
        }
        guard let receipt = entry.receipt, cursors.lastFullSnapshotRevision >= receipt.revision else { return }
        finishUsageCommand()
        if pendingUsageCommand == nil { settledUsageCommand = receipt }
    }

    func retainParkedTaskMove(_ entry: PendingParkedTaskMove) -> Bool {
        guard entry.isValid(deviceID: store.device.deviceID),
            pendingParkedTaskMove == nil || pendingParkedTaskMove?.command == entry.command
        else { return false }
        let previous = pendingParkedTaskMove
        pendingParkedTaskMove = entry
        guard persist() else {
            pendingParkedTaskMove = previous
            return false
        }
        return true
    }

    func finishParkedTaskMove() {
        let previous = pendingParkedTaskMove
        pendingParkedTaskMove = nil
        if !persist() { pendingParkedTaskMove = previous }
    }

    func settleParkedTaskMove() {
        guard store.freshness == .fresh, let cursors, let entry = pendingParkedTaskMove else { return }
        if cursors.syncEpoch != entry.syncEpoch {
            finishParkedTaskMove()
            return
        }
        guard let receipt = entry.receipt, cursors.lastFullSnapshotRevision >= receipt.revision else { return }
        finishParkedTaskMove()
    }

    func retainTaskLineChange(_ entry: PendingTaskLineChange) -> Bool {
        guard entry.isValid(deviceID: store.device.deviceID),
            pendingTaskLineChange == nil || pendingTaskLineChange?.command == entry.command
        else { return false }
        let previous = pendingTaskLineChange
        pendingTaskLineChange = entry
        guard persist() else {
            pendingTaskLineChange = previous
            return false
        }
        return true
    }

    func finishTaskLineChange() {
        let previous = pendingTaskLineChange
        pendingTaskLineChange = nil
        if !persist() { pendingTaskLineChange = previous }
    }

    func settleTaskLineChange() {
        guard store.freshness == .fresh, let cursors, let entry = pendingTaskLineChange else { return }
        if cursors.syncEpoch != entry.syncEpoch {
            finishTaskLineChange()
            return
        }
        guard let receipt = entry.receipt, cursors.lastFullSnapshotRevision >= receipt.revision else { return }
        finishTaskLineChange()
    }
}
