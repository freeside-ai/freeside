import Foundation
import FreesideAPI
import FreesideTestSupport
import Testing

@testable import FreesideCore
@testable import FreesideModel

@Suite @MainActor struct AccountUsageModelTests {
    private func coordinator(
        _ server: MockServer = MockServer(), cache: any CacheStore = InMemoryCacheStore()
    ) async -> SyncCoordinator {
        let result = SyncCoordinator(
            client: APIClientFactory.mock(server: server), device: DeviceIdentity(deviceID: "device-mock"),
            cache: cache, submissionDaemonID: "mock")
        await result.refresh()
        return result
    }

    private func pool(_ coordinator: SyncCoordinator, _ id: String) throws -> Components.Schemas.UsagePoolSnapshot {
        try #require(coordinator.usagePools.first { $0.pool.id == id })
    }

    @Test func poolLimitsPreserveAnInterveningChangeAndRetryAnUntrustedAnswer() async throws {
        let server = MockServer()
        let first = await coordinator(server)
        let second = await coordinator(server)
        let model = AccountUsageModel(coordinator: first)
        let id = UsageFixtures.readingPoolID
        var draft = PoolLimitDraft()
        for invalid in ["", "0", "-1", "1.5", "9223372036854775808"] {
            draft.launches = invalid
            #expect(draft.payload(for: id) == nil)
        }
        draft.launches = ""
        draft.unlimited = true
        #expect(draft.payload(for: id)?.max_parallel_executions == LaunchLimit.unlimited)
        await AccountUsageModel(coordinator: second).setLimits(
            .init(kind: .set_pool_limit, pool: id, max_calls_per_site: 7))
        await first.heartbeat()
        #expect(try pool(first, id).pool.max_calls_per_site == 7)
        let payload = try #require(draft.payload(for: id))
        #expect(payload.max_calls_per_site == nil)
        await server.setCommandResultTransform { result in
            guard case .set_pool_limit(var record) = result.record else { return result }
            record.requested_max_calls_per_site = 7
            return .init(record: .set_pool_limit(record), revision: result.revision)
        }
        await model.setLimits(payload)
        let pending = try #require(model.pending)
        #expect(pending.receipt == nil)
        let applied = try await revision(first)
        await server.setCommandResultTransform(nil)
        await model.retry()
        #expect(try await revision(first) == applied)
        #expect(model.pending == nil)
        guard case .set_pool_limit(let record) = model.settled?.record else {
            Issue.record("Missing limit receipt")
            return
        }
        #expect(record.command_id == pending.command.command_id)
        #expect(try pool(first, id).pool.max_parallel_executions == LaunchLimit.unlimited)
        draft.unlimited = false
        draft.launches = String(Int.max)
        await model.setLimits(try #require(draft.payload(for: id)))
        #expect(try pool(first, id).pool.max_parallel_executions == Int.max)
        #expect(try pool(first, id).pool.max_calls_per_site == 7)
    }

    @Test func poolLimitsDiscardLegacyProjectionAndRequireBootstrap() async throws {
        let cache = InMemoryCacheStore()
        _ = await coordinator(cache: cache)
        let state = try #require(cache.load())
        let data = try JSONEncoder().encode(state)
        let old = String(decoding: data, as: UTF8.self).replacingOccurrences(of: "max_calls_per_site", with: "absent")
        let decoded = try JSONDecoder().decode(CachedState.self, from: Data(old.utf8))
        #expect(decoded.usagePools.isEmpty)
        #expect(decoded.cursors == nil)
    }

    @Test func syncAdoptsThePoolsAndARelaunchRestoresThem() async throws {
        let cache = InMemoryCacheStore()
        let first = await coordinator(cache: cache)
        #expect(first.usagePools.map(\.pool.id) == UsageFixtures.defaultUsagePools().map(\.pool.id).sorted())
        #expect(cache.load()?.usagePools == first.usagePools)
        let restored = SyncCoordinator(client: first.store.client, cache: cache)
        #expect(restored.usagePools == first.usagePools)
    }

    @Test func aRecordWriteReachesTheClientThroughTheRevision() async throws {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let before = try pool(coordinator, UsageFixtures.readingPoolID)
        await server.advanceUsagePool(id: UsageFixtures.readingPoolID)
        await coordinator.refresh()
        #expect(try pool(coordinator, UsageFixtures.readingPoolID).entity_version == before.entity_version + 1)
    }

    @Test func anAcceptedRefreshSaysItWasRequestedAndReadingsArriveThroughSync() async throws {
        let server = MockServer()
        let cache = InMemoryCacheStore()
        let coordinator = await coordinator(server, cache: cache)
        let model = AccountUsageModel(coordinator: coordinator)
        let before = try pool(coordinator, UsageFixtures.readingPoolID)
        await model.refresh(pool: UsageFixtures.readingPoolID)
        #expect(coordinator.pendingUsageCommand == nil)
        #expect(cache.load()?.pendingUsageCommand == nil)
        guard case .refresh_usage(let record) = model.settled?.record else {
            Issue.record("no settled refresh")
            return
        }
        #expect(record.pool == UsageFixtures.readingPoolID)
        #expect(try pool(coordinator, UsageFixtures.readingPoolID).entity_version == before.entity_version)
        await server.advanceUsagePool(id: UsageFixtures.readingPoolID)
        await coordinator.refresh()
        #expect(try pool(coordinator, UsageFixtures.readingPoolID).entity_version == before.entity_version + 1)
        let id = before.pool.id
        func feedback() throws -> String {
            let synced = try pool(coordinator, id).pool
            return try #require(AccountUsageModel(coordinator: coordinator).feedback(for: synced))
        }
        #expect(try feedback().contains("No newer"))
        await server.advanceUsagePool(id: id) {
            $0.windows.removeFirst()
            $0.last_attempt = .init(
                value1: .init(status: .succeeded, at: Self.base.addingTimeInterval(3_000), detail: ""))
        }
        await coordinator.refresh()
        #expect(try feedback().contains("No newer"))
        await server.advanceUsagePool(id: id) {
            $0.windows.append(before.pool.windows[0])
            $0.windows[0].observed_at = Self.base.addingTimeInterval(3_100)
            $0.last_attempt = .init(value1: .init(status: .failed, at: Self.base.addingTimeInterval(3_200), detail: ""))
        }
        await coordinator.refresh()
        #expect(try feedback().contains("newer reading"))
        #expect(try feedback().contains("latest synced attempt failed"))
        await server.advanceUsagePool(id: id) {
            $0.windows = before.pool.windows
            var additional = $0.windows[0]
            additional.window = "seven_day"
            $0.windows.append(additional)
            $0.last_attempt = .init(
                value1: .init(status: .unsupported, at: Self.base.addingTimeInterval(3_300), detail: ""))
        }
        await coordinator.refresh()
        #expect(try feedback().contains("new window"))
        #expect(try feedback().contains("unsupported"))
        await model.reassign(pool: id, to: UsageFixtures.readingSecondEnrollmentID)
        #expect(model.feedback(for: try pool(coordinator, id).pool) == nil)
    }

    @Test func openingUsesTheEarliestInclusiveWindowDeadlineRegardlessOfAttempts() throws {
        var pool = try emptyPool()
        pool.last_attempt = .init(value1: .init(status: .failed, at: Self.base.addingTimeInterval(899), detail: ""))
        #expect(AccountUsageModel.isDue(pool, at: Self.base))
        var fresh = reading("five_hour", percent: 10)
        fresh.observed_at = Self.base.addingTimeInterval(30)
        pool.windows = [fresh, reading("seven_day", percent: 99)]
        func due(_ offset: TimeInterval) -> Bool {
            AccountUsageModel.isDue(pool, at: Self.base.addingTimeInterval(offset))
        }
        #expect(!due(899))
        #expect(due(900))
        #expect(!UsageDisplay.isStale(pool.windows[1], now: Self.base.addingTimeInterval(900)))
        pool.windows[1].resets_at = Self.base.addingTimeInterval(600)
        #expect(!due(599))
        #expect(due(600))
        pool.windows[1].stale_at = Self.base.addingTimeInterval(300)
        #expect(!due(299))
        #expect(due(300))
    }

    @Test func onlyDesignatedCodexCollectorsRefreshOnOpenAndManualRefreshBypassesTheInterval() async throws {
        var first = UsageFixtures.codexPool(id: "a")
        first.pool.enrollments.insert(UsageFixtures.defaultUsagePools()[0].pool.enrollments[0], at: 0)
        var missing = UsageFixtures.codexPool(id: "missing")
        missing.pool.collector = nil
        var unsupported = UsageFixtures.codexPool(id: "unsupported")
        unsupported.pool.last_attempt = .init(value1: .init(status: .unsupported, at: Self.base, detail: ""))
        let server = MockServer(
            usagePools: UsageFixtures.defaultUsagePools() + [
                first, missing, unsupported, UsageFixtures.codexPool(id: "b", observed: Self.base),
            ])
        let sync = await coordinator(server)
        let start = try await revision(sync)
        func model(_ offset: TimeInterval) -> AccountUsageModel {
            AccountUsageModel(coordinator: sync, now: { Self.base.addingTimeInterval(offset) })
        }
        await model(900).refreshOnOpen()
        #expect(try await revision(sync) == start + 2)
        for id in ["a", "b"] {
            let synced = try pool(sync, id).pool
            #expect(model(900).feedback(for: synced)?.contains("No newer") == true)
        }
        await server.advanceUsagePool(id: "a") {
            $0.last_attempt = .init(value1: .init(status: .failed, at: Self.base.addingTimeInterval(901), detail: ""))
        }
        await sync.refresh()
        await model(1_799).refreshOnOpen()
        #expect(try await revision(sync) == start + 3)
        await model(1_799).refresh(pool: "a")
        await model(1_799).refresh(pool: "unsupported")
        #expect(try await revision(sync) == start + 5)
        await model(1_800).refreshOnOpen()
        #expect(try await revision(sync) == start + 6)
        await server.rotateEpoch()
        await sync.refresh()
        #expect(model(1_800).feedback(for: try pool(sync, "a").pool) == nil)
        let rotated = try await revision(sync)
        await model(1_800).refreshOnOpen()
        #expect(try await revision(sync) == rotated + 2)
    }

    @Test func manualDispatchSuppressesReopensUntilANewBoundaryOrCooldown() async throws {
        var snapshot = UsageFixtures.codexPool(observed: Self.base)
        snapshot.pool.windows[0].resets_at = Self.base.addingTimeInterval(920)
        let server = MockServer(usagePools: [snapshot])
        let sync = await coordinator(server)
        let start = try await revision(sync)
        func model(_ offset: TimeInterval) -> AccountUsageModel {
            AccountUsageModel(coordinator: sync, now: { Self.base.addingTimeInterval(offset) })
        }
        await model(900).refresh(pool: "codex")
        await model(919).refreshOnOpen()
        #expect(try await revision(sync) == start + 1)
        await model(920).refreshOnOpen()
        await model(921).refreshOnOpen()
        #expect(try await revision(sync) == start + 2)
        await model(1_800).refreshOnOpen()
        #expect(try await revision(sync) == start + 3)
    }

    @Test func openingRechecksOtherPoolsAndComparesAgainstTheSnapshotBeforeTheReceipt() async throws {
        let server = MockServer(usagePools: [UsageFixtures.codexPool(id: "a"), UsageFixtures.codexPool(id: "b")])
        let sync = await coordinator(server)
        let model = AccountUsageModel(coordinator: sync, now: { Self.base })
        let operations = OperationLog()
        await server.setAfterRespond { operation in
            guard operation == "submitCommand" else { return }
            await operations.record(operation)
            await server.setAfterRespond(nil)
            for id in ["a", "b"] {
                await server.advanceUsagePool(id: id) {
                    $0.windows = UsageFixtures.codexPool(id: id, observed: Self.base).pool.windows
                }
            }
            await sync.refresh()
            await model.refreshOnOpen()
        }
        let start = try await revision(sync)
        await model.refreshOnOpen()
        #expect(await operations.operations == ["submitCommand"])
        #expect(try await revision(sync) == start + 3)
        #expect(model.feedback(for: try pool(sync, "a").pool)?.contains("newer reading") == true)
        #expect(model.feedback(for: try pool(sync, "b").pool) == nil)
    }

    @Test func closingUsageLetsTheSavedCommandFinishButStopsBeforeTheNextPool() async throws {
        let server = MockServer(usagePools: [UsageFixtures.codexPool(id: "a"), UsageFixtures.codexPool(id: "b")])
        let sync = await coordinator(server)
        let model = AccountUsageModel(coordinator: sync)
        let entered = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operation in
            if operation == "submitCommand" {
                await entered.open()
                await release.wait()
                try Task.checkCancellation()
            }
        }
        let start = try await revision(sync)
        let opening = Task { await model.refreshOnOpen() }
        await entered.wait()
        #expect(model.sending)
        opening.cancel()
        await release.open()
        await opening.value
        #expect(model.pending == nil)
        #expect(try await revision(sync) == start + 1)
        #expect(model.feedback(for: try pool(sync, "a").pool)?.contains("accepted") == true)
    }

