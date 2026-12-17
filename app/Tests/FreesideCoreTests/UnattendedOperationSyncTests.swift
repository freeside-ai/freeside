import Foundation
import FreesideAPI
import FreesideTestSupport
import Testing

@testable import FreesideCore
@testable import FreesideModel

@MainActor
struct UnattendedOperationSyncTests {
    private static let noticeID = "system-health-unattended-stopped-cmd-stop"

    private func backupWaiverServer() -> MockServer {
        var item = AttentionFixtures.fixture(type: .system_health)
        item.item.posture = .init(value1: .blocking)
        item.item.blocking_supersession = .init(
            value1: .init(kind: .backup_encryption_waiver, repository_id: 424_242))
        return MockServer(items: [item])
    }

    @Test func heartbeatBootstrapsBothBackupHealthTransitionsAtTheSameRevision() async throws {
        let server = backupWaiverServer()
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()
        let initial = try #require(coordinator.cursors)
        #expect(coordinator.unattendedOperation == .init(admission: .open, stops: []))

        for healthy in [false, true] {
            await server.setBackupHealthy(healthy)
            await coordinator.heartbeat()
            let expected = try await coordinator.store.client.getSyncRevision().ok.body.json
            #expect(coordinator.unattendedOperation == expected.unattended_operation)
            #expect(coordinator.unattendedOperation?.admission == (healthy ? .open : .stopped))
            #expect(coordinator.cursors == initial)
            #expect(coordinator.store.freshness == .fresh)
            #expect(cache.load()?.unattendedOperation == expected.unattended_operation)

            if !healthy {
                let adoptedVerdict = coordinator.unattendedOperation
                let adoptedCursors = coordinator.cursors
                let operations = OperationLog()
                await server.setBeforeRespond { await operations.append($0) }

                await coordinator.heartbeat()

                let issued = await operations.ids
                #expect(!issued.contains("getSyncBootstrap"))
                #expect(coordinator.unattendedOperation == adoptedVerdict)
                #expect(coordinator.cursors == adoptedCursors)
                #expect(coordinator.store.freshness == .fresh)
                await server.setBeforeRespond(nil)
            }
        }
    }

    @Test func failedBootstrapAfterGateChangeDoesNotLeaveOldVerdictFresh() async throws {
        let server = backupWaiverServer()
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        let initial = try #require(coordinator.cursors)
        await server.setBackupHealthy(false)
        await server.setBeforeRespond { operationID in
            if operationID == "getSyncBootstrap" { throw MockOutage() }
        }

        await coordinator.heartbeat()

        #expect(coordinator.unattendedOperation == .init(admission: .open, stops: []))
        #expect(coordinator.cursors == initial)
        #expect(coordinator.store.freshness != .fresh)
    }

    private func makeCoordinator(
        server: MockServer, cache: CacheStore = InMemoryCacheStore()
    ) -> SyncCoordinator {
        SyncCoordinator(client: APIClientFactory.mock(server: server), cache: cache)
    }

    private func submit(
        _ action: Components.Schemas.Action, id: String, on itemID: String,
        through coordinator: SyncCoordinator, server: MockServer
    ) async throws {
        let snapshot = try #require(await server.snapshot(itemID: itemID))
        let command = Components.Schemas.ClientCommand(
            command_id: id,
            device_id: coordinator.store.device.deviceID,
            expected_entity_version: snapshot.entity_version,
            expected_bindings: .init(additionalProperties: [:]),
            payload: .decision(
                .init(
                    kind: .decision, item_id: itemID, action: action,
                    item_version: snapshot.item.item_version,
                    pr_head_sha: snapshot.item.pr_head_sha,
                    artifact_digests: snapshot.item.artifact_digests)))
        _ = try await coordinator.store.client.submitCommand(body: .json(command)).ok.body.json
    }

