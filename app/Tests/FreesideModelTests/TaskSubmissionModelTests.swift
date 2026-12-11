import Foundation
import FreesideAPI
import FreesideTestSupport
import Testing

@testable import FreesideModel

@Suite @MainActor struct TaskSubmissionModelTests {
    private func coordinator(server: MockServer = MockServer()) -> SyncCoordinator {
        SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
    }

    @Test func submitCreatesTaskVisibleAfterRefresh() async throws {
        let coordinator = coordinator()
        let model = TaskSubmissionModel(coordinator: coordinator)
        let taskID = await model.submit(
            projectID: "project-1", source: "# Add a health endpoint\n\nExpose /health.",
            name: "Health endpoint")
        guard let taskID else {
            Issue.record("submit returned no task id; state \(model.state)")
            return
        }
        #expect(model.state == .submitted(taskID: taskID))
        let runs = try await coordinator.store.client.listRuns().ok.body.json
        #expect(runs.contains { $0.run.task_id == taskID })
    }

    @Test func submitSeesTheTaskEvenWhenARefreshWasAlreadyInFlight() async throws {
        let server = MockServer()
        let coordinator = coordinator(server: server)
        let model = TaskSubmissionModel(coordinator: coordinator)
        let reached = AsyncGate()
        let release = AsyncGate()
        let committed = AsyncGate()
        await server.setBeforeRespond { operationID in
            guard operationID == "submitCommand" else { return }
            let firstHeartbeat = ScriptedResponses([.hold(reached: reached, release: release)])
            await server.setAfterRespond { operationID in
                switch operationID {
                case "submitCommand": await committed.open()
                case "getSyncRevision": try await firstHeartbeat.next()
                default: break
                }
            }
            Task { @MainActor in await coordinator.refresh() }
            await reached.wait()
        }

        let submission = Task {
            await model.submit(projectID: "project-1", source: "# Health check")
        }
        await committed.wait()
        await Task.yield()
        await release.open()
        let taskID = await submission.value

        let id = try #require(taskID)
        #expect(model.state == .submitted(taskID: id))
        #expect(coordinator.tasks.contains { $0.task.id == id })
    }

    @Test func submitValidatesAnUnvalidatedCacheBeforeSending() async throws {
        let server = MockServer()
        let coordinator = coordinator(server: server)
        await coordinator.bootstrap()
        await server.advanceRun(id: RunFixtures.activeRunID)
        await coordinator.refreshRuns()
        #expect(coordinator.store.freshness == .unvalidated)
        #expect(TaskSubmissionModel.canCompose(freshness: coordinator.store.freshness))

        let operations = OperationLog()
        await server.setBeforeRespond { await operations.append($0) }
        let model = TaskSubmissionModel(coordinator: coordinator)
        let taskID = await model.submit(projectID: "project-1", source: "# Health check")

        let id = try #require(taskID)
        #expect(model.state == .submitted(taskID: id))
        let issued = await operations.ids
        let send = try #require(issued.firstIndex(of: "submitCommand"))
        #expect(issued[..<send].contains("getSyncRevision"))
    }

    @Test func cancellingDuringValidationSendsNothing() async {
        let server = MockServer()
        let coordinator = coordinator(server: server)
        await coordinator.bootstrap()
        let reached = AsyncGate()
        let release = AsyncGate()
        let validationRead = ScriptedResponses([.hold(reached: reached, release: release)])
        let operations = OperationLog()
        await server.setBeforeRespond { operationID in
            await operations.append(operationID)
            if operationID == "getSyncRevision" { try await validationRead.next() }
        }

        let model = TaskSubmissionModel(coordinator: coordinator)
        let submission = Task {
            await model.submit(projectID: "project-1", source: "# Health check")
        }
        await reached.wait()
        submission.cancel()
        await release.open()
        let taskID = await submission.value

        #expect(taskID == nil)
        #expect(model.state == .idle)
        #expect(model.pendingSubmissions.isEmpty)
        #expect(!(await operations.ids).contains("submitCommand"))
    }