    @Test func openingRevalidatesAnAgedSessionBeforeUsingItsCollector() async throws {
        let server = MockServer(usagePools: [UsageFixtures.codexPool()])
        let sync = await coordinator(server)
        let wake = try #require(sync.lastUpdatedAt).addingTimeInterval(SyncCoordinator.stalenessThreshold)
        await server.advanceUsagePool(id: "codex") {
            $0.enrollments[0].harness_client = .claude_code
        }
        let start = try await revision(sync)
        await AccountUsageModel(coordinator: sync, now: { wake }).refreshOnOpen()
        #expect(try pool(sync, "codex").pool.enrollments[0].harness_client == .claude_code)
        #expect(try await revision(sync) == start)
    }

    @Test func openingRequiresValidatedSyncAndStopsAfterLostAccessOrAFailedSync() async throws {
        let server = MockServer(usagePools: [UsageFixtures.codexPool(id: "a"), UsageFixtures.codexPool(id: "b")])
        let cache = InMemoryCacheStore()
        let first = await coordinator(server, cache: cache)
        let sync = SyncCoordinator(client: first.store.client, cache: cache)
        let model = AccountUsageModel(coordinator: sync)
        let operations = OperationLog()
        await server.setBeforeRespond { operation in
            await operations.record(operation)
            throw MockServer.ForcedStatus(503)
        }
        #expect(!model.canSend)
        await model.refreshOnOpen()
        for state: InboxStore.Freshness in [
            .unreachable, .syncFailing, .unauthenticated,
            .incompatible(.appBelowFloor(floor: 99, daemonVersion: "test")),
        ] {
            sync.store.publish(state)
            await model.refreshOnOpen()
        }
        #expect(await !operations.operations.contains("submitCommand"))
        await server.setBeforeRespond { operation in
            await operations.record(operation)
            if operation == "getSyncBootstrap" { throw MockServer.ForcedStatus(503) }
        }
        await AccountUsageModel(coordinator: first).refreshOnOpen()
        #expect(await operations.operations.count { $0 == "submitCommand" } == 1)
        #expect(first.pendingUsageCommand == nil)
        #expect(first.store.freshness != .fresh)
    }

