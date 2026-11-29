import Foundation
import FreesideAPI
import Observation
import OpenAPIRuntime

/// The client half of plan §5.14's consistency contract. Owns the
/// cursor pair and the disposable disk cache over the InboxStore's
/// table: only a bootstrap (the daemon's one canonical single-read
/// snapshot) advances `lastFullSnapshotRevision`, any canonical read
/// may advance `highestObservedServerRevision`, a heartbeat gap between
/// them or a changed admission verdict triggers a bootstrap (sync test 11).
/// An epoch change discards the cache outright before resyncing (sync test 8). The
/// daemon is sole authority; everything here is rebuildable from one
/// bootstrap, so every sync failure degrades to the cached read-only
/// view with a freshness banner, never an error the user must resolve.
@MainActor
@Observable
public final class SyncCoordinator {
    /// The heartbeat loop's pacing and the age at which the last successful
    /// refresh is called stale, declared together because the cadence must
    /// stay well under the threshold. Between rounds the loop long-polls the
    /// daemon's revision, which answers on a change or at the daemon's
    /// 25-second bound, and each answer starts a round; `heartbeatInterval`
    /// is the floor between rounds when a round fails or a long poll answers
    /// nothing new. So a Stale banner means several consecutive rounds all
    /// ended without reaching a stamp (`performHeartbeat` or the bootstrap
    /// `adopt`), not a single missed beat. `SyncCoordinatorTests` pins the
    /// ordering between the two.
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
    /// The routing policy change sent and not yet settled by sync; one at a
    /// time, because each change names the revision it replaces.
    public private(set) var pendingRoutingPolicyChange: PendingRoutingPolicyChange?
    /// The last change sync confirmed this session, for the view's notice.
    public private(set) var confirmedRoutingPolicyChange: Components.Schemas.RoutingPolicyChangeRecord?
    /// Whether the change is being sent, and its refusal: here rather than
    /// in the sheet's model, so a sheet reopened mid-send sees both.
    package internal(set) var routingPolicySending = false
    package internal(set) var routingPolicyFailure: RoutingPolicyFailure?
    /// The workflow policy change sent and not yet settled by sync, kept as
    /// the routing change is: one at a time, because each change names the
    /// revision it replaces.
    public private(set) var pendingWorkflowPolicyChange: PendingWorkflowPolicyChange?
    /// The last change sync confirmed this session, for the view's notice.
    public private(set) var confirmedWorkflowPolicyChange: Components.Schemas.WorkflowPolicyChangeRecord?
    package internal(set) var workflowPolicySending = false
    package internal(set) var workflowPolicyFailure: WorkflowPolicyFailure?
    /// The usage command (a refresh or a collector reassignment) sent and not
    /// yet settled by sync; one at a time, so a reopened sheet finds it.
    public private(set) var pendingUsageCommand: PendingUsageCommand?
    /// The receipt of the last usage command settled this session, for the
    /// view's notice.
    public private(set) var settledUsageCommand: Components.Schemas.CommandResult?
    package internal(set) var usageCommandSending = false
    package internal(set) var usageCommandFailure: String?
    /// The move of a parked task sent and not yet settled by sync; one at a
    /// time, so the task page finds it after a relaunch.
    public private(set) var pendingParkedTaskMove: PendingParkedTaskMove?
    package internal(set) var parkedTaskMoveSending = false
    package internal(set) var parkedTaskMoveFailure: ParkedTaskMoveFailure?
    @ObservationIgnored package lazy var parkedTaskMove = ParkedTaskMoveModel(coordinator: self)
    /// The change of a task's line sent and not yet settled by sync; one at
    /// a time, so the task page finds it after a relaunch.
    public private(set) var pendingTaskLineChange: PendingTaskLineChange?
    package internal(set) var taskLineChangeSending = false
    package internal(set) var taskLineChangeFailure: TaskLineChangeFailure?
    @ObservationIgnored package lazy var taskLineChange = TaskLineChangeModel(coordinator: self)
    /// The daemon's execution hosts, read once for every surface that lists
    /// or names one.
    @ObservationIgnored package lazy var executionHosts = ExecutionHostsModel(coordinator: self)
    private let submissionDaemonID: String
    public let promptHistory: TaskPromptHistory
    /// The New Task composer's unsent draft, held here so it outlives the
    /// sheet (#2935).
    public let newTaskDraft: NewTaskDraftStore
    public private(set) var cursors: SyncCursors?
    public private(set) var runs: [Components.Schemas.RunSnapshot] = []
    public private(set) var schedules: [Components.Schemas.ScheduleSnapshot] = []
    /// The daemon's unattended-admission state from the last adopted
    /// bootstrap, the only source for the standing stopped indicator: it is
    /// never inferred from attention items, so acknowledging or dismissing
    /// the item that raised a stop cannot clear it. Nil until a bootstrap
    /// supplies one. A changed heartbeat verdict triggers another bootstrap,
    /// never direct adoption. Like every restored row it is only as current as
    /// `store.freshness` says.
    public private(set) var unattendedOperation: Components.Schemas.UnattendedOperationSnapshot?
    /// The enrollments and the committed agent tree's lineup from the last
    /// adopted bootstrap, which say what a client offers. Nil until a
    /// bootstrap supplies one; a daemon that holds no tree serves one with a
    /// null lineup revision and no lineup. A daemon restarted on a changed
    /// tree moves no revision, so a heartbeat whose lineup revision differs
    /// triggers another bootstrap, never direct adoption.
    public private(set) var agentCatalog: Components.Schemas.AgentCatalog?
    /// The configured projects the daemon accepts client task submissions for,
    /// from the last adopted bootstrap; nil until a bootstrap supplies the
    /// list or against an older daemon that omits it. An empty array is
    /// distinct from nil: it means the daemon accepts submissions for no
    /// project. A restart on a changed client-task policy file moves no
    /// revision, so a heartbeat carrying a different list triggers another
    /// bootstrap, never direct adoption.
    public private(set) var configuredProjects: [Components.Schemas.ConfiguredProject]?
    /// The current routing policy; nil when none was ever set. Every change
    /// advances the revision, so the revision check alone refreshes it.
    public private(set) var routingPolicy: Components.Schemas.RoutingPolicySnapshot?
    /// The workflow policy layers for the general section and each served
    /// project; nil until a bootstrap from a daemon that projects them.
    /// Every change advances the server revision, so the revision check
    /// alone refreshes it.
    public private(set) var workflowPolicy: Components.Schemas.WorkflowPolicySnapshot?
    /// Every usage pool's record from the last adopted bootstrap, in the
    /// order the daemon lists them. Every record write is a client-visible
    /// transaction, so the revision check alone brings a new reading.
    public private(set) var usagePools: [Components.Schemas.UsagePoolSnapshot] = []
    public private(set) var timelinesByRunID: [String: Components.Schemas.RunTimeline] = [:]
    public private(set) var timelineLoadStates: [String: TimelineLoadState] = [:]
    public private(set) var tasks: [Components.Schemas.TaskSnapshot] = []
    public private(set) var taskTimelinesByTaskID: [String: Components.Schemas.TaskTimeline] = [:]
    public private(set) var taskTimelineLoadStates: [String: TimelineLoadState] = [:]
    /// The run and task timelines the daemon has answered since the cache
    /// was last discarded. A refetch moves the load state back to loading,
    /// so the state alone can't tell a routine refresh of history the
    /// daemon already served from history read off disk (#1460). Not
    /// persisted: a relaunch reads from disk, and nothing is answered yet.
    public private(set) var answeredRunTimelineIDs: Set<String> = []
    public private(set) var answeredTaskTimelineIDs: Set<String> = []
    public private(set) var lastUpdatedAt: Date?
    /// When the most recent refresh round finished, whether it succeeded or
    /// failed. `lastUpdatedAt` stays the last successful sync, while this lets
    /// an unloaded list report when it last tried to reach the daemon.
    public private(set) var lastAttemptAt: Date?
    /// The named features the daemon's `/health` listed at its last answered
    /// compatible read, which opens every refresh round (#1266, #3109). A surface whose feature is missing offers no control and
    /// sends no command, rather than failing on a command the daemon refuses.
    /// A daemon that omits the list serves none of the named features. A read
    /// that fails keeps the last answered set, and the set is empty until the
    /// first one answers. Not persisted: every round reads it again, which is
    /// what catches a daemon restarted on another build, a change that moves
    /// neither the sync epoch nor the revision.
    public internal(set) var daemonFeatures: Set<Components.Schemas.DaemonFeature> = []
    /// This app's compatibility level, the one each round judges the daemon's
    /// answer against (#3109). Always the compiled-in level outside tests; a
    /// test raises it to stand for a newer app.
    var appCompatibilityLevel = APIContract.compatibilityLevel

