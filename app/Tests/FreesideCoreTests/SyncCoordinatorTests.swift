import Foundation
import FreesideAPI
import FreesideTestSupport
import HTTPTypes
import Observation
import OpenAPIRuntime
import Testing

@testable import FreesideCore
@testable import FreesideModel

@MainActor
private func makeCoordinator(
    server: MockServer, cache: CacheStore = InMemoryCacheStore()
) -> SyncCoordinator {
    SyncCoordinator(client: APIClientFactory.mock(server: server), cache: cache)
}

/// The operation IDs a mock server answered, in arrival order.
private actor OperationRecorder {
    private(set) var recorded: [String] = []
    func append(_ operation: String) { recorded.append(operation) }
}

/// A newer daemon: renames one attention type in the bootstrap body to a
/// value this client's contract doesn't declare.
private struct NewerAttentionTypeTransport: ClientTransport {
    let base: MockServerTransport

    func send(
        _ request: HTTPRequest, body: HTTPBody?, baseURL: URL, operationID: String
    ) async throws -> (HTTPResponse, HTTPBody?) {
        let (response, responseBody) = try await base.send(
            request, body: body, baseURL: baseURL, operationID: operationID)
        guard operationID == "getSyncBootstrap", let responseBody else {
            return (response, responseBody)
        }
        let text = String(decoding: try await Data(collecting: responseBody, upTo: .max), as: UTF8.self)
        let renamed = text.replacingOccurrences(
            of: #""type"\s*:\s*"spec_approval""#, with: #""type":"added_by_a_newer_daemon""#,
            options: .regularExpression)
        precondition(renamed != text, "the bootstrap carries no spec_approval item")
        return (response, HTTPBody(Data(renamed.utf8)))
    }
}

/// The mock answered a submit_task command with a non-submission record.
private struct UnexpectedCommandRecord: Error {}

/// Commits a task through the raw client, exactly as `TaskSubmissionModel`
/// builds the command, and returns its task id. The read-your-write tests use
/// it to land a commit while a pre-commit sync round is held.
@MainActor
private func submitTask(
    through coordinator: SyncCoordinator,
    projectID: String = "project-1",
    source: String
) async throws -> String {
    let command = Components.Schemas.ClientCommand(
        command_id: UUID().uuidString,
        device_id: coordinator.store.device.deviceID,
        payload: .submit_task(
            .init(kind: .submit_task, project_id: projectID, source: source, name: nil)))
    let result = try await coordinator.store.client.submitCommand(body: .json(command)).ok.body.json
    guard case .submit_task(let record) = result.record else {
        throw UnexpectedCommandRecord()
    }
    return record.task_id
}

/// A cache whose saves fail on demand, to drive the durable-persistence
/// submission precondition (#163). Loads and discards delegate to an
/// in-memory backing, so whatever did persist is still visible to a
/// relaunch; `failSaves` can be flipped mid-test to model a disk that
/// recovers.
private final class FailingCacheStore: CacheStore, @unchecked Sendable {
    struct SaveRefused: Error {}

    private let backing = InMemoryCacheStore()
    private let lock = NSLock()
    private var _failSaves: Bool

    init(failSaves: Bool) { _failSaves = failSaves }

    var failSaves: Bool {
        get { lock.withLock { _failSaves } }
        set { lock.withLock { _failSaves = newValue } }
    }

    func load() -> CachedState? { backing.load() }

    func save(_ state: CachedState) throws {
        if failSaves { throw SaveRefused() }
        try backing.save(state)
    }

    func discard() { backing.discard() }
}

private final class CountingCacheStore: CacheStore, @unchecked Sendable {
    private let backing = InMemoryCacheStore()
    private let lock = NSLock()
    private var _saveCount = 0

    var saveCount: Int { lock.withLock { _saveCount } }

    func load() -> CachedState? { backing.load() }

    func save(_ state: CachedState) throws {
        lock.withLock { _saveCount += 1 }
        try backing.save(state)
    }

    func discard() { backing.discard() }
}

/// The client half of plan §5.14's cursor and freshness semantics,
/// against the mock daemon.
@Suite @MainActor struct SyncCoordinatorTests {
    @Test func cachedHandoffConvergesAfterReturnToAgentAndRepublication() async throws {
        let ready = AttentionFixtures.publishedTaskReady()
        let server = MockServer(items: [ready])
        let cache = InMemoryCacheStore()
        let live = makeCoordinator(server: server, cache: cache)
        await live.bootstrap()
        func heading(_ coordinator: SyncCoordinator) throws -> String? {
            let task = try #require(coordinator.tasks.first { $0.task.id == "task-campaign-freeside-ready" }).task
            return TaskDisplay.position(
                task, runs: coordinator.runs, attentionItems: coordinator.store.orderedSnapshots)?.heading?.label
        }
        #expect(try heading(live) == "Ready for Final Review")
        let cached = makeCoordinator(server: server, cache: cache)
        #expect(cached.store.freshness == .unvalidated)
        #expect(try heading(cached) == "Ready for Final Review")
        await server.setBeforeRespond { _ in throw MockOutage() }
        await cached.heartbeat()
        #expect(cached.store.freshness == .unreachable)
        #expect(try heading(cached) == "Ready for Final Review")
        await server.setBeforeRespond(nil)

        let model = DecisionModel(store: live.store, itemID: ready.item.id)
        await model.validate()
        await model.submitReturnToAgent(message: "Revise the published work")
        #expect(live.store.snapshotsByID[ready.item.id]?.item.status == .superseded)
        #expect(try heading(live) == "Verification")
        let before = try #require(cached.cursors)
        await cached.refreshRuns()
        #expect(cached.cursors?.lastFullSnapshotRevision == before.lastFullSnapshotRevision)
        // A partial success retains the more specific outage warning until
        // a full sync validates the cached attention items too.
        #expect(cached.store.freshness == .unreachable)
        #expect(try heading(cached) == "Ready for Final Review")
        await cached.heartbeat()
        #expect(cached.store.freshness == .fresh)
        #expect(try heading(cached) == "Verification")

        // The next canonical bootstrap may replace the concluded item with
        // a new publication. Only that newly accepted item supplies the title.
        let replacement = AttentionFixtures.publishedTaskReady(degraded: true)
        await server.setBootstrapTransform { response in
            var response = response
            var replacement = replacement
            replacement.as_of_revision = response.revision
            response.attention_items = [replacement]
            return response
        }
        await cached.bootstrap()
        #expect(try heading(cached) == "Ready for Final Review (Degraded)")
        #expect(cached.store.snapshotsByID[ready.item.id] == nil)
        await server.setBootstrapTransform(nil)
        await server.restoreAttentionState(items: [], revision: 1)
        await cached.heartbeat()
        #expect(cached.cursors?.syncEpoch != before.syncEpoch)
        #expect(cached.store.orderedSnapshots.isEmpty)
        #expect(try heading(cached) == "Verification")
        #expect(cache.load()?.attentionItems.isEmpty == true)
    }

    @Test func bootstrapSetsBothCursorsAndPersistsTheCache() async throws {
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: MockServer(), cache: cache)
        #expect(coordinator.store.freshness == .unvalidated)

        await coordinator.bootstrap()