    @Test func aLostAutomaticReplyBlocksOtherPoolsAndRetryAfterRelaunchKeepsItsID() async throws {
        let server = MockServer(usagePools: [UsageFixtures.codexPool(id: "a"), UsageFixtures.codexPool(id: "b")])
        let cache = InMemoryCacheStore()
        let first = await coordinator(server, cache: cache)
        let lost = InjectedFailures(times: 1)
        await server.setAfterRespond { operation in
            if operation == "submitCommand" { try await lost.consume() }
        }
        let start = try await revision(first)
        await AccountUsageModel(coordinator: first).refreshOnOpen()
        let saved = try #require(first.pendingUsageCommand)
        let restored = await coordinator(server, cache: cache)
        let model = AccountUsageModel(coordinator: restored)
        await model.refreshOnOpen()
        #expect(model.pending == saved)
        await model.retry()
        #expect(try await revision(restored) == start + 1)
        #expect(model.pending == nil)
        #expect(model.feedback(for: try pool(restored, "a").pool)?.contains("unavailable for comparison") == true)
    }

    @Test(arguments: [false, true])
    func syncBetweenTwoLostRepliesPreservesTheCommittedRetrySnapshot(replaced: Bool) async throws {
        let server = MockServer(usagePools: [UsageFixtures.codexPool()])
        let sync = await coordinator(server)
        let lost = InjectedFailures(times: 1)
        await server.setBeforeRespond { operation in
            if operation == "submitCommand" { try await lost.consume() }
        }
        let now = Self.base.addingTimeInterval(901)
        await server.advanceTime(to: now)
        let model = AccountUsageModel(coordinator: sync, now: { now })
        await model.refreshOnOpen()
        await server.advanceUsagePool(id: "codex") {
            if replaced {
                $0.collector = "replacement"
                $0.enrollments[0].enrollment_id = "replacement"
            }
            $0.windows = UsageFixtures.codexPool(observed: Self.base).pool.windows
            $0.windows[0].enrollment_id = $0.enrollments[0].enrollment_id
        }
        await sync.refresh()
        let lostReply = InjectedFailures(times: 1)
        await server.setAfterRespond { operation in
            if operation == "submitCommand" { try await lostReply.consume() }
        }
        let start = try await revision(sync)
        await model.retry()
        #expect(model.pending != nil)
        await sync.refresh()
        await model.retry()
        #expect(model.feedback(for: try pool(sync, "codex").pool)?.contains("No newer") == true)
        await model.refreshOnOpen()
        #expect(try await revision(sync) == start + 1)
    }

    @Test func aRejectedRetryAfterRelaunchAlsoBoundsRepeatedOpens() async throws {
        let server = MockServer(usagePools: [UsageFixtures.codexPool()])
        let cache = InMemoryCacheStore()
        let sync = await coordinator(server, cache: cache)
        await server.setBeforeRespond { operation in
            if operation == "submitCommand" { throw MockServer.ForcedStatus(503) }
        }
        await AccountUsageModel(coordinator: sync).refreshOnOpen()
        let restored = await coordinator(server, cache: cache)
        let model = AccountUsageModel(coordinator: restored)
        let sends = OperationLog()
        await server.setBeforeRespond { operation in
            if operation == "submitCommand" {
                await sends.record(operation)
                throw MockServer.ForcedStatus(400)
            }
        }
        await model.retry()
        #expect(model.canSend)
        #expect(model.feedback(for: try pool(restored, "codex").pool)?.contains("rejected") == true)
        await model.refreshOnOpen()
        #expect(await sends.operations == ["submitCommand"])
    }

    @Test(arguments: [false, true])
    func retryThatFirstReachesTheDaemonStartsTheCooldownAtAcceptance(interveningRead: Bool) async throws {
        let server = MockServer(usagePools: [UsageFixtures.codexPool()])
        let sync = await coordinator(server)
        let lost = InjectedFailures(times: 1)
        await server.setBeforeRespond { operation in
            if operation == "submitCommand" { try await lost.consume() }
        }
        await AccountUsageModel(coordinator: sync, now: { Self.base }).refreshOnOpen()
        #expect(sync.pendingUsageCommand != nil)
        if interveningRead {
            await server.advanceUsagePool(id: "codex") {
                $0.windows = UsageFixtures.codexPool(observed: Self.base).pool.windows
            }
            await sync.refresh()
        }
        let later = Self.base.addingTimeInterval(901)
        await server.advanceTime(to: later)
        let model = AccountUsageModel(coordinator: sync, now: { later })
        let start = try await revision(sync)
        await model.retry()
        #expect(model.pending == nil)
        #expect(model.feedback(for: try pool(sync, "codex").pool)?.contains("No newer") == true)
        await model.refreshOnOpen()
        #expect(try await revision(sync) == start + 1)
    }