    @Test func unreachableDaemonSendsNothing() async {
        let server = MockServer()
        let coordinator = coordinator(server: server)
        await coordinator.bootstrap()
        let operations = OperationLog()
        await server.setBeforeRespond { operationID in
            await operations.append(operationID)
            throw InjectedFailure()
        }

        let model = TaskSubmissionModel(coordinator: coordinator)
        let taskID = await model.submit(projectID: "project-1", source: "# Health check")

        #expect(taskID == nil)
        guard case .rejected = model.state else {
            Issue.record("expected a rejection; state \(model.state)")
            return
        }
        #expect(model.pendingSubmissions.isEmpty)
        #expect(!(await operations.ids).contains("submitCommand"))
    }

    @Test func sameSourceCreatesDistinctTasks() async {
        let coordinator = coordinator()
        let model = TaskSubmissionModel(coordinator: coordinator)
        let first = await model.submit(projectID: "project-1", source: "Repeated source.")
        let second = await model.submit(projectID: "project-1", source: "Repeated source.")
        #expect(first != nil)
        #expect(first != second)
    }

    @Test func differentProjectsCreateDistinctTasks() async {
        let coordinator = coordinator()
        let model = TaskSubmissionModel(coordinator: coordinator)
        let a = await model.submit(projectID: "project-1", source: "Shared source.")
        let b = await model.submit(projectID: "project-2", source: "Shared source.")
        #expect(a != nil && b != nil)
        #expect(a != b)
    }

    @Test func trustGateRejectsATamperedResult() async {
        let server = MockServer()
        await server.setCommandResultTransform { result in
            guard case .submit_task(var record) = result.record else { return result }
            record.source_digest = .init(value1: "sha256:" + String(repeating: "0", count: 64))
            return .init(record: .submit_task(record), revision: result.revision)
        }
        let model = TaskSubmissionModel(coordinator: coordinator(server: server))
        let taskID = await model.submit(projectID: "project-1", source: "Some work.")
        #expect(taskID == nil)
        #expect(model.state == .lost)
        #expect(model.pendingSubmissions.count == 1)
        #expect(model.promptHistory.entries.isEmpty)
    }

    @Test func lostResponseRetriesWithTheSameCommandID() async throws {
        let server = MockServer()
        let coordinator = coordinator(server: server)
        let model = TaskSubmissionModel(coordinator: coordinator)
        let lost = InjectedFailures(times: 1)
        await server.setAfterRespond { operationID in
            if operationID == "submitCommand" { try await lost.consume() }
        }
        let first = await model.submit(projectID: "project-1", source: "Add a health endpoint.")
        #expect(first == nil)
        #expect(model.state == .lost)

        let taskID = await model.retry()
        guard let taskID else {
            Issue.record("retry returned no task id; state \(model.state)")
            return
        }
        #expect(model.state == .submitted(taskID: taskID))
        let runs = try await coordinator.store.client.listRuns().ok.body.json
        #expect(runs.filter { $0.run.task_id == taskID }.count == 1)
    }

    @Test func revokedDevicePreservesSubmissionAndSetsUnauthenticated() async throws {
        let server = MockServer(authMode: .enforcing)
        await server.seedPairingCode("483911")
        let grant = try await APIClientFactory.mock(server: server).pairDevice(
            body: .json(.init(pairing_code: "483911", display_name: "Ben's iPhone"))
        ).created.body.json
        guard case .active(let active) = grant.device.device else {
            Issue.record("expected an active device")
            return
        }
        let client = APIClientFactory.mock(server: server) { grant.device_token }
        let coordinator = SyncCoordinator(
            client: client, device: DeviceIdentity(deviceID: active.id), cache: InMemoryCacheStore())
        await server.setBeforeRespond { operationID in
            guard operationID == "submitCommand" else { return }
            _ = try await client.revokeDevice(path: .init(device_id: active.id)).ok
        }

        let model = TaskSubmissionModel(coordinator: coordinator)
        let taskID = await model.submit(projectID: "project-1", source: "Work after revocation.")
        #expect(taskID == nil)
        #expect(model.state == .lost)
        #expect(model.pendingSubmissions.count == 1)
        #expect(coordinator.store.freshness == .unauthenticated)
    }