    @Test func stopRebuildAcknowledgeResume() async throws {
        let server = MockServer(
            items: AttentionFixtures.defaultInbox().filter {
                $0.item.id != AttentionFixtures.blockingSystemHealth().item.id
            })
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()
        #expect(coordinator.unattendedOperation == .init(admission: .open, stops: []))
        #expect(coordinator.unattendedStoppedMessage() == nil)

        try await submit(
            .stop_unattended, id: "cmd-stop", on: "item-system_health",
            through: coordinator, server: server)
        await coordinator.heartbeat()
        let stopped = try #require(coordinator.unattendedOperation)
        #expect(stopped.admission == .stopped)
        #expect(stopped.stops.map(\.kind) == [.operator_stop])
        #expect(stopped.stops.first?.item_id == Self.noticeID)
        #expect(stopped.stops.first?.command_id == "cmd-stop")
        #expect(coordinator.unattendedStoppedMessage() != nil)
        #expect(cache.load()?.unattendedOperation == stopped)

        let rebuilt = makeCoordinator(server: server)
        await rebuilt.bootstrap()
        #expect(rebuilt.unattendedOperation == stopped)

        try await submit(
            .acknowledge, id: "cmd-ack", on: Self.noticeID,
            through: coordinator, server: server)
        await coordinator.heartbeat()
        #expect(coordinator.unattendedOperation?.admission == .stopped)

        try await submit(
            .resume_unattended, id: "cmd-resume", on: Self.noticeID,
            through: coordinator, server: server)
        await coordinator.heartbeat()
        #expect(coordinator.unattendedOperation == .init(admission: .open, stops: []))
        #expect(coordinator.unattendedStoppedMessage() == nil)
        #expect(cache.load()?.unattendedOperation?.admission == .open)
    }