    @Test(arguments: [false, true])
    func retryingALostReplyPreservesTheOriginalResetBoundary(relaunch: Bool) async throws {
        var snapshot = UsageFixtures.codexPool(observed: Self.base)
        snapshot.pool.windows[0].resets_at = Self.base.addingTimeInterval(120)
        let server = MockServer(usagePools: [snapshot])
        await server.advanceTime(to: Self.base)
        let cache = InMemoryCacheStore()
        let first = await coordinator(server, cache: cache)
        let lost = InjectedFailures(times: 1)
        await server.setAfterRespond { operation in
            if operation == "submitCommand" { try await lost.consume() }
        }
        await AccountUsageModel(coordinator: first, now: { Self.base }).refresh(pool: "codex")
        let sync = relaunch ? await coordinator(server, cache: cache) : first
        let later = Self.base.addingTimeInterval(180)
        await server.advanceTime(to: later)
        let model = AccountUsageModel(coordinator: sync, now: { later })
        let start = try await revision(sync)
        await model.retry()
        #expect(model.pending == nil)
        #expect(try await revision(sync) == start)
        await model.refreshOnOpen()
        #expect(try await revision(sync) == start + 1)
    }

    @Test func aLegacyRefreshReceiptConfirmsOnlyTheCommandAndCannotThrottleTheCurrentCollector() async throws {
        let server = MockServer(usagePools: [UsageFixtures.codexPool()])
        let cache = InMemoryCacheStore()
        let first = await coordinator(server, cache: cache)
        let lost = InjectedFailures(times: 1)
        await server.setAfterRespond { operation in
            if operation == "submitCommand" { try await lost.consume() }
        }
        await AccountUsageModel(coordinator: first).refreshOnOpen()
        var state = try #require(cache.load())
        let pending = try #require(state.pendingUsageCommand)
        state.pendingUsageCommand = PendingUsageCommand(
            command: pending.command, syncEpoch: pending.syncEpoch, refreshCollector: nil)
        try cache.save(state)
        let restored = await coordinator(server, cache: cache)
        let model = AccountUsageModel(coordinator: restored)
        let start = try await revision(restored)
        await model.retry()
        #expect(try await revision(restored) == start)
        #expect(model.feedback(for: try pool(restored, "codex").pool)?.contains("unavailable for comparison") == true)
        await model.refreshOnOpen()
        #expect(try await revision(restored) == start + 1)
    }

    @Test(arguments: [false, true])
    func retryOnlySuppressesAReplacementCollectorWhenItFirstCommitsAfterTheChange(committed: Bool) async throws {
        let server = MockServer(usagePools: [UsageFixtures.codexPool()])
        await server.advanceTime(to: Self.base)
        let cache = InMemoryCacheStore()
        let first = await coordinator(server, cache: cache)
        let lost = InjectedFailures(times: 1)
        if committed {
            await server.setAfterRespond { operation in
                if operation == "submitCommand" { try await lost.consume() }
            }
        } else {
            await server.setBeforeRespond { operation in
                if operation == "submitCommand" { try await lost.consume() }
            }
        }
        await AccountUsageModel(coordinator: first).refreshOnOpen()
        let saved = try #require(first.pendingUsageCommand)
        await server.advanceUsagePool(id: "codex") {
            $0.enrollments[0].enrollment_id = "replacement"
            $0.collector = "replacement"
        }
        let restored = await coordinator(server, cache: cache)
        let model = AccountUsageModel(coordinator: restored, now: { Self.base })
        #expect(model.pending == saved)
        let start = try await revision(restored)
        await model.retry()
        let feedback = model.feedback(for: try pool(restored, "codex").pool)
        if committed {
            #expect(try await revision(restored) == start)
            #expect(feedback == nil)
        } else {
            #expect(try await revision(restored) == start + 1)
            #expect(feedback?.contains("accepted") == true)
        }
        await model.refreshOnOpen()
        #expect(try await revision(restored) == start + 1)
    }

    @Test func aRefusedAutomaticRefreshIsBoundedButManualRecoveryRemainsAvailable() async throws {
        let server = MockServer(usagePools: [UsageFixtures.codexPool()])
        let sync = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        let operations = OperationLog()
        await server.setBeforeRespond { operation in
            if operation == "submitCommand" {
                await operations.record(operation)
                throw MockServer.ForcedStatus(400)
            }
        }
        let model = AccountUsageModel(coordinator: sync, now: { Self.base })
        await model.refreshOnOpen()
        await model.refreshOnOpen()
        #expect(await operations.operations == ["submitCommand"])
        let pool = try pool(sync, "codex").pool
        #expect(model.feedback(for: pool)?.contains("rejected") == true)
        #expect(model.canSend)
        await server.setBeforeRespond(nil)
        await model.refresh(pool: "codex")
        #expect(model.feedback(for: pool)?.contains("accepted") == true)
    }

    @Test func guidanceUsesTheDesignatedEnrollmentAndStructuredAnswersOnly() {
        var pool = UsageFixtures.codexPool().pool
        pool.enrollments.insert(UsageFixtures.defaultUsagePools()[0].pool.enrollments[0], at: 0)
        #expect(UsageDisplay.guidance(pool)?.contains("No reading yet") == true)
        pool.last_attempt = .init(value1: .init(status: .unknown, at: Self.base, detail: "Restart now"))
        #expect(UsageDisplay.guidance(pool)?.contains("unknown") == true)
        #expect(UsageDisplay.guidance(pool)?.contains("Restart") == false)
        pool.last_attempt = nil
        pool.enrollments[1].availability = .init(value1: .init(answer: .unsupported, observed_at: Self.base))
        #expect(UsageDisplay.guidance(pool)?.contains("unsupported") == true)
        pool.collector = pool.enrollments[0].enrollment_id
        #expect(UsageDisplay.guidance(pool)?.contains("designated writer") == true)
        pool.collector = nil
        #expect(UsageDisplay.guidance(pool)?.contains("No collector") == true)
    }

    @Test func aRefreshSettlesOnItsReceiptEvenWhenSyncFails() async throws {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let model = AccountUsageModel(coordinator: coordinator)
        await server.setBeforeRespond { operation in
            if operation == "getSyncBootstrap" { throw MockServer.ForcedStatus(503) }
        }
        await model.refresh(pool: UsageFixtures.readingPoolID)
        #expect(coordinator.pendingUsageCommand == nil)
        #expect(model.settled != nil)
    }

    @Test func anAcceptedReassignmentSettlesOnceSyncShowsTheNewCollector() async throws {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let model = AccountUsageModel(coordinator: coordinator)
        await server.setBeforeRespond { operation in
            if operation == "getSyncBootstrap" { throw MockServer.ForcedStatus(503) }
        }
        await model.reassign(pool: UsageFixtures.readingPoolID, to: UsageFixtures.readingSecondEnrollmentID)
        #expect(coordinator.pendingUsageCommand?.receipt != nil)
        #expect(try pool(coordinator, UsageFixtures.readingPoolID).pool.collector == UsageFixtures.readingCollectorID)
        #expect(model.settled == nil)
        #expect(!model.canSend)

        await server.setBeforeRespond(nil)
        await coordinator.refresh()
        #expect(coordinator.pendingUsageCommand == nil)
        let synced = try pool(coordinator, UsageFixtures.readingPoolID)
        #expect(synced.pool.collector == UsageFixtures.readingSecondEnrollmentID)
        #expect(synced.pool.windows.isEmpty)
        guard case .reassign_collector(let record) = model.settled?.record else {
            Issue.record("no settled reassignment")
            return
        }
        #expect(record.collector == UsageFixtures.readingSecondEnrollmentID)
        #expect(model.canSend)
    }