    private let cache: CacheStore
    /// The bytes of the attachments `pendingTaskSubmissions` and the
    /// store's pending discuss commands name, so a retry can upload them
    /// again.
    private let submissionAttachments: any SubmissionAttachmentStore
    /// Overlapping sync rounds resolve by recency, as the store's
    /// refresh and validation generations do: only the newest round may
    /// adopt a snapshot or write freshness, so a bootstrap response
    /// held open across a restore cannot land late and win the cache
    /// back for a dead epoch (or regress the full-snapshot cursor
    /// within one).
    private var syncGeneration = 0
    // A successful canonical replacement invalidates partial responses that
    // were issued against the prior cache image. Unlike syncGeneration this
    // token does not advance for an ordinary same-epoch heartbeat, so a lazy
    // timeline fetch may finish while liveness is being confirmed. The
    // timeline views key their refetch on it, so a read this drops is
    // reissued even when the replacement left every revision unchanged.
    package private(set) var cacheGeneration = 0
    private var runListGeneration = 0
    private var timelineGenerations: [String: Int] = [:]
    private var taskTimelineGenerations: [String: Int] = [:]
    private struct TaskHistoryKey: Equatable {
        let taskID: String
        let revision: Int64?
        let epoch: String?
        let fullRevision: Int64?
        let generation: Int
    }
    private struct TaskHistoryRequest {
        let key: TaskHistoryKey
        let token: UUID
        let operation: Task<Void, Never>
    }
    private var taskHistoryRequests: [String: TaskHistoryRequest] = [:]

    private func taskHistoryKey(_ taskID: String) -> TaskHistoryKey {
        .init(
            taskID: taskID, revision: tasks.first { $0.task.id == taskID }?.as_of_revision,
            epoch: cursors?.syncEpoch, fullRevision: cursors?.lastFullSnapshotRevision,
            generation: cacheGeneration)
    }
    private struct TaskReviewRequest {
        let key: TaskReviewRequestKey
        let token: UUID
        let operation: Task<Void, Never>
    }
    private var taskReviewRequests: [String: TaskReviewRequest] = [:]

    package struct TaskReviewRequestKey: Hashable {
        let taskID: String
        let taskRevision: Int64
        let historyRevision: Int64
        let epoch: String
        let fullSnapshotRevision: Int64?
        let cacheGeneration: Int
        let runIDs: [String]
    }

    package func taskReviewRequestKey(for taskID: String, revision: Int64) -> TaskReviewRequestKey? {
        guard let history = taskTimelinesByTaskID[taskID], let cursors else { return nil }
        var seen = Set<String>()
        let runIDs = history.sections.flatMap(\.runs).filter {
            ($0.role == nil || $0.role?.value1 == .implementation) && seen.insert($0.run_id).inserted
        }.map(\.run_id)
        return .init(
            taskID: taskID, taskRevision: revision, historyRevision: history.as_of_revision,
            epoch: cursors.syncEpoch, fullSnapshotRevision: cursors.lastFullSnapshotRevision,
            cacheGeneration: cacheGeneration, runIDs: runIDs)
    }