    @Test func relaunchRestoresTheStopWithoutClaimingItIsCurrent() async throws {
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()
        try await submit(
            .stop_unattended, id: "cmd-stop", on: "item-system_health",
            through: coordinator, server: server)
        await coordinator.heartbeat()
        let stopped = try #require(coordinator.unattendedOperation)

        let relaunched = makeCoordinator(server: server, cache: cache)

        #expect(relaunched.unattendedOperation == stopped)
        #expect(relaunched.store.freshness == .unvalidated)
        let presentation = try #require(
            UnattendedStoppedPresentation.make(
                operation: relaunched.unattendedOperation,
                freshness: relaunched.store.freshness,
                lastUpdatedAt: relaunched.lastUpdatedAt, now: .now,
                reason: { _ in nil }, diagnosticCode: { _ in nil }))
        #expect(!presentation.isCurrent)
        #expect(presentation.message.hasPrefix("At the last successful refresh"))
        #expect(presentation.tone == .neutral)
    }

    @Test func aNewEpochDiscardsTheOldEpochsStop() async throws {
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()
        try await submit(
            .stop_unattended, id: "cmd-stop", on: "item-system_health",
            through: coordinator, server: server)
        await coordinator.heartbeat()
        #expect(coordinator.unattendedOperation?.admission == .stopped)

        await server.restoreAttentionState(items: [], revision: 1)
        await coordinator.heartbeat()

        #expect(coordinator.unattendedOperation == .init(admission: .open, stops: []))
        #expect(cache.load()?.unattendedOperation?.admission == .open)
    }

    @Test func aCacheWithoutCursorsCarriesNoOperatingState() async throws {
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()
        try await submit(
            .stop_unattended, id: "cmd-stop", on: "item-system_health",
            through: coordinator, server: server)
        await coordinator.heartbeat()

        await server.rotateEpoch()
        await server.setBeforeRespond { operationID in
            if operationID == "getSyncBootstrap" { throw MockOutage() }
        }
        await coordinator.heartbeat()

        #expect(coordinator.cursors == nil)
        #expect(coordinator.unattendedOperation == nil)
        #expect(makeCoordinator(server: server, cache: cache).unattendedOperation == nil)
    }

    private func drainingCoordinator(_ server: MockServer) async -> SyncCoordinator {
        await server.requestUpdateDrain()
        await server.setRestartBlockers([.init(kind: .execution_launch, count: 2)])
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        await coordinator.updateDrainRead?.value
        return coordinator
    }

    @Test func drainProgressFollowsOrdinaryRoundsAtTheSameRevision() async throws {
        let server = MockServer(items: [])
        let coordinator = await drainingCoordinator(server)
        #expect(coordinator.updateDrainProgress == .workRunning)
        #expect(
            coordinator.unattendedStoppedMessage()
                == "The daemon has paused new launches for an update. Work is still running. "
                + "You can still submit tasks.")
        let cursors = try #require(coordinator.cursors)

        await server.setRestartBlockers([])
        await coordinator.heartbeat()
        await coordinator.updateDrainRead?.value
        #expect(coordinator.updateDrainProgress == .noWorkReported)
        #expect(coordinator.cursors == cursors)

        await server.liftUpdateDrain()
        await coordinator.heartbeat()
        #expect(coordinator.updateDrainProgress == nil)
        #expect(coordinator.updateDrainRead == nil)
        #expect(coordinator.unattendedStoppedMessage() == nil)
    }

    @Test func readinessIsReadOnlyDuringADrain() async {
        let server = MockServer(items: [])
        let operations = OperationLog()
        await server.setBeforeRespond { await operations.append($0) }
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        await coordinator.heartbeat()
        #expect(coordinator.updateDrainRead == nil)
        #expect(await !operations.ids.contains("getRestartReadiness"))

        await server.requestUpdateDrain()
        await coordinator.heartbeat()
        await coordinator.updateDrainRead?.value
        #expect(await operations.ids.filter { $0 == "getRestartReadiness" }.count == 1)
    }

    @Test func aFailedReadinessReadKeepsTheCauseAndTheSync() async {
        let server = MockServer(items: [])
        let coordinator = await drainingCoordinator(server)
        await server.setBeforeRespond { operationID in
            if operationID == "getRestartReadiness" { throw MockOutage() }
        }

        await coordinator.heartbeat()
        await coordinator.updateDrainRead?.value

        #expect(coordinator.updateDrainProgress == nil)
        #expect(coordinator.store.freshness == .fresh)
        #expect(
            coordinator.unattendedStoppedMessage()
                == "The daemon has paused new launches for an update. You can still submit tasks.")
    }

    @Test func anUnansweredReadinessReadNeitherBlocksSyncNorOutlivesItsRound() async throws {
        let server = MockServer(items: [])
        let coordinator = await drainingCoordinator(server)
        let gate = AsyncGate()
        await server.setBeforeRespond { operationID in
            if operationID == "getRestartReadiness" { await gate.wait() }
        }

        await coordinator.heartbeat()
        #expect(coordinator.store.freshness == .fresh)
        #expect(coordinator.updateDrainProgress == .workRunning)
        await coordinator.heartbeat()
        #expect(coordinator.updateDrainProgress == nil)

        let late = try #require(coordinator.updateDrainRead)
        await server.liftUpdateDrain()
        await coordinator.heartbeat()
        await gate.open()
        await late.value
        #expect(coordinator.updateDrainProgress == nil)
        #expect(coordinator.unattendedOperation == .init(admission: .open, stops: []))
    }

    @Test func drainProgressReadBeforeAnOutageIsNotCurrentAfterIt() async {
        let server = MockServer(items: [])
        let coordinator = await drainingCoordinator(server)
        await server.setBeforeRespond { operationID in
            if operationID == "getSyncRevision" { throw MockOutage() }
        }
        await coordinator.heartbeat()
        #expect(coordinator.store.freshness != .fresh)
        #expect(coordinator.updateDrainProgress == nil)
    }

    @Test func aDrainAndItsProgressAreDiscardedWithTheEpoch() async {
        let server = MockServer(items: [])
        let coordinator = await drainingCoordinator(server)
        await server.restoreAttentionState(items: [], revision: 1)
        await coordinator.heartbeat()
        #expect(coordinator.updateDrainProgress == nil)
        #expect(coordinator.updateDrainRead == nil)
    }

    @Test(
        arguments: [
            (0, false, 1, .workRunning), (0, true, 0, .noWorkReported),
            (0, true, 1, nil), (0, false, 0, nil), (1, false, 1, nil), (nil, false, 1, nil),
        ] as [(TimeInterval?, Bool, Int, UpdateDrainProgress?)])
    func progressNeedsAConsistentReadOfTheSameDrain(
        drainOffset: TimeInterval?, ready: Bool, blockers: Int, expected: UpdateDrainProgress?
    ) {
        let since = Date(timeIntervalSince1970: 1_786_502_645)
        let readiness = Components.Schemas.RestartReadiness(
            ready: ready,
            drain: drainOffset.map { .init(value1: .init(since: since.addingTimeInterval($0), forced: false)) },
            blockers: Array(repeating: .init(kind: .execution_launch, count: 1), count: blockers), as_of: since)
        let stop = Components.Schemas.UnattendedStop(
            kind: .update_drain, item_id: nil, command_id: nil, since: since)
        #expect(UpdateDrainProgress(readiness, matching: stop) == expected)
    }
}

