import Foundation
import FreesideAPI
import Testing

@testable import FreesideModel

@MainActor
@Suite struct UnifiedListCacheTests {
    @Test func cachedUnifiedListReflectsFilterNarrowingSnapshotAndBootstrapChanges() async throws {
        let server = MockServer(workflowProjects: ["empty-project", "freeside"])
        let coordinator = SyncCoordinator(
            client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        await coordinator.bootstrap()

        let initial = coordinator.unifiedList
        #expect(initial.knownProjects.contains("empty-project"))
        #expect(initial.knownProjects.contains("freeside"))
        #expect(!initial.needsYou.isEmpty)
        let workingTaskID = try #require(initial.working.first?.taskSnapshot?.task.id)

        coordinator.store.selectProjectFilter("empty-project")
        let filtered = coordinator.unifiedList
        #expect(filtered.needsYou.isEmpty)
        #expect(filtered.working.isEmpty)
        #expect(filtered.finished.isEmpty)

        coordinator.store.selectProjectFilter(nil)
        #expect(coordinator.unifiedList.rows.map(\.id) == initial.rows.map(\.id))

        coordinator.store.selectNarrowing(.position(.waitingOnYou))
        let narrowed = coordinator.unifiedList
        #expect(narrowed.working.isEmpty)
        #expect(narrowed.finished.isEmpty)
        #expect(!narrowed.holds(.task(workingTaskID)))

        coordinator.store.applyListFilters(
            .init(projectID: nil, narrowing: .position(.waitingOnYou), keptSelection: .task(workingTaskID)))
        #expect(coordinator.unifiedList.holds(.task(workingTaskID)))

        coordinator.store.selectNarrowing(nil)
        #expect(coordinator.unifiedList.rows.map(\.id) == initial.rows.map(\.id))

        var arrived = AttentionFixtures.fixture(type: .spec_approval)
        arrived.item.id = "item-cache-arrival"
        #expect(!coordinator.unifiedList.isOpen(itemID: arrived.item.id))
        #expect(coordinator.store.apply(arrived))
        #expect(coordinator.unifiedList.isOpen(itemID: arrived.item.id))

        var extraTask = try #require(TaskFixtures.defaultTasks().first { $0.task.id == workingTaskID })
        extraTask.task.id = "task-cache-arrival"
        var extraRun = try #require(RunFixtures.defaultRuns().first)
        extraRun.run.id = "run-cache-arrival"
        extraRun.run.task_id = extraTask.task.id
        extraRun.run.hold_usage_pool = "pool-cache-test"
        let addedTask = extraTask
        let addedRun = extraRun

        await server.setWorkflowProjects(["added-project", "empty-project", "freeside"])
        await server.setBootstrapTransform { snapshot in
            var copy = snapshot
            copy.tasks.append(addedTask)
            copy.runs.append(addedRun)
            return copy
        }
        await coordinator.bootstrap()

        let refreshed = coordinator.unifiedList
        #expect(refreshed.knownProjects.contains("added-project"))
        #expect(refreshed.holds(.task(addedTask.task.id)))

        coordinator.store.selectNarrowing(.waitingForSlot(pool: "pool-cache-test"))
        #expect(coordinator.unifiedList.rows.map(\.id) == [.task(addedTask.task.id)])
    }

    @Test func unchangedBootstrapAndRunPollLeaveVersionCountersUnchanged() async {
        let server = MockServer(workflowProjects: ["empty-project", "freeside"])
        let coordinator = SyncCoordinator(
            client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        await coordinator.bootstrap()
        await coordinator.rowHistoryLoad?.value

        let listInputsVersionBefore = coordinator.listInputsVersion
        let snapshotListVersionBefore = coordinator.store.snapshotListVersion

        await coordinator.bootstrap()
        await coordinator.rowHistoryLoad?.value
        #expect(coordinator.listInputsVersion == listInputsVersionBefore)
        #expect(coordinator.store.snapshotListVersion == snapshotListVersionBefore)

        await coordinator.refreshRuns()
        #expect(coordinator.listInputsVersion == listInputsVersionBefore)
        #expect(coordinator.store.snapshotListVersion == snapshotListVersionBefore)
    }
}