    /// Only fetched task membership authorizes these reads. Mark before awaiting
    /// so overlapping views share work; failed/cancelled reads can be retried.
    package func refreshTaskReviews(for taskID: String, revision: Int64) async {
        guard let key = taskReviewRequestKey(for: taskID, revision: revision) else { return }
        runLoop: for runID in key.runIDs {
            guard !Task.isCancelled,
                key == taskReviewRequestKey(for: taskID, revision: revision)
            else { return }
            while let existing = taskReviewRequests[runID], existing.key == key {
                await existing.operation.value
                guard !Task.isCancelled,
                    key == taskReviewRequestKey(for: taskID, revision: revision)
                else { return }
                if timelineLoadStates[runID] == .loaded { continue runLoop }
                if taskReviewRequests[runID]?.token == existing.token {
                    taskReviewRequests[runID] = nil
                }
            }
            let operation = Task { await refreshTimeline(for: runID) }
            let token = UUID()
            taskReviewRequests[runID] = .init(key: key, token: token, operation: operation)
            await withTaskCancellationHandler {
                await operation.value
            } onCancel: {
                operation.cancel()
            }
            if taskReviewRequests[runID]?.token == token,
                timelineLoadStates[runID] != .loaded || key.cacheGeneration != cacheGeneration
            {
                taskReviewRequests[runID] = nil
            }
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
    ) {
        store = InboxStore(client: client, device: device)
        self.cache = cache
        self.submissionAttachments = submissionAttachments
        self.submissionDaemonID = submissionDaemonID
        self.promptHistory =
            promptHistory ?? TaskPromptHistory(deploymentID: submissionDaemonID, deviceID: device.deviceID)
        self.newTaskDraft =
            newTaskDraft ?? NewTaskDraftStore(deploymentID: submissionDaemonID, deviceID: device.deviceID)
        if let cached = cache.load() {
            if cached.stopDaemonID == submissionDaemonID {
                pendingTaskStops = (cached.pendingTaskStops ?? [:]).filter { id, entry in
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
            // The ledger restores even without cursors: an epoch discard
            // preserves it precisely so an unresolved command's retry
            // survives the relaunch that follows (#115).
            if let pending = cached.pendingCommands {
                store.restorePendingCommands(pending)
            }
            // The telemetry queue restores alongside the ledger, and for the
            // same reason: a queued event survives the relaunch that follows
            // and drains on the next round (plan §8).
            store.restoreComprehension(
                queue: cached.comprehensionQueue ?? [],
                sequence: cached.comprehensionSequence ?? 0,
                fingerprint: cached.registeredCapabilityFingerprint,
                owningDeviceID: cached.comprehensionDeviceID)
            // Bytes no restored submission or pending command names belong
            // to one that finished, that a filter above dropped (another
            // device or daemon), or that a crash left between the bytes and
            // the command. Only a cache that loaded can say so: one that can't
            // be read yet (an iPhone launched before first unlock) may
            // still hold the submissions that name them.
            releaseSubmissionAttachments(submissionAttachments.storedDigests())
        }
        // Freshness stays .unvalidated until a round-trip settles it:
        // the cached view renders immediately, but nothing claims it is
        // current before the first heartbeat or bootstrap says so.
        store.revisionObserver = { [weak self] revision in
            self?.observe(revision: revision)
        }
        store.syncCursorsProvider = { [weak self] in self?.cursors }
        store.taskProjectsProvider = { [weak self] in
            guard let self else { return [] }
            return self.tasks.map(\.task.project_id) + (self.configuredProjects?.map(\.project_id) ?? [])
        }
        store.snapshotObserver = { [weak self] revision in
            self?.observe(snapshotRevision: revision)
        }
        // Every ledger mutation persists immediately: a sync round may
        // never come before termination, and the persisted ledger is the
        // §5.14 test-4 guarantee across a restart (#115). The observer
        // reports whether the write reached disk so registration can gate
        // the first send on durability (#163); a coordinator torn down
        // mid-registration reports false and fails the send closed.
        store.pendingCommandsObserver = { [weak self] in
            self?.persist() ?? false
        }
        // A discuss command's attachment bytes live beside a task
        // submission's (#2995), so one release rule covers both.
        store.pendingCommandAttachments = .init(
            save: { [weak self] in self?.saveSubmissionAttachments($0) ?? false },
            load: { [weak self] in self?.submissionAttachments.load(digest: $0) },
            release: { [weak self] in self?.releaseSubmissionAttachments($0) })
        // Persist the telemetry queue on every mutation, like the ledger, so a
        // queued event survives a relaunch (plan §8).
        store.comprehensionObserver = { [weak self] in _ = self?.persist() }
    }

    /// Registers the capability contract when the local action set differs from
    /// the last one registered, then drains the telemetry queue. Both are
    /// best-effort: a failure retries on the next round. Runs after a
    /// successful bootstrap so it has a settled session.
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
                persist()
            } catch {
                // Best-effort: a failed registration retries next round.
            }
        }
        await store.drainComprehensionEvents()
    }

    /// Full resync: the canonical snapshot replaces the cached rows and
    /// both cursors. Bootstrap-on-gap is deliberately coarse for phase
    /// 1 — the plan permits "full bootstrap or refetch of all
    /// potentially affected resources", and the payloads are small.
    public func bootstrap() async {
        syncGeneration += 1
        let generation = syncGeneration
        do {
            let output = try await store.client.getSyncBootstrap()
            guard generation == syncGeneration else { return }
            switch output {
            case .ok(let ok):
                let snapshot = try ok.body.json
                try ConversationContractValidation.validate(
                    snapshot.conversations, maximumRevision: snapshot.revision)
                if adopt(snapshot) {
                    await postRoundHousekeeping()
                } else {
                    // A same-epoch partial read completed while this
                    // bootstrap response was in flight. Fetch one new
                    // canonical snapshot rather than replacing that newer
                    // observation with an older full image.
                    await bootstrap()
                }
            case .undocumented(let statusCode, _):
                let diagnosed = failureFreshness(status: statusCode)
                guard generation == syncGeneration else { return }
                publish(diagnosed)
            }
        } catch {
            guard generation == syncGeneration else { return }
            // A decoded-but-invalid conversation is a reachable, failing read.
            let diagnosed: InboxStore.Freshness =
                error is ConversationContractValidation.InvalidConversation
                ? .syncFailing : freshnessForReadError(error)
            guard generation == syncGeneration else { return }
            publish(diagnosed)
        }
    }

    /// The periodic loss detector (plan §5.14: push and WebSocket are
    /// latency-only; the heartbeat is what catches a missed
    /// invalidation). An epoch mismatch or a revision past the last
    /// full snapshot resyncs, as does a changed admission verdict, lineup
    /// revision, or configured project list even with no revision gap.
    /// Otherwise the heartbeat confirms the cache current.
    public func heartbeat() async {
        if let heartbeatTask {
            await heartbeatTask.value
            return
        }

        let token = UUID()
        let task = Task { @MainActor [weak self] in
            guard let self else { return }
            await performHeartbeat()
        }
        heartbeatToken = token
        heartbeatTask = task
        await task.value
        if heartbeatToken == token {
            heartbeatTask = nil
            heartbeatToken = nil
        }
    }