private actor OperationLog {
    private(set) var ids: [String] = []

    func append(_ id: String) {
        ids.append(id)
    }
}

@MainActor
struct UnattendedStoppedPresentationTests {
    private static let now = Date(timeIntervalSince1970: 1_786_502_645)

    private func make(
        _ stops: [Components.Schemas.UnattendedStop],
        admission: Components.Schemas.UnattendedAdmission = .stopped,
        freshness: InboxStore.Freshness = .fresh,
        age: TimeInterval = 5,
        updateDrainProgress: UpdateDrainProgress? = nil,
        reason: String? = "An open item",
        diagnosticCode: String? = nil
    ) -> UnattendedStoppedPresentation? {
        .make(
            operation: .init(admission: admission, stops: stops), freshness: freshness,
            lastUpdatedAt: Self.now.addingTimeInterval(-age), now: Self.now,
            updateDrainProgress: updateDrainProgress,
            reason: { _ in reason }, diagnosticCode: { _ in diagnosticCode })
    }

    private static let operatorStop = Components.Schemas.UnattendedStop(
        kind: .operator_stop, item_id: "notice", command_id: "cmd", since: now)
    private static let finding = Components.Schemas.UnattendedStop(
        kind: .blocking_system_health, item_id: "finding", command_id: nil, since: now)
    private static let drain = Components.Schemas.UnattendedStop(
        kind: .update_drain, item_id: nil, command_id: nil, since: now)

    @Test func startChecksAloneReadAsCheckingWithNothingToPress() throws {
        let checks = Components.Schemas.UnattendedStop(
            kind: .blocking_system_health, item_id: "checks", command_id: nil, since: Self.now)
        let presentation = try #require(make([checks], diagnosticCode: "start_checks_running"))
        #expect(presentation.keyword == "Checking")
        #expect(presentation.tone == .neutral)
        #expect(presentation.actionTitle == nil)
        #expect(
            presentation.message
                == "The daemon is running its start-up checks. New work waits until they finish.")

