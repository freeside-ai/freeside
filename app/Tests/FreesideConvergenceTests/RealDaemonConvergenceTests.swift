import Foundation
import FreesideAPI
import FreesideCore
import Testing

@Suite(.serialized, .enabled(if: ConvergenceEnvironment.isConfigured))
@MainActor
struct RealDaemonConvergenceTests {
    @Test func automationReadAndStaleControlLeaveTheRevisionAlone() async throws {
        let device = try await ConvergenceHarness.pairDevice(displayName: "Automation inspection")
        let coordinator = ConvergenceHarness.coordinator(for: device, cache: InMemoryCacheStore())
        await coordinator.refresh()
        let revision = try await device.client.getSyncRevision().ok.body.json.revision
        let status = try await device.client.listAutomations().ok.body.json
        #expect(status.as_of_revision == revision)
        await coordinator.automations.refresh()
        #expect(coordinator.automations.roles == status.roles)
        #expect(coordinator.automations.roles.allSatisfy { coordinator.automations.choices($0).isEmpty })
        #expect(status.roles.map(\.role) == [.land_hyphen_approved_hyphen_prs, .merge_hyphen_cleanup])
        #expect(status.roles.allSatisfy { $0.available_controls.isEmpty && $0.authority == .unavailable })
        let command = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: device.identity.deviceID,
            payload: .control_automation(
                .init(
                    kind: .control_automation, sync_epoch: status.sync_epoch, project_id: "submission-convergence",
                    repository_id: 12, role: .merge_hyphen_cleanup, generation: 2, control_revision: 1, action: .pause))
        )
        let rejection = try await device.client.submitCommand(body: .json(command)).conflict.body.json
        guard case .AutomationRejection(let conflict) = rejection else {
            Issue.record("Expected a replacement automation view")
            return
        }
        #expect(conflict.current_automations.roles == status.roles)
        #expect(try await device.client.getSyncRevision().ok.body.json.revision == status.as_of_revision)
    }

    @Test func taskSubmissionRestoresForManualRetryAndNewWorkStaysDistinct() async throws {
        let device = try await ConvergenceHarness.pairDevice(displayName: "Submission recovery")
        let cache = InMemoryCacheStore()
        let first = ConvergenceHarness.coordinator(for: device, cache: cache)
        let model = TaskSubmissionModel(coordinator: first)
        device.transport.loseResponses(operations: ["submitCommand"])
        #expect(await model.submit(projectID: "submission-convergence", source: "# Same deliberate work") == nil)
        let saved = try #require(model.pendingSubmissions.first)
        #expect(model.state == .lost)
        device.transport.restore()

        let restored = ConvergenceHarness.coordinator(for: device, cache: cache)
        let recovered = TaskSubmissionModel(coordinator: restored)
        await restored.refresh()
        #expect(device.transport.count(for: "submitCommand") == 1)
        #expect(recovered.selectPending(saved.command_id) != nil)
        #expect(device.transport.count(for: "submitCommand") == 1)
        let originalTask = try #require(await recovered.retry())
        #expect(device.transport.count(for: "submitCommand") == 2)
        #expect(recovered.pendingSubmissions.isEmpty)
        let nextTask = try #require(
            await recovered.submit(projectID: "submission-convergence", source: "# Same deliberate work"))
        #expect(originalTask != nextTask)
        let original = try #require(restored.tasks.first { $0.task.id == originalTask })
        let next = try #require(restored.tasks.first { $0.task.id == nextTask })
        #expect(original.task.run_ids.count == 1 && next.task.run_ids.count == 1)
        #expect(original.task.run_ids != next.task.run_ids)
        #expect(original.task.campaign_ids != next.task.campaign_ids)
    }

    @Test func submittedAgentChoicesBecomeTheTasksLinesAndReplayInAnyOrder() async throws {
        let device = try await ConvergenceHarness.pairDevice(displayName: "Agent choice")
        let coordinator = ConvergenceHarness.coordinator(for: device)
        let claude = UsageFixtures.selection("convergence-claude/claude_code", "opus", "high")
        let codex = UsageFixtures.selection("convergence-codex/codex_cli", "gpt-5.5-codex", "harness_default")
        let lines = try #require(
            AgentChoiceDisplay.taskLines(choices: [
                .specifier: claude, .implementer: claude, .remediator: claude, .reviewer: codex,
            ]))
        let commandID = UUID().uuidString
        func command(_ lines: [Components.Schemas.TaskLineInput]) -> Components.Schemas.ClientCommand {
            .init(
                command_id: commandID, device_id: device.identity.deviceID,
                payload: .submit_task(
                    .init(
                        kind: .submit_task, project_id: "submission-convergence", source: "# Agent choice fixture",
                        task_lines: lines)))
        }
        let created = try await device.client.submitCommand(body: .json(command(lines))).ok.body.json
        guard case .submit_task(let record) = created.record else {
            Issue.record("expected a submit_task record")
            return
        }
        #expect(record.task_lines?.map(\.role) == lines.map(\.role))
        #expect(record.task_lines?.allSatisfy { $0.agent == nil } == true)
        #expect(record.task_lines?.map(\.selection?.value1) == lines.map(\.selection))
        await coordinator.refresh()
        let task = try #require(coordinator.tasks.first { $0.task.id == record.task_id }?.task)
        #expect(task.task_lines.map(\.role) == [.specifier, .implementer, .remediator, .reviewer])
        #expect(task.task_lines.allSatisfy { $0.agent == nil })
        #expect(task.task_lines.map(\.selection?.value1) == lines.map(\.selection))
        for line in task.task_lines {
            #expect(line.source == .submit_task && line.set_by == commandID && line.version == 1)
            #expect(line.predecessor_id == nil && line.provenance == nil)
        }

        let replay = try await device.client.submitCommand(body: .json(command(lines.reversed()))).ok.body.json
        #expect(replay.record == created.record)
        let sonnet = UsageFixtures.selection("convergence-claude/claude_code", "sonnet", "high")
        let changed = lines.map { Components.Schemas.TaskLineInput(role: $0.role, selection: sonnet) }
        guard case .badRequest = try await device.client.submitCommand(body: .json(command(changed))) else {
            Issue.record("expected changed lines to be refused 400")
            return
        }

        let unserved = UsageFixtures.selection("convergence-claude/claude_code", "haiku", "high")
        let fresh = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: device.identity.deviceID,
            payload: .submit_task(
                .init(
                    kind: .submit_task, project_id: "submission-convergence", source: "# Unserved model",
                    task_lines: [.init(role: .implementer, selection: unserved)])))
        guard case .badRequest = try await device.client.submitCommand(body: .json(fresh)) else {
            Issue.record("expected an unserved model to be refused 400")
            return
        }
    }

    @Test func stopTaskAcceptanceReplayAndStaleBinding() async throws {
        let device = try await ConvergenceHarness.pairDevice(displayName: "Task Stop")
        let submission = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: device.deviceID,
            payload: .submit_task(
                .init(
                    kind: .submit_task, project_id: "submission-convergence", source: "# Cancellation contract fixture")
            ))
        let submitted = try await device.client.submitCommand(body: .json(submission)).ok.body.json
        guard case .submit_task(let created) = submitted.record else {
            Issue.record("missing submission")
            return
        }
        let before = try await device.client.getSyncBootstrap().ok.body.json
        let task = try #require(before.tasks.first { $0.task.id == created.task_id })
        let command = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: device.deviceID,
            expected_entity_version: task.entity_version,
            payload: .stop_task(
                .init(
                    kind: .stop_task, task_id: task.task.id, project_id: task.task.project_id,
                    expected_sync_epoch: before.sync_epoch)))
        let result = try await device.client.submitCommand(body: .json(command)).ok.body.json
        #expect(CommandResultTrust.accepts(result, for: command))
        #expect(try await device.client.submitCommand(body: .json(command)).ok.body.json == result)
        let after = try await device.client.getSyncBootstrap().ok.body.json
        let current = try #require(after.tasks.first { $0.task.id == task.task.id })
        #expect(current.task.cancellation?.value1.state == .requested)
        #expect(current.task.cancellation?.value1.acknowledgement == nil)
        #expect(current.task.wip == task.task.wip)
        #expect(current.task.lifecycle == task.task.lifecycle)
        #expect(current.task.lifecycle_facts == task.task.lifecycle_facts)
        #expect(current.task.current_position == task.task.current_position)
        var stale = command
        stale.command_id = UUID().uuidString
        stale.expected_entity_version = after.revision + 1
        let rejection = try await device.client.submitCommand(body: .json(stale)).conflict.body.json
        guard case .StaleTaskRejection(let replacement) = rejection else {
            Issue.record("wrong rejection arm")
            return
        }
        #expect(replacement.replacement_task == current)
        #expect(replacement.sync_epoch == after.sync_epoch)
    }

    @Test func stopTaskAcceptsVersionBelowCurrentAfterUnrelatedWrite() async throws {
        let device = try await ConvergenceHarness.pairDevice(displayName: "Task Stop live revision")
        let submission = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: device.deviceID,
            payload: .submit_task(
                .init(kind: .submit_task, project_id: "submission-convergence", source: "# Live-task Stop fixture")))
        let submitted = try await device.client.submitCommand(body: .json(submission)).ok.body.json
        guard case .submit_task(let created) = submitted.record else {
            Issue.record("missing submission")
            return
        }
        let before = try await device.client.getSyncBootstrap().ok.body.json
        let task = try #require(before.tasks.first { $0.task.id == created.task_id })
        let command = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: device.deviceID,
            expected_entity_version: task.entity_version,
            payload: .stop_task(
                .init(
                    kind: .stop_task, task_id: task.task.id, project_id: task.task.project_id,
                    expected_sync_epoch: before.sync_epoch)))
        let filler = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: device.deviceID,
            payload: .submit_task(
                .init(kind: .submit_task, project_id: "submission-convergence", source: "# Unrelated work")))
        _ = try await device.client.submitCommand(body: .json(filler)).ok.body.json
        let moved = try await device.client.getSyncRevision().ok.body.json
        #expect(moved.revision > task.entity_version)
        let result = try await device.client.submitCommand(body: .json(command)).ok.body.json
        #expect(CommandResultTrust.accepts(result, for: command))
        guard case .stop_task(let receipt) = result.record else {
            Issue.record("missing Stop receipt")
            return
        }
        #expect(receipt.expected_entity_version == task.entity_version)
        #expect(receipt.cancellation.state == .requested)
        let after = try await device.client.getSyncBootstrap().ok.body.json
        let current = try #require(after.tasks.first { $0.task.id == task.task.id })
        #expect(current.task.cancellation?.value1.state == .requested)
    }

    @Test func pairingPreviewReportsHostFactsAndLeavesTheCodeRedeemable() async throws {
        let apiURL = try #require(ConvergenceEnvironment.apiURL)
        let code = try await ConvergenceHarness.control().mintPairingCode()
        let api = APIClientFactory.live(serverURL: apiURL)

        let facts = try await api.previewPairing(body: .json(.init(pairing_code: code)))
            .ok.body.json
        #expect(facts.connection_mode == .loopback)
        #expect(!facts.host_display_name.isEmpty)
        #expect(facts.code_expires_at > Date())
        #expect(facts.granted_scope == ._operator)

        let grant = try await api.pairDevice(
            body: .json(.init(pairing_code: code, display_name: "Convergence preview"))
        ).created.body.json
        #expect(grant.facts == facts)
    }

    @Test func epochChangeNotRevisionDiscardsCursorsAndBootstraps() async throws {
        let control = try ConvergenceHarness.control()
        let itemID = try await ConvergenceHarness.seedUniqueItem(label: "t8")
        let device = try await ConvergenceHarness.pairDevice(displayName: "Convergence 8")
        let cache = InMemoryCacheStore()
        let coordinator = ConvergenceHarness.coordinator(for: device, cache: cache)
        await coordinator.bootstrap()
        let before = try #require(coordinator.cursors)
        #expect(coordinator.store.snapshotsByID[itemID] != nil)

        try await control.rotateEpoch()
        await coordinator.heartbeat()

        let after = try #require(coordinator.cursors)
        #expect(after.syncEpoch != before.syncEpoch)
        #expect(after.lastFullSnapshotRevision == after.highestObservedServerRevision)
        #expect(coordinator.store.freshness == .fresh)
        #expect(coordinator.store.snapshotsByID[itemID] != nil)
        #expect(cache.load()?.cursors?.syncEpoch == after.syncEpoch)
    }

    @Test func restoreEvictsTheCachedCardDespiteVersionRollback() async throws {
        let control = try ConvergenceHarness.control()
        let itemID = try await ConvergenceHarness.seedUniqueItem(label: "t165")
        let device = try await ConvergenceHarness.pairDevice(displayName: "Convergence 165")
        let cache = InMemoryCacheStore()
        let coordinator = ConvergenceHarness.coordinator(for: device, cache: cache)

        let checkpoint = try await control.checkpoint()
        await coordinator.bootstrap()
        let before = try #require(coordinator.cursors)
        #expect(coordinator.store.snapshotsByID[itemID]?.item.item_version == 1)

        try await control.seedItem(id: itemID, version: 2)
        await coordinator.heartbeat()
        #expect(coordinator.store.snapshotsByID[itemID]?.item.item_version == 2)

        try await control.restore(checkpoint: checkpoint)
        await coordinator.heartbeat()

        let after = try #require(coordinator.cursors)
        #expect(after.syncEpoch != before.syncEpoch)
        #expect(coordinator.store.freshness == .fresh)
        #expect(after.lastFullSnapshotRevision == after.highestObservedServerRevision)
        #expect(coordinator.store.snapshotsByID[itemID]?.item.item_version == 1)
        #expect(cache.load()?.cursors?.syncEpoch == after.syncEpoch)

        let model = DecisionModel(store: coordinator.store, itemID: itemID)
        await model.validate()
        #expect(model.actionsEnabled)
        #expect(model.snapshot?.item.item_version == 1)
    }

    @Test func partialRefetchAdvancesOnlyTheObservedCursor() async throws {
        let control = try ConvergenceHarness.control()
        let itemID = try await ConvergenceHarness.seedUniqueItem(label: "t11")
        let device = try await ConvergenceHarness.pairDevice(displayName: "Convergence 11")
        let coordinator = ConvergenceHarness.coordinator(for: device)
        await coordinator.bootstrap()
        let before = try #require(coordinator.cursors)

        try await control.seedItem(id: itemID, version: 2)
        let model = DecisionModel(store: coordinator.store, itemID: itemID)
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

    @Test func runListScheduleJoinAndTimelineConvergeThroughTheRealDaemon() async throws {
        let control = try ConvergenceHarness.control()
        let runID = ConvergenceHarness.uniqueRunID("657")
        try await control.seedRun(id: runID)
        let device = try await ConvergenceHarness.pairDevice(displayName: "Convergence 657")
        let coordinator = ConvergenceHarness.coordinator(for: device)
        await coordinator.bootstrap()

        let run = try #require(coordinator.runs.first { $0.run.id == runID })
        #expect(run.run.project_id == "proj-convergence")
        #expect(run.run.latest_milestone?.value1 == .run_submitted)
        #expect(run.run.outcome == .pending)
        #expect(run.run.hold_reason?.value1 == .verification_findings)
        let createdAt = try #require(run.run.created_at)
        let lastActivityAt = try #require(run.run.last_activity_at)
        #expect(lastActivityAt >= createdAt)
        #expect(coordinator.schedules.contains { $0.schedule.run_id == runID })

        let before = try #require(coordinator.cursors)
        try await control.seedRun(id: runID)
        await coordinator.refreshRuns()
        await coordinator.refreshTimeline(for: runID)

        let partial = try #require(coordinator.cursors)
        #expect(partial.lastFullSnapshotRevision == before.lastFullSnapshotRevision)
        #expect(partial.highestObservedServerRevision > partial.lastFullSnapshotRevision)
        let timeline = try #require(coordinator.timelinesByRunID[runID])
        #expect(timeline.milestones.map(\.kind) == [.run_submitted])
        #expect(timeline.hold?.value1.reason == .verification_findings)
        #expect(timeline.invocations.first?.status == .running)
        #expect(run.run.stages.first?.attempts.first?.number == 1)
    }

    @Test func resolveOnOneDeviceConvergesTheOther() async throws {
        let itemID = try await ConvergenceHarness.seedUniqueItem(label: "t1")
        let a = try await ConvergenceHarness.pairDevice(displayName: "Convergence 1A")
        let b = try await ConvergenceHarness.pairDevice(displayName: "Convergence 1B")
        let deviceA = ConvergenceHarness.coordinator(for: a)
        let deviceB = ConvergenceHarness.coordinator(for: b)
        await deviceA.bootstrap()
        await deviceB.bootstrap()

        let model = DecisionModel(store: deviceA.store, itemID: itemID)
        await model.validate()
        await model.submit(.stop)
        #expect(deviceA.store.snapshotsByID[itemID]?.item.status == .resolved)
        #expect(deviceA.store.snapshotsByID[itemID]?.item.decided_at != nil)
        #expect(deviceB.store.snapshotsByID[itemID]?.item.status == .open)

        await deviceB.heartbeat()

        let converged = try #require(deviceB.store.snapshotsByID[itemID])
        #expect(converged == deviceA.store.snapshotsByID[itemID])
        let cursorsB = try #require(deviceB.cursors)
        #expect(cursorsB.lastFullSnapshotRevision == cursorsB.highestObservedServerRevision)
        #expect(
            cursorsB.highestObservedServerRevision
                == deviceA.cursors?.highestObservedServerRevision)
    }

    @Test func staleSecondDeviceSubmissionRendersTheReplacement() async throws {
        let itemID = try await ConvergenceHarness.seedUniqueItem(label: "t2")
        let a = try await ConvergenceHarness.pairDevice(displayName: "Convergence 2A")
        let b = try await ConvergenceHarness.pairDevice(displayName: "Convergence 2B")
        let deviceA = ConvergenceHarness.coordinator(for: a)
        let deviceB = ConvergenceHarness.coordinator(for: b)
        await deviceA.bootstrap()
        await deviceB.bootstrap()

        let modelB = DecisionModel(store: deviceB.store, itemID: itemID)
        await modelB.validate()
        #expect(modelB.actionsEnabled)

        let modelA = DecisionModel(store: deviceA.store, itemID: itemID)
        await modelA.validate()
        await modelA.submit(.stop)

        await modelB.submit(.dismiss)

        #expect(modelB.phase == .superseded)
        let replacement = try #require(deviceB.store.snapshotsByID[itemID])
        #expect(replacement.item.status == .resolved)
        #expect(replacement.item.decided_at != nil)
        #expect(replacement == deviceA.store.snapshotsByID[itemID])
    }

    @Test func engineLessDiscussSyncsConversationToAwaitingAgent() async throws {
        let control = try ConvergenceHarness.control()
        let itemID = ConvergenceHarness.uniqueItemID("t693-discuss")
        let seeded = try await control.seedItemOutcome(
            id: itemID,
            type: .spec_approval,
            actions: [.approve, .request_changes, .discuss, .stop])
        #expect(seeded.statusCode == 200)
        let a = try await ConvergenceHarness.pairDevice(displayName: "Convergence 693A")
        let b = try await ConvergenceHarness.pairDevice(displayName: "Convergence 693B")
        let deviceA = ConvergenceHarness.coordinator(for: a)
        let deviceB = ConvergenceHarness.coordinator(for: b)
        await deviceA.bootstrap()
        await deviceB.bootstrap()

        let model = DecisionModel(store: deviceA.store, itemID: itemID)
        await model.validate()
        await model.submitDiscuss(message: "Please preserve the migration order.")

        let discussed = try #require(model.snapshot)
        let conversation = try #require(model.conversation)
        #expect(discussed.item.status == .open)
        #expect(discussed.item.item_version == 2)
        #expect(conversation.conversation.status == .awaiting_agent)
        #expect(conversation.conversation.messages.count == 1)
        #expect(conversation.conversation.messages[0].author == .user)
        #expect(!model.isSubmittable(.discuss))

        await model.submitDiscuss(message: "Second message")
        #expect(model.submissionError == nil)
        #expect(model.conversation?.conversation.messages.count == 1)

        await deviceB.heartbeat()
        let converged = try #require(
            deviceB.store.conversation(for: discussed.item))
        #expect(converged == model.conversation)
    }

    @Test func engineLessRequestChangesSupersedesAndEmptyInputSendsNothing() async throws {
        let control = try ConvergenceHarness.control()
        let itemID = ConvergenceHarness.uniqueItemID("t693-revision")
        let seeded = try await control.seedItemOutcome(
            id: itemID,
            type: .spec_approval,
            actions: [.approve, .request_changes, .discuss, .stop])
        #expect(seeded.statusCode == 200)
        let device = try await ConvergenceHarness.pairDevice(
            displayName: "Convergence 693 revision")
        let coordinator = ConvergenceHarness.coordinator(for: device)
        await coordinator.bootstrap()
        let model = DecisionModel(store: coordinator.store, itemID: itemID)
        await model.validate()
        let sendsBefore = device.transport.count(for: "submitCommand")

        await model.submitRequestChanges(message: " \n ")
        #expect(device.transport.count(for: "submitCommand") == sendsBefore)
        #expect(model.snapshot?.item.status == .open)

        await model.submitRequestChanges(message: "Keep the migration order.")
        #expect(device.transport.count(for: "submitCommand") == sendsBefore + 1)
        #expect(model.snapshot?.item.status == .superseded)
        #expect(model.snapshot?.item.decided_at != nil)
    }

    @Test func consumedAndUnknownCodesRejectUndifferentiated() async throws {
        let apiURL = try #require(ConvergenceEnvironment.apiURL)
        let control = try ConvergenceHarness.control()
        let code = try await control.mintPairingCode()

        let winner = PairingModel(
            client: APIClientFactory.live(serverURL: apiURL),
            credentials: InMemoryCredentialStore())
        winner.pairingCode = code
        winner.displayName = "Convergence 13"
        await winner.refreshFacts()

        let loser = PairingModel(
            client: APIClientFactory.live(serverURL: apiURL),
            credentials: InMemoryCredentialStore())
        loser.pairingCode = code
        loser.displayName = "Convergence 13 probe"
        await loser.refreshFacts()
        #expect(loser.canSubmit)

        let credential = await winner.pair()
        #expect(credential != nil)
        #expect(credential?.token.hasPrefix("fsd1.") == true)

        #expect(await loser.pair() == nil)
        guard case .failed(let message) = loser.phase else {
            Issue.record("expected a rejection for the consumed code, got \(loser.phase)")
            return
        }
        #expect(message.contains("invalid, expired, or already used"))

        let unknown = PairingModel(
            client: APIClientFactory.live(serverURL: apiURL),
            credentials: InMemoryCredentialStore())
        unknown.pairingCode = "ZZZZZZZZ"
        unknown.displayName = "Convergence 13 probe"
        await unknown.refreshFacts()

        #expect(unknown.facts == nil)
        #expect(!unknown.canSubmit)
        #expect(unknown.phase == .idle)
    }

    @Test func simultaneousPairingAttemptsYieldOneDevice() async throws {
        let apiURL = try #require(ConvergenceEnvironment.apiURL)
        let control = try ConvergenceHarness.control()
        let code = try await control.mintPairingCode()
        let client = APIClientFactory.live(serverURL: apiURL)

        async let first = client.pairDevice(
            body: .json(.init(pairing_code: code, display_name: "Racer 1")))
        async let second = client.pairDevice(
            body: .json(.init(pairing_code: code, display_name: "Racer 2")))
        let outcomes = try await [first, second]

        var tokens: [String] = []
        for outcome in outcomes {
            if case .created(let created) = outcome {
                tokens.append(try created.body.json.device_token)
            }
        }
        #expect(tokens.count == 1)

        let token = try #require(tokens.first)
        let authorized = APIClientFactory.live(serverURL: apiURL) { token }
        _ = try await authorized.getSyncRevision().ok
    }

    @Test func revokedDeviceCannotSubmitAPreparedCommand() async throws {
        let itemID = try await ConvergenceHarness.seedUniqueItem(label: "t15")
        let a = try await ConvergenceHarness.pairDevice(displayName: "Convergence 15A")
        let b = try await ConvergenceHarness.pairDevice(displayName: "Convergence 15B")
        let storeA = InboxStore(client: a.client, device: a.identity)
        await storeA.refresh()
        let model = DecisionModel(store: storeA, itemID: itemID)
        await model.validate()
        #expect(model.actionsEnabled)
        let before = try await snapshot(of: itemID, via: b)

        _ = try await a.client.revokeDevice(path: .init(device_id: a.deviceID)).ok

        await model.submit(.stop)

        #expect(model.phase == .idle)
        #expect(model.appliedRecord == nil)
        #expect(model.submissionError != nil)
        #expect(storeA.pendingCommandsByItemID[itemID] == nil)
        #expect(storeA.freshness == .unauthenticated)
        #expect(!model.actionsEnabled)
        #expect(try await snapshot(of: itemID, via: b) == before)
    }

    @Test func revokedRetryOfAnUncommittedCommandStaysAmbiguousNotFalselyRejected() async throws {
        let itemID = try await ConvergenceHarness.seedUniqueItem(label: "t16")
        let a = try await ConvergenceHarness.pairDevice(displayName: "Convergence 16A")
        let b = try await ConvergenceHarness.pairDevice(displayName: "Convergence 16B")
        let storeA = InboxStore(client: a.client, device: a.identity)
        await storeA.refresh()
        let model = DecisionModel(store: storeA, itemID: itemID)
        await model.validate()
        let before = try await snapshot(of: itemID, via: b)

        a.transport.fail(operations: ["submitCommand"])
        await model.submit(.stop)
        #expect(storeA.pendingCommandsByItemID[itemID]?.state == .unresolved)
        a.transport.restore()

        _ = try await a.client.revokeDevice(path: .init(device_id: a.deviceID)).ok

        #expect(model.canRetryLostResponse)
        await model.retryLostResponse()

        #expect(storeA.pendingCommandsByItemID[itemID]?.state == .unresolved)
        #expect(model.appliedRecord == nil)
        #expect(storeA.freshness == .unauthenticated)
        #expect(!model.actionsEnabled)
        #expect(try await snapshot(of: itemID, via: b) == before)
    }

    @Test func anUploadedImageRendersFromTheRealDaemon() async throws {
        let device = try await ConvergenceHarness.pairDevice(displayName: "Convergence 128")
        let digest = try await ConvergenceHarness.uploadAttachment(
            AttentionFixtures.fixtureImagePNG, on: device)
        let loader = AttachmentLoader(client: device.client)

        await loader.load(
            digest,
            reference: AttachmentReference(
                mediaType: "image/png",
                sizeBytes: AttentionFixtures.fixtureImagePNG.count,
                availability: .available))

        guard case .image = loader.phase(for: digest) else {
            Issue.record("expected .image, got \(String(describing: loader.phase(for: digest)))")
            return
        }
    }

    @Test func anUnstoredDigestRendersTheUnavailablePlaceholder() async throws {
        let device = try await ConvergenceHarness.pairDevice(displayName: "Convergence 128N")
        let unstored = "sha256:" + String(repeating: "11", count: 32)
        let loader = AttachmentLoader(client: device.client)

        await loader.load(
            unstored,
            reference: AttachmentReference(
                mediaType: "image/png", sizeBytes: 256, availability: .bytesAbsent))

        #expect(loader.phase(for: unstored) == .unavailable)
    }

    @Test func aTextClaimRoundTripsThroughTheRealDaemon() async throws {
        let control = try ConvergenceHarness.control()
        let itemID = ConvergenceHarness.uniqueItemID("t217")
        let summary = "Work on **\(itemID)** is ready; one decision is open."
        try await control.seedItem(id: itemID, version: 1, textClaim: summary)
        let device = try await ConvergenceHarness.pairDevice(displayName: "Convergence 217")
        let coordinator = ConvergenceHarness.coordinator(for: device, cache: InMemoryCacheStore())

        await coordinator.bootstrap()

        let item = try #require(coordinator.store.snapshotsByID[itemID]?.item)
        let claim = try #require(item.agent_claims.first { $0.text != nil })
        let text = try #require(claim.text)
        #expect(text.media_type == .text_sol_markdown)
        #expect(text.content == summary)
        #expect(item.artifact_digests.contains(claim.digest))
        #expect(claim.metadata.source == .claim)
        #expect(claim.metadata.media_type == .text_sol_markdown)
        #expect(claim.metadata.availability == .available)
    }

    @Test(arguments: AttentionFixtures.phase1Types)
    func daemonPolicyMatchesTheFixtureMatrix(
        _ type: Components.Schemas.AttentionType
    ) async throws {
        let control = try ConvergenceHarness.control()
        if type == .agent_question {
            let producer = try await control.seedItemOutcome(
                id: ConvergenceHarness.uniqueItemID("pol-agent_question-producer"),
                type: type, actions: [.answer_and_retry, .stop])
            #expect(
                producer.statusCode == 200,
                "producer action set for agent_question rejected: \(producer.message ?? "")")
            return
        }
        let allowed = try #require(AttentionFixtures.phase1ActionSets[type])
        let allowedSet = Set(allowed)
        func constructible(_ action: Components.Schemas.Action) -> Bool {
            action != .retry_with_capabilities && action != .retry_with_alternate_agent
                && !(type == .publish_blocked && action == .open_pr)
                && !(type == .review_dispute && action == .adjudicate_findings)
        }
        let constructibleAllowed = allowed.filter(constructible)

        let whole = try await control.seedItemOutcome(
            id: ConvergenceHarness.uniqueItemID("pol-\(type.rawValue)-all"),
            type: type, actions: constructibleAllowed)
        if type == .task_proposal || type == .effect_proposal {
            #expect(whole.statusCode == 400)
            #expect(
                whole.message?.contains("requires atomic proposal admission") == true,
                "allowed task-proposal set did not reach admission: \(whole.message ?? "")")
        } else {
            #expect(
                whole.statusCode == 200,
                "allowed set for \(type.rawValue) rejected: \(whole.message ?? "")")
        }

        for action in AttentionFixtures.phase1Actions where constructible(action) {
            let outcome = try await control.seedItemOutcome(
                id: ConvergenceHarness.uniqueItemID("pol-\(type.rawValue)-\(action.rawValue)"),
                type: type, actions: [action])
            if allowedSet.contains(action) {
                if type == .task_proposal || type == .effect_proposal {
                    #expect(outcome.statusCode == 400)
                    #expect(
                        outcome.message?.contains("requires atomic proposal admission") == true,
                        "\(action.rawValue) did not pass task-proposal policy: \(outcome.message ?? "")")
                } else {
                    #expect(
                        outcome.statusCode == 200,
                        "\(action.rawValue) should be allowed for \(type.rawValue): \(outcome.message ?? "")")
                }
            } else {
                #expect(
                    outcome.statusCode == 400,
                    "\(action.rawValue) should be rejected for \(type.rawValue)")
                #expect(
                    outcome.message?.contains("is not allowed for") == true,
                    "want not-allowed 400 for \(action.rawValue): \(outcome.message ?? "")")
            }
        }

        let empty = try await control.seedItemOutcome(
            id: ConvergenceHarness.uniqueItemID("pol-\(type.rawValue)-empty"),
            type: type, actions: [])
        #expect(empty.statusCode == 400)
        #expect(
            empty.message?.contains("offers no requested decision") == true,
            "expected ErrNoActions for \(type.rawValue), got: \(empty.message ?? "")")
    }

    @Test func daemonRefusesAnOpenBlockedItem() async throws {
        let control = try ConvergenceHarness.control()
        #expect(!AttentionFixtures.phase1Types.contains(.blocked))

        let refused = try await control.seedItemOutcome(
            id: ConvergenceHarness.uniqueItemID("pol-blocked-retired"),
            type: .blocked, actions: [])
        #expect(refused.statusCode == 400)
        #expect(
            refused.message?.contains("retired attention type cannot be open") == true,
            "expected the retirement refusal, got: \(refused.message ?? "")")
    }

    @Test func daemonRejectsUnknownTypeAndAction() async throws {
        let control = try ConvergenceHarness.control()

        let unknownType = try await control.seedItemOutcome(
            id: ConvergenceHarness.uniqueItemID("pol-unknown-type"),
            type: "not_a_real_type", actions: ["stop"])
        #expect(unknownType.statusCode == 400)
        #expect(
            unknownType.message?.contains("unknown attention type") == true,
            "got: \(unknownType.message ?? "")")

        let unknownAction = try await control.seedItemOutcome(
            id: ConvergenceHarness.uniqueItemID("pol-unknown-action"),
            type: Components.Schemas.AttentionType.spec_approval.rawValue,
            actions: ["not_a_real_action"])
        #expect(unknownAction.statusCode == 400)
        #expect(
            unknownAction.message?.contains("invalid action") == true,
            "got: \(unknownAction.message ?? "")")
    }

    private func snapshot(
        of itemID: String, via device: LiveDevice
    ) async throws -> Components.Schemas.AttentionItemSnapshot {
        try await device.client.getAttentionItem(path: .init(item_id: itemID)).ok.body.json
    }
}
