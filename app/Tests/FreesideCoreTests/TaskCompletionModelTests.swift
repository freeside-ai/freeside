import Foundation
import FreesideAPI
import FreesideTestSupport
import SwiftUI
import Testing

@testable import FreesideCore
@testable import FreesideModel

@Suite @MainActor struct TaskCompletionModelTests {
    private func coordinator(
        _ server: MockServer = MockServer(), cache: any CacheStore = InMemoryCacheStore(),
        device: String = "device-mock", daemon: String = "mock"
    ) async -> SyncCoordinator {
        let result = SyncCoordinator(
            client: APIClientFactory.mock(server: server),
            device: DeviceIdentity(deviceID: device), cache: cache, submissionDaemonID: daemon)
        await result.refresh()
        return result
    }

    private func wipPreparation(_ coordinator: SyncCoordinator) throws -> TaskCompletionModel.Confirmation {
        let task = try #require(
            coordinator.tasks.first { $0.task.wip && TaskDisplay.offersCompletion($0.task) })
        return try #require(coordinator.taskCompletion.prepare(taskID: task.task.id))
    }

    @Test func bindsSnapshotAndConvergesWIPTaskThroughCompletingToFinished() async throws {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let prepared = try wipPreparation(coordinator)
        let before = try #require(coordinator.tasks.first { $0.task.id == prepared.entry.taskID })
        let command = prepared.entry.command
        #expect(command.expected_entity_version == before.entity_version)
        #expect(command.expected_bindings == nil)
        #expect(command.device_id == coordinator.store.device.deviceID)
        guard case .complete_task(let payload) = command.payload else {
            Issue.record("Wrong payload")
            return
        }
        #expect(payload.expected_sync_epoch == coordinator.cursors?.syncEpoch)
        #expect(payload.project_id == before.task.project_id)

        await coordinator.taskCompletion.confirm(prepared)
        let completing = try #require(coordinator.tasks.first { $0.task.id == before.task.id })
        #expect(completing.task.lifecycle == .completing)
        #expect(completing.task.wip)
        #expect(TaskDisplay.rowStatus(completing.task) == "Completing…")
        #expect(TaskCompletionView(coordinator: coordinator, taskID: before.task.id).showsSyncedCompletion)
        #expect(coordinator.pendingTaskCompletions.isEmpty)
        #expect(coordinator.taskCompletion.prepare(taskID: before.task.id) == nil)

        await server.confirmPendingCompletion(taskID: before.task.id)
        await coordinator.refresh()
        let finished = try #require(coordinator.tasks.first { $0.task.id == before.task.id })
        #expect(finished.task.lifecycle == .finished)
        #expect(!finished.task.wip)
        #expect(finished.task.lifecycle_facts.last?.kind == .operator_completed)
        #expect(TaskDisplay.rowStatus(finished.task) == "Finished · Marked Complete")
        #expect(TaskCompletionView(coordinator: coordinator, taskID: before.task.id).showsSyncedCompletion)
        #expect(coordinator.pendingTaskCompletions.isEmpty)
    }

    @Test func idleTaskFinishesImmediatelyOnConfirm() async throws {
        var idle = try #require(TaskFixtures.defaultTasks().first { $0.task.wip && $0.task.lifecycle == .active })
        idle.task.wip = false
        let coordinator = await coordinator(MockServer(tasks: [idle]))
        let prepared = try #require(coordinator.taskCompletion.prepare(taskID: idle.task.id))
        await coordinator.taskCompletion.confirm(prepared)
        let finished = try #require(coordinator.tasks.first { $0.task.id == idle.task.id })
        #expect(finished.task.lifecycle == .finished)
        #expect(!finished.task.wip)
        #expect(finished.task.cancellation == nil)
        #expect(finished.task.lifecycle_facts.last?.kind == .operator_completed)
        #expect(TaskDisplay.rowStatus(finished.task) == "Finished · Marked Complete")
        #expect(coordinator.pendingTaskCompletions.isEmpty)
    }

    @Test func eligibilityFollowsStartedFactAndLifecycle() async throws {
        let active = try #require(TaskFixtures.defaultTasks().first { $0.task.wip && $0.task.lifecycle == .active })
        let finished = try #require(TaskFixtures.defaultTasks().first { $0.task.lifecycle == .finished })
        var unstarted = active
        unstarted.task.lifecycle_facts = []
        let stopped = TaskFixtures.confirmedStopped(active)
        let abandoned = TaskFixtures.explicitlyAbandoned(active)

        let unstartedCoordinator = await coordinator(MockServer(tasks: [unstarted]))
        #expect(unstartedCoordinator.taskCompletion.prepare(taskID: unstarted.task.id) == nil)
        let unstartedMenu = TaskActionsMenu(
            coordinator: unstartedCoordinator, taskID: unstarted.task.id,
            confirmation: .constant(nil), completion: .constant(nil), deletion: .constant(nil),
            lineChange: .constant(nil))
        #expect(!unstartedMenu.offersCompletion)

        let finishedCoordinator = await coordinator(MockServer(tasks: [finished]))
        #expect(finishedCoordinator.taskCompletion.prepare(taskID: finished.task.id) == nil)
        let finishedMenu = TaskActionsMenu(
            coordinator: finishedCoordinator, taskID: finished.task.id,
            confirmation: .constant(nil), completion: .constant(nil), deletion: .constant(nil),
            lineChange: .constant(nil))
        #expect(!finishedMenu.offersCompletion)
        #expect(!TaskCompletionView(coordinator: finishedCoordinator, taskID: finished.task.id).showsSyncedCompletion)

        let stoppedCoordinator = await coordinator(MockServer(tasks: [stopped]))
        #expect(stoppedCoordinator.taskCompletion.prepare(taskID: stopped.task.id) != nil)
        let stoppedMenu = TaskActionsMenu(
            coordinator: stoppedCoordinator, taskID: stopped.task.id,
            confirmation: .constant(nil), completion: .constant(nil), deletion: .constant(nil),
            lineChange: .constant(nil))
        #expect(stoppedMenu.offersCompletion)
        #expect(!stoppedMenu.offersStop)
        #expect(stoppedMenu.drawsMenu)
        #expect(!stoppedMenu.isDisabled)

        let abandonedCoordinator = await coordinator(MockServer(tasks: [abandoned]))
        #expect(abandonedCoordinator.taskCompletion.prepare(taskID: abandoned.task.id) != nil)
        let abandonedMenu = TaskActionsMenu(
            coordinator: abandonedCoordinator, taskID: abandoned.task.id,
            confirmation: .constant(nil), completion: .constant(nil), deletion: .constant(nil),
            lineChange: .constant(nil))
        #expect(abandonedMenu.offersCompletion)
    }

    @Test func completingTeardownFailureShowsUnprovableStopGuidance() async throws {
        let active = try #require(TaskFixtures.defaultTasks().first { $0.task.wip && $0.task.lifecycle == .active })
        var failed = TaskFixtures.confirmedStopped(active)
        failed.task.lifecycle = .completing
        failed.task.wip = true
        failed.task.cancellation?.value1.state = .failed_to_stop
        failed.task.cancellation?.value1.acknowledgement?.value1.state = .failed_to_stop
        let coordinator = await coordinator(MockServer(tasks: [failed]))
        let task = try #require(coordinator.tasks.first { $0.task.id == failed.task.id }?.task)
        #expect(TaskDisplay.rowStatus(task) == "Stop Unconfirmed · No New Work")
        #expect(!TaskStopView(coordinator: coordinator, taskID: task.id).isQuiet)
        #expect(coordinator.taskCompletion.prepare(taskID: task.id) == nil)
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
        await first.taskCompletion.confirm(prepared)
        #expect(first.pendingTaskCompletions[prepared.id]?.command == prepared.entry.command)
        #expect(first.pendingTaskCompletions[prepared.id]?.receipt == nil)
        #expect(!TaskCompletionView(coordinator: first, taskID: prepared.entry.taskID).isQuiet)
        let revision = try await first.store.client.getSyncRevision().ok.body.json

        let restored = SyncCoordinator(client: first.store.client, cache: cache)
        #expect(restored.taskCompletion.pending.first == prepared.entry)
        await restored.refresh()
        #expect(try await restored.store.client.getSyncRevision().ok.body.json == revision)
        #expect(restored.pendingTaskCompletions[prepared.id]?.command == prepared.entry.command)
        await restored.taskCompletion.retry(prepared.id)
        #expect(restored.pendingTaskCompletions.isEmpty)
        #expect(try await restored.store.client.getSyncRevision().ok.body.json == revision)
    }

    @Test func staleConflictClearsPendingAndRequiresNewConfirmation() async throws {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let prepared = try wipPreparation(coordinator)
        guard case .complete_task(let payload) = prepared.entry.command.payload else {
            Issue.record("Wrong payload")
            return
        }
        let rotated = Counter()
        await server.setBeforeRespond { operation in
            if operation == "submitCommand", await rotated.incrementAndGet() == 1 { await server.rotateEpoch() }
        }
        await coordinator.taskCompletion.confirm(prepared)
        #expect(await rotated.count == 1)
        #expect(coordinator.pendingTaskCompletions.isEmpty)
        #expect(
            coordinator.taskCompletion.messages[prepared.entry.taskID]?.contains("confirm Mark Complete again") == true)
        let next = try #require(coordinator.taskCompletion.prepare(taskID: prepared.entry.taskID))
        #expect(next.id != prepared.id)
        guard case .complete_task(let nextPayload) = next.entry.command.payload else {
            Issue.record("Wrong payload")
            return
        }
        #expect(nextPayload.expected_sync_epoch != payload.expected_sync_epoch)
    }

    @Test func badRequestClearsPendingAndShowsRefusalMessage() async throws {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let prepared = try wipPreparation(coordinator)
        await server.setBeforeRespond { operation in
            if operation == "submitCommand" { throw MockServer.ForcedStatus(400) }
        }
        await coordinator.taskCompletion.confirm(prepared)
        #expect(coordinator.pendingTaskCompletions.isEmpty)
        #expect(coordinator.taskCompletion.messages[prepared.entry.taskID]?.contains("rejected by the daemon") == true)
        #expect(!TaskCompletionView(coordinator: coordinator, taskID: prepared.entry.taskID).isQuiet)
    }

    @Test func unansweredCompletionClearsWhenDeletedTaskLeavesSync() async throws {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let prepared = try wipPreparation(coordinator)
        let target = try #require(coordinator.tasks.first { $0.task.id == prepared.entry.taskID })
        let epoch = try #require(coordinator.cursors?.syncEpoch)
        let lost = InjectedFailures(times: 1)
        await server.setBeforeRespond { operation in
            if operation == "submitCommand" { try await lost.consume() }
        }
        await coordinator.taskCompletion.confirm(prepared)
        #expect(coordinator.pendingTaskCompletions[prepared.id]?.receipt == nil)
        #expect(
            FreesideRootView.unsentActionCount(
                pendingCommands: 0, pendingTaskSubmissions: 0, taskStops: [],
                taskCompletions: coordinator.pendingTaskCompletions.values, taskDeletions: []) == 1)

        let deleteCommand = Components.Schemas.ClientCommand(
            command_id: "delete-\(target.task.id)", device_id: coordinator.store.device.deviceID,
            expected_entity_version: target.entity_version,
            payload: .delete_task(
                .init(
                    kind: .delete_task, task_id: target.task.id, project_id: target.task.project_id,
                    expected_sync_epoch: epoch)))
        _ = try await coordinator.store.client.submitCommand(body: .json(deleteCommand)).ok
        await server.confirmPendingDelete(taskID: target.task.id)

        await coordinator.refresh()
        #expect(!coordinator.tasks.contains { $0.task.id == target.task.id })
        #expect(coordinator.pendingTaskCompletions.isEmpty)
        #expect(
            FreesideRootView.unsentActionCount(
                pendingCommands: 0, pendingTaskSubmissions: 0, taskStops: [],
                taskCompletions: coordinator.pendingTaskCompletions.values, taskDeletions: []) == 0)
    }
}