        let stale = try #require(
            make(
                [checks], age: SyncCoordinator.stalenessThreshold,
                diagnosticCode: "start_checks_running"))
        #expect(
            stale.message
                == "At the last successful refresh, the daemon was running its start-up checks.")

        let unsynced = try #require(make([checks], reason: nil))
        #expect(unsynced.cause == .blockingFinding)

        let other = Components.Schemas.UnattendedStop(
            kind: .update_drain, item_id: nil, command_id: nil, since: Self.now)
        let alongside = try #require(make([checks, other], diagnosticCode: "start_checks_running"))
        #expect(alongside.keyword == "Stopped")
        #expect(alongside.tone == .wax)
    }

    @Test func openOrUnknownShowsNothing() {
        #expect(make([], admission: .open) == nil)
        #expect(
            UnattendedStoppedPresentation.make(
                operation: nil, freshness: .fresh, lastUpdatedAt: Self.now, now: Self.now,
                reason: { _ in nil }, diagnosticCode: { _ in nil }) == nil)
    }

    @Test func anOperatorStopIsWordedAsADecisionAndLinksItsNotice() throws {
        let presentation = try #require(
            make([
                .init(kind: .operator_stop, item_id: "notice", command_id: "cmd", since: Self.now),
                .init(kind: .blocking_system_health, item_id: "finding", command_id: nil, since: nil),
            ]))
        #expect(presentation.cause == .operatorStop)
        #expect(presentation.itemID == "notice")
        #expect(presentation.isCurrent)
        #expect(presentation.tone == .wax)
        #expect(
            presentation.message
                == "Unattended operation is stopped by operator decision. 1 other stop is in force.")
        #expect(presentation.actionTitle == "Review to Resume")
    }

    @Test func aBlockingFindingNeverClaimsAnOperatorStoppedIt() throws {
        let presentation = try #require(
            make(
                [.init(kind: .blocking_system_health, item_id: "finding", command_id: nil, since: nil)],
                reason: "The daemon stopped after a restart loop"))
        #expect(presentation.cause == .blockingFinding)
        #expect(
            presentation.message == "Unattended operation is stopped by a system health finding.")
        #expect(!presentation.message.contains("operator"))
        #expect(presentation.actionTitle == "Open Finding")
    }

    @Test func aFindingsReasonNeverEntersTheMessage() throws {
        let stops: [Components.Schemas.UnattendedStop] = [
            .init(kind: .blocking_system_health, item_id: "finding", command_id: nil, since: nil)
        ]
        let chain = (1...10).map { "load publication disposition history \($0): parent key" }
            .joined(separator: "\n")
        let long = try #require(make(stops, reason: chain))
        let short = try #require(make(stops, reason: "A restart loop"))
        #expect(long == short)
        #expect(!long.message.contains("disposition"))
        #expect(long.itemID == "finding")
    }

    @Test func anUpdateDrainNamesTheUpdate() throws {
        let presentation = try #require(
            make([.init(kind: .update_drain, item_id: nil, command_id: nil, since: Self.now)]))
        #expect(presentation.cause == .updateDrain)
        #expect(presentation.keyword == "Stopped")
        #expect(presentation.tone == .wax)
        #expect(presentation.itemID == nil)
        #expect(
            presentation.message
                == "The daemon has paused new launches for an update. You can still submit tasks.")
        #expect(presentation.actionTitle == "Open System Health")
    }

    @Test func aCurrentDrainReportsItsProgress() throws {
        let running = try #require(make([Self.drain], updateDrainProgress: .workRunning))
        #expect(
            running.message
                == "The daemon has paused new launches for an update. Work is still running. "
                + "You can still submit tasks.")
        let idle = try #require(make([Self.drain], updateDrainProgress: .noWorkReported))
        #expect(
            idle.message
                == "The daemon has paused new launches for an update. It reports no running work. "
                + "You can still submit tasks.")
    }

    @Test func aStaleDrainIsPastNeutralAndSilentOnProgress() throws {
        let stale = SyncCoordinator.stalenessThreshold
        let lone = try #require(make([Self.drain], age: stale, updateDrainProgress: .workRunning))
        #expect(lone.tone == .neutral)
        #expect(
            lone.message
                == "At the last successful refresh, the daemon had paused new launches for an update.")
        let mixed = try #require(
            make(
                [Self.operatorStop, Self.finding, Self.drain], age: stale, updateDrainProgress: .workRunning))
        #expect(
            mixed.message
                == "At the last successful refresh, unattended operation was stopped by operator decision. "
                + "The daemon had also paused new launches for an update. 1 other stop was in force.")
        #if os(macOS)
            #expect(DaemonMenuPanel.StoppedNotice(lone).tone == .neutral)
        #endif
    }

    @Test func anotherStopLeadsADrainAndKeepsItsAction() throws {
        let decided = try #require(
            make([Self.operatorStop, Self.drain], updateDrainProgress: .workRunning))
        #expect(decided.cause == .operatorStop)
        #expect(decided.itemID == "notice")
        #expect(decided.actionTitle == "Review to Resume")
        #expect(
            decided.message
                == "Unattended operation is stopped by operator decision. "
                + "The daemon has also paused new launches for an update. Work is still running.")

        let found = try #require(make([Self.finding, Self.finding, Self.drain]))
        #expect(found.cause == .blockingFinding)
        #expect(found.itemID == "finding")
        #expect(found.actionTitle == "Open Finding")
        #expect(
            found.message
                == "Unattended operation is stopped by a system health finding. "
                + "The daemon has also paused new launches for an update. 1 other stop is in force.")
    }

    @Test func anUnknownStopKeepsTheGenericWordsBesideADrain() throws {
        let unknown = Components.Schemas.UnattendedStop(
            kind: .unknown, item_id: nil, command_id: nil, since: Self.now)
        let lone = try #require(make([unknown]))
        #expect(lone.cause == .unspecified)
        #expect(lone.message == "Unattended operation is stopped.")
        let mixed = try #require(make([unknown, Self.drain]))
        #expect(
            mixed.message
                == "Unattended operation is stopped. "
                + "The daemon has also paused new launches for an update.")
    }

    @Test func aStopWhoseItemIsNotOpenHereOffersSystemHealth() throws {
        let presentation = try #require(
            make(
                [.init(kind: .operator_stop, item_id: "notice", command_id: "cmd", since: Self.now)],
                reason: nil))
        #expect(presentation.cause == .operatorStop)
        #expect(presentation.itemID == nil)
        #expect(presentation.actionTitle == "Open System Health")
        #expect(presentation.message == "Unattended operation is stopped by operator decision.")
    }

    @Test func anOperatorStopWithNoOpenNoticeStillStands() throws {
        let presentation = try #require(
            make([.init(kind: .operator_stop, item_id: nil, command_id: "cmd", since: Self.now)]))
        #expect(presentation.cause == .operatorStop)
        #expect(presentation.itemID == nil)
        #expect(presentation.actionTitle == "Open System Health")
    }

    @Test(
        arguments: [
            (Components.Schemas.UnattendedStopKind.operator_stop, "An open notice", "Review to Resume", "item"),
            (.blocking_system_health, "An open finding", "Open Finding", "item"),
            (.operator_stop, nil, "Open System Health", nil),
            (.blocking_system_health, nil, "Open System Health", nil),
        ] as [(Components.Schemas.UnattendedStopKind, String?, String, String?)])
    func theActionOpensSystemHealthOnTheNamedOpenItem(
        kind: Components.Schemas.UnattendedStopKind, reason: String?, title: String, opened: String?
    ) throws {
        let stop = Components.Schemas.UnattendedStop(
            kind: kind, item_id: "item", command_id: kind == .operator_stop ? "cmd" : nil, since: Self.now)
        let presentation = try #require(make([stop], reason: reason))
        var received: [String?] = []
        let indicator = UnattendedStoppedIndicator(
            operation: .init(admission: .stopped, stops: [stop]), freshness: .fresh,
            lastUpdatedAt: Self.now, reason: { _ in reason },
            onOpenSystemHealth: { received.append($0) })
        let action = try #require(indicator.action(for: presentation))
        #expect(action.label == title)
        action.handler()
        #expect(received == [opened])
    }

    @Test func aReadOnlySurfaceWithNoHandlerOffersNoAction() throws {
        let stop = Components.Schemas.UnattendedStop(
            kind: .operator_stop, item_id: nil, command_id: "cmd", since: Self.now)
        let presentation = try #require(make([stop]))
        let indicator = UnattendedStoppedIndicator(
            operation: .init(admission: .stopped, stops: [stop]), freshness: .fresh,
            lastUpdatedAt: Self.now, reason: { _ in nil }, onOpenSystemHealth: nil)
        #expect(indicator.action(for: presentation) == nil)
    }

    @Test(arguments: [
        (InboxStore.Freshness.fresh, true),
        (.unvalidated, false), (.unreachable, false), (.syncFailing, false),
        (.unauthenticated, false),
        (.incompatible(.appBelowFloor(floor: 1, daemonVersion: "other")), false),
    ])
    func aSnapshotThatIsNotCurrentIsNeverWordedAsCurrent(
        freshness: InboxStore.Freshness, pastThreshold: Bool
    ) throws {
        let presentation = try #require(
            make(
                [.init(kind: .operator_stop, item_id: "notice", command_id: "cmd", since: Self.now)],
                freshness: freshness,
                age: pastThreshold ? SyncCoordinator.stalenessThreshold : 5))
        #expect(!presentation.isCurrent)
        #expect(presentation.tone == .neutral)
        #expect(
            presentation.message
                == "At the last successful refresh, unattended operation was stopped by "
                + "operator decision.")
    }
}

private struct MockOutage: Error {}