    @Test func chosenAgentsReachTheTaskAsSubmitLines() async throws {
        let coordinator = coordinator()
        let model = TaskSubmissionModel(coordinator: coordinator)
        let lines = AgentChoiceDisplay.taskLines(choices: [
            .specifier: UsageFixtures.agentSelection("claude-secondary"),
            .implementer: UsageFixtures.agentSelection("claude-secondary"),
            .remediator: UsageFixtures.agentSelection("claude-secondary"),
            .reviewer: UsageFixtures.agentSelection("codex-primary"),
        ])
        let taskID = try #require(
            await model.submit(projectID: "project-1", source: "Add a health endpoint.", taskLines: lines))
        let task = try #require(coordinator.tasks.first { $0.task.id == taskID }?.task)
        #expect(task.task_lines.map(\.role) == [.specifier, .implementer, .remediator, .reviewer])
        #expect(task.task_lines.allSatisfy { $0.agent == nil })
        #expect(
            task.task_lines.map(\.selection?.value1)
                == [
                    "claude-secondary", "claude-secondary", "claude-secondary", "codex-primary",
                ].map(UsageFixtures.agentSelection))
        #expect(task.task_lines.allSatisfy { $0.source == .submit_task && $0.version == 1 })
    }

    @Test func noChoiceSendsNoTaskLinesField() async throws {
        let server = MockServer()
        let coordinator = coordinator(server: server)
        let model = TaskSubmissionModel(coordinator: coordinator)
        await server.setBeforeRespond { operationID in
            if operationID == "submitCommand" { throw MockServer.ForcedStatus(503) }
        }
        await model.submit(projectID: "project-1", source: "Add a health endpoint.")
        let command = try #require(model.pendingSubmissions.first)
        let json = try #require(String(data: JSONEncoder().encode(command), encoding: .utf8))
        #expect(!json.contains("task_lines"))
    }

    @Test func retryResendsTheSavedLinesUnchanged() async throws {
        let server = MockServer()
        let coordinator = coordinator(server: server)
        let model = TaskSubmissionModel(coordinator: coordinator)
        let lost = InjectedFailures(times: 1)
        await server.setAfterRespond { operationID in
            if operationID == "submitCommand" { try await lost.consume() }
        }
        let lines = AgentChoiceDisplay.taskLines(choices: [.reviewer: UsageFixtures.agentSelection("claude-primary")])
        #expect(
            await model.submit(projectID: "project-1", source: "Add a health endpoint.", taskLines: lines) == nil)
        let saved = try #require(model.pendingSubmissions.first)
        guard case .submit_task(let payload) = saved.payload else {
            Issue.record("expected a submit_task command")
            return
        }
        #expect(payload.task_lines == lines)

        let taskID = try #require(await model.retry())
        let task = try #require(coordinator.tasks.first { $0.task.id == taskID }?.task)
        #expect(task.task_lines.map(\.selection?.value1) == [UsageFixtures.agentSelection("claude-primary")])
        #expect(task.task_lines.first?.set_by == saved.command_id)
    }

    @Test func canComposeUnlessSyncIsFailing() {
        #expect(TaskSubmissionModel.canCompose(freshness: .fresh))
        #expect(TaskSubmissionModel.canCompose(freshness: .unvalidated))
        for freshness in Self.failingFreshness {
            #expect(!TaskSubmissionModel.canCompose(freshness: freshness))
        }
    }

    @Test func everyClosedComposerStatesItsReason() {
        #expect(TaskSubmissionModel.composeBlockedReason(freshness: .fresh) == nil)
        #expect(TaskSubmissionModel.composeBlockedReason(freshness: .unvalidated) == nil)
        for freshness in Self.failingFreshness {
            let reason = TaskSubmissionModel.composeBlockedReason(freshness: freshness)
            #expect(reason?.isEmpty == false)
        }
    }

    private static let failingFreshness: [InboxStore.Freshness] = [
        .unreachable,
        .syncFailing,
        .incompatible(.appBelowFloor(floor: 1, daemonVersion: "other")),
        .unauthenticated,
    ]
}

actor OperationLog {
    private(set) var ids: [String] = []

    func append(_ id: String) {
        ids.append(id)
    }
}
