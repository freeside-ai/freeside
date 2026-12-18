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

private actor OperationRecorder {
    private(set) var recorded: [String] = []
    func append(_ operation: String) { recorded.append(operation) }
}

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

private struct UnexpectedCommandRecord: Error {}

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
        #expect(cached.store.freshness == .unreachable)
        #expect(try heading(cached) == "Ready for Final Review")
        await cached.heartbeat()
        #expect(cached.store.freshness == .fresh)
        #expect(try heading(cached) == "Verification")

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
        #expect(coordinator.tasks.allSatisfy { $0.content_digest != nil })
        #expect(
            coordinator.tasks.map { snapshot in
                var stripped = snapshot
                stripped.content_digest = nil
                return stripped
            } == projectedTasks)
        let taskID = try #require(
            coordinator.tasks.first { $0.task.run_ids.contains(RunFixtures.activeRunID) }
        ).task.id

        await coordinator.refreshTaskTimeline(for: taskID)
        #expect(coordinator.taskTimelinesByTaskID[taskID]?.task_id == taskID)
        #expect(coordinator.taskTimelineLoadStates[taskID] == .loaded)
        #expect(cache.load()?.taskTimelines.map(\.task_id) == [taskID])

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

    enum TimelineRead: CaseIterable {
        case task, run, runPoll
    }

    @Test(arguments: TimelineRead.allCases)
    func aTimelineNotFoundRemovesATaskDeletedElsewhere(_ read: TimelineRead) async throws {
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let earlier = makeCoordinator(server: server, cache: cache)
        await earlier.refresh()
        let runID = RunFixtures.activeRunID
        let taskID = try #require(earlier.tasks.first { $0.task.run_ids.contains(runID) }).task.id
        await earlier.refreshTaskTimeline(for: taskID)
        await earlier.refreshTimeline(for: runID)
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.refresh()
        #expect(coordinator.taskTimelinesByTaskID[taskID] != nil)
        #expect(coordinator.timelinesByRunID[runID] != nil)
        let stop = try #require(coordinator.taskStop.prepare(taskID: taskID))
        let completion = try #require(coordinator.taskCompletion.prepare(taskID: taskID))
        let deletion = try #require(coordinator.taskDeletion.prepare(taskID: taskID))
        #expect(coordinator.retainTaskStop(stop.entry))
        #expect(coordinator.retainTaskCompletion(completion.entry))
        #expect(coordinator.retainTaskDeletion(deletion.entry))

        let other = makeCoordinator(server: server)
        await other.refresh()
        let elsewhere = try #require(other.taskDeletion.prepare(taskID: taskID))
        await other.taskDeletion.confirm(elsewhere)
        await server.confirmPendingDelete(taskID: taskID)

        let operations = OperationRecorder()
        await server.setBeforeRespond { await operations.append($0) }
        switch read {
        case .task: await coordinator.refreshTaskTimeline(for: taskID)
        case .run: await coordinator.refreshTimeline(for: runID)
        case .runPoll: await coordinator.pollTimeline(for: runID)
        }

        #expect(!coordinator.tasks.contains { $0.task.id == taskID })
        #expect(!coordinator.runs.contains { $0.run.id == runID })
        #expect(coordinator.taskTimelinesByTaskID[taskID] == nil)
        #expect(coordinator.timelinesByRunID[runID] == nil)
        #expect(coordinator.taskTimelineLoadStates[taskID] == nil)
        #expect(coordinator.timelineLoadStates[runID] == nil)
        #expect(coordinator.pendingTaskStops.isEmpty)
        #expect(coordinator.pendingTaskCompletions.isEmpty)
        #expect(coordinator.pendingTaskDeletions.isEmpty)
        #expect(coordinator.store.freshness == .fresh)
        #expect(cache.load()?.taskTimelines.isEmpty == true)
        let recorded = await operations.recorded
        #expect(recorded.filter { $0 == "getSyncBootstrap" }.count == 1)
        #expect(recorded.filter { $0.hasSuffix("Timeline") }.count == 1)
    }

    @Test func aPollNotFoundForAListedRunChecksTheDaemonOnce() async throws {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.refresh()
        let runID = RunFixtures.activeRunID
        await coordinator.refreshTimeline(for: runID)
        let operations = OperationRecorder()
        await server.setBeforeRespond { operation in
            await operations.append(operation)
            if operation == "getRunTimeline" { throw MockServer.ForcedStatus(404) }
        }
        await coordinator.pollTimeline(for: runID)
        #expect(coordinator.timelinesByRunID[runID] == nil)
        #expect(coordinator.timelineLoadStates[runID] == .unavailable)
        #expect(coordinator.store.freshness == .fresh)

        await coordinator.pollTimeline(for: runID)
        #expect(await operations.recorded.filter { $0 == "getSyncRevision" }.count == 1)
    }

    @Test func aTimelineResponseDroppedByABootstrapIsNotLeftLoading() async throws {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        func requestKey() throws -> RunTimelineView.TimelineRequestKey {
            let snapshot = try #require(coordinator.runs.first { $0.run.id == RunFixtures.activeRunID })
            return RunTimelineView.TimelineRequestKey(
                snapshot: snapshot, cursors: coordinator.cursors,
                discardGeneration: coordinator.cacheDiscardGeneration,
                retry: coordinator.runTimelineRetries[RunFixtures.activeRunID])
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
        await server.advanceRun(id: RunFixtures.activeRunID)
        await coordinator.heartbeat()
        await release.open()
        await refresh.value

        #expect(coordinator.timelineLoadStates[RunFixtures.activeRunID] == .idle)
        #expect(try requestKey() != keyBefore)
    }

    private func backupWaiverServer() -> MockServer {
        var item = AttentionFixtures.fixture(type: .system_health)
        item.item.posture = .init(value1: .blocking)
        item.item.blocking_supersession = .init(
            value1: .init(kind: .backup_encryption_waiver, repository_id: 424_242))
        return MockServer(items: [item])
    }

    @Test func aRunTimelineReadSurvivesABootstrapThatLeavesTheRunUnchanged() async throws {
        let server = backupWaiverServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let cursors = coordinator.cursors
        func requestKey() throws -> RunTimelineView.TimelineRequestKey {
            let snapshot = try #require(coordinator.runs.first { $0.run.id == RunFixtures.activeRunID })
            return RunTimelineView.TimelineRequestKey(
                snapshot: snapshot, cursors: coordinator.cursors,
                discardGeneration: coordinator.cacheDiscardGeneration,
                retry: coordinator.runTimelineRetries[RunFixtures.activeRunID])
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
        await coordinator.heartbeat()
        await server.setBeforeRespond(nil)
        await release.open()
        await refresh.value

        #expect(coordinator.cursors == cursors)
        #expect(coordinator.timelineLoadStates[RunFixtures.activeRunID] == .loaded)
        #expect(try requestKey() == keyBefore)
    }

    @Test func aTaskTimelineReadSurvivesABootstrapThatLeavesTheTaskUnchanged() async throws {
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
                snapshot: snapshot, cursors: coordinator.cursors,
                discardGeneration: coordinator.cacheDiscardGeneration,
                retry: coordinator.taskTimelineRetries[taskID])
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
        #expect(coordinator.taskTimelineLoadStates[taskID] == .loaded)
        #expect(try requestKey() == keyBefore)
    }

    @Test func bootstrapChangingOnlyOneTaskDigestRefetchesOnlyThatTask() async throws {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        try #require(coordinator.tasks.count >= 2)
        let taskA = coordinator.tasks[0].task.id
        let taskB = coordinator.tasks[1].task.id
        func requestKey(_ taskID: String) throws -> TaskPageView.TimelineRequestKey {
            let snapshot = try #require(coordinator.tasks.first { $0.task.id == taskID })
            return TaskPageView.TimelineRequestKey(
                snapshot: snapshot, cursors: coordinator.cursors,
                discardGeneration: coordinator.cacheDiscardGeneration,
                retry: coordinator.taskTimelineRetries[taskID])
        }
        await coordinator.refreshTaskTimeline(for: taskA)
        await coordinator.refreshTaskTimeline(for: taskB)
        let keyABefore = try requestKey(taskA)
        let keyBBefore = try requestKey(taskB)

        let recorder = OperationRecorder()
        await server.setBeforeRespond { operation in
            if operation == "getTaskTimeline" { await recorder.append(operation) }
        }
        await server.advanceTask(id: taskA)
        await coordinator.heartbeat()

        #expect(try requestKey(taskA) != keyABefore)
        #expect(try requestKey(taskB) == keyBBefore)

        await coordinator.refreshTaskTimeline(for: taskA)
        await coordinator.refreshTaskTimeline(for: taskB)
        #expect(await recorder.recorded.count == 1)
        #expect(coordinator.taskTimelineLoadStates[taskA] == .loaded)
        #expect(coordinator.taskTimelineLoadStates[taskB] == .loaded)
    }

    @Test func epochRotationChangesEveryTimelineKeyAndRefetchesEveryTimeline() async throws {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        try #require(coordinator.tasks.count >= 2)
        try #require(coordinator.runs.count >= 2)
        let taskA = coordinator.tasks[0].task.id
        let taskB = coordinator.tasks[1].task.id
        let runA = coordinator.runs[0].run.id
        let runB = coordinator.runs[1].run.id
        func taskKey(_ taskID: String) throws -> TaskPageView.TimelineRequestKey {
            let snapshot = try #require(coordinator.tasks.first { $0.task.id == taskID })
            return TaskPageView.TimelineRequestKey(
                snapshot: snapshot, cursors: coordinator.cursors,
                discardGeneration: coordinator.cacheDiscardGeneration,
                retry: coordinator.taskTimelineRetries[taskID])
        }
        func runKey(_ runID: String) throws -> RunTimelineView.TimelineRequestKey {
            let snapshot = try #require(coordinator.runs.first { $0.run.id == runID })
            return RunTimelineView.TimelineRequestKey(
                snapshot: snapshot, cursors: coordinator.cursors,
                discardGeneration: coordinator.cacheDiscardGeneration,
                retry: coordinator.runTimelineRetries[runID])
        }
        await coordinator.refreshTaskTimeline(for: taskA)
        await coordinator.refreshTaskTimeline(for: taskB)
        await coordinator.refreshTimeline(for: runA)
        await coordinator.refreshTimeline(for: runB)
        let taskABefore = try taskKey(taskA)
        let taskBBefore = try taskKey(taskB)
        let runABefore = try runKey(runA)
        let runBBefore = try runKey(runB)
        let reviewBefore = try #require(coordinator.taskReviewRequestKey(for: taskA))
        let discardBefore = coordinator.cacheDiscardGeneration

        let recorder = OperationRecorder()
        await server.setBeforeRespond { operation in
            if operation == "getTaskTimeline" || operation == "getRunTimeline" {
                await recorder.append(operation)
            }
        }
        await server.rotateEpoch()
        await coordinator.heartbeat()

        #expect(coordinator.cacheDiscardGeneration > discardBefore)
        #expect(try taskKey(taskA) != taskABefore)
        #expect(try taskKey(taskB) != taskBBefore)
        #expect(try runKey(runA) != runABefore)
        #expect(try runKey(runB) != runBBefore)

        await coordinator.refreshTaskTimeline(for: taskA)
        await coordinator.refreshTaskTimeline(for: taskB)
        let reviewAfter = try #require(coordinator.taskReviewRequestKey(for: taskA))
        #expect(reviewAfter != reviewBefore)
        await coordinator.refreshTimeline(for: runA)
        await coordinator.refreshTimeline(for: runB)

        let recorded = await recorder.recorded
        #expect(recorded.filter { $0 == "getTaskTimeline" }.count == 2)
        #expect(recorded.filter { $0 == "getRunTimeline" }.count == 2)
    }

    @Test func withoutContentDigestsAdvancingARunMovesItsKeyAndRefetchesIt() async throws {
        let server = MockServer()
        await server.setServesContentDigests(false)
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let runID = RunFixtures.activeRunID
        let taskID = try #require(coordinator.runs.first { $0.run.id == runID }?.run.task_id)
        let initialRun = try #require(coordinator.runs.first { $0.run.id == runID })
        let initialTask = try #require(coordinator.tasks.first { $0.task.id == taskID })
        #expect(initialRun.content_digest == nil)
        #expect(initialTask.content_digest == nil)
        func runKey() throws -> RunTimelineView.TimelineRequestKey {
            let snapshot = try #require(coordinator.runs.first { $0.run.id == runID })
            return RunTimelineView.TimelineRequestKey(
                snapshot: snapshot, cursors: coordinator.cursors,
                discardGeneration: coordinator.cacheDiscardGeneration,
                retry: coordinator.runTimelineRetries[runID])
        }
        func taskKey() throws -> TaskPageView.TimelineRequestKey {
            let snapshot = try #require(coordinator.tasks.first { $0.task.id == taskID })
            return TaskPageView.TimelineRequestKey(
                snapshot: snapshot, cursors: coordinator.cursors,
                discardGeneration: coordinator.cacheDiscardGeneration,
                retry: coordinator.taskTimelineRetries[taskID])
        }
        await coordinator.refreshTaskTimeline(for: taskID)
        await coordinator.refreshTaskReviews(for: taskID)
        let runKeyBefore = try runKey()
        let taskKeyBefore = try taskKey()

        let recorder = OperationRecorder()
        await server.setBeforeRespond { operation in
            if operation == "getTaskTimeline" || operation == "getRunTimeline" {
                await recorder.append(operation)
            }
        }
        await server.advanceRun(id: runID)
        await coordinator.heartbeat()

        #expect(try runKey() != runKeyBefore)
        #expect(try taskKey() != taskKeyBefore)

        await coordinator.refreshTaskTimeline(for: taskID)
        await coordinator.refreshTaskReviews(for: taskID)
        let recorded = await recorder.recorded
        #expect(recorded.filter { $0 == "getTaskTimeline" }.count == 1)
        #expect(recorded.filter { $0 == "getRunTimeline" }.count == 1)
    }

    @Test func failedTimelineReadsRetryOnTheNextAdoptionWithoutRefetchingLoadedSiblings() async throws {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let taskB = TaskFixtures.retryTaskID
        let taskA = try #require(coordinator.tasks.first { $0.task.id != taskB }?.task.id)
        let runA = RunFixtures.activeRunID
        let runB = try #require(coordinator.runs.first { $0.run.id != runA }?.run.id)
        func taskKey(_ taskID: String) throws -> TaskPageView.TimelineRequestKey {
            let snapshot = try #require(coordinator.tasks.first { $0.task.id == taskID })
            return TaskPageView.TimelineRequestKey(
                snapshot: snapshot, cursors: coordinator.cursors,
                discardGeneration: coordinator.cacheDiscardGeneration,
                retry: coordinator.taskTimelineRetries[taskID])
        }
        func runKey(_ runID: String) throws -> RunTimelineView.TimelineRequestKey {
            let snapshot = try #require(coordinator.runs.first { $0.run.id == runID })
            return RunTimelineView.TimelineRequestKey(
                snapshot: snapshot, cursors: coordinator.cursors,
                discardGeneration: coordinator.cacheDiscardGeneration,
                retry: coordinator.runTimelineRetries[runID])
        }

        await coordinator.refreshTaskTimeline(for: taskB)
        await coordinator.refreshTimeline(for: runB)
        #expect(coordinator.taskTimelineLoadStates[taskB] == .loaded)
        #expect(coordinator.timelineLoadStates[runB] == .loaded)

        await server.setBeforeRespond { operation in
            if operation == "getTaskTimeline" || operation == "getRunTimeline" {
                throw InjectedFailure()
            }
        }
        await coordinator.refreshTaskTimeline(for: taskA)
        await coordinator.refreshTimeline(for: runA)
        #expect(coordinator.taskTimelineLoadStates[taskA] == .unavailable)
        #expect(coordinator.timelineLoadStates[runA] == .unavailable)

        let taskABefore = try taskKey(taskA)
        let taskBBefore = try taskKey(taskB)
        let runABefore = try runKey(runA)
        let runBBefore = try runKey(runB)
        let reviewBefore = try #require(coordinator.taskReviewRequestKey(for: taskB))

        await server.setBeforeRespond(nil)
        await coordinator.bootstrap()

        #expect(try taskKey(taskA) != taskABefore)
        #expect(try runKey(runA) != runABefore)
        #expect(try taskKey(taskB) == taskBBefore)
        #expect(try runKey(runB) == runBBefore)
        #expect(try #require(coordinator.taskReviewRequestKey(for: taskB)) != reviewBefore)

        await coordinator.refreshTaskTimeline(for: taskA)
        await coordinator.refreshTimeline(for: runA)
        #expect(coordinator.taskTimelineLoadStates[taskA] == .loaded)
        #expect(coordinator.timelineLoadStates[runA] == .loaded)

        let taskAAfterLoad = try taskKey(taskA)
        let runAAfterLoad = try runKey(runA)
        await coordinator.bootstrap()
        #expect(try taskKey(taskA) == taskAAfterLoad)
        #expect(try runKey(runA) == runAAfterLoad)
    }

    @Test func partialRefetchAdvancesOnlyTheObservedCursor() async throws {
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
        #expect(after.lastFullSnapshotRevision < before.lastFullSnapshotRevision)
        #expect(after.highestObservedServerRevision == after.lastFullSnapshotRevision)
        #expect(coordinator.store.freshness == .fresh)
        #expect(cache.load()?.cursors?.syncEpoch == after.syncEpoch)
    }

    @Test func aDeadEpochIsEvictedEvenWhenTheRebootstrapFails() async throws {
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

        #expect(coordinator.store.freshness == .unreachable)
        #expect(coordinator.store.rows == rows)

        await server.setBeforeRespond(nil)
        await coordinator.heartbeat()
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func reachableDaemonWithFailingReadsSurfacesSyncFailing() async throws {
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
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()

        func check(_ expected: InboxStore.Freshness, failingSyncReadsWith error: any Error) async throws {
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
        let level = APIContract.compatibilityLevel
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.refresh()
        #expect(coordinator.store.freshness == .fresh)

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
        #expect(coordinator.store.rows == rows)
        #expect(coordinator.store.pendingCommandsByItemID["item-spec_approval"] == pending)

        await server.setBeforeRespond { op in
            await operations.append(op)
            throw MockOutage()
        }
        await coordinator.refresh()
        #expect(coordinator.store.freshness == refusal)
        #expect(await operations.recorded == ["getHealth", "getHealth", "getHealth"])

        await server.setBeforeRespond(nil)
        await server.setHealthCompatibility(level: level + 2, floor: level)
        #expect(await coordinator.refreshAfterCommit())
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func aFailingReadNoLongerStandsInForAnIncompatibility() async throws {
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

        await server.setBeforeRespond { _ in throw MockServer.ForcedStatus(401) }
        await coordinator.bootstrap()
        coordinator.store.publish(.unauthenticated)
        #expect(coordinator.store.freshness == refusal)
    }

    @Test func aDaemonBelowThisAppsLevelNeedsAnUpdateAndResumesWhenUpdated() async throws {
        let level = APIContract.compatibilityLevel
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        coordinator.appCompatibilityLevel = level + 1

        let operations = OperationRecorder()
        await server.setBeforeRespond { op in await operations.append(op) }
        await coordinator.refresh()
        #expect(
            coordinator.store.freshness
                == .incompatible(.daemonBelowLevel(reportedLevel: level, daemonVersion: "mock")))
        #expect(await operations.recorded == ["getHealth"])

        await server.setBeforeRespond(nil)
        await server.setHealthCompatibility(level: level + 1, floor: level)
        #expect(await coordinator.refreshAfterCommit())
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func aCompatibleDaemonSyncsWhateverItsDigest() async throws {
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
        let server = MockServer()
        await server.setHealthCompatibility(level: nil, floor: nil)
        let current = makeCoordinator(server: server)
        current.appCompatibilityLevel = 0
        await current.refresh()
        #expect(current.store.freshness == .fresh)

        let newer = makeCoordinator(server: server)
        newer.appCompatibilityLevel = 1
        await newer.refresh()
        #expect(newer.store.freshness == .incompatible(.daemonBelowLevel(reportedLevel: nil, daemonVersion: "mock")))
    }

    @Test func answered200WithUndecodableBodySurfacesSyncFailing() async throws {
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
        let coordinator = makeCoordinator(server: MockServer(authMode: .enforcing))
        await coordinator.heartbeat()
        #expect(coordinator.store.freshness == .unauthenticated)
    }

    @Test func aStaleBootstrapResponseNeverWinsOverANewerRound() async throws {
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
        let stale = Task { await coordinator.bootstrap() }
        await reached.wait()
        await server.setAfterRespond(nil)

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
        let cursorsB = try #require(deviceB.cursors)
        #expect(cursorsB.lastFullSnapshotRevision == cursorsB.highestObservedServerRevision)
        #expect(
            cursorsB.highestObservedServerRevision
                == deviceA.cursors?.highestObservedServerRevision)
    }

    @Test func anUnresolvedCommandSurvivesRelaunch() async throws {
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
        let cache = InMemoryCacheStore()
        let first = makeCoordinator(server: MockServer(), cache: cache)
        #expect(first.store.registerPendingCommand(makeCommand(itemID: "item-x")) == .registered)
        #expect(cache.load()?.pendingCommands?["item-x"]?.state == .inFlight)

        let second = makeCoordinator(server: MockServer(), cache: cache)
        #expect(second.store.pendingCommandsByItemID["item-x"]?.state == .unresolved)
    }

    @Test func restoreDropsEntriesTheReGateRejects() async throws {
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

        await modelB.submit(.stop)

        #expect(modelB.phase == .superseded)
        let replacement = try #require(deviceB.store.snapshotsByID["item-spec_approval"])
        #expect(replacement.item.status == .resolved)
        #expect(replacement == deviceA.store.snapshotsByID["item-spec_approval"])
    }

    @Test func anEpochEvictionInvalidatesAPriorValidation() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")
        await model.validate()
        #expect(model.actionsEnabled)

        await server.rotateEpoch(revision: 1)
        await coordinator.heartbeat()

        #expect(coordinator.store.cacheGeneration > 0)
        #expect(model.snapshot?.item.status == .open)
        #expect(!model.actionsEnabled)

        await model.validate()
        #expect(model.actionsEnabled)
    }

    @Test func aValidationEvictedMidFetchRefetchesInsteadOfCertifying() async {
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

        coordinator.store.discardSnapshots()

        await release.open()
        await validation.value

        #expect(await getCalls.count == 3)
        #expect(model.validation == .validated)
    }

    @Test func aPostCommitRefetchEvictedMidFetchRefetchesInsteadOfCertifying() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")
        await model.validate()
        #expect(model.actionsEnabled)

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

        coordinator.store.discardSnapshots()

        await release.open()
        await submission.value

        #expect(await getCalls.count >= 2)
    }

    @Test func aSuccessResultEvictedMidFlightIsTreatedAsAmbiguousNotCleared() async {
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

        coordinator.store.discardSnapshots()

        await release.open()
        await submission.value

        #expect(await submitCalls.count == 2)
    }

    @Test func aRefetchEvictedMidFlightIsSettledAmbiguousNotFalselyApplied() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")
        await model.validate()
        #expect(model.actionsEnabled)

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

        coordinator.store.discardSnapshots()

        await release.open()
        await submission.value

        #expect(await submitCalls.count == 2)
    }

    @Test func aFailedLedgerPersistBlocksTheSendAndSurfacesIt() async throws {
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

        #expect(await submitCalls.count == 0)
        #expect(model.submissionError != nil)
        #expect(model.phase == .idle)
        #expect(coordinator.store.pendingCommandsByItemID["item-spec_approval"] == nil)
    }

    @Test func aRecoveredLedgerPersistLetsTheSendProceed() async throws {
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
        #expect(await submitCalls.count == 0)

        cache.failSaves = false
        await model.submit(.approve)

        #expect(await submitCalls.count == 1)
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
        #expect(await runCalls.count == 0)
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
        #expect(await runCalls.count == 0)
    }

    @Test func heartbeatLoopLongPollsFromTheHighestObservedRevision() async throws {
        let server = MockServer()
        await server.setRevisionWaitBound(.seconds(3600))
        let coordinator = makeCoordinator(server: server)
        let clock = ManualClock()

        let loop = Task { await coordinator.heartbeatLoop(every: .seconds(3600), clock: clock) }
        defer { loop.cancel() }
        await server.waitForHeldRevisionRequests(1)
        let cursors = try #require(coordinator.cursors)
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

        let operations = OperationRecorder()
        await server.setBeforeRespond { operationID in
            await operations.append(operationID)
        }
        await server.advance(itemID: "item-spec_approval")
        try #require(await clock.sleepRequest(2) == .init(offset: .zero))
        await server.waitForHeldRevisionRequests(1)

        #expect(await bootstrapCalls.count == 2)
        #expect(coordinator.cursors?.lastFullSnapshotRevision == start + 1)
        #expect(coordinator.store.freshness == .fresh)
        #expect(await server.receivedRevisionAfters == [nil, start, start + 1])
        let recorded = await operations.recorded
        #expect(Array(recorded.prefix(2)) == ["getHealth", "getSyncBootstrap"])
        #expect(recorded.filter { $0 == "getSyncRevision" }.count == 1)
        loop.cancel()
        await loop.value
    }

    @Test func heartbeatLoopDropsAnnouncedRevisionWhenHealthFails() async throws {
        let server = MockServer()
        await server.setRevisionWaitBound(.seconds(3600))
        let coordinator = makeCoordinator(server: server)
        let clock = ManualClock()

        let interval = Duration.seconds(3600)
        let floor = Duration.seconds(1)
        let loop = Task {
            await coordinator.heartbeatLoop(every: interval, changeFloor: floor, clock: clock)
        }
        defer { loop.cancel() }
        await server.waitForHeldRevisionRequests(1)
        let start = try #require(coordinator.cursors).lastFullSnapshotRevision
        #expect(await clock.sleepRequest(1) == .init(offset: .seconds(35)))

        await server.advance(itemID: "item-spec_approval")
        let held = await clock.sleepRequest(2)
        try #require(held == .init(offset: floor))

        await coordinator.refresh()
        #expect(coordinator.cursors?.lastFullSnapshotRevision == start + 1)
        #expect(coordinator.cursors?.highestObservedServerRevision == start + 1)
        #expect(coordinator.store.freshness == .fresh)

        let operations = OperationRecorder()
        await server.setBeforeRespond { operationID in
            await operations.append(operationID)
            throw MockOutage()
        }

        clock.advance(to: held)
        let backoff = await clock.sleepRequest(3)
        loop.cancel()
        await loop.value

        #expect(backoff == held.advanced(by: interval))
        #expect(coordinator.store.freshness == .unreachable)
        #expect(await operations.recorded == ["getHealth", "getSyncRevision", "listRuns"])
    }

    @Test func adoptingAnUnchangedSnapshotDoesNotNotifyUnchangedProperties() async throws {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let taskID = try #require(
            coordinator.tasks.first { $0.task.run_ids.contains(RunFixtures.activeRunID) }
        ).task.id
        await coordinator.refreshTimeline(for: RunFixtures.activeRunID)
        await coordinator.refreshTaskTimeline(for: taskID)
        #expect(!coordinator.answeredRunTimelineIDs.isEmpty)
        #expect(!coordinator.answeredTaskTimelineIDs.isEmpty)

        final class NotificationFlag: @unchecked Sendable {
            private let lock = NSLock()
            private var value = false
            var fired: Bool { lock.withLock { value } }
            func mark() { lock.withLock { value = true } }
        }

        func track(_ name: String, read: () -> Void) -> (String, NotificationFlag) {
            let flag = NotificationFlag()
            withObservationTracking {
                read()
            } onChange: {
                flag.mark()
            }
            return (name, flag)
        }

        let tracked: [(String, NotificationFlag)] = [
            track("runs") { _ = coordinator.runs },
            track("schedules") { _ = coordinator.schedules },
            track("usagePools") { _ = coordinator.usagePools },
            track("agentCatalog") { _ = coordinator.agentCatalog },
            track("tasks") { _ = coordinator.tasks },
            track("configuredProjects") { _ = coordinator.configuredProjects },
            track("routingPolicy") { _ = coordinator.routingPolicy },
            track("workflowPolicy") { _ = coordinator.workflowPolicy },
            track("unattendedOperation") { _ = coordinator.unattendedOperation },
            track("timelinesByRunID") { _ = coordinator.timelinesByRunID },
            track("answeredRunTimelineIDs") { _ = coordinator.answeredRunTimelineIDs },
            track("answeredTaskTimelineIDs") { _ = coordinator.answeredTaskTimelineIDs },
            track("store.snapshotsByID") { _ = coordinator.store.snapshotsByID },
            track("store.conversationsByID") { _ = coordinator.store.conversationsByID },
            track("store.openSnapshots") { _ = coordinator.store.openSnapshots },
        ]

        await coordinator.bootstrap()

        let notified = tracked.filter { $0.1.fired }.map(\.0)
        #expect(notified.isEmpty, "Unexpected notifications: \(notified)")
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
        clock.advance(by: .milliseconds(400))
        await server.advance(itemID: "item-spec_approval")
        let held = await clock.sleepRequest(2)
        try #require(held == .init(offset: floor))
        #expect(await calls.count == 2)

        clock.advance(to: held)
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

    @Test func anIdleLongPollTimeoutReadsNoRunList() async throws {
        let server = MockServer()
        await server.setRevisionWaitBound(.seconds(3600))
        let coordinator = makeCoordinator(server: server)
        let clock = ManualClock()
        let revisionCalls = Counter()
        let runCalls = Counter()
        let secondLongPoll = AsyncGate()
        await server.setBeforeRespond { operationID in
            switch operationID {
            case "getSyncRevision":
                if await revisionCalls.incrementAndGet() == 4 { await secondLongPoll.open() }
            case "listRuns":
                await runCalls.increment()
            default:
                break
            }
        }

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

        #expect(await runCalls.count == 0)
        #expect(coordinator.store.freshness == .fresh)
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
        let firstHeartbeat = ScriptedResponses([.hold(reached: reached, release: release)])
        await server.setAfterRespond { operationID in
            switch operationID {
            case "getSyncBootstrap":
                await bootstrapCalls.increment()
            case "getSyncRevision":
                try await firstHeartbeat.next()
            default:
                break
            }
        }

        await coordinator.bootstrap()
        let preCommitRound = Task { await coordinator.refresh() }
        await reached.wait()

        let taskID = try await submitTask(through: coordinator, source: "# Health check")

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

        await coordinator.refreshAfterCommit()

        #expect(await heartbeatCalls.count == 1)
        #expect(await bootstrapCalls.count == 1)
        #expect(await runCalls.count == 0)
        #expect(coordinator.lastUpdatedAt != nil)
    }

    @Test func aRoundSkipsTheRunListWhenItsHeartbeatEndsFresh() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        let bootstrapCalls = Counter()
        let runCalls = Counter()
        await server.setBeforeRespond { operationID in
            switch operationID {
            case "getSyncBootstrap":
                await bootstrapCalls.increment()
            case "listRuns":
                await runCalls.increment()
            default:
                break
            }
        }

        await coordinator.refresh()

        #expect(await bootstrapCalls.count == 1)
        #expect(await runCalls.count == 0)
        #expect(!coordinator.runs.isEmpty)
        #expect(coordinator.runs.map(\.run.id) == RunFixtures.defaultRuns().map(\.run.id).sorted())
        #expect(coordinator.store.freshness == .fresh)

        await coordinator.refresh()

        #expect(await bootstrapCalls.count == 1)
        #expect(await runCalls.count == 0)
        #expect(coordinator.store.freshness == .fresh)
    }

    @Test func manualRefreshJoinsTheRoundRefreshAfterCommitStarted() async {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        let heartbeatCalls = Counter()
        let reachedFirst = AsyncGate()
        let releaseFirst = AsyncGate()
        let reachedSecond = AsyncGate()
        let releaseSecond = AsyncGate()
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

        let afterCommit = Task { await coordinator.refreshAfterCommit() }
        await releaseFirst.open()
        await reachedSecond.wait()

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
        let failOpeningHeartbeat = OneShot()
        let mutation = OneShot()
        await server.setBeforeRespond { operationID in
            if operationID == "getSyncRevision", await failOpeningHeartbeat.fire() {
                throw MockServer.ForcedStatus(500)
            }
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
        #expect(await runCalls.count == 0)
    }

    @Test func recentFailedRefreshDoesNotSuppressReachabilityRecovery() async throws {
        let server = MockServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        await server.setBeforeRespond { operationID in
            if operationID == "getSyncRevision" { throw MockOutage() }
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

    @Test func coalescingDiskCachePersistsBootstrapSnapshotAndDurableStop() async throws {
        let directory = FileManager.default.temporaryDirectory
            .appendingPathComponent("freeside-sync-coalesce-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: directory) }
        let cache = CoalescingCacheStore.disk(directory: directory)
        let coordinator = makeCoordinator(server: MockServer(), cache: cache)

        await coordinator.bootstrap()
        let task = try #require(coordinator.tasks.first { $0.task.cancellation == nil })
        let prepared = try #require(coordinator.taskStop.prepare(taskID: task.task.id))
        #expect(coordinator.retainTaskStop(prepared.entry))
        await cache.waitForPendingWrites()

        let reloaded = try #require(DiskCacheStore(directory: directory).load())
        #expect(reloaded.cursors == coordinator.cursors)
        #expect(reloaded.tasks == coordinator.tasks)
        #expect(reloaded.attentionItems == coordinator.store.orderedSnapshots)
        #expect(reloaded.pendingTaskStops?[prepared.id] == prepared.entry)
    }
}

private struct MockOutage: Error {}