    private func performHeartbeat() async {
        syncGeneration += 1
        let generation = syncGeneration
        do {
            let output = try await store.client.getSyncRevision()
            guard generation == syncGeneration else { return }
            switch output {
            case .ok(let ok):
                let server = try ok.body.json
                guard let cursors else {
                    await bootstrap()
                    return
                }
                if server.sync_epoch != cursors.syncEpoch {
                    // The epoch is dead the moment the heartbeat says so:
                    // evict now, not after a successful re-bootstrap, or
                    // an outage window keeps rendering (and would relaunch
                    // into) pre-restore rows (§5.14 cache eviction on
                    // epoch change).
                    discardCache()
                    await bootstrap()
                } else {
                    // The response's revision is only a lower bound on the
                    // live cursor: a partial read may have completed while
                    // this heartbeat was in flight. Re-read that cursor
                    // after observing the response before claiming freshness.
                    observe(revision: server.revision)
                    guard let current = self.cursors else {
                        await bootstrap()
                        return
                    }
                    if current.highestObservedServerRevision > current.lastFullSnapshotRevision {
                        // Partial reads may already have shown pieces of
                        // these revisions, but only a bootstrap makes the
                        // whole cache current (test 11).
                        await bootstrap()
                    } else if server.unattended_operation != unattendedOperation {
                        // Backup health can change the gate without a write.
                        // Only bootstrap replaces the adopted verdict.
                        await bootstrap()
                    } else if server.lineup_revision?.value1 != agentCatalog?.lineup_revision?.value1 {
                        // A restart on a changed agent tree moves no
                        // revision; only bootstrap replaces the catalog.
                        await bootstrap()
                    } else if let serverProjects = server.projects, serverProjects != configuredProjects {
                        // A restart on a changed client-task policy file moves
                        // no revision, and an older cache restores nil. Only
                        // bootstrap adopts the list; an absent heartbeat list
                        // means an older daemon and never triggers one.
                        await bootstrap()
                    } else {
                        publish(.fresh)
                        lastUpdatedAt = .now
                        settleTaskStops()
                        settleRoutingPolicyChange()
                        settleWorkflowPolicyChange()
                        settleUsageCommand()
                        settleParkedTaskMove()
                        settleTaskLineChange()
                    }
                }
            case .badRequest:
                // Only a malformed `after` earns a 400, and this read sends
                // none, so it is a failed read like any other status.
                let diagnosed = failureFreshness(status: 400)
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

    /// Heartbeats until cancelled; failures already degrade to the
    /// banner, so the loop itself never exits early. After a round that ends
    /// fresh, the loop long-polls the revision so a change starts the next
    /// round in about a second; otherwise it waits `interval`.
    ///
    /// `waitLimit` caps one long poll at the daemon's 25-second bound plus
    /// slack: a connection that died silently (a network handoff, an app
    /// suspended in the background) would otherwise hold the loop until
    /// URLSession's 60-second timeout. `changeFloor` is the least time from a
    /// long poll's start to the round its change starts, so a burst of
    /// daemon commits costs one round, not one per commit.
    ///
    /// `clock` times the interval, the wait limit, and the floor. It is a
    /// test seam: the app's callers pass none and wait on `ContinuousClock`,
    /// while a test drives a manual clock and asserts each wait it asks for,
    /// so a loaded main actor slows those tests but cannot time them out.
    public func heartbeatLoop(
        every interval: Duration, waitLimit: Duration = .seconds(35), changeFloor: Duration = .seconds(1),
        clock: some Clock<Duration> = ContinuousClock()
    ) async {
        while !Task.isCancelled {
            // Periodic, manual, foreground, and reachability refreshes share
            // one operation. Otherwise a periodic heartbeat can invalidate
            // the manual round's generation while that round still reports
            // completion to its caller.
            await periodicRefresh()
            if store.freshness == .fresh, let cursors {
                await awaitRevisionChange(
                    after: cursors.highestObservedServerRevision, epoch: cursors.syncEpoch,
                    limit: waitLimit, changeFloor: changeFloor, unchangedFloor: interval, clock: clock)
            } else {
                try? await clock.sleep(for: interval)
            }
        }
    }

    /// Holds the daemon's revision long poll open until it answers (plan
    /// §5.14: a latency channel only). The answer is never adopted: it only
    /// ends the wait, and the caller's next round reads and judges the state
    /// as every round does. So the wait stays outside `heartbeat()` and the
    /// shared refresh task, and a manual refresh never joins it.
    ///
    /// An answer that moved nothing arrives at the daemon's bound; a failed,
    /// cut-off, or unchanged answer that came sooner (a transport failure, or
    /// a daemon too old to wait) is held to `unchangedFloor` so it cannot spin.
    private func awaitRevisionChange(
        after: Int64, epoch: String, limit: Duration, changeFloor: Duration, unchangedFloor: Duration,
        clock: some Clock<Duration>
    ) async {
        let start = clock.now
        let client = store.client
        let changed = await withTaskGroup(of: Bool.self) { group in
            group.addTask {
                guard let output = try? await client.getSyncRevision(query: .init(after: after)),
                    case .ok(let ok) = output, let server = try? ok.body.json
                else { return false }
                return server.revision != after || server.sync_epoch != epoch
            }
            group.addTask {
                try? await clock.sleep(for: limit)
                return false
            }
            let first = await group.next() ?? false
            group.cancelAll()
            return first
        }
        try? await Task.sleep(until: start.advanced(by: changed ? changeFloor : unchangedFloor), clock: clock)
    }

    func periodicRefresh() async {
        await refresh()
    }

    /// One user-visible refresh operation. Concurrent callers join the same
    /// task, so pull-to-refresh, toolbar, keyboard, and activation triggers
    /// cannot multiply daemon traffic. Manual callers always start a round
    /// when none is in flight.
    public func refresh() async {
        if let refreshTask {
            _ = await refreshTask.value
            return
        }
        await startRefreshRound()
    }

    /// Read-your-write refresh: always runs a sync round whose first daemon
    /// read is issued after this call, so a caller that just committed a
    /// command can await it and then trust the cache to reflect the commit
    /// (plan §5.14). A round already in flight may have read its bootstrap
    /// before the commit, so unlike `refresh()` this call never returns on the
    /// strength of it: it waits for that round to finish, then starts a fresh
    /// round, or joins one that another caller started after this call.
    ///
    /// It waits rather than cancels because cancelling the in-flight round
    /// would bump `syncGeneration` under that round's caller and return it
    /// without a stamp, which the `heartbeatLoop` comment forbids. The cost is
    /// one extra round of latency when a refresh is mid-flight at commit time.
    ///
    /// Returns whether that round ended `.fresh`. The result is captured
    /// when the round finishes, so a partial read that lands after the round
    /// and demotes the published freshness cannot fail it; one that lands
    /// inside the round's final step still can, which fails closed.
    @discardableResult
    public func refreshAfterCommit() async -> Bool {
        // A round tagged with the token observed at entry began before this
        // call. Awaiting it drains that pre-commit round; only a round whose
        // token differs started after the call and may be joined.
        let entryToken = refreshToken
        if let refreshTask {
            _ = await refreshTask.value
        }
        if let refreshTask, refreshToken != entryToken {
            return await refreshTask.value
        }
        return await startRefreshRound()
    }

    /// Starts and awaits one daemon round, publishing its task and token so
    /// concurrent `refresh()` callers coalesce onto it. Every round awaits its
    /// own `heartbeat()` before finishing, and nothing outside a round calls
    /// `heartbeat()`, so a later `refreshAfterCommit()` that awaits this round
    /// observes reads it issued, never a stale heartbeat from an earlier round.
    @discardableResult
    private func startRefreshRound() async -> Bool {
        let token = UUID()
        let task = Task { @MainActor [weak self] in
            guard let self else { return false }
            defer { self.lastAttemptAt = .now }
            // The health read runs ahead of the round's reads, not beside
            // them: its compatibility verdict decides whether this round may
            // read or resend anything at all (#3109). That costs one round
            // trip per round.
            if let health = await Self.readHealth(store.client) {
                if let incompatibility = DaemonIncompatibility.verdict(for: health, appLevel: appCompatibilityLevel) {
                    store.freshness = .incompatible(incompatibility)
                    return false
                }
                if case .incompatible = store.freshness { store.freshness = .unvalidated }
                daemonFeatures = Set(health.features ?? [])
            } else if case .incompatible = store.freshness {
                // An unanswered health read keeps the last verdict: a daemon
                // that refused this app is read again only once it answers
                // compatibly. Any other state runs the round, whose reads
                // diagnose the outage as before.
                return false
            }
            await heartbeat()
            let observedBeforeRuns = cursors?.highestObservedServerRevision
            await refreshRuns()
            if let cursors,
                cursors.highestObservedServerRevision > cursors.lastFullSnapshotRevision,
                store.freshness == .unvalidated
                    || cursors.highestObservedServerRevision != observedBeforeRuns
            {
                // The run-list partial read can observe a mutation that
                // committed after the opening heartbeat. Close that gap
                // before a user-visible refresh reports completion. A run
                // list that advanced the cursor also earns the retry after a
                // failed opening heartbeat: a partial read leaves a failing
                // state in place (#1947), so `.unvalidated` alone would skip it.
                await heartbeat()
            }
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

    /// Foreground and restored-reachability events always enter the shared
    /// refresh gateway. Overlapping events join its in-flight task, but a
    /// recent success never suppresses the first read after an interruption.
    public func automaticRefresh() async {
        await refresh()
    }

    public func isStale(at now: Date = .now) -> Bool {
        guard let lastUpdatedAt else { return true }
        return now.timeIntervalSince(lastUpdatedAt) >= Self.stalenessThreshold
    }

    /// Starts `source`, which reports each network-path update as
    /// satisfied or not, from any thread, and returns the call that stops
    /// it. The platform source is `startReachabilityMonitoring()`
    /// (`PlatformServices.swift`).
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

    /// A canonical partial read advances only the observed cursor,
    /// never the full-snapshot cursor (test 11). Reads that arrive
    /// before any bootstrap scoped an epoch carry no usable cursor.
    /// A newer revision demotes a fresh cache to unvalidated, but a
    /// partial read never clears a failing state: it proves one read,
    /// not the cache, so only a successful sync round does (#1947).
    public func observe(revision: Int64) {
        guard advanceObservedRevision(to: revision) else { return }
        persist()
    }

    /// An accepted resource snapshot must persist even when another row
    /// from the same transaction already advanced the observed cursor.
    private func observe(snapshotRevision revision: Int64) {
        guard cursors != nil else { return }
        _ = advanceObservedRevision(to: revision)
        persist()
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

    /// Refreshes the list-level run projections without claiming the whole
    /// cache current. The response's highest revision advances only the
    /// observed cursor (plan §5.14 sync test 11).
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
                    // An empty collection has no row carrying the read's
                    // revision. Confirm it through the revision endpoint so
                    // the client never keeps a stale full cache fresh merely
                    // because no run exists to advance the partial cursor.
                    await performHeartbeat()
                }
                persist()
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
        case .notFound, .undocumented:
            throw ReviewEvidenceReadError.unavailable
        }
    }

    public enum InvocationTranscriptReadError: Error {
        /// The daemon's 404: no such invocation on this run.
        case unavailable
        /// Any other answer, such as the 500 for a claim set that disagrees
        /// with its invocation: the read failed, which is not the same as
        /// no transcript being kept.
        case failed
        case bindingMismatch
        /// The daemon's 400: `after` is no longer an offset it can serve
        /// from, as when the writer's handoff restarted. The reader drops
        /// what it holds and reads again from 0.
        case offsetRefused
    }

    /// Reads one writer invocation's transcript on a tap, and, while the
    /// writer runs, its records after byte offset `after` on each poll. A
    /// response for another run or invocation, a claim another invocation
    /// produced, or a live range that doesn't continue from `after` is
    /// refused rather than shown under this one.
    public func invocationTranscript(
        runID: String, invocationID: String, after: Int64 = 0
    ) async throws -> Components.Schemas.InvocationTranscript {
        let generation = cacheGeneration
        let output = try await store.client.getInvocationTranscript(
            path: .init(run_id: runID, invocation_id: invocationID),
            query: .init(after: after == 0 ? nil : after))
        try Task.checkCancellation()
        guard generation == cacheGeneration else { throw CancellationError() }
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
        case .undocumented:
            throw InvocationTranscriptReadError.failed
        }
    }

    /// A live answer must carry its records and continue from `after`: at
    /// `after` itself, or later only when it says earlier records left the
    /// daemon's window. Any other answer must carry no live records.
    static func liveRangeContinues(_ transcript: Components.Schemas.InvocationTranscript, after: Int64) -> Bool {
        guard transcript.availability == .live else { return transcript.live == nil }
        guard let live = transcript.live?.value1 else { return false }
        return live.start <= live.end && (live.start == after || (live.start > after && live.omitted_before))
    }

    /// Fetches one computed run timeline on navigation. A cached same-epoch
    /// value remains available while unreachable; a successful partial read
    /// replaces it and advances only the observed cursor.
    public func refreshTimeline(for runID: String) async {
        await refreshComputedTimeline(
            id: runID,
            generations: \.timelineGenerations,
            loadStates: \.timelineLoadStates,
            answered: \.answeredRunTimelineIDs,
            read: {
                switch try await store.client.getRunTimeline(path: .init(run_id: runID)) {
                case .ok(let ok): .ok(try ok.body.json)
                case .notFound: .notFound
                case .undocumented(let statusCode, _): .undocumented(status: statusCode)
                }
            },
            binds: { $0.run_id == runID },
            adopt: { timelinesByRunID[runID] = $0 },
            revision: \.as_of_revision)
    }

    /// The task counterpart of `refreshTimeline(for:)`, keyed by task id and
    /// held under the same cache-generation rules.
    public func refreshTaskTimeline(for taskID: String) async {
        let key = taskHistoryKey(taskID)
        while let existing = taskHistoryRequests[taskID], existing.key == key {
            await existing.operation.value
            guard !Task.isCancelled, key == taskHistoryKey(taskID) else { return }
            if taskTimelineLoadStates[taskID] == .loaded { return }
            if taskHistoryRequests[taskID]?.token == existing.token { taskHistoryRequests[taskID] = nil }
        }
        guard !Task.isCancelled else { return }
        let token = UUID()
        let operation = Task { await loadTaskTimeline(for: taskID) }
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

    private func loadTaskTimeline(for taskID: String) async {
        await refreshComputedTimeline(
            id: taskID,
            generations: \.taskTimelineGenerations,
            loadStates: \.taskTimelineLoadStates,
            answered: \.answeredTaskTimelineIDs,
            read: {
                switch try await store.client.getTaskTimeline(path: .init(task_id: taskID)) {
                case .ok(let ok): .ok(try ok.body.json)
                case .notFound: .notFound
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
            revision: \.as_of_revision)
    }

    /// One computed-timeline read's outcome, the shape both operations
    /// reduce their generated output to.
    private enum TimelineRead<Timeline> {
        case ok(Timeline)
        case notFound
        case undocumented(status: Int)
    }

    /// The generation and load-state discipline the run and task timelines
    /// share. The newest request per id wins; a result issued against a
    /// cache that a bootstrap replaced mid-flight is dropped; and whenever
    /// this newest request produces nothing, the load state returns to
    /// `.idle` rather than staying `.loading` with no request in flight,
    /// which is what let the spinner stick after a bootstrap. The view's
    /// refetch, keyed on the cache generation the bootstrap advanced, issues
    /// the fresh request, even when the bootstrap left every revision
    /// unchanged. `binds` rejects an answer for the wrong entity: the daemon
    /// responded, so that is a reachable-but-failing read, not silence.
    private func refreshComputedTimeline<Timeline>(
        id: String,
        generations: ReferenceWritableKeyPath<SyncCoordinator, [String: Int]>,
        loadStates: ReferenceWritableKeyPath<SyncCoordinator, [String: TimelineLoadState]>,
        answered: ReferenceWritableKeyPath<SyncCoordinator, Set<String>>,
        read: () async throws -> TimelineRead<Timeline>,
        binds: (Timeline) -> Bool,
        adopt: (Timeline) -> Void,
        revision: KeyPath<Timeline, Int64>
    ) async {
        let requestGeneration = (self[keyPath: generations][id] ?? 0) + 1
        self[keyPath: generations][id] = requestGeneration
        let requestCacheGeneration = cacheGeneration
        self[keyPath: loadStates][id] = .loading
        // A failed read no longer vouches for the history, so its retry
        // reads as refreshing again rather than current.
        func fail() {
            self[keyPath: loadStates][id] = .unavailable
            self[keyPath: answered].remove(id)
        }
        do {
            let output = try await read()
            try Task.checkCancellation()
            guard self[keyPath: generations][id] == requestGeneration else { return }
            guard requestCacheGeneration == cacheGeneration else {
                self[keyPath: loadStates][id] = .idle
                return
            }
            switch output {
            case .ok(let timeline):
                guard binds(timeline) else {
                    fail()
                    publish(.syncFailing)
                    return
                }
                adopt(timeline)
                self[keyPath: loadStates][id] = .loaded
                self[keyPath: answered].insert(id)
                observe(revision: timeline[keyPath: revision])
                persist()
            case .notFound:
                fail()
            case .undocumented(let statusCode):
                fail()
                let diagnosed = failureFreshness(status: statusCode)
                guard self[keyPath: generations][id] == requestGeneration,
                    requestCacheGeneration == cacheGeneration
                else { return }
                publish(diagnosed)
            }
        } catch {
            guard self[keyPath: generations][id] == requestGeneration else { return }
            guard requestCacheGeneration == cacheGeneration else {
                self[keyPath: loadStates][id] = .idle
                return
            }
            if error is CancellationError || Task.isCancelled {
                self[keyPath: loadStates][id] = .idle
                return
            }
            fail()
            let diagnosed = freshnessForReadError(error)
            guard self[keyPath: generations][id] == requestGeneration,
                requestCacheGeneration == cacheGeneration
            else { return }
            publish(diagnosed)
        }
    }

    /// Returns false when a same-epoch canonical snapshot was overtaken by a
    /// partial read. The caller must refetch instead of letting older rows
    /// replace the newer observation and falsely claim the cache is current.
    /// A failing state stays for the retry bootstrap to settle.
    private func adopt(_ snapshot: Components.Schemas.BootstrapSnapshot) -> Bool {
        if let cursors,
            cursors.syncEpoch == snapshot.sync_epoch,
            cursors.highestObservedServerRevision > snapshot.revision
        {
            if !store.freshness.isFailing { store.freshness = .unvalidated }
            return false
        }
        if let cursors, cursors.syncEpoch != snapshot.sync_epoch {
            // The old epoch's cache and cursors are dead (test 8), even
            // when its revisions ran ahead of the restored daemon's:
            // revisions never compare across epochs.
            discardCache()
        }
        cacheGeneration += 1
        taskReviewRequests = [:]
        // Set configuredProjects and tasks before replaceAll so its project
        // filter repair sees both the new configured list and the new tasks.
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
        // Timelines are not in the bootstrap payload, so a same-epoch
        // bootstrap can neither replace nor invalidate a cached one: keep
        // every timeline whose run the snapshot still lists and drop the
        // rest. The view refetches after each replacement (its request key
        // folds in `cacheGeneration`), so holding the prior
        // projection until then is the same trust the relaunch path already
        // extends to cached timelines. A live run advances the observed
        // revision every round and so bootstraps every round; discarding the
        // timeline here is what made the detail pane flap to a spinner. The
        // epoch-change path above already cleared both through
        // `discardCache()`, and revisions never compare across epochs, so a
        // cross-epoch timeline is never retained.
        let listedRunIDs = Set(snapshot.runs.map(\.run.id))
        timelinesByRunID = timelinesByRunID.filter { listedRunIDs.contains($0.key) }
        timelineLoadStates = timelineLoadStates.filter { listedRunIDs.contains($0.key) }
        answeredRunTimelineIDs.formIntersection(listedRunIDs)
        let listedTaskIDs = Set(snapshot.tasks.map(\.task.id))
        taskTimelinesByTaskID = taskTimelinesByTaskID.filter { listedTaskIDs.contains($0.key) }
        taskTimelineLoadStates = taskTimelineLoadStates.filter { listedTaskIDs.contains($0.key) }
        answeredTaskTimelineIDs.formIntersection(listedTaskIDs)
        taskHistoryRequests = taskHistoryRequests.filter { listedTaskIDs.contains($0.key) }
        cursors = SyncCursors(
            syncEpoch: snapshot.sync_epoch,
            lastFullSnapshotRevision: snapshot.revision,
            highestObservedServerRevision: max(
                cursors?.highestObservedServerRevision ?? 0, snapshot.revision)
        )
        publish(.fresh)
        lastUpdatedAt = .now
        settleTaskStops()
        settleRoutingPolicyChange()
        settleWorkflowPolicyChange()
        settleUsageCommand()
        settleParkedTaskMove()
        settleTaskLineChange()
        persist()
        return true
    }

    /// Maps an answered non-401 status to its freshness state. The daemon
    /// responded, so this is never `.unreachable`: 401 is the credential
    /// state, and any other status is a reachable daemon whose reads are
    /// failing. A contract digest difference is no diagnosis of its own
    /// (#3109): the round's health read already decided compatibility.
    private func failureFreshness(status: Int) -> InboxStore.Freshness {
        status == 401 ? .unauthenticated : .syncFailing
    }

    /// `InboxStore.publish(_:)`, which keeps a compatibility verdict.
    private func publish(_ freshness: InboxStore.Freshness) {
        store.publish(freshness)
    }

    /// Reads `/health`, or nil when it doesn't answer 200 with a body this
    /// client decodes within a short timeout. The timeout keeps a daemon that
    /// stops mid-round, or a network that black-holes traffic, from holding
    /// the shared refresh task until the transport gives up.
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

    /// Classifies a thrown sync-read error. OpenAPIRuntime raises a
    /// `ClientError` for both a transport failure and a response that
    /// arrived but could not be decoded (a 200 whose body is malformed or
    /// schema-incompatible, since the generated client decodes eagerly on
    /// the operation call). The decode failure carries the received
    /// response; the transport failure carries none. The former is a
    /// reachable daemon whose read failed (`.syncFailing`), the latter is
    /// silence (`.unreachable`). A non-`ClientError` cannot have reached a
    /// response, so it fails closed to `.unreachable`.
    private func freshnessForReadError(_ error: any Error) -> InboxStore.Freshness {
        (error as? ClientError)?.response != nil ? .syncFailing : .unreachable
    }

    private func discardCache() {
        // Replace the cache atomically after clearing its snapshots. Never
        // delete the last durable command copy before its replacement saves.
        // If saving fails, restored snapshots remain unvalidated until sync;
        // the epoch-independent commands still survive for manual retry.
        cacheGeneration += 1
        store.discardSnapshots()
        runs = []
        schedules = []
        unattendedOperation = nil
        agentCatalog = nil
        configuredProjects = nil
        routingPolicy = nil
        workflowPolicy = nil
        usagePools = []
        timelinesByRunID = [:]
        timelineLoadStates = [:]
        answeredRunTimelineIDs = []
        tasks = []
        taskTimelinesByTaskID = [:]
        taskTimelineLoadStates = [:]
        answeredTaskTimelineIDs = []
        taskHistoryRequests = [:]
        cursors = nil
        executionHosts.discard()
        persist()
    }

    /// Writes the current cache and reports whether it reached disk. The
    /// read-cache/cursor callers discard the result (a lost save costs one
    /// bootstrap), while the ledger-registration observer gates the first
    /// send on it (#163).
    @discardableResult
    private func persist() -> Bool {
        let pending = store.pendingCommandsByItemID
        let comprehensionQueue = store.comprehensionQueue
        let fingerprint = store.registeredCapabilityFingerprint
        // Nothing worth a file: keeping one would undo an eviction. An
        // empty ledger is durably recorded by definition. The telemetry queue
        // and fingerprint keep a file alive on their own, so a queued event or
        // a registered contract survives a relaunch with no cursors.
        guard
            cursors != nil || !pending.isEmpty || !pendingTaskSubmissions.isEmpty || !pendingTaskStops.isEmpty
                || pendingRoutingPolicyChange != nil || pendingWorkflowPolicyChange != nil
                || pendingUsageCommand != nil
                || pendingParkedTaskMove != nil || pendingTaskLineChange != nil
                || !comprehensionQueue.isEmpty
                || fingerprint != nil
        else {
            cache.discard()
            return true
        }
        // Rows are meaningless without the cursors that scope them, so a
        // cursor-less save carries the ledger alone.
        do {
            try cache.save(
                CachedState(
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
                        ? [] : timelinesByRunID.keys.sorted().compactMap { timelinesByRunID[$0] },
                    tasks: cursors == nil ? [] : tasks,
                    taskTimelines: cursors == nil
                        ? [] : taskTimelinesByTaskID.keys.sorted().compactMap { taskTimelinesByTaskID[$0] },
                    pendingCommands: pending,
                    pendingTaskSubmissions: pendingTaskSubmissions,
                    submissionDaemonID: submissionDaemonID,
                    pendingTaskStops: pendingTaskStops,
                    stopDaemonID: submissionDaemonID,
                    pendingRoutingPolicyChange: pendingRoutingPolicyChange,
                    routingDaemonID: submissionDaemonID,
                    pendingWorkflowPolicyChange: pendingWorkflowPolicyChange,
                    workflowDaemonID: submissionDaemonID,
                    pendingUsageCommand: pendingUsageCommand,
                    usageDaemonID: submissionDaemonID,
                    pendingParkedTaskMove: pendingParkedTaskMove,
                    moveDaemonID: submissionDaemonID,
                    pendingTaskLineChange: pendingTaskLineChange,
                    lineChangeDaemonID: submissionDaemonID,
                    comprehensionQueue: comprehensionQueue,
                    comprehensionSequence: store.comprehensionSequence,
                    registeredCapabilityFingerprint: fingerprint,
                    comprehensionDeviceID: comprehensionQueue.isEmpty && fingerprint == nil
                        ? nil : store.device.deviceID
                ))
            return true
        } catch {
            return false
        }
    }

    /// Durability is a precondition for sending, including a manual retry.
    /// The attachment bytes are saved before the command, so a saved
    /// command never names bytes that were not written; a retry passes
    /// none, since its bytes are already saved. A failed write keeps no
    /// bytes that no other saved submission names.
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
        // A failed write leaves the cache naming this submission, so a
        // relaunch restores it; its bytes stay for that resend.
        guard persist() else { return }
        releaseSubmissionAttachments(finished?.attachmentDigests ?? [])
    }

    /// The saved bytes of an attachment a saved submission names.
    func submissionAttachmentBytes(digest: String) -> Data? {
        submissionAttachments.load(digest: digest)
    }

    /// Saves every one of `bytesByDigest`, or keeps none that nothing
    /// else names and says so.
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

    /// Deletes each of `digests` that no saved submission and no pending
    /// discuss command names.
    private func releaseSubmissionAttachments(_ digests: Set<String>) {
        let commands = Array(pendingTaskSubmissions.values) + store.pendingCommandsByItemID.values.map(\.command)
        let named = commands.reduce(into: Set<String>()) { $0.formUnion($1.attachmentDigests) }
        for digest in digests.subtracting(named) {
            submissionAttachments.delete(digest: digest)
        }
    }

    /// Persist exact retry identity before sending; failed writes roll back.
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
            guard let receipt = entry.receipt, case .stop_task(let payload) = entry.command.payload,
                let task = tasks.first(where: { $0.task.id == entry.taskID })
            else { continue }
            if cursors.syncEpoch != payload.expected_sync_epoch
                || (task.as_of_revision >= receipt.revision && task.task.cancellation != nil)
            {
                finishTaskStop(entry.command.command_id)
            }
        }
    }

    /// Persist the exact command before sending it; a failed write rolls
    /// back. Holds one change at a time: a different command is refused
    /// while another is unresolved.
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

    /// A change the daemon accepted settles once fresh sync holds its
    /// revision or a later one (another operator's later change also
    /// settles it; the view then shows that newer policy). A new epoch
    /// settles any change, answered or not: revisions never compare across
    /// epochs, so a resend could overwrite a policy the operator never saw,
    /// and the restored daemon's policy is what sync now shows.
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

    /// Persist the exact command before sending it; a failed write rolls
    /// back. Holds one change at a time, as the routing change does.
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

    /// Settles as the routing change does: once fresh sync holds the
    /// change's revision or a later one, or at once in a new epoch, where
    /// the revision it expected means nothing.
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

    /// Persist the exact command before sending it; a failed write rolls
    /// back. Holds one usage command at a time: a different command is
    /// refused while another is unresolved.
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
        if !persist() { pendingUsageCommand = previous }
    }

    func clearSettledUsageCommand() { settledUsageCommand = nil }

    /// A refresh settles once the daemon accepted it: its readings may never
    /// come (a backoff or a failed read), and whenever they do they arrive
    /// through sync. A reassignment settles once fresh sync's full snapshot
    /// is at or past the receipt's revision, the one the daemon recorded the
    /// new collector at, or recorded nothing at when that enrollment already
    /// collected; a later reassignment from anywhere settles it too. A new
    /// epoch settles either, answered or not, as it settles a routing
    /// change: the restored daemon's record is what sync now shows.
    func settleUsageCommand() {
        guard let entry = pendingUsageCommand else { return }
        if let receipt = entry.receipt, case .refresh_usage = receipt.record {
            finishUsageCommand()
            if pendingUsageCommand == nil { settledUsageCommand = receipt }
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

    /// Persist the exact command before sending it; a failed write rolls
    /// back. Holds one move at a time: a different command is refused while
    /// another is unresolved.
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

    /// An accepted move settles once fresh sync's full snapshot is at or past
    /// the receipt's revision, where the task's new lines are recorded. A new
    /// epoch settles any move, answered or not: the restored daemon's park
    /// is what sync now shows, and a resend could move a task the operator
    /// never saw parked.
    func settleParkedTaskMove() {
        guard store.freshness == .fresh, let cursors, let entry = pendingParkedTaskMove else { return }
        if cursors.syncEpoch != entry.syncEpoch {
            finishParkedTaskMove()
            return
        }
        guard let receipt = entry.receipt, cursors.lastFullSnapshotRevision >= receipt.revision else { return }
        finishParkedTaskMove()
    }

    /// Persist the exact command before sending it; a failed write rolls
    /// back. Holds one change at a time: a different command is refused
    /// while another is unresolved.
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

    /// An accepted change settles once fresh sync's full snapshot is at or
    /// past the receipt's revision, where the task's new line is recorded. A
    /// new epoch settles any change, answered or not: the restored daemon's
    /// lines are what sync now shows, and a resend could change a line the
    /// operator never saw.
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