        let cursors = try #require(coordinator.cursors)
        #expect(cursors.lastFullSnapshotRevision == cursors.highestObservedServerRevision)
        let openFixtures = AttentionFixtures.defaultInbox().filter { $0.item.status == .open }
        #expect(coordinator.store.rows.count == openFixtures.count)
        #expect(
            coordinator.store.orderedConversations == AttentionFixtures.defaultConversations())
        #expect(coordinator.store.freshness == .fresh)
        let persisted = try #require(cache.load())
        #expect(persisted.cursors == cursors)
        #expect(persisted.attentionItems.count == coordinator.store.orderedSnapshots.count)
        #expect(persisted.conversations == coordinator.store.orderedConversations)
        #expect(persisted.runs == coordinator.runs)
        #expect(persisted.schedules == coordinator.schedules)
    }

    @Test func malformedBootstrapConversationFailsClosedBeforeCacheAdoption() async {
        var malformed = AttentionFixtures.defaultConversations()[0]
        malformed.conversation.messages[0].conversation_id = "conv-other"
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(
            server: MockServer(conversations: [malformed]), cache: cache)

        await coordinator.bootstrap()

        #expect(coordinator.cursors == nil)
        #expect(coordinator.store.rows.isEmpty)
        #expect(coordinator.store.conversationsByID.isEmpty)
        #expect(coordinator.store.freshness == .syncFailing)
        #expect(cache.load() == nil)
    }

    @Test func bootstrapConversationBeyondItsRevisionFailsClosed() async {
        let server = MockServer()
        await server.setBootstrapTransform { snapshot in
            var malformed = snapshot
            malformed.conversations[0].as_of_revision = snapshot.revision + 1
            return malformed
        }
        let coordinator = makeCoordinator(server: server)

        await coordinator.bootstrap()

        #expect(coordinator.cursors == nil)
        #expect(coordinator.store.rows.isEmpty)
        #expect(coordinator.store.conversationsByID.isEmpty)
        #expect(coordinator.store.freshness == .syncFailing)
    }

    @Test func malformedCachedConversationIsNotRestoredOnRelaunch() throws {
        var malformed = AttentionFixtures.defaultConversations()[0]
        malformed.conversation.messages[1].sequence = 4
        let cache = InMemoryCacheStore()
        try cache.save(
            CachedState(
                cursors: .init(
                    syncEpoch: "mock-epoch", lastFullSnapshotRevision: 1,
                    highestObservedServerRevision: 1),
                attentionItems: AttentionFixtures.defaultInbox(),
                conversations: [malformed]))

        let coordinator = makeCoordinator(server: MockServer(), cache: cache)

        #expect(coordinator.cursors == nil)
        #expect(coordinator.store.rows.isEmpty)
        #expect(coordinator.store.conversationsByID.isEmpty)
        #expect(coordinator.store.freshness == .unvalidated)
    }

    @Test func cachedConversationBeyondItsCursorIsNotRestoredOnRelaunch() throws {
        var future = AttentionFixtures.defaultConversations()[0]
        future.as_of_revision = 2
        let cache = InMemoryCacheStore()
        try cache.save(
            CachedState(
                cursors: .init(
                    syncEpoch: "mock-epoch", lastFullSnapshotRevision: 1,
                    highestObservedServerRevision: 1),
                attentionItems: AttentionFixtures.defaultInbox(),
                conversations: [future]))

        let coordinator = makeCoordinator(server: MockServer(), cache: cache)

        #expect(coordinator.cursors == nil)
        #expect(coordinator.store.rows.isEmpty)
        #expect(coordinator.store.conversationsByID.isEmpty)
        #expect(coordinator.store.freshness == .unvalidated)
    }

    @Test func sameRevisionConversationUpdatePersistsForRelaunch() async throws {
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()
        let model = DecisionModel(
            store: coordinator.store, itemID: "item-spec_approval", onConclusion: { _ in })
        await model.validate()

        await model.submitDiscuss(message: "Preserve this acknowledged message.")

        let relaunched = makeCoordinator(server: server, cache: cache)
        let item = try #require(relaunched.store.snapshotsByID["item-spec_approval"])
        let conversation = try #require(relaunched.store.conversation(for: item.item))
        #expect(conversation.conversation.status == .awaiting_agent)
        #expect(conversation.conversation.messages.last?.author == .user)
        #expect(conversation.conversation.messages.last?.body == "Preserve this acknowledged message.")
    }

    @Test func unchangedHeartbeatDoesNotRewriteTheCache() async {
        let cache = CountingCacheStore()
        let coordinator = makeCoordinator(server: MockServer(), cache: cache)
        await coordinator.bootstrap()
        let savesAfterBootstrap = cache.saveCount

        await coordinator.heartbeat()

        #expect(savesAfterBootstrap == 1)
        #expect(cache.saveCount == savesAfterBootstrap)
    }

    @Test func runAndTimelinePartialReadsDoNotMarkTheCacheCurrent() async throws {
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()
        let before = try #require(coordinator.cursors)

        await server.advanceRun(id: RunFixtures.activeRunID)
        await coordinator.refreshRuns()
        await coordinator.refreshTimeline(for: RunFixtures.activeRunID)

        let partial = try #require(coordinator.cursors)
        #expect(partial.lastFullSnapshotRevision == before.lastFullSnapshotRevision)
        #expect(partial.highestObservedServerRevision > partial.lastFullSnapshotRevision)
        #expect(coordinator.store.freshness == .unvalidated)
        #expect(coordinator.timelinesByRunID[RunFixtures.activeRunID] != nil)
        #expect(coordinator.timelineLoadStates[RunFixtures.activeRunID] == .loaded)
        #expect(cache.load()?.runTimelines.map(\.run_id) == [RunFixtures.activeRunID])

        await coordinator.heartbeat()
        let converged = try #require(coordinator.cursors)
        #expect(converged.lastFullSnapshotRevision == converged.highestObservedServerRevision)
    }

    @Test func emptyRunListBootstrapsAfterTheServerRevisionAdvances() async throws {
        let server = MockServer(runs: [])
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let before = try #require(coordinator.cursors)

        await server.advance(itemID: AttentionFixtures.defaultInbox()[0].item.id)
        await coordinator.refreshRuns()

        let after = try #require(coordinator.cursors)
        #expect(after.lastFullSnapshotRevision > before.lastFullSnapshotRevision)
        #expect(after.highestObservedServerRevision > before.highestObservedServerRevision)
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func timelineNotFoundStopsLoading() async {
        let server = MockServer(timelines: [])
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()

        await coordinator.refreshTimeline(for: RunFixtures.activeRunID)

        #expect(coordinator.timelinesByRunID[RunFixtures.activeRunID] == nil)
        #expect(coordinator.timelineLoadStates[RunFixtures.activeRunID] == .unavailable)
    }

    @Test func timelineResponseInFlightAcrossEpochChangeIsDiscarded() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operationID in
            if operationID == "getRunTimeline" {
                await reached.open()
                await release.wait()
            }
        }

        let refresh = Task { await coordinator.refreshTimeline(for: RunFixtures.activeRunID) }
        await reached.wait()
        await server.rotateEpoch(revision: 1)
        await coordinator.heartbeat()
        await release.open()
        await refresh.value

        #expect(coordinator.timelinesByRunID.isEmpty)
    }

    @Test func timelineResponseMayFinishAcrossOrdinaryHeartbeat() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operationID in
            if operationID == "getRunTimeline" {
                await reached.open()
                await release.wait()
            }
        }

        let refresh = Task { await coordinator.refreshTimeline(for: RunFixtures.activeRunID) }
        await reached.wait()
        await coordinator.heartbeat()
        await release.open()
        await refresh.value

        #expect(coordinator.timelinesByRunID[RunFixtures.activeRunID] != nil)
        #expect(coordinator.timelineLoadStates[RunFixtures.activeRunID] == .loaded)
    }

    @Test func staleRunFailureCannotOverwriteReplacementFreshness() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operationID in
            if operationID == "listRuns" {
                await reached.open()
                await release.wait()
                throw InjectedFailure()
            }
        }

        let refresh = Task { await coordinator.refreshRuns() }
        await reached.wait()
        await server.rotateEpoch(revision: 1)
        await coordinator.heartbeat()
        await release.open()
        await refresh.value

        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func canceledTimelineRequestIsNotAnOutage() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let reached = AsyncGate()
        await server.setBeforeRespond { operationID in
            if operationID == "getRunTimeline" {
                await reached.open()
                try await Task.sleep(for: .seconds(30))
            }
        }

        let refresh = Task { await coordinator.refreshTimeline(for: RunFixtures.activeRunID) }
        await reached.wait()
        refresh.cancel()
        await refresh.value

        #expect(coordinator.store.freshness == .fresh)
        #expect(coordinator.timelineLoadStates[RunFixtures.activeRunID] == .idle)
    }

    @Test func sameEpochBootstrapKeepsALoadedTimeline() async throws {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        await coordinator.refreshTimeline(for: RunFixtures.activeRunID)
        #expect(coordinator.timelinesByRunID[RunFixtures.activeRunID] != nil)
        let before = try #require(coordinator.cursors)

        // An unrelated advance makes the next heartbeat bootstrap; the
        // bootstrap no longer discards the timeline it did not carry.
        await server.advance(itemID: AttentionFixtures.defaultInbox()[0].item.id)
        await coordinator.heartbeat()

        let after = try #require(coordinator.cursors)
        #expect(after.lastFullSnapshotRevision > before.lastFullSnapshotRevision)
        #expect(coordinator.timelinesByRunID[RunFixtures.activeRunID] != nil)
    }

    @Test func steadyRunActivityNeverDropsTheTimeline() async throws {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        await coordinator.refreshTimeline(for: RunFixtures.activeRunID)
        let baseCount = try #require(
            coordinator.timelinesByRunID[RunFixtures.activeRunID]
        ).milestones.count

        for round in 1...3 {
            await server.recordMilestone(runID: RunFixtures.activeRunID, kind: .invocation_started)
            // The recorded event advances the revision, so `refresh` bootstraps
            // every round; the retained timeline must survive each one.
            await coordinator.refresh()
            #expect(coordinator.timelinesByRunID[RunFixtures.activeRunID] != nil)
            await coordinator.refreshTimeline(for: RunFixtures.activeRunID)
            let count = try #require(
                coordinator.timelinesByRunID[RunFixtures.activeRunID]
            ).milestones.count
            #expect(count == baseCount + round)
        }
    }

    @Test func bootstrapDropsTimelinesOfRunsNoLongerListed() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        await coordinator.refreshTimeline(for: RunFixtures.activeRunID)
        #expect(coordinator.timelinesByRunID[RunFixtures.activeRunID] != nil)

        await server.setBootstrapTransform { snapshot in
            var snapshot = snapshot
            snapshot.runs = snapshot.runs.filter { $0.run.id != RunFixtures.activeRunID }
            return snapshot
        }
        await server.advance(itemID: AttentionFixtures.defaultInbox()[0].item.id)
        await coordinator.heartbeat()

        #expect(coordinator.timelinesByRunID[RunFixtures.activeRunID] == nil)
    }

    @Test func bootstrapCarriesTasksAndDropsUnlistedTaskTimelines() async throws {
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()
        let taskRevision = try #require(coordinator.cursors).highestObservedServerRevision
        let projectedTasks = TaskFixtures.defaultTasks().map { snapshot in
            var projected = snapshot
            projected.entity_version = taskRevision
            projected.as_of_revision = taskRevision
            return projected
        }
        #expect(coordinator.tasks == projectedTasks)
        let taskID = try #require(
            coordinator.tasks.first { $0.task.run_ids.contains(RunFixtures.activeRunID) }
        ).task.id

        await coordinator.refreshTaskTimeline(for: taskID)
        #expect(coordinator.taskTimelinesByTaskID[taskID]?.task_id == taskID)
        #expect(coordinator.taskTimelineLoadStates[taskID] == .loaded)
        #expect(cache.load()?.taskTimelines.map(\.task_id) == [taskID])

        // A same-epoch bootstrap replaces the task list and keeps only the
        // timelines of tasks it still lists, the rule the run timelines follow.
        await server.setBootstrapTransform { snapshot in
            var snapshot = snapshot
            snapshot.tasks = snapshot.tasks.filter { $0.task.id != taskID }
            return snapshot
        }
        await server.advance(itemID: AttentionFixtures.defaultInbox()[0].item.id)
        await coordinator.heartbeat()

        #expect(!coordinator.tasks.contains { $0.task.id == taskID })
        #expect(coordinator.tasks.count == TaskFixtures.defaultTasks().count - 1)
        #expect(coordinator.taskTimelinesByTaskID[taskID] == nil)
        #expect(coordinator.taskTimelineLoadStates[taskID] == nil)
        #expect(cache.load()?.taskTimelines.isEmpty == true)
    }

    @Test func relaunchRestoresTasksAndTaskTimelinesFromTheCache() async throws {
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()
        let taskID = try #require(
            coordinator.tasks.first { $0.task.run_ids.contains(RunFixtures.activeRunID) }
        ).task.id
        await coordinator.refreshTaskTimeline(for: taskID)

        let relaunched = makeCoordinator(server: server, cache: cache)

        #expect(relaunched.tasks == coordinator.tasks)
        #expect(relaunched.taskTimelinesByTaskID == coordinator.taskTimelinesByTaskID)
        #expect(relaunched.taskTimelineLoadStates.isEmpty)
    }

    @Test func taskTimelineNotFoundStopsLoading() async throws {
        let server = MockServer(tasks: [])
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        #expect(coordinator.tasks.isEmpty)
        let taskID = try #require(TaskFixtures.defaultTasks().first).task.id

        await coordinator.refreshTaskTimeline(for: taskID)

        #expect(coordinator.taskTimelinesByTaskID[taskID] == nil)
        #expect(coordinator.taskTimelineLoadStates[taskID] == .unavailable)
    }

    @Test func aTimelineResponseDroppedByABootstrapIsNotLeftLoading() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operationID in
            if operationID == "getRunTimeline" {
                await reached.open()
                await release.wait()
            }
        }

        let refresh = Task { await coordinator.refreshTimeline(for: RunFixtures.activeRunID) }
        await reached.wait()
        // A same-epoch bootstrap replaces the cache while the read is in
        // flight, so its response is dropped. It is still the newest request,
        // so nothing else clears the `.loading` set on entry.
        await server.advanceRun(id: RunFixtures.activeRunID)
        await coordinator.heartbeat()
        await release.open()
        await refresh.value

        #expect(coordinator.timelineLoadStates[RunFixtures.activeRunID] == .idle)
    }

    /// A blocking system-health item with a backup-encryption waiver, so a
    /// backup-health change moves `unattended_operation` without moving the
    /// revision: the heartbeat then bootstraps at an unchanged revision.
    private func backupWaiverServer() -> MockServer {
        var item = AttentionFixtures.fixture(type: .system_health)
        item.item.posture = .init(value1: .blocking)
        item.item.blocking_supersession = .init(
            value1: .init(kind: .backup_encryption_waiver, repository_id: 424_242))
        return MockServer(items: [item])
    }

    @Test func aRunTimelineReadDroppedByASameRevisionBootstrapIsReissued() async throws {
        let server = backupWaiverServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let cursors = coordinator.cursors
        func requestKey() throws -> RunTimelineView.TimelineRequestKey {
            let snapshot = try #require(coordinator.runs.first { $0.run.id == RunFixtures.activeRunID })
            return RunTimelineView.TimelineRequestKey(
                snapshot: snapshot, cursors: coordinator.cursors, cacheGeneration: coordinator.cacheGeneration)
        }
        let keyBefore = try requestKey()
        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operationID in
            if operationID == "getRunTimeline" {
                await reached.open()
                await release.wait()
            }
        }

        let refresh = Task { await coordinator.refreshTimeline(for: RunFixtures.activeRunID) }
        await reached.wait()
        await server.setBackupHealthy(false)
        // The view reads the generation in its body; the bootstrap must
        // notify that read, or the changed key never reaches `.task(id:)`.
        await confirmation { generationChanged in
            withObservationTracking {
                _ = coordinator.cacheGeneration
            } onChange: {
                generationChanged()
            }
            await coordinator.heartbeat()
        }
        await server.setBeforeRespond(nil)
        await release.open()
        await refresh.value

        // No revision moved, so only the cache generation tells the view's
        // `.task(id:)` to reissue the read the bootstrap dropped.
        #expect(coordinator.cursors == cursors)
        #expect(coordinator.timelineLoadStates[RunFixtures.activeRunID] == .idle)
        #expect(try requestKey() != keyBefore)
        await coordinator.refreshTimeline(for: RunFixtures.activeRunID)
        #expect(coordinator.timelineLoadStates[RunFixtures.activeRunID] == .loaded)

        // A heartbeat that adopts nothing leaves the key alone, so the view
        // does not refetch on every beat.
        let keyAfterReissue = try requestKey()
        await coordinator.heartbeat()
        #expect(try requestKey() == keyAfterReissue)
    }

    @Test func aTaskTimelineReadDroppedByASameRevisionBootstrapIsReissued() async throws {
        let server = backupWaiverServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let cursors = coordinator.cursors
        let taskID = try #require(
            coordinator.tasks.first { $0.task.run_ids.contains(RunFixtures.activeRunID) }
        ).task.id
        func requestKey() throws -> TaskPageView.TimelineRequestKey {
            let snapshot = try #require(coordinator.tasks.first { $0.task.id == taskID })
            return TaskPageView.TimelineRequestKey(
                snapshot: snapshot, cursors: coordinator.cursors, cacheGeneration: coordinator.cacheGeneration)
        }
        let keyBefore = try requestKey()
        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operationID in
            if operationID == "getTaskTimeline" {
                await reached.open()
                await release.wait()
            }
        }

        let refresh = Task { await coordinator.refreshTaskTimeline(for: taskID) }
        await reached.wait()
        await server.setBackupHealthy(false)
        await coordinator.heartbeat()
        await server.setBeforeRespond(nil)
        await release.open()
        await refresh.value

        #expect(coordinator.cursors == cursors)
        #expect(coordinator.taskTimelineLoadStates[taskID] == .idle)
        #expect(try requestKey() != keyBefore)
        await coordinator.refreshTaskTimeline(for: taskID)
        #expect(coordinator.taskTimelineLoadStates[taskID] == .loaded)
    }

    @Test func partialRefetchAdvancesOnlyTheObservedCursor() async throws {
        // Test 11, client half: a concurrent write refetched item-by-item
        // must not mark the whole cache current; the heartbeat then finds
        // the gap and only the bootstrap closes it.
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let before = try #require(coordinator.cursors)

        await server.advance(itemID: "item-spec_approval")
        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")
        await model.validate()

        let partial = try #require(coordinator.cursors)
        #expect(partial.lastFullSnapshotRevision == before.lastFullSnapshotRevision)
        #expect(partial.highestObservedServerRevision > partial.lastFullSnapshotRevision)

        await coordinator.heartbeat()

        let converged = try #require(coordinator.cursors)
        #expect(converged.lastFullSnapshotRevision == converged.highestObservedServerRevision)
        #expect(converged.lastFullSnapshotRevision > before.lastFullSnapshotRevision)
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func epochChangePreservesDurableSubmissionWhenReplacementSaveFails() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let cache = FailingCacheStore(failSaves: false)
        let coordinator = SyncCoordinator(client: client, cache: cache)
        await coordinator.refresh()
        let command = Components.Schemas.ClientCommand(
            command_id: "saved-before-restore", device_id: "device-mock",
            payload: .submit_task(.init(kind: .submit_task, project_id: "project-1", source: "Saved work")))
        #expect(coordinator.retainTaskSubmission(command))
        cache.failSaves = true
        await server.rotateEpoch()
        await coordinator.heartbeat()
        let restored = SyncCoordinator(client: client, cache: cache)
        #expect(restored.pendingTaskSubmissions == [command.command_id: command])
        #expect(restored.store.freshness == .unvalidated)
    }

    @Test func epochChangeDiscardsTheCacheAndBootstraps() async throws {
        // Test 8, client half: a restored daemon issues a new epoch; the
        // client discards its cache and cursors — even though they sit
        // ahead of the restored revision — and bootstraps fresh.
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()
        await server.advance(itemID: "item-spec_approval")
        await coordinator.heartbeat()
        let before = try #require(coordinator.cursors)

        await server.rotateEpoch(revision: 1)
        await coordinator.heartbeat()

        let after = try #require(coordinator.cursors)
        #expect(after.syncEpoch != before.syncEpoch)
        // The dead epoch's cursors are gone, not compared: the new pair
        // adopts the restored revision even though it runs behind.
        #expect(after.lastFullSnapshotRevision < before.lastFullSnapshotRevision)
        #expect(after.highestObservedServerRevision == after.lastFullSnapshotRevision)
        #expect(coordinator.store.freshness == .fresh)
        #expect(cache.load()?.cursors?.syncEpoch == after.syncEpoch)
    }

    @Test func aDeadEpochIsEvictedEvenWhenTheRebootstrapFails() async throws {
        // §5.14 cache eviction on epoch change: the rows are dead the
        // moment the heartbeat reports a new epoch, so an outage during
        // the re-bootstrap must not keep rendering (or persisting)
        // pre-restore state.
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()
        #expect(!coordinator.store.rows.isEmpty)

        let taskID = try #require(coordinator.tasks.first).task.id
        await coordinator.refreshTaskTimeline(for: taskID)
        #expect(coordinator.taskTimelinesByTaskID[taskID] != nil)

        await server.rotateEpoch()
        await server.setBeforeRespond { operationID in
            if operationID == "getSyncBootstrap" { throw MockOutage() }
        }
        await coordinator.heartbeat()

        #expect(coordinator.store.rows.isEmpty)
        #expect(coordinator.runs.isEmpty)
        #expect(coordinator.schedules.isEmpty)
        #expect(coordinator.timelinesByRunID.isEmpty)
        #expect(coordinator.tasks.isEmpty)
        #expect(coordinator.taskTimelinesByTaskID.isEmpty)
        #expect(coordinator.cursors == nil)
        #expect(cache.load() == nil)
        #expect(coordinator.store.freshness == .unreachable)

        await server.setBeforeRespond(nil)
        await coordinator.heartbeat()
        #expect(coordinator.store.freshness == .fresh)
        #expect(!coordinator.store.rows.isEmpty)
    }

    @Test func launchingFromTheCacheRendersRowsWithoutClaimingFreshness() async throws {
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let first = makeCoordinator(server: server, cache: cache)
        await first.bootstrap()

        // A new session over the same cache: rows render before any
        // network call, but nothing claims they are current.
        let second = makeCoordinator(server: server, cache: cache)
        #expect(second.store.rows.count == first.store.rows.count)
        #expect(second.cursors == first.cursors)
        #expect(second.store.freshness == .unvalidated)

        await second.heartbeat()
        #expect(second.store.freshness == .fresh)
    }

    @Test func unreachableDaemonDegradesToTheBannerAndRecovers() async throws {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let rows = coordinator.store.rows

        await server.setBeforeRespond { _ in throw MockOutage() }
        await coordinator.heartbeat()

        // The cached view survives; only the freshness claim changes.
        #expect(coordinator.store.freshness == .unreachable)
        #expect(coordinator.store.rows == rows)

        await server.setBeforeRespond(nil)
        await coordinator.heartbeat()
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func reachableDaemonWithFailingReadsSurfacesSyncFailing() async throws {
        // A non-401 answered failure on any of the four sync reads is a
        // reachable-but-failing daemon: a state distinct from unreachable
        // (which is a transport outage, still asserted separately above),
        // keeping the cache readable and recovering to fresh on the next
        // good round.
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let rows = coordinator.store.rows

        func force(_ operationID: String) async {
            await server.setBeforeRespond { op in
                if op == operationID { throw MockServer.ForcedStatus(500) }
            }
        }
        func recover() async {
            await server.setBeforeRespond(nil)
            await coordinator.heartbeat()
            #expect(coordinator.store.freshness == .fresh)
        }

        await force("getSyncBootstrap")
        await coordinator.bootstrap()
        #expect(coordinator.store.freshness == .syncFailing)
        #expect(coordinator.store.rows == rows)
        await recover()

        await force("getSyncRevision")
        await coordinator.heartbeat()
        #expect(coordinator.store.freshness == .syncFailing)
        await recover()

        await force("listRuns")
        await coordinator.refreshRuns()
        #expect(coordinator.store.freshness == .syncFailing)
        await recover()

        await force("getRunTimeline")
        await coordinator.refreshTimeline(for: RunFixtures.activeRunID)
        #expect(coordinator.store.freshness == .syncFailing)
        #expect(coordinator.timelineLoadStates[RunFixtures.activeRunID] == .unavailable)
        await recover()
    }

    @Test func aPartialReadAtANewerRevisionKeepsAFailingSyncState() async throws {
        // A timeline read that succeeds at a newer revision proves one read,
        // not a sync round (#1947). It advances the observed cursor but
        // leaves the failure on screen; the cursor gap makes the next good
        // round bootstrap back to fresh.
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()

        func check(_ expected: InboxStore.Freshness, failingSyncReadsWith error: any Error) async throws {
            // Only the sync reads fail, so the timeline read succeeds.
            await server.setBeforeRespond { op in
                if op == "getSyncRevision" || op == "getSyncBootstrap" { throw error }
            }
            await coordinator.heartbeat()
            #expect(coordinator.store.freshness == expected)

            await server.advanceRun(id: RunFixtures.activeRunID)
            await coordinator.refreshTimeline(for: RunFixtures.activeRunID)
            #expect(coordinator.timelineLoadStates[RunFixtures.activeRunID] == .loaded)
            #expect(coordinator.store.freshness == expected)
            let partial = try #require(coordinator.cursors)
            #expect(partial.highestObservedServerRevision > partial.lastFullSnapshotRevision)

            await server.setBeforeRespond(nil)
            await coordinator.heartbeat()
            #expect(coordinator.store.freshness == .fresh)
            let recovered = try #require(coordinator.cursors)
            #expect(recovered.lastFullSnapshotRevision == partial.highestObservedServerRevision)
        }

        try await check(.unreachable, failingSyncReadsWith: MockOutage())
        try await check(.syncFailing, failingSyncReadsWith: MockServer.ForcedStatus(500))
        try await check(.unauthenticated, failingSyncReadsWith: MockServer.ForcedStatus(401))
    }

    @Test func aDaemonWhoseFloorIsAboveThisAppStopsEveryReadButHealth() async throws {
        // #3109: a daemon whose floor is above this app's level refuses
        // nothing itself; the app reads only /health, publishes the verdict,
        // and sends nothing else until a round finds the two compatible.
        let level = APIContract.compatibilityLevel
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.refresh()
        #expect(coordinator.store.freshness == .fresh)

        // A decision whose response was lost waits, unresolved, for its
        // resend; the refusal must leave it queued and send nothing for it.
        await server.setAfterRespond { op in
            if op == "submitCommand" { throw MockOutage() }
        }
        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")
        await model.validate()
        await model.submit(.approve)
        await server.setAfterRespond(nil)
        let pending = try #require(coordinator.store.pendingCommandsByItemID["item-spec_approval"])
        #expect(pending.state == .unresolved)
        await coordinator.refresh()
        let rows = coordinator.store.rows

        let operations = OperationRecorder()
        await server.setBeforeRespond { op in await operations.append(op) }
        await server.setHealthCompatibility(level: level + 2, floor: level + 1)
        let endedFresh = await coordinator.refreshAfterCommit()
        #expect(!endedFresh)
        let refusal = InboxStore.Freshness.incompatible(.appBelowFloor(floor: level + 1, daemonVersion: "mock"))
        #expect(coordinator.store.freshness == refusal)
        await coordinator.refresh()
        #expect(await operations.recorded == ["getHealth", "getHealth"])
        // The cache stays on disk for when sync resumes; only the screen
        // stops showing it. The unresolved command stays queued.
        #expect(coordinator.store.rows == rows)
        #expect(coordinator.store.pendingCommandsByItemID["item-spec_approval"] == pending)

        // A daemon that no longer answers keeps the refusal and still
        // reads nothing else.
        await server.setBeforeRespond { op in
            await operations.append(op)
            throw MockOutage()
        }
        await coordinator.refresh()
        #expect(coordinator.store.freshness == refusal)
        #expect(await operations.recorded == ["getHealth", "getHealth", "getHealth"])

        // Once the daemon serves this app's level again, the next round
        // syncs with no relaunch.
        await server.setBeforeRespond(nil)
        await server.setHealthCompatibility(level: level + 2, floor: level)
        #expect(await coordinator.refreshAfterCommit())
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func aFailingReadNoLongerStandsInForAnIncompatibility() async throws {
        // A sync read that fails while /health reports a compatible daemon
        // stays a sync failure, and a refusal published by one round is not
        // replaced by a later failing read from outside a round: only a
        // round's health read sets or clears it.
        let level = APIContract.compatibilityLevel
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.refresh()

        await server.setBeforeRespond { op in
            if op == "getSyncBootstrap" || op == "getSyncRevision" { throw MockServer.ForcedStatus(500) }
        }
        await coordinator.bootstrap()
        #expect(coordinator.store.freshness == .syncFailing)

        await server.setBeforeRespond(nil)
        await server.setHealthCompatibility(level: level + 1, floor: level + 1)
        await coordinator.refresh()
        let refusal = InboxStore.Freshness.incompatible(.appBelowFloor(floor: level + 1, daemonVersion: "mock"))
        #expect(coordinator.store.freshness == refusal)

        await server.setBeforeRespond { _ in throw MockServer.ForcedStatus(500) }
        await coordinator.refreshRuns()
        await coordinator.bootstrap()
        #expect(coordinator.store.freshness == refusal)

        // A revoked answer landing behind the refusal, from a read or from a
        // model's command, doesn't reopen the inbox either.
        await server.setBeforeRespond { _ in throw MockServer.ForcedStatus(401) }
        await coordinator.bootstrap()
        coordinator.store.publish(.unauthenticated)
        #expect(coordinator.store.freshness == refusal)
    }

    @Test func aDaemonBelowThisAppsLevelNeedsAnUpdateAndResumesWhenUpdated() async throws {
        // #3109: an app's minimum daemon level is its own level. A daemon
        // below it gets the daemon-needs-an-update refusal and no other
        // read; once it reports a compatible level, the next round syncs
        // with no relaunch.
        let level = APIContract.compatibilityLevel
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        coordinator.appCompatibilityLevel = level + 1

        let operations = OperationRecorder()
        await server.setBeforeRespond { op in await operations.append(op) }
        await coordinator.refresh()
        #expect(
            coordinator.store.freshness
                == .incompatible(.daemonBelowLevel(level: level, daemonVersion: "mock")))
        #expect(await operations.recorded == ["getHealth"])

        await server.setBeforeRespond(nil)
        await server.setHealthCompatibility(level: level + 1, floor: level)
        #expect(await coordinator.refreshAfterCommit())
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func aCompatibleDaemonSyncsWhateverItsDigest() async throws {
        // #3109: a digest difference alone is never a refusal. A daemon on
        // another spec at this app's level, with features this app knows
        // left off, syncs with those features off; so does a newer daemon
        // whose floor still admits this app.
        let level = APIContract.compatibilityLevel
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await server.setHealthContractDigest("sha256:" + String(repeating: "a", count: 64))
        await server.setHealthFeatures([.parked_task_move])
        await coordinator.refresh()
        #expect(coordinator.store.freshness == .fresh)
        #expect(coordinator.daemonFeatures == [.parked_task_move])

        await server.setHealthCompatibility(level: level + 3, floor: level)
        await coordinator.refresh()
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func aDaemonThatOmitsItsLevelReadsAsLevelZero() async throws {
        // A daemon built before #3109 reports neither field; each reads as
        // 0, so it serves a level-0 app and is too old for a level-1 one.
        let server = MockServer()
        await server.setHealthCompatibility(level: nil, floor: nil)
        let current = makeCoordinator(server: server)
        current.appCompatibilityLevel = 0
        await current.refresh()
        #expect(current.store.freshness == .fresh)

        let newer = makeCoordinator(server: server)
        newer.appCompatibilityLevel = 1
        await newer.refresh()
        #expect(newer.store.freshness == .incompatible(.daemonBelowLevel(level: 0, daemonVersion: "mock")))
    }

    @Test func answered200WithUndecodableBodySurfacesSyncFailing() async throws {
        // Schema skew: the daemon answers 200 but the body does not match
        // this client's schema, so `ok.body.json` throws. That is an
        // answered-but-failing read, not a transport outage, and must
        // reach syncFailing on every path rather than falling into the
        // transport catch. ForcedStatus(200) pairs a 200 with an
        // error-shaped body the sync/run schemas cannot decode.
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let rows = coordinator.store.rows

        func force(_ operationID: String) async {
            await server.setBeforeRespond { op in
                if op == operationID { throw MockServer.ForcedStatus(200) }
            }
        }
        func recover() async {
            await server.setBeforeRespond(nil)
            await coordinator.heartbeat()
            #expect(coordinator.store.freshness == .fresh)
        }

        await force("getSyncBootstrap")
        await coordinator.bootstrap()
        #expect(coordinator.store.freshness == .syncFailing)
        #expect(coordinator.store.rows == rows)
        await recover()

        await force("getSyncRevision")
        await coordinator.heartbeat()
        #expect(coordinator.store.freshness == .syncFailing)
        await recover()

        await force("listRuns")
        await coordinator.refreshRuns()
        #expect(coordinator.store.freshness == .syncFailing)
        await recover()

        await force("getRunTimeline")
        await coordinator.refreshTimeline(for: RunFixtures.activeRunID)
        #expect(coordinator.store.freshness == .syncFailing)
        #expect(coordinator.timelineLoadStates[RunFixtures.activeRunID] == .unavailable)
        await recover()
    }

    /// #1266: every round reads the daemon's features, which catches a daemon
    /// restarted on another build, a change that moves neither the sync epoch
    /// nor the revision. A daemon that omits the list serves none of them,
    /// and a read that fails keeps the last answered set.
    @Test func eachRoundReadsFeaturesAndKeepsTheLastSetOnAFailedRead() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        #expect(coordinator.daemonFeatures.isEmpty)
        await coordinator.refresh()
        #expect(coordinator.daemonFeatures == Set(MockServer.servedFeatures))

        await server.setHealthFeatures(nil)
        await coordinator.refresh()
        #expect(coordinator.daemonFeatures.isEmpty)

        await server.setHealthFeatures([.parked_task_move])
        await coordinator.refresh()
        #expect(coordinator.daemonFeatures == [.parked_task_move])
        await server.setHealthFeatures([])
        await server.setHealthAvailable(false)
        await coordinator.refresh()
        #expect(coordinator.daemonFeatures == [.parked_task_move])
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func anUndeclaredAttentionTypeSyncsAsUnknown() async throws {
        // Responses tolerate additive change (#1266): a type a newer daemon
        // adds decodes as unknown instead of failing the whole sync read.
        let server = MockServer()
        // swift-format-ignore: NeverForceUnwrap
        let client = Client(
            serverURL: URL(string: "https://freeside.invalid")!,
            transport: NewerAttentionTypeTransport(base: MockServerTransport(server: server)))
        let coordinator = SyncCoordinator(client: client, cache: InMemoryCacheStore())
        await coordinator.bootstrap()
        #expect(coordinator.store.freshness == .fresh)
        let newer = coordinator.store.rows.filter { $0.item._type == .unknown }
        #expect(newer.map(\.item.id) == ["item-spec_approval"])
    }

    @Test func rejectedCredentialSurfacesAsUnauthenticated() async throws {
        // An enforcing server with no credential: every sync read is
        // 401, which is a distinct honest state (revoked or unpaired),
        // never a generic outage.
        let coordinator = makeCoordinator(server: MockServer(authMode: .enforcing))
        await coordinator.heartbeat()
        #expect(coordinator.store.freshness == .unauthenticated)
    }

    @Test func aStaleBootstrapResponseNeverWinsOverANewerRound() async throws {
        // Refute-first finding: a bootstrap response held open across a
        // restore must not land late and win the cache back for the
        // dead epoch. Only the newest sync round may adopt.
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)

        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setAfterRespond { operationID in
            if operationID == "getSyncBootstrap" {
                await reached.open()
                await release.wait()
            }
        }
        // The stale round: its epoch-1 snapshot is computed, its
        // response held open.
        let stale = Task { await coordinator.bootstrap() }
        await reached.wait()
        await server.setAfterRespond(nil)

        // The restore lands and a newer round adopts the new epoch.
        await server.rotateEpoch()
        await coordinator.bootstrap()
        let adopted = try #require(coordinator.cursors)

        await release.open()
        await stale.value

        #expect(coordinator.cursors == adopted)
        #expect(cache.load()?.cursors == adopted)
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func aBootstrapOlderThanAPartialReadRefetchesBeforeAdopting() async throws {
        // A bootstrap is canonical only at the revision it read. If a
        // same-epoch partial run read reaches a later revision while that
        // response is delayed, the old bootstrap must not replace it and call
        // the cache fresh.
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let before = try #require(coordinator.cursors)

        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setAfterRespond { operationID in
            if operationID == "getSyncBootstrap" {
                await reached.open()
                await release.wait()
            }
        }
        let stale = Task { await coordinator.bootstrap() }
        await reached.wait()
        await server.setAfterRespond(nil)

        await server.advanceRun(id: RunFixtures.activeRunID)
        await coordinator.refreshRuns()
        let partial = try #require(coordinator.cursors)
        #expect(partial.highestObservedServerRevision > before.lastFullSnapshotRevision)

        await release.open()
        await stale.value

        let adopted = try #require(coordinator.cursors)
        #expect(adopted.lastFullSnapshotRevision == adopted.highestObservedServerRevision)
        #expect(adopted.lastFullSnapshotRevision == partial.highestObservedServerRevision)
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func anOvertakenBootstrapLeavesAFailingStateToItsRetry() async throws {
        // Rejecting an overtaken bootstrap is not a successful round, so it
        // must not clear a failing state either (#1947): the retry bootstrap
        // decides what the state becomes.
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        await server.setBeforeRespond { op in
            if op == "getSyncRevision" { throw MockServer.ForcedStatus(500) }
        }
        await coordinator.heartbeat()
        #expect(coordinator.store.freshness == .syncFailing)

        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setAfterRespond { operationID in
            if operationID == "getSyncBootstrap" {
                await reached.open()
                await release.wait()
            }
        }
        let stale = Task { await coordinator.bootstrap() }
        await reached.wait()
        await server.setAfterRespond(nil)

        await server.advanceRun(id: RunFixtures.activeRunID)
        await coordinator.refreshRuns()
        #expect(coordinator.store.freshness == .syncFailing)

        // Hold the retry so the state between rejection and retry shows.
        let retryReached = AsyncGate()
        let retryRelease = AsyncGate()
        await server.setBeforeRespond { operationID in
            if operationID == "getSyncBootstrap" {
                await retryReached.open()
                await retryRelease.wait()
            }
        }
        await release.open()
        await retryReached.wait()
        #expect(coordinator.store.freshness == .syncFailing)

        await retryRelease.open()
        await stale.value
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func aRoundWhoseRunListAdvancesRetriesAFailedOpeningHeartbeat() async throws {
        // A partial read no longer demotes a failing state (#1947), so the
        // round cannot rely on that demotion to reach its closing heartbeat.
        // A run list that answered at a newer revision still earns the
        // retry, and the round can end fresh, as before.
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        await server.advanceRun(id: RunFixtures.activeRunID)

        let failOnce = OneShot()
        await server.setBeforeRespond { op in
            if op == "getSyncRevision", await failOnce.fire() { throw MockServer.ForcedStatus(500) }
        }
        #expect(await coordinator.refreshAfterCommit())
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func aHeartbeatOlderThanAPartialReadBootstrapsBeforeFreshness() async throws {
        // A heartbeat's server revision is only the value it captured. If a
        // partial read reaches a newer revision before that response returns,
        // the heartbeat must inspect the live cursor and bootstrap instead of
        // restoring a false .fresh state.
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let before = try #require(coordinator.cursors)

        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setAfterRespond { operationID in
            if operationID == "getSyncRevision" {
                await reached.open()
                await release.wait()
            }
        }
        let heartbeat = Task { await coordinator.heartbeat() }
        await reached.wait()
        await server.setAfterRespond(nil)

        await server.advanceRun(id: RunFixtures.activeRunID)
        await coordinator.refreshRuns()
        let partial = try #require(coordinator.cursors)
        #expect(partial.highestObservedServerRevision > before.lastFullSnapshotRevision)

        await release.open()
        await heartbeat.value

        let converged = try #require(coordinator.cursors)
        #expect(converged.lastFullSnapshotRevision == converged.highestObservedServerRevision)
        #expect(converged.lastFullSnapshotRevision == partial.highestObservedServerRevision)
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func resolveOnOneDeviceConvergesTheOther() async throws {
        // Test 1, client half: device A resolves; device B's heartbeat
        // finds the gap and its bootstrap converges on the same state.
        let server = MockServer()
        let deviceA = makeCoordinator(server: server)
        let deviceB = makeCoordinator(server: server)
        await deviceA.bootstrap()
        await deviceB.bootstrap()

        let model = DecisionModel(store: deviceA.store, itemID: "item-spec_approval")
        await model.validate()
        await model.submit(.approve)
        #expect(deviceA.store.snapshotsByID["item-spec_approval"]?.item.status == .resolved)
        #expect(deviceB.store.snapshotsByID["item-spec_approval"]?.item.status == .open)

        await deviceB.heartbeat()

        let converged = try #require(deviceB.store.snapshotsByID["item-spec_approval"])
        #expect(converged == deviceA.store.snapshotsByID["item-spec_approval"])
        // B is fully current again; A's own full-snapshot cursor lags by
        // design until its next heartbeat, its partial read having
        // advanced only the observed cursor.
        let cursorsB = try #require(deviceB.cursors)
        #expect(cursorsB.lastFullSnapshotRevision == cursorsB.highestObservedServerRevision)
        #expect(
            cursorsB.highestObservedServerRevision
                == deviceA.cursors?.highestObservedServerRevision)
    }

    @Test func anUnresolvedCommandSurvivesRelaunch() async throws {
        // #115, §5.14 test 4 across a restart: a command whose response
        // was lost keeps its retry affordance through a relaunch, and
        // the restored slot still blocks a second command for the item.
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let first = makeCoordinator(server: server, cache: cache)
        await first.bootstrap()

        await server.setAfterRespond { operationID in
            if operationID == "submitCommand" { throw MockOutage() }
        }
        let model = DecisionModel(store: first.store, itemID: "item-spec_approval")
        await model.validate()
        await model.submit(.approve)
        let entry = try #require(first.store.pendingCommandsByItemID["item-spec_approval"])
        #expect(entry.state == .unresolved)

        let second = makeCoordinator(server: server, cache: cache)
        let restored = try #require(
            second.store.pendingCommandsByItemID["item-spec_approval"])
        #expect(restored.command == entry.command)
        #expect(restored.state == .unresolved)
        #expect(
            second.store.registerPendingCommand(
                makeCommand(itemID: "item-spec_approval", commandID: "cmd-duplicate"))
                == .slotOccupied)
    }

    @Test func anInFlightEntryRestoresAsUnresolved() async throws {
        // A command persisted mid-flight has failed ambiguously by the
        // time a relaunch reads it: no task awaits its response, so only
        // the unresolved state (the retry affordance) is honest.
        let cache = InMemoryCacheStore()
        let first = makeCoordinator(server: MockServer(), cache: cache)
        #expect(first.store.registerPendingCommand(makeCommand(itemID: "item-x")) == .registered)
        #expect(cache.load()?.pendingCommands?["item-x"]?.state == .inFlight)

        let second = makeCoordinator(server: MockServer(), cache: cache)
        #expect(second.store.pendingCommandsByItemID["item-x"]?.state == .unresolved)
    }

    @Test func restoreDropsEntriesTheReGateRejects() async throws {
        // Decoded ledger fields are re-gated, never trusted (Codex P2 on
        // #125): another device's command must not occupy this device's
        // slots — after a re-pair its verbatim resend would die at the
        // daemon's device gate and clear a possibly committed outcome —
        // and a key naming a different item than its command must not
        // block that item. Only the consistent same-device entry lands.
        let cache = InMemoryCacheStore()
        try cache.save(
            CachedState(
                cursors: nil,
                attentionItems: [],
                pendingCommands: [
                    "item-mine": .init(
                        command: makeCommand(itemID: "item-mine"), state: .unresolved),
                    "item-foreign": .init(
                        command: makeCommand(
                            itemID: "item-foreign", commandID: "cmd-foreign",
                            deviceID: "device-old"),
                        state: .unresolved),
                    "item-mismatched": .init(
                        command: makeCommand(
                            itemID: "item-other", commandID: "cmd-mismatched"),
                        state: .unresolved),
                ]))
        let coordinator = makeCoordinator(server: MockServer(), cache: cache)

        #expect(coordinator.store.pendingCommandsByItemID.count == 1)
        #expect(coordinator.store.pendingCommandsByItemID["item-mine"] != nil)
    }

    @Test func aRestoredRetryReplaysTheRecordedResult() async throws {
        // #115 acceptance 2, recorded-result branch: the command
        // committed, its response was lost, the app restarted. The
        // restored verbatim resend is served the recorded result — no
        // second side effect — and the slot clears.
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let first = makeCoordinator(server: server, cache: cache)
        await first.bootstrap()

        await server.setAfterRespond { operationID in
            if operationID == "submitCommand" { throw MockOutage() }
        }
        let model = DecisionModel(store: first.store, itemID: "item-spec_approval")
        await model.validate()
        await model.submit(.approve)
        let lost = try #require(first.store.pendingCommandsByItemID["item-spec_approval"])
        await server.setAfterRespond(nil)

        let second = makeCoordinator(server: server, cache: cache)
        await second.bootstrap()
        let restored = DecisionModel(store: second.store, itemID: "item-spec_approval")
        await restored.validate()
        #expect(restored.canRetryLostResponse)

        await restored.retryLostResponse()

        #expect(restored.appliedRecord?.command_id == lost.command.command_id)
        #expect(second.store.pendingCommandsByItemID["item-spec_approval"] == nil)
        #expect(
            second.store.snapshotsByID["item-spec_approval"]?.item.status == .resolved)
    }

    @Test func aRestoredRetryAcceptsAuthoritativeRejection() async throws {
        // #115 acceptance 2, rejection branch: a restored command the
        // daemon never recorded, for an item it does not know, draws an
        // authoritative rejection on resend and the slot clears — the
        // decision was definitively not recorded, nothing to recover.
        let cache = InMemoryCacheStore()
        try cache.save(
            CachedState(
                cursors: nil,
                attentionItems: [],
                pendingCommands: [
                    "item-ghost": .init(
                        command: makeCommand(itemID: "item-ghost"), state: .unresolved)
                ]))
        let coordinator = makeCoordinator(server: MockServer(), cache: cache)
        let model = DecisionModel(store: coordinator.store, itemID: "item-ghost")
        #expect(model.canRetryLostResponse)

        await model.retryLostResponse()

        #expect(coordinator.store.pendingCommandsByItemID["item-ghost"] == nil)
        #expect(model.submissionError != nil)
    }

    @Test func aHeartbeatEpochDiscardPreservesTheLedger() async throws {
        // #115 acceptance 4 on the eager path: the heartbeat's epoch
        // mismatch evicts rows and cursors immediately, but commitment
        // is epoch-independent — the ledger survives the eviction, the
        // persisted file, and a relaunch inside the outage window.
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()

        await server.setAfterRespond { operationID in
            if operationID == "submitCommand" { throw MockOutage() }
        }
        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")
        await model.validate()
        await model.submit(.approve)
        #expect(coordinator.store.pendingCommandsByItemID["item-spec_approval"] != nil)
        await server.setAfterRespond(nil)

        await server.rotateEpoch()
        await server.setBeforeRespond { operationID in
            if operationID == "getSyncBootstrap" { throw MockOutage() }
        }
        await coordinator.heartbeat()

        #expect(coordinator.store.rows.isEmpty)
        #expect(coordinator.cursors == nil)
        let persisted = try #require(cache.load())
        #expect(persisted.cursors == nil)
        #expect(persisted.attentionItems.isEmpty)
        #expect(persisted.pendingCommands?["item-spec_approval"] != nil)

        let second = makeCoordinator(server: server, cache: cache)
        #expect(
            second.store.pendingCommandsByItemID["item-spec_approval"]?.state
                == .unresolved)
    }

    @Test func aBootstrapEpochDiscardPreservesTheLedger() async throws {
        // #115 acceptance 4 on the backstop path: an epoch change first
        // observed by a direct bootstrap discards and re-adopts in one
        // motion; the re-persisted cache carries the new cursors and the
        // surviving ledger together.
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()

        await server.setAfterRespond { operationID in
            if operationID == "submitCommand" { throw MockOutage() }
        }
        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")
        await model.validate()
        await model.submit(.approve)
        await server.setAfterRespond(nil)

        await server.rotateEpoch()
        await coordinator.bootstrap()

        let persisted = try #require(cache.load())
        #expect(persisted.cursors?.syncEpoch == coordinator.cursors?.syncEpoch)
        #expect(persisted.pendingCommands?["item-spec_approval"] != nil)
        #expect(
            coordinator.store.pendingCommandsByItemID["item-spec_approval"] != nil)
    }

    @Test func clearingTheLastLedgerEntryAfterDiscardRemovesTheFile() async throws {
        // Once the surviving ledger settles with no cursors to keep, the
        // file goes too: keeping one would undo the epoch eviction.
        let cache = InMemoryCacheStore()
        let command = makeCommand(itemID: "item-x")
        try cache.save(
            CachedState(
                cursors: nil,
                attentionItems: [],
                pendingCommands: [
                    "item-x": .init(command: command, state: .unresolved)
                ]))
        let coordinator = makeCoordinator(server: MockServer(), cache: cache)
        #expect(coordinator.store.pendingCommandsByItemID["item-x"] != nil)

        coordinator.store.clearPendingCommand(
            itemID: "item-x", commandID: command.command_id)

        #expect(cache.load() == nil)
    }

    @Test func staleSecondDeviceSubmissionRendersTheReplacement() async throws {
        // Test 2, client half: device B validated while the item was
        // open, device A then resolved it, and B's submission against
        // the superseded version is rejected with the replacement item
        // rendered — never applied, never an error dead-end.
        let server = MockServer()
        let deviceA = makeCoordinator(server: server)
        let deviceB = makeCoordinator(server: server)
        await deviceA.bootstrap()
        await deviceB.bootstrap()

        let modelB = DecisionModel(store: deviceB.store, itemID: "item-spec_approval")
        await modelB.validate()
        #expect(modelB.actionsEnabled)

        let modelA = DecisionModel(store: deviceA.store, itemID: "item-spec_approval")
        await modelA.validate()
        await modelA.submit(.approve)

        // stop is a concluding action this unit can submit; the point is
        // the version binding, not which decision B picked.
        await modelB.submit(.stop)

        #expect(modelB.phase == .superseded)
        let replacement = try #require(deviceB.store.snapshotsByID["item-spec_approval"])
        #expect(replacement.item.status == .resolved)
        #expect(replacement == deviceA.store.snapshotsByID["item-spec_approval"])
    }

    @Test func anEpochEvictionInvalidatesAPriorValidation() async {
        // A card validated before a daemon restore must not stay enabled
        // once the heartbeat evicts the dead epoch and re-bootstraps the
        // rows: the pre-restore validation certified an epoch this card
        // never revalidated, so actions fail closed until it does (#162;
        // plan §5.14 cache eviction on epoch change).
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")
        await model.validate()
        #expect(model.actionsEnabled)

        // The daemon restores under a new epoch; the heartbeat discards
        // the cache and re-bootstraps the same open item.
        await server.rotateEpoch(revision: 1)
        await coordinator.heartbeat()

        #expect(coordinator.store.cacheGeneration > 0)
        #expect(model.snapshot?.item.status == .open)  // the row is back...
        #expect(!model.actionsEnabled)  // ...but not certified

        // A fresh validation against the new epoch re-enables actions.
        await model.validate()
        #expect(model.actionsEnabled)
    }

    @Test func aValidationEvictedMidFetchRefetchesInsteadOfCertifying() async {
        // Everything is @MainActor, so a heartbeat eviction can land while
        // validate()'s getAttentionItem is suspended at its await. The
        // response is then from a possibly dead epoch, so validate must
        // drop it and re-fetch against the current epoch rather than
        // applying and certifying it under the new generation (#162).
        //
        // The in-process mock computes each response at delivery time, so
        // it cannot hand back a genuinely stale-epoch body; what is
        // asserted here is that the eviction is detected and forces the
        // re-fetch (a second getAttentionItem), which is the mechanism that
        // protects against the stale-epoch response a real daemon can send.
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")

        let reached = AsyncGate()
        let release = AsyncGate()
        let firstGet = OneShot()
        let getCalls = Counter()
        await server.setBeforeRespond { operationID in
            if operationID == "getAttentionItem" {
                await getCalls.increment()
                if await firstGet.fire() {
                    await reached.open()
                    await release.wait()
                }
            }
        }
        let validation = Task { await model.validate() }
        await reached.wait()

        // Evict the cache for a new epoch while the fetch is in flight.
        coordinator.store.discardSnapshots()

        await release.open()
        await validation.value

        // The guard fired: a second fetch happened rather than certifying
        // the in-flight response, then the conversation-bearing item was
        // confirmed once more around its thread read before certification.
        #expect(await getCalls.count == 3)
        #expect(model.validation == .validated)
    }

    @Test func aPostCommitRefetchEvictedMidFetchRefetchesInsteadOfCertifying() async {
        // The read-your-write refetch after a successful submit is another
        // @MainActor await an eviction can land inside; like validate() it
        // must not apply/certify a response that resumed under a changed
        // cache generation (#162). Same mock caveat as the validate case:
        // the assertion is that the eviction forces a re-validate rather
        // than certifying the in-flight refetch.
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")
        await model.validate()  // getAttentionItem #1
        #expect(model.actionsEnabled)

        // Installed after the initial validate(), so the first fetch this
        // hook sees is the post-commit read-your-write refetch; hold it.
        let reached = AsyncGate()
        let release = AsyncGate()
        let getCalls = Counter()
        await server.setBeforeRespond { operationID in
            if operationID == "getAttentionItem" {
                if await getCalls.incrementAndGet() == 1 {
                    await reached.open()
                    await release.wait()
                }
            }
        }
        let submission = Task { await model.submit(.approve) }
        await reached.wait()

        // Evict the cache for a new epoch while the refetch is in flight.
        coordinator.store.discardSnapshots()

        await release.open()
        await submission.value

        // The guard fired: the .ok path recovered against the current
        // epoch (at least one further getAttentionItem) instead of
        // certifying the single in-flight refetch. (The exact count depends
        // on the recovery path — settleAmbiguousOutcome re-validates and
        // replays — so this pins the property, not a brittle count.)
        #expect(await getCalls.count >= 2)
    }

    @Test func aSuccessResultEvictedMidFlightIsTreatedAsAmbiguousNotCleared() async {
        // A 200 that resumes after a mid-flight eviction is from a possibly
        // rolled-back pre-restore epoch. Clearing the ledger then would drop
        // the retry state discardSnapshots() preserves, so the .ok arm must
        // treat it as ambiguous (keep the slot, replay) rather than applied
        // (#162). Observable via the replay: a second submitCommand runs.
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")
        await model.validate()
        #expect(model.actionsEnabled)

        let reached = AsyncGate()
        let release = AsyncGate()
        let firstSubmit = OneShot()
        let submitCalls = Counter()
        await server.setBeforeRespond { operationID in
            if operationID == "submitCommand" {
                await submitCalls.increment()
                if await firstSubmit.fire() {
                    await reached.open()
                    await release.wait()
                }
            }
        }
        let submission = Task { await model.submit(.approve) }
        await reached.wait()

        // Evict the cache for a new epoch while the command is in flight.
        coordinator.store.discardSnapshots()

        await release.open()
        await submission.value

        // Treated as ambiguous (settleAmbiguousOutcome replays), not cleared
        // as applied: a second submitCommand ran.
        #expect(await submitCalls.count == 2)
    }

    @Test func aRefetchEvictedMidFlightIsSettledAmbiguousNotFalselyApplied() async {
        // The 200 was valid (no eviction during submitCommand), but a
        // restore lands during the read-your-write refetch. Because the
        // record and slot are settled only after the refetch confirms the
        // generation, this is handled as ambiguous (keep the slot, replay)
        // rather than left showing a false "applied" with the retry slot
        // dropped (#162). Observable via the replay: a second submitCommand.
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")
        await model.validate()
        #expect(model.actionsEnabled)

        // Installed after the initial validate(), so the first fetch this
        // hook sees is the post-commit refetch; hold it.
        let reached = AsyncGate()
        let release = AsyncGate()
        let getCalls = Counter()
        let submitCalls = Counter()
        await server.setBeforeRespond { operationID in
            if operationID == "submitCommand" { await submitCalls.increment() }
            if operationID == "getAttentionItem", await getCalls.incrementAndGet() == 1 {
                await reached.open()
                await release.wait()
            }
        }
        let submission = Task { await model.submit(.approve) }
        await reached.wait()

        // Restore during the read-your-write refetch.
        coordinator.store.discardSnapshots()

        await release.open()
        await submission.value

        // Settled ambiguous (a replay ran), not the refetch-eviction branch
        // just revalidating and leaving the optimistic record in place.
        #expect(await submitCalls.count == 2)
    }

    @Test func aFailedLedgerPersistBlocksTheSendAndSurfacesIt() async throws {
        // #163: the pending-command ledger must reach disk before the
        // first byte leaves. If the durable write fails, no command is
        // sent (its reusable command_id would be lost on relaunch), the
        // in-memory slot is rolled back, and the failure surfaces on the
        // card instead of passing silently as disposable-cache loss.
        let server = MockServer()
        let cache = FailingCacheStore(failSaves: true)
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()

        let submitCalls = Counter()
        await server.setBeforeRespond { operationID in
            if operationID == "submitCommand" { await submitCalls.increment() }
        }

        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")
        await model.validate()
        #expect(model.actionsEnabled)

        await model.submit(.approve)

        #expect(await submitCalls.count == 0)  // nothing left the client
        #expect(model.submissionError != nil)  // surfaced, not swallowed
        #expect(model.phase == .idle)
        #expect(coordinator.store.pendingCommandsByItemID["item-spec_approval"] == nil)
    }

    @Test func aRecoveredLedgerPersistLetsTheSendProceed() async throws {
        // The precondition fails closed, it does not wedge: once the
        // device can persist again, the same decision submits normally
        // (#163). Guards against the gate over-blocking a healthy write.
        let server = MockServer()
        let cache = FailingCacheStore(failSaves: true)
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()

        let submitCalls = Counter()
        await server.setBeforeRespond { operationID in
            if operationID == "submitCommand" { await submitCalls.increment() }
        }

        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")
        await model.validate()
        await model.submit(.approve)
        #expect(await submitCalls.count == 0)  // blocked while the write fails

        // The disk recovers; resubmitting the same decision now persists
        // its ledger entry and sends.
        cache.failSaves = false
        await model.submit(.approve)

        #expect(await submitCalls.count == 1)  // the command left this time
        #expect(model.submissionError == nil)
        #expect(model.phase == .applied)
        #expect(coordinator.store.pendingCommandsByItemID.isEmpty)
    }

    @Test func concurrentManualRefreshesShareOneDaemonRound() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        let heartbeatCalls = Counter()
        let bootstrapCalls = Counter()
        let runCalls = Counter()
        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operationID in
            switch operationID {
            case "getSyncRevision":
                await heartbeatCalls.increment()
                await reached.open()
                await release.wait()
            case "getSyncBootstrap":
                await bootstrapCalls.increment()
            case "listRuns":
                await runCalls.increment()
            default:
                break
            }
        }

        let first = Task { await coordinator.refresh() }
        await reached.wait()
        let second = Task { await coordinator.refresh() }
        await release.open()
        await first.value
        await second.value

        #expect(await heartbeatCalls.count == 1)
        #expect(await bootstrapCalls.count == 1)
        #expect(await runCalls.count == 1)
        #expect(coordinator.lastUpdatedAt != nil)
    }

    @Test func periodicAndManualRefreshesShareOneDaemonRound() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        let heartbeatCalls = Counter()
        let bootstrapCalls = Counter()
        let runCalls = Counter()
        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operationID in
            switch operationID {
            case "getSyncRevision":
                await heartbeatCalls.increment()
                await reached.open()
                await release.wait()
            case "getSyncBootstrap":
                await bootstrapCalls.increment()
            case "listRuns":
                await runCalls.increment()
            default:
                break
            }
        }

        let periodic = Task { await coordinator.periodicRefresh() }
        await reached.wait()
        let manual = Task { await coordinator.refresh() }
        await release.open()
        await periodic.value
        await manual.value

        #expect(await heartbeatCalls.count == 1)
        #expect(await bootstrapCalls.count == 1)
        #expect(await runCalls.count == 1)
    }

    // The heartbeat loop's long poll. Each test drives the loop's waits with
    // a manual clock and awaits every wait the loop asks for, asserting its
    // deadline before moving the clock. A step that waited on the wrong bound
    // fails an assertion, and a loaded main actor slows these tests without
    // timing them out (#2564). The clock starts at zero, so a deadline is the
    // wait's length from the long poll's start. A test that holds a poll
    // sets the mock's own long-poll bound to an hour of real time, so only
    // the loop's wait limit ends it.
    //
    // They carry no time limit. Every wait is asserted rather than timed,
    // and a full app run starves the main actor long enough that a
    // one-minute limit failed tests that were still making progress. A
    // true deadlock here hangs the run until its job timeout instead.

    @Test func heartbeatLoopLongPollsFromTheHighestObservedRevision() async throws {
        let server = MockServer()
        await server.setRevisionWaitBound(.seconds(3600))
        let coordinator = makeCoordinator(server: server)
        let clock = ManualClock()

        let loop = Task { await coordinator.heartbeatLoop(every: .seconds(3600), clock: clock) }
        defer { loop.cancel() }
        await server.waitForHeldRevisionRequests(1)
        let cursors = try #require(coordinator.cursors)
        // The opening round's immediate heartbeat, then the long poll, whose
        // only wait is its limit.
        #expect(await server.receivedRevisionAfters == [nil, cursors.highestObservedServerRevision])
        #expect(await clock.sleepRequest(1) == .init(offset: .seconds(35)))
        loop.cancel()
        await loop.value
    }

    @Test func heartbeatLoopBootstrapsOnceWhenTheLongPollReportsAChange() async throws {
        let server = MockServer()
        await server.setRevisionWaitBound(.seconds(3600))
        let coordinator = makeCoordinator(server: server)
        let clock = ManualClock()
        let bootstrapCalls = Counter()
        await server.setAfterRespond { operationID in
            if operationID == "getSyncBootstrap" { await bootstrapCalls.increment() }
        }

        let loop = Task {
            await coordinator.heartbeatLoop(every: .seconds(3600), changeFloor: .zero, clock: clock)
        }
        defer { loop.cancel() }
        await server.waitForHeldRevisionRequests(1)
        let start = try #require(coordinator.cursors).lastFullSnapshotRevision
        #expect(await bootstrapCalls.count == 1)
        #expect(await clock.sleepRequest(1) == .init(offset: .seconds(35)))

        await server.advance(itemID: "item-spec_approval")
        // The change ends the poll, and the zero floor is already due.
        try #require(await clock.sleepRequest(2) == .init(offset: .zero))
        await server.waitForHeldRevisionRequests(1)

        // The gap took the ordinary path: one immediate heartbeat saw it and
        // one bootstrap closed it, with no refresh interval in between.
        #expect(await bootstrapCalls.count == 2)
        #expect(coordinator.cursors?.lastFullSnapshotRevision == start + 1)
        #expect(coordinator.store.freshness == .fresh)
        #expect(await server.receivedRevisionAfters == [nil, start, nil, start + 1])
        loop.cancel()
        await loop.value
    }

    @Test func manualRefreshDuringALongPollDoesNotJoinIt() async throws {
        let server = MockServer()
        await server.setRevisionWaitBound(.seconds(3600))
        let coordinator = makeCoordinator(server: server)
        let clock = ManualClock()

        let loop = Task { await coordinator.heartbeatLoop(every: .seconds(3600), clock: clock) }
        defer { loop.cancel() }
        await server.waitForHeldRevisionRequests(1)
        await coordinator.refresh()

        #expect(coordinator.store.freshness == .fresh)
        #expect(await server.receivedRevisionAfters.last == .some(nil))
        loop.cancel()
        await loop.value
    }

    @Test func heartbeatLoopHoldsAChangeToTheFloor() async throws {
        let server = MockServer()
        await server.setRevisionWaitBound(.seconds(3600))
        let coordinator = makeCoordinator(server: server)
        let clock = ManualClock()
        let calls = Counter()
        let nextRound = AsyncGate()
        await server.setBeforeRespond { operationID in
            guard operationID == "getSyncRevision" else { return }
            if await calls.incrementAndGet() == 3 { await nextRound.open() }
        }

        let floor = Duration.seconds(1)
        let loop = Task {
            await coordinator.heartbeatLoop(every: .seconds(3600), changeFloor: floor, clock: clock)
        }
        defer { loop.cancel() }
        await server.waitForHeldRevisionRequests(1)
        #expect(await clock.sleepRequest(1) == .init(offset: .seconds(35)))
        // The change lands partway into the floor, which runs from the long
        // poll's start, not from the change.
        clock.advance(by: .milliseconds(400))
        await server.advance(itemID: "item-spec_approval")
        let held = await clock.sleepRequest(2)
        try #require(held == .init(offset: floor))
        // No round starts while the floor holds: the immediate heartbeat and
        // the poll are still the only revision reads.
        #expect(await calls.count == 2)

        clock.advance(to: held)
        // Arrival 3 is the round the change started.
        await nextRound.wait()
        loop.cancel()
        await loop.value
    }

    @Test func heartbeatLoopAbandonsALongPollPastItsLimit() async throws {
        let server = MockServer()
        await server.setRevisionWaitBound(.seconds(3600))
        let coordinator = makeCoordinator(server: server)
        let clock = ManualClock()
        let calls = Counter()
        let secondLongPoll = AsyncGate()
        await server.setBeforeRespond { operationID in
            guard operationID == "getSyncRevision" else { return }
            if await calls.incrementAndGet() == 4 { await secondLongPoll.open() }
        }

        // A daemon that never answers stands in for a dead connection: the
        // loop gives up on the poll at its limit, waits out the interval from
        // the poll's start as for any unchanged answer, runs a round, and
        // polls again.
        let interval = Duration.seconds(3600)
        let waitLimit = Duration.seconds(35)
        let loop = Task {
            await coordinator.heartbeatLoop(every: interval, waitLimit: waitLimit, clock: clock)
        }
        defer { loop.cancel() }
        await server.waitForHeldRevisionRequests(1)
        let limit = await clock.sleepRequest(1)
        try #require(limit == .init(offset: waitLimit))
        clock.advance(to: limit)
        let backoff = await clock.sleepRequest(2)
        try #require(backoff == .init(offset: interval))
        clock.advance(to: backoff)
        await secondLongPoll.wait()
        loop.cancel()
        await loop.value

        let after = coordinator.cursors?.highestObservedServerRevision
        #expect(await server.receivedRevisionAfters.prefix(4) == [nil, after, nil, after])
    }

    @Test func heartbeatLoopBacksOffAfterAFailedLongPoll() async throws {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        let clock = ManualClock()
        let calls = Counter()
        let nextRound = AsyncGate()
        await server.setBeforeRespond { operationID in
            guard operationID == "getSyncRevision" else { return }
            switch await calls.incrementAndGet() {
            case 2:
                // The first long poll fails in transport, as a dropped
                // connection would.
                throw InjectedFailure()
            case 3:
                await nextRound.open()
            default:
                break
            }
        }

        let interval = Duration.seconds(3600)
        let loop = Task { await coordinator.heartbeatLoop(every: interval, clock: clock) }
        defer { loop.cancel() }
        // The failure ends the poll before its limit, so the loop backs off
        // by the interval from the poll's start.
        #expect(await clock.sleepRequest(1) == .init(offset: .seconds(35)))
        let backoff = await clock.sleepRequest(2)
        try #require(backoff == .init(offset: interval))
        #expect(await calls.count == 2)

        clock.advance(to: backoff)
        await nextRound.wait()
        loop.cancel()
        await loop.value
    }

    @Test func refreshAfterCommitNeverJoinsARoundBegunBeforeTheCall() async throws {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        let bootstrapCalls = Counter()
        let reached = AsyncGate()
        let release = AsyncGate()
        // Hold the pre-commit round on its run-list read, its last daemon read,
        // so every read it makes precedes the commit: its bootstrap ran, and
        // its run list observes no new revision, so it cannot close the gap
        // itself. Only a round begun after the commit can surface the task.
        // Holding earlier (on the bootstrap) would let this round's own later
        // run-list read see the commit and re-bootstrap, masking coalescing.
        let firstRunList = ScriptedResponses([.hold(reached: reached, release: release)])
        await server.setAfterRespond { operationID in
            switch operationID {
            case "getSyncBootstrap":
                await bootstrapCalls.increment()
            case "listRuns":
                try await firstRunList.next()
            default:
                break
            }
        }

        // The pre-commit round: bootstrap, then hold on the run-list read.
        let preCommitRound = Task { await coordinator.refresh() }
        await reached.wait()

        // Commit a task while that round is held on its pre-commit reads.
        let taskID = try await submitTask(through: coordinator, source: "# Health check")

        // The read-your-write refresh enters while the pre-commit round is
        // still in flight. `Task.yield` lets it reach its wait on that round
        // before we release it, so a regression that coalesced (returning on
        // the pre-commit round) would leave the task unseen with one bootstrap.
        let afterCommit = Task { await coordinator.refreshAfterCommit() }
        await Task.yield()
        await release.open()
        await preCommitRound.value
        await afterCommit.value

        #expect(coordinator.tasks.contains { $0.task.id == taskID })
        #expect(await bootstrapCalls.count == 2)
    }

    @Test func refreshAfterCommitWithNoRoundInFlightRunsOneRound() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        let heartbeatCalls = Counter()
        let bootstrapCalls = Counter()
        let runCalls = Counter()
        await server.setBeforeRespond { operationID in
            switch operationID {
            case "getSyncRevision":
                await heartbeatCalls.increment()
            case "getSyncBootstrap":
                await bootstrapCalls.increment()
            case "listRuns":
                await runCalls.increment()
            default:
                break
            }
        }

        // With nothing in flight it behaves exactly like `refresh()`.
        await coordinator.refreshAfterCommit()

        #expect(await heartbeatCalls.count == 1)
        #expect(await bootstrapCalls.count == 1)
        #expect(await runCalls.count == 1)
        #expect(coordinator.lastUpdatedAt != nil)
    }

    @Test func manualRefreshJoinsTheRoundRefreshAfterCommitStarted() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        let heartbeatCalls = Counter()
        let reachedFirst = AsyncGate()
        let releaseFirst = AsyncGate()
        let reachedSecond = AsyncGate()
        let releaseSecond = AsyncGate()
        // Hold each round on its heartbeat: the first is the pre-call round the
        // read-your-write call must drain, the second is the round it starts.
        let heartbeats = ScriptedResponses([
            .hold(reached: reachedFirst, release: releaseFirst),
            .hold(reached: reachedSecond, release: releaseSecond),
        ])
        await server.setBeforeRespond { operationID in
            if operationID == "getSyncRevision" {
                await heartbeatCalls.increment()
                try await heartbeats.next()
            }
        }

        let preCommitRound = Task { await coordinator.refresh() }
        await reachedFirst.wait()

        // The read-your-write call waits for the pre-call round, then starts
        // its own; `reachedSecond` fires once that post-call round is in flight.
        let afterCommit = Task { await coordinator.refreshAfterCommit() }
        await releaseFirst.open()
        await reachedSecond.wait()

        // A plain refresh coalesces onto the post-call round rather than
        // opening a third round.
        let manual = Task { await coordinator.refresh() }
        await Task.yield()
        await releaseSecond.open()
        await preCommitRound.value
        await afterCommit.value
        await manual.value

        #expect(await heartbeatCalls.count == 2)
        #expect(coordinator.lastUpdatedAt != nil)
    }

    @Test func refreshClosesAGapObservedByTheRunList() async throws {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let before = try #require(coordinator.cursors)
        let mutation = OneShot()
        await server.setBeforeRespond { operationID in
            if operationID == "listRuns", await mutation.fire() {
                await server.advanceRun(id: RunFixtures.activeRunID)
            }
        }

        await coordinator.refresh()

        let converged = try #require(coordinator.cursors)
        #expect(converged.lastFullSnapshotRevision > before.lastFullSnapshotRevision)
        #expect(converged.lastFullSnapshotRevision == converged.highestObservedServerRevision)
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func rapidAutomaticRefreshesShareOneDaemonRound() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        let heartbeatCalls = Counter()
        let bootstrapCalls = Counter()
        let runCalls = Counter()
        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operationID in
            switch operationID {
            case "getSyncRevision":
                await heartbeatCalls.increment()
                await reached.open()
                await release.wait()
            case "getSyncBootstrap":
                await bootstrapCalls.increment()
            case "listRuns":
                await runCalls.increment()
            default:
                break
            }
        }

        let first = Task { await coordinator.automaticRefresh() }
        await reached.wait()
        let second = Task { await coordinator.automaticRefresh() }
        await release.open()
        await first.value
        await second.value

        #expect(await heartbeatCalls.count == 1)
        #expect(await bootstrapCalls.count == 1)
        #expect(await runCalls.count == 1)
    }

    @Test func recentFailedRefreshDoesNotSuppressReachabilityRecovery() async throws {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await server.setBeforeRespond { operationID in
            if operationID == "listRuns" { throw MockOutage() }
        }

        await coordinator.refresh()
        #expect(coordinator.store.freshness == .unreachable)
        #expect(coordinator.lastUpdatedAt != nil)

        await server.setBeforeRespond(nil)
        await coordinator.automaticRefresh()

        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func lastUpdatedTurnsStaleAtTheNamedThreshold() async throws {
        let coordinator = makeCoordinator(server: MockServer())
        await coordinator.bootstrap()
        let updatedAt = try #require(coordinator.lastUpdatedAt)

        #expect(!coordinator.isStale(at: updatedAt.addingTimeInterval(59)))
        #expect(coordinator.isStale(at: updatedAt.addingTimeInterval(60)))
    }

    @Test func heartbeatCadenceStaysUnderTheStalenessThreshold() {
        // The banner (and every app's heartbeat loop) trusts that a single
        // missed beat cannot cross the staleness threshold: the cadence must
        // divide well into it, so recovery keeps the banner clear (#1130).
        #expect(
            SyncCoordinator.heartbeatInterval < .seconds(SyncCoordinator.stalenessThreshold))
    }

    @Test func reachabilityRunsOneInjectedSourceUntilStopped() {
        let coordinator = makeCoordinator(server: MockServer())
        var starts = 0
        var stops = 0
        let source: (@escaping @Sendable (Bool) -> Void) -> () -> Void = { _ in
            starts += 1
            return { stops += 1 }
        }

        coordinator.startReachabilityMonitoring(source: source)
        coordinator.startReachabilityMonitoring(source: source)
        #expect(starts == 1)

        coordinator.stopReachabilityMonitoring()
        #expect(stops == 1)

        coordinator.startReachabilityMonitoring(source: source)
        #expect(starts == 2)
    }

    @Test func failedFirstRefreshRecordsLastAttemptWhileKeepingLastUpdatedNil() async throws {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        #expect(coordinator.lastAttemptAt == nil)
        #expect(coordinator.lastUpdatedAt == nil)
        #expect(coordinator.store.loadState == .idle)

        await server.setBeforeRespond { _ in throw MockOutage() }
        await coordinator.refresh()

        let failedAttempt = try #require(coordinator.lastAttemptAt)
        #expect(coordinator.lastUpdatedAt == nil)
        #expect(coordinator.store.loadState == .idle)
        #expect(coordinator.store.freshness == .unreachable)

        await server.setBeforeRespond(nil)
        await coordinator.refresh()

        let recoveredAttempt = try #require(coordinator.lastAttemptAt)
        #expect(recoveredAttempt >= failedAttempt)
        #expect(coordinator.lastUpdatedAt != nil)
        #expect(coordinator.store.loadState == .loaded)
        #expect(coordinator.store.freshness == .fresh)
    }
}

private struct MockOutage: Error {}
