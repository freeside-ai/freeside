import Foundation
import FreesideAPI
import FreesideTestSupport
import SwiftUI
import Testing

@testable import FreesideCore
@testable import FreesideModel

@Suite @MainActor struct TaskDeletionModelTests {
    private func coordinator(
        _ server: MockServer = MockServer(), cache: any CacheStore = InMemoryCacheStore()
    ) async -> SyncCoordinator {
        let result = SyncCoordinator(
            client: APIClientFactory.mock(server: server),
            device: DeviceIdentity(deviceID: "device-mock"), cache: cache, submissionDaemonID: "mock")
        await result.refresh()
        return result
    }

    private func active() throws -> Components.Schemas.TaskSnapshot {
        try #require(TaskFixtures.defaultTasks().first { $0.task.wip && $0.task.lifecycle == .active })
    }

    private func wipPreparation(_ coordinator: SyncCoordinator) throws -> TaskDeletionModel.Confirmation {
        let task = try #require(
            coordinator.tasks.first { $0.task.wip && TaskDisplay.offersDeletion($0.task) })
        return try #require(coordinator.taskDeletion.prepare(taskID: task.task.id))
    }

    private func menu(_ coordinator: SyncCoordinator, _ taskID: String) -> TaskActionsMenu {
        TaskActionsMenu(
            coordinator: coordinator, taskID: taskID, confirmation: .constant(nil), completion: .constant(nil),
            deletion: .constant(nil), lineChange: .constant(nil))
    }

    @Test func bindsSnapshotAndKeepsWIPTaskWorkingUntilItsWorkStops() async throws {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let prepared = try wipPreparation(coordinator)
        let taskID = prepared.entry.taskID
        let before = try #require(coordinator.tasks.first { $0.task.id == taskID })
        let command = prepared.entry.command
        #expect(command.expected_entity_version == before.entity_version)
        #expect(command.device_id == coordinator.store.device.deviceID)
        guard case .delete_task(let payload) = command.payload else {
            Issue.record("Wrong payload")
            return
        }
        #expect(payload.expected_sync_epoch == coordinator.cursors?.syncEpoch)
        #expect(payload.project_id == before.task.project_id)

        await coordinator.taskDeletion.confirm(prepared)
        let deleting = try #require(coordinator.tasks.first { $0.task.id == taskID }).task
        #expect(deleting.lifecycle == .deleting)
        #expect(TaskDisplay.rowStatus(deleting) == "Deleting…")
        let list = coordinator.unifiedList
        #expect((list.needsYou + list.working).contains { $0.taskSnapshot?.task.id == taskID })
        #expect(!list.finished.contains { $0.taskSnapshot?.task.id == taskID })
        #expect(coordinator.pendingTaskDeletions.isEmpty)
        #expect(!menu(coordinator, taskID).offersDeletion)

        await server.confirmPendingDelete(taskID: taskID)
        await coordinator.refresh()
        #expect(!coordinator.tasks.contains { $0.task.id == taskID })
        #expect(coordinator.pendingTaskDeletions.isEmpty)
        #expect(coordinator.taskDeletion.messages[taskID] == nil)
    }

    @Test func idleTaskLeavesAtOnce() async throws {
        var idle = try active()
        idle.task.wip = false
        let coordinator = await coordinator(MockServer(tasks: [idle]))
        let prepared = try #require(coordinator.taskDeletion.prepare(taskID: idle.task.id))
        await coordinator.taskDeletion.confirm(prepared)
        #expect(coordinator.tasks.isEmpty)
        #expect(coordinator.pendingTaskDeletions.isEmpty)
        #expect(coordinator.taskDeletion.messages[idle.task.id] == nil)
    }

    @Test(arguments: [
        (Components.Schemas.Task.lifecyclePayload?.some(.active), true), (.finished, true), (.stopped, true),
        (.abandoned, true), (nil, true), (.completing, false), (.deleting, false), (.unknown, false),
    ])
    func offerFollowsLifecycle(_ lifecycle: Components.Schemas.Task.lifecyclePayload?, offered: Bool) throws {
        var task = try active().task
        task.lifecycle = lifecycle
        #expect(TaskDisplay.offersDeletion(task) == offered)
    }

    @Test func menuOffersDeleteOnlyWhenTheDaemonServesIt() async throws {
        let finished = try #require(TaskFixtures.defaultTasks().first { $0.task.lifecycle == .finished })
        let server = MockServer(tasks: [finished])
        let coordinator = await coordinator(server)
        let menu = menu(coordinator, finished.task.id)
        #expect(menu.offersDeletion && menu.drawsMenu && !menu.isDisabled)

        coordinator.store.freshness = .syncFailing
        #expect(menu.offersDeletion && menu.deletionIsUnavailable && menu.isDisabled)
        #expect(coordinator.taskDeletion.prepare(taskID: finished.task.id) == nil)

        await server.setHealthFeatures([])
        await coordinator.refresh()
        #expect(coordinator.store.freshness == .fresh)
        #expect(!menu.offersDeletion)
        #expect(coordinator.taskDeletion.prepare(taskID: finished.task.id) == nil)
    }

    @Test func onlyLabelIntakeTasksCarryTheReintakeWarning() async throws {
        let issue = try #require(TaskFixtures.defaultTasks().first { $0.task.id == TaskFixtures.retryTaskID })
        let coordinator = await coordinator(MockServer(tasks: [issue]))
        #expect(coordinator.taskDeletion.prepare(taskID: issue.task.id)?.isFromLabelIntake == true)
        let artifact = TaskFixtures.artifactSourced(issue, artifactID: "artifact-1", digest: "sha256:prompt")
        #expect(!TaskDisplay.isFromLabelIntake(artifact.task))
    }

    @Test func unprovableStopKeepsTheDeletingTaskVisible() async throws {
        var failed = TaskFixtures.confirmedStopped(try active())
        failed.task.lifecycle = .deleting
        failed.task.wip = true
        failed.task.cancellation?.value1.state = .failed_to_stop
        failed.task.cancellation?.value1.acknowledgement?.value1.state = .failed_to_stop
        let coordinator = await coordinator(MockServer(tasks: [failed]))
        let task = try #require(coordinator.tasks.first).task
        #expect(TaskDisplay.isActive(task))
        #expect(TaskDisplay.rowStatus(task) == "Stop Unconfirmed · No New Work")
        #expect(!TaskStopView(coordinator: coordinator, taskID: task.id).isQuiet)
        #expect(coordinator.taskDeletion.prepare(taskID: task.id) == nil)
    }

    @Test func lostResponseSurvivesRelaunchAndRetryReplaysOriginalCommand() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let cache = DiskCacheStore(directory: directory)
        let server = MockServer()
        let first = await coordinator(server, cache: cache)
        let prepared = try wipPreparation(first)
        let lost = InjectedFailures(times: 1)
        await server.setAfterRespond { operation in
            if operation == "submitCommand" { try await lost.consume() }
        }
        await first.taskDeletion.confirm(prepared)
        #expect(first.pendingTaskDeletions[prepared.id]?.command == prepared.entry.command)
        #expect(first.pendingTaskDeletions[prepared.id]?.receipt == nil)
        #expect(!TaskDeletionView(coordinator: first, taskID: prepared.entry.taskID).isQuiet)
        let revision = try await first.store.client.getSyncRevision().ok.body.json

        let elsewhere = SyncCoordinator(client: first.store.client, cache: cache, submissionDaemonID: "other")
        #expect(elsewhere.taskDeletion.pending.isEmpty)

        let restored = SyncCoordinator(client: first.store.client, cache: cache)
        #expect(restored.taskDeletion.pending.first == prepared.entry)
        await restored.refresh()
        #expect(restored.pendingTaskDeletions[prepared.id]?.command == prepared.entry.command)
        await restored.taskDeletion.retry(prepared.id)
        #expect(restored.pendingTaskDeletions.isEmpty)
        #expect(try await restored.store.client.getSyncRevision().ok.body.json == revision)
    }

    @Test func staleConflictClearsPendingAndRequiresNewConfirmation() async throws {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let prepared = try wipPreparation(coordinator)
        let rotated = Counter()
        await server.setBeforeRespond { operation in
            if operation == "submitCommand", await rotated.incrementAndGet() == 1 { await server.rotateEpoch() }
        }
        await coordinator.taskDeletion.confirm(prepared)
        #expect(await rotated.count == 1)
        #expect(coordinator.pendingTaskDeletions.isEmpty)
        #expect(coordinator.taskDeletion.messages[prepared.entry.taskID]?.contains("confirm Delete again") == true)
        let next = try #require(coordinator.taskDeletion.prepare(taskID: prepared.entry.taskID))
        #expect(next.id != prepared.id)
    }

    @Test func refusalClearsPendingAndSaysSoWhileTheTaskIsListed() async throws {
        for status in [400, 404] {
            let server = MockServer()
            let coordinator = await coordinator(server)
            let prepared = try wipPreparation(coordinator)
            await server.setBeforeRespond { operation in
                if operation == "submitCommand" { throw MockServer.ForcedStatus(status) }
            }
            await coordinator.taskDeletion.confirm(prepared)
            #expect(coordinator.pendingTaskDeletions.isEmpty)
            #expect(
                coordinator.taskDeletion.messages[prepared.entry.taskID]?.contains("rejected by the daemon") == true)
        }
    }

    @Test func deleteAnsweredNotFoundAfterAnotherDeviceDeletedIsNotAnError() async throws {
        var idle = try active()
        idle.task.wip = false
        let server = MockServer(tasks: [idle])
        let coordinator = await coordinator(server)
        let other = await self.coordinator(server)
        let elsewhere = try #require(other.taskDeletion.prepare(taskID: idle.task.id))
        let prepared = try #require(coordinator.taskDeletion.prepare(taskID: idle.task.id))
        let otherClient = other.store.client
        let submissions = Counter()
        await server.setBeforeRespond { operation in
            if operation == "submitCommand", await submissions.incrementAndGet() == 1 {
                _ = try await otherClient.submitCommand(body: .json(elsewhere.entry.command)).ok
            }
        }
        await coordinator.taskDeletion.confirm(prepared)
        #expect(await submissions.count == 2)
        #expect(coordinator.tasks.isEmpty)
        #expect(coordinator.pendingTaskDeletions.isEmpty)
        #expect(coordinator.taskDeletion.messages[idle.task.id] == nil)
        #expect(coordinator.store.freshness == .fresh)
    }
}