    @Test func reassigningTheCurrentCollectorSettles() async throws {
        let coordinator = await coordinator()
        let model = AccountUsageModel(coordinator: coordinator)
        let before = try pool(coordinator, UsageFixtures.readingPoolID)
        await model.reassign(pool: UsageFixtures.readingPoolID, to: UsageFixtures.readingCollectorID)
        #expect(coordinator.pendingUsageCommand == nil)
        #expect(model.settled != nil)
        #expect(try pool(coordinator, UsageFixtures.readingPoolID) == before)
    }

    @Test func aLaterReassignmentFromAnotherDeviceReplacesTheNotice() async throws {
        let coordinator = await coordinator()
        let model = AccountUsageModel(coordinator: coordinator)
        await model.reassign(pool: UsageFixtures.readingPoolID, to: UsageFixtures.readingSecondEnrollmentID)
        #expect(model.settled != nil)
        let other = Components.Schemas.ClientCommand(
            command_id: "other-reassign", device_id: DeviceFixtures.otherDeviceID,
            payload: .reassign_collector(
                .init(
                    kind: .reassign_collector, pool: UsageFixtures.readingPoolID,
                    enrollment_id: UsageFixtures.readingCollectorID)))
        _ = try await coordinator.store.client.submitCommand(body: .json(other)).ok
        await coordinator.refresh()
        #expect(model.settled == nil)
    }

    @Test func theCommandIsSavedBeforeItIsSentAndNotSentWhenSavingFails() async throws {
        let coordinator = await coordinator(cache: RefusingCache())
        let model = AccountUsageModel(coordinator: coordinator)
        let before = try await revision(coordinator)
        await model.reassign(pool: UsageFixtures.readingPoolID, to: UsageFixtures.readingSecondEnrollmentID)
        #expect(model.failure?.contains("Nothing was sent") == true)
        #expect(coordinator.pendingUsageCommand == nil)
        #expect(try await revision(coordinator) == before)
    }

    @Test func oneUsageCommandIsPendingAtATime() async throws {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let model = AccountUsageModel(coordinator: coordinator)
        await server.setBeforeRespond { operation in
            if operation == "submitCommand" { throw MockServer.ForcedStatus(503) }
        }
        await model.refresh(pool: UsageFixtures.readingPoolID)
        let first = try #require(coordinator.pendingUsageCommand)
        await model.reassign(pool: UsageFixtures.readingPoolID, to: UsageFixtures.readingSecondEnrollmentID)
        #expect(coordinator.pendingUsageCommand == first)
    }

    @Test func aLostAnswerSurvivesRelaunchAndRetryResendsTheSameCommand() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let cache = DiskCacheStore(directory: directory)
        let server = MockServer()
        let first = await coordinator(server, cache: cache)
        let lost = InjectedFailures(times: 1)
        await server.setAfterRespond { operation in
            if operation == "submitCommand" { try await lost.consume() }
        }
        let firstModel = AccountUsageModel(coordinator: first)
        await firstModel.reassign(pool: UsageFixtures.readingPoolID, to: UsageFixtures.readingSecondEnrollmentID)
        let saved = try #require(first.pendingUsageCommand)
        #expect(saved.receipt == nil)
        let applied = try await revision(first)

        let restored = SyncCoordinator(
            client: first.store.client, device: DeviceIdentity(deviceID: "device-mock"), cache: cache,
            submissionDaemonID: "mock")
        #expect(restored.pendingUsageCommand == saved)
        await restored.refresh()
        #expect(restored.pendingUsageCommand == saved)
        let restoredModel = AccountUsageModel(coordinator: restored)
        await restoredModel.retry()
        #expect(restored.pendingUsageCommand == nil)
        #expect(try await revision(restored) == applied)
        #expect(restoredModel.settled?.revision == applied)
        #expect(
            try pool(restored, UsageFixtures.readingPoolID).pool.collector
                == UsageFixtures.readingSecondEnrollmentID)
    }

    @Test func aSavedCommandFromAnotherDeviceOrDaemonIsNotRestored() async throws {
        let cache = InMemoryCacheStore()
        let server = MockServer()
        let first = await coordinator(server, cache: cache)
        await server.setBeforeRespond { operation in
            if operation == "submitCommand" { throw MockServer.ForcedStatus(503) }
        }
        await AccountUsageModel(coordinator: first).refresh(pool: UsageFixtures.readingPoolID)
        #expect(first.pendingUsageCommand != nil)
        let otherDevice = SyncCoordinator(
            client: first.store.client, device: DeviceIdentity(deviceID: "device-other"), cache: cache,
            submissionDaemonID: "mock")
        #expect(otherDevice.pendingUsageCommand == nil)
        let otherDaemon = SyncCoordinator(
            client: first.store.client, device: DeviceIdentity(deviceID: "device-mock"), cache: cache,
            submissionDaemonID: "other")
        #expect(otherDaemon.pendingUsageCommand == nil)
    }

    @Test func aForgedReceiptLeavesTheCommandUnresolved() async throws {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let model = AccountUsageModel(coordinator: coordinator)
        await server.setCommandResultTransform { result in
            guard case .reassign_collector(var record) = result.record else { return result }
            record.collector = UsageFixtures.readingCollectorID
            return .init(record: .reassign_collector(record), revision: result.revision)
        }
        await model.reassign(pool: UsageFixtures.readingPoolID, to: UsageFixtures.readingSecondEnrollmentID)
        let pending = try #require(coordinator.pendingUsageCommand)
        #expect(pending.receipt == nil)
        #expect(model.settled == nil)
    }

    @Test func anUnknownPoolFailsAndChangesNothing() async throws {
        let coordinator = await coordinator()
        let model = AccountUsageModel(coordinator: coordinator)
        let before = coordinator.usagePools
        await model.refresh(pool: "missing")
        #expect(coordinator.pendingUsageCommand == nil)
        #expect(model.failure?.contains("status 404") == true)
        #expect(model.failure?.contains("Nothing was changed") == true)
        #expect(coordinator.usagePools == before)
    }

    @Test func anEnrollmentNotOnThePoolFailsAndChangesNothing() async throws {
        let coordinator = await coordinator()
        let model = AccountUsageModel(coordinator: coordinator)
        let before = coordinator.usagePools
        await model.reassign(pool: UsageFixtures.unsupportedPoolID, to: UsageFixtures.readingSecondEnrollmentID)
        #expect(coordinator.pendingUsageCommand == nil)
        #expect(model.failure?.contains("status 400") == true)
        #expect(coordinator.usagePools == before)
        #expect(AccountUsageModel(coordinator: coordinator).failure == model.failure)
    }

    @Test(arguments: [401, 403, 413, 500, 503])
    func anUnresolvedAnswerKeepsTheSavedCommand(status: Int) async throws {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let model = AccountUsageModel(coordinator: coordinator)
        await server.setBeforeRespond { operation in
            if operation == "submitCommand" { throw MockServer.ForcedStatus(status) }
        }
        await model.refresh(pool: UsageFixtures.readingPoolID)
        let pending = try #require(coordinator.pendingUsageCommand)
        #expect(pending.receipt == nil)
        #expect(!model.canSend)
        guard status == 401 || status == 403 else { return }
        #expect(coordinator.store.freshness == .unauthenticated)
        let operations = OperationLog()
        await server.setBeforeRespond { await operations.record($0) }
        await model.retry()
        #expect(await !operations.operations.contains("submitCommand"))
        #expect(coordinator.pendingUsageCommand == pending)
    }

    @Test func anUnansweredCommandIsNotResentInANewEpoch() async throws {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let model = AccountUsageModel(coordinator: coordinator)
        await server.setBeforeRespond { operation in
            if operation == "submitCommand" { throw MockServer.ForcedStatus(503) }
        }
        await model.reassign(pool: UsageFixtures.readingPoolID, to: UsageFixtures.readingSecondEnrollmentID)
        #expect(coordinator.pendingUsageCommand?.receipt == nil)
        await server.setBeforeRespond(nil)
        await server.rotateEpoch()
        let operations = OperationLog()
        await server.setBeforeRespond { await operations.record($0) }
        await coordinator.refresh()
        await model.retry()
        #expect(coordinator.pendingUsageCommand == nil)
        #expect(await !operations.operations.contains("submitCommand"))
        #expect(try pool(coordinator, UsageFixtures.readingPoolID).pool.collector == UsageFixtures.readingCollectorID)
    }

    @Test func anAcceptedReassignmentFinishesWithoutANoticeInANewEpoch() async throws {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let model = AccountUsageModel(coordinator: coordinator)
        await server.setBeforeRespond { operation in
            if operation == "getSyncBootstrap" { throw MockServer.ForcedStatus(503) }
        }
        await model.reassign(pool: UsageFixtures.readingPoolID, to: UsageFixtures.readingSecondEnrollmentID)
        #expect(coordinator.pendingUsageCommand?.receipt != nil)
        await server.setBeforeRespond(nil)
        await server.rotateEpoch()
        await coordinator.refresh()
        #expect(coordinator.pendingUsageCommand == nil)
        #expect(model.settled == nil)
        #expect(model.canSend)
    }

    nonisolated private static let base = Date(timeIntervalSince1970: 1_786_502_400)

    private func reading(
        _ window: String, percent: Int? = nil, quantity: Int64? = nil, unit: String? = nil,
        status: Components.Schemas.WindowStatus = .allowed, staleAt: Date? = nil
    ) -> Components.Schemas.UsageWindowReading {
        .init(
            window: window, enrollment_id: "enrollment", generation: 1, status: status, used_percent: percent,
            quantity: quantity, unit: unit, observed_at: Self.base, stale_at: staleAt)
    }

    @Test func aShareIsTheReadingsOwnNumberOrNone() {
        #expect(UsageDisplay.share(reading("seven_day", percent: 42)) == "42%")
        #expect(UsageDisplay.share(reading("credits", quantity: 1_200, unit: "credits")) == "1200 credits")
        #expect(UsageDisplay.share(reading("five_hour", status: .exhausted)) == nil)
    }

    @Test func aReadingIsStaleOnceTheClockReachesItsStaleAt() {
        let stale = reading("seven_day", percent: 10, staleAt: Self.base.addingTimeInterval(60))
        #expect(!UsageDisplay.isStale(stale, now: Self.base))
        #expect(UsageDisplay.isStale(stale, now: Self.base.addingTimeInterval(60)))
        #expect(!UsageDisplay.isStale(reading("seven_day"), now: .distantFuture))
    }

    @Test func aWindowIsExhaustedWhileAnyMarkHasNotLapsed() {
        let lapsing = Components.Schemas.UsageExhaustedMark(
            window: "seven_day", source: .usage_reading, reading_observed_at: Self.base,
            resets_at: Self.base.addingTimeInterval(60), set_at: Self.base)
        let holding = Components.Schemas.UsageExhaustedMark(
            window: "five_hour", source: .provider_refusal, invocation_id: "invocation", set_at: Self.base)
        let marks = [lapsing, holding]
        #expect(UsageDisplay.isExhausted(window: "seven_day", marks: marks, now: Self.base))
        #expect(!UsageDisplay.isExhausted(window: "seven_day", marks: marks, now: Self.base.addingTimeInterval(60)))
        #expect(UsageDisplay.isExhausted(window: "five_hour", marks: marks, now: .distantFuture))
        #expect(!UsageDisplay.isExhausted(window: "seven_day_opus", marks: marks, now: Self.base))
    }

    @Test func theWindowsAreEveryReadingAndMarkInWindowOrder() throws {
        var pool = try #require(UsageFixtures.defaultUsagePools().first).pool
        #expect(UsageDisplay.windows(pool) == ["five_hour", "seven_day_opus"])
        pool.windows = []
        #expect(UsageDisplay.windows(pool) == ["seven_day_opus"])
    }

    @Test func aNoticeNamesTheCommandRetryResends() async throws {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let model = AccountUsageModel(coordinator: coordinator)
        await server.setBeforeRespond { operation in
            if operation == "submitCommand" { throw MockServer.ForcedStatus(503) }
        }
        await model.reassign(pool: UsageFixtures.readingPoolID, to: UsageFixtures.readingSecondEnrollmentID)
        let pending = try #require(model.pending)
        #expect(
            AccountUsageView.describe(pending)
                == "making \(UsageFixtures.readingSecondEnrollmentID) the collector for \(UsageFixtures.readingPoolID)")
    }

    @Test func thePoolsGroupUnderTheirProviderInFirstAppearanceOrder() {
        let groups = AccountUsageView.providerGroups(UsageFixtures.defaultUsagePools())
        #expect(groups.map(\.provider) == ["anthropic", "openai"])
        #expect(
            groups.map { $0.pools.map(\.id) }
                == [
                    [UsageFixtures.readingPoolID, UsageFixtures.unrecordedPoolID], [UsageFixtures.unsupportedPoolID],
                ])
    }

    @Test func knownWindowsHaveWordsAndOthersShowTheirId() {
        #expect(UsageDisplay.label("seven_day") == "Weekly")
        #expect(UsageDisplay.label("five_hour") == "5-hour")
        #expect(UsageDisplay.label("seven_day_overage_included") == "Weekly Fable")
        #expect(UsageDisplay.label("seven_day_cowork") == nil)
    }

    @Test func theCountdownIsToTheMinute() {
        let now = Self.base
        #expect(UsageDisplay.countdown(to: now.addingTimeInterval(30), now: now) == "in 1m")
        #expect(UsageDisplay.countdown(to: now.addingTimeInterval(45 * 60), now: now) == "in 45m")
        #expect(UsageDisplay.countdown(to: now.addingTimeInterval(2 * 3_600), now: now) == "in 2h")
        #expect(UsageDisplay.countdown(to: now.addingTimeInterval(9_000), now: now) == "in 2h 30m")
        #expect(UsageDisplay.countdown(to: now.addingTimeInterval(3 * 86_400 + 4 * 3_600), now: now) == "in 3d 4h")
        #expect(UsageDisplay.countdown(to: now, now: now) == "passed")
    }

    private func mark(_ window: String, resetsAt: Date?) -> Components.Schemas.UsageExhaustedMark {
        .init(
            window: window, source: .provider_refusal, invocation_id: "invocation", resets_at: resetsAt,
            set_at: Self.base)
    }

    private func emptyPool() throws -> Components.Schemas.UsagePoolUsage {
        var pool = try #require(UsageFixtures.defaultUsagePools().first).pool
        pool.windows = []
        pool.recorded_exhausted_marks = []
        return pool
    }

    @Test func aLiveRefusalKeepsThePreviousAllowanceWithItsMeasurement() throws {
        var pool = try emptyPool()
        let previous = reading("five_hour", percent: 40, staleAt: Self.base.addingTimeInterval(60))
        pool.windows = [previous]
        pool.recorded_exhausted_marks = [mark("five_hour", resetsAt: nil)]
        pool.recorded_exhausted_marks[0].set_at = Self.base.addingTimeInterval(300)
        let now = Self.base.addingTimeInterval(301)
        let capacity = UsageDisplay.capacity(window: "five_hour", in: pool, now: now)
        #expect(capacity.value == "Used up")
        let label = UsageDisplay.measurementLabel(
            previous, stale: UsageDisplay.isStale(previous, now: now),
            exhausted: UsageDisplay.isExhausted(window: "five_hour", marks: pool.recorded_exhausted_marks, now: now))
        #expect(label == "Stale · Previous reading · 60% left · Measured")
    }

    @Test func whatIsLeftIsWhatTheReadingsPercentLeaves() {
        #expect(UsageDisplay.left(reading("seven_day", percent: 42)) == 58)
        #expect(UsageDisplay.left(reading("seven_day", percent: 100)) == 0)
        #expect(UsageDisplay.left(reading("seven_day", percent: 120)) == 0)
        #expect(UsageDisplay.left(reading("credits", quantity: 1_200, unit: "credits")) == nil)
        #expect(UsageDisplay.left(reading("five_hour", status: .exhausted)) == nil)
    }

    @Test func theFixturesWindowsReadAsWhatIsLeft() throws {
        let pool = try #require(UsageFixtures.defaultUsagePools().first).pool
        let now = Self.base.addingTimeInterval(3_000)
        #expect(
            UsageDisplay.capacity(window: "five_hour", in: pool, now: now)
                == .init(
                    window: "five_hour", name: "5-hour", value: "58% left", left: 58, level: .fine,
                    resetsAt: Self.base.addingTimeInterval(9_000)))
        #expect(
            UsageDisplay.capacity(window: "seven_day_opus", in: pool, now: now)
                == .init(
                    window: "seven_day_opus", name: "Weekly Opus", value: "Used up", left: 0, level: .usedUp,
                    resetsAt: Self.base.addingTimeInterval(172_800)))
    }

    @Test func aWindowIsLowAtFifteenLeftAndNotAtSixteen() throws {
        var pool = try emptyPool()
        pool.windows = [reading("seven_day", percent: 85), reading("five_hour", percent: 84)]
        let low = UsageDisplay.capacity(window: "seven_day", in: pool, now: Self.base)
        #expect(low.level == .low)
        #expect(low.value == "15% left")
        let fine = UsageDisplay.capacity(window: "five_hour", in: pool, now: Self.base)
        #expect(fine.level == .fine)
        #expect(fine.left == 16)
    }

    @Test func anExhaustedStatusOrALiveMarkIsUsedUpWithNothingLeft() throws {
        var pool = try emptyPool()
        pool.windows = [reading("five_hour", status: .exhausted)]
        pool.recorded_exhausted_marks = [mark("seven_day_opus", resetsAt: Self.base.addingTimeInterval(600))]
        for window in ["five_hour", "seven_day_opus"] {
            let capacity = UsageDisplay.capacity(window: window, in: pool, now: Self.base)
            #expect(capacity.level == .usedUp, "\(window)")
            #expect(capacity.left == 0, "\(window)")
            #expect(capacity.value == "Used up", "\(window)")
        }
        #expect(
            UsageDisplay.capacity(window: "seven_day_opus", in: pool, now: Self.base).resetsAt
                == Self.base.addingTimeInterval(600))
        pool.windows = [reading("credits", quantity: 1_200, unit: "credits")]
        pool.recorded_exhausted_marks = [mark("credits", resetsAt: nil)]
        #expect(UsageDisplay.capacity(window: "credits", in: pool, now: Self.base).left == 0)
    }

    @Test func aReadingWithNoPercentDrawsItsValueAndNoMeter() throws {
        var pool = try emptyPool()
        pool.windows = [reading("credits", quantity: 1_200, unit: "credits"), reading("five_hour")]
        let quantity = UsageDisplay.capacity(window: "credits", in: pool, now: Self.base)
        #expect(quantity.value == "1200 credits")
        #expect(quantity.left == nil)
        #expect(quantity.level == .fine)
        #expect(quantity.nameIsWindowID)
        let status = UsageDisplay.capacity(window: "five_hour", in: pool, now: Self.base)
        #expect(status.value == "Allowed")
        #expect(status.left == nil)
        #expect(!status.nameIsWindowID)
    }

    @Test func aWindowWhoseMarksHaveAllLapsedHasNoReading() throws {
        var pool = try emptyPool()
        let reset = Self.base.addingTimeInterval(600)
        pool.recorded_exhausted_marks = [mark("seven_day_opus", resetsAt: reset)]
        #expect(
            UsageDisplay.capacity(window: "seven_day_opus", in: pool, now: reset)
                == .init(
                    window: "seven_day_opus", name: "Weekly Opus", value: "No reading", left: nil,
                    level: .noReading, resetsAt: nil))
    }

    @Test func aUsedUpWindowResetsWithItsLastLiveCause() throws {
        var pool = try emptyPool()
        pool.windows = [reading("seven_day", percent: 40)]
        pool.recorded_exhausted_marks = [mark("seven_day", resetsAt: Self.base.addingTimeInterval(1_200))]
        #expect(
            UsageDisplay.capacity(window: "seven_day", in: pool, now: Self.base).resetsAt
                == Self.base.addingTimeInterval(1_200))
        pool.windows[0].status = .exhausted
        pool.windows[0].resets_at = Self.base.addingTimeInterval(3_600)
        #expect(
            UsageDisplay.capacity(window: "seven_day", in: pool, now: Self.base).resetsAt
                == Self.base.addingTimeInterval(3_600))
        pool.recorded_exhausted_marks.append(mark("seven_day", resetsAt: Self.base.addingTimeInterval(7_200)))
        #expect(
            UsageDisplay.capacity(window: "seven_day", in: pool, now: Self.base.addingTimeInterval(7_200)).resetsAt
                == Self.base.addingTimeInterval(3_600))
        pool.recorded_exhausted_marks.append(mark("seven_day", resetsAt: nil))
        #expect(UsageDisplay.capacity(window: "seven_day", in: pool, now: Self.base).resetsAt == nil)
    }

    @Test func theResetLineCountsDownThenNamesTheWeekdayThenTheDate() {
        let now = Self.base
        func line(_ offset: TimeInterval) -> String {
            UsageDisplay.resetLine(
                to: now.addingTimeInterval(offset), now: now, locale: Locale(identifier: "en_US"), timeZone: .gmt
            ).replacing("\u{202F}", with: " ")
        }
        #expect(line(41 * 60) == "Resets in 41m")
        #expect(line(86_400 - 60) == "Resets in 23h 59m")
        #expect(line(86_400) == "Resets Thu 2:40 AM")
        #expect(line(6 * 86_400) == "Resets Tue 2:40 AM")
        #expect(line(7 * 86_400 - 60) == "Resets Aug 19, 2:39 AM")
        #expect(line(7 * 86_400) == "Resets Aug 19, 2:40 AM")
        #expect(line(0) == "Resets passed")
    }

    @Test func staleSinceIsTheEarliestStaleAtTheClockHasPassed() throws {
        var pool = try emptyPool()
        pool.windows = [
            reading("seven_day", percent: 10, staleAt: Self.base.addingTimeInterval(120)),
            reading("five_hour", percent: 10, staleAt: Self.base.addingTimeInterval(60)),
            reading("credits", quantity: 5, unit: "credits"),
        ]
        #expect(UsageDisplay.staleSince(pool, now: Self.base) == nil)
        #expect(
            UsageDisplay.staleSince(pool, now: Self.base.addingTimeInterval(60)) == Self.base.addingTimeInterval(60))
        #expect(UsageDisplay.staleSince(pool, now: .distantFuture) == Self.base.addingTimeInterval(60))
    }

    @Test func aFailedAttemptRemainsVisibleAfterWeeklyAllowanceExpires() throws {
        var pool = try emptyPool()
        pool.windows = [reading("seven_day", percent: 99, staleAt: Self.base.addingTimeInterval(60))]
        let failure = Self.base.addingTimeInterval(120)
        pool.last_attempt = .init(value1: .init(status: .failed, at: failure, detail: ""))
        let line = UsageDisplay.attemptLine(pool, now: Self.base.addingTimeInterval(121))
        #expect(line.text.contains("failed"))
        #expect(line.instant == failure)
    }

    @Test func theAttemptLineSaysWhatTheCollectorLastDidEvenWhenReadingsAreStale() throws {
        var pool = try emptyPool()
        let at = Self.base.addingTimeInterval(-3_600)
        func line(now: Date = Self.base) -> UsageDisplay.AttemptLine {
            let line = UsageDisplay.attemptLine(pool, now: now, locale: Locale(identifier: "en_US"), timeZone: .gmt)
            return .init(text: line.text.replacing("\u{202F}", with: " "), isWax: line.isWax, instant: line.instant)
        }
        pool.last_attempt = nil
        #expect(line() == .init(text: "no attempt yet", isWax: false, instant: nil))
        pool.last_attempt = .init(value1: .init(status: .succeeded, at: at, detail: ""))
        #expect(line() == .init(text: "check succeeded Aug 12, 1:40 AM", isWax: false, instant: at))
        pool.last_attempt = .init(value1: .init(status: .failed, at: at, detail: "timed out"))
        #expect(line() == .init(text: "refresh failed Aug 12, 1:40 AM", isWax: true, instant: at))
        pool.last_attempt = .init(value1: .init(status: .unsupported, at: at, detail: ""))
        #expect(line() == .init(text: "unsupported Aug 12, 1:40 AM", isWax: false, instant: at))
        pool.windows = [reading("seven_day", percent: 10, staleAt: Self.base)]
        #expect(line() == .init(text: "unsupported Aug 12, 1:40 AM", isWax: false, instant: at))
    }

    @Test func theSlotWaitersAreTheSyncedRunsWhoseHoldNamesThePool() {
        let defaults = RunFixtures.defaultRuns()
        #expect(defaults.contains { $0.run.hold_reason?.value1 == .verification_findings })
        #expect(defaults.contains { $0.run.hold_reason == nil })
        let runs =
            defaults + [
                ParkedRunFixtures.run("run-parked-1", on: "pool-a"),
                ParkedRunFixtures.run("run-parked-2", on: "pool-a"),
            ]
        #expect(UsageDisplay.slotWaiters(on: "pool-a", in: runs) == 2)
        #expect(UsageDisplay.slotWaiters(on: "pool-b", in: runs) == 0)
        #expect(UsageDisplay.slotWaiters(on: "pool-a", in: defaults) == 0)
    }

    @Test func theSlotRowShowsWheneverARunWaits() {
        #expect(UsageDisplay.slotWaitersLine(count: 2) == "2 runs waiting for a slot")
        #expect(UsageDisplay.slotWaitersLine(count: 1) == "1 run waiting for a slot")
        #expect(UsageDisplay.slotWaitersLine(count: 0) == nil)
    }

    @Test func theModelCountsTheRunsSyncAdopted() async {
        let parked = [
            ParkedRunFixtures.run("run-parked-1", on: UsageFixtures.readingPoolID),
            ParkedRunFixtures.run("run-parked-2", on: UsageFixtures.readingPoolID),
        ]
        let model = AccountUsageModel(
            coordinator: await coordinator(MockServer(runs: RunFixtures.defaultRuns() + parked)))
        #expect(model.slotWaiters(on: UsageFixtures.readingPoolID) == 2)
        #expect(model.slotWaiters(on: UsageFixtures.unsupportedPoolID) == 0)
    }

    private func revision(_ coordinator: SyncCoordinator) async throws -> Int64 {
        try await coordinator.store.client.getSyncRevision().ok.body.json.revision
    }
}

private struct RefusingCache: CacheStore {
    struct Unavailable: Error {}
    func load() -> CachedState? { nil }
    func save(_ state: CachedState) throws { throw Unavailable() }
    func discard() {}
}

private actor OperationLog {
    private(set) var operations: [String] = []
    func record(_ operation: String) { operations.append(operation) }
}
