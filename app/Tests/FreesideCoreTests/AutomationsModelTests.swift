import Foundation
import FreesideAPI
import HTTPTypes
import OpenAPIRuntime
import Testing

@testable import FreesideCore
@testable import FreesideModel

private actor AutomationTransport: ClientTransport {
    typealias Command = Components.Schemas.ClientCommand
    typealias Status = Components.Schemas.AutomationStatus
    enum Reply { case accept, conflict, deny, lose, mismatch, forbidden }

    let server = MockServer()
    private(set) var reads = 0
    private(set) var sent: [Command] = []
    private(set) var effects: Set<String> = []
    private var reply = Reply.accept
    private var status: Status?
    private var readError: Int?
    private var hold = false
    private var holdBootstrap = false
    private var held: CheckedContinuation<Void, Never>?
    private var waiting: CheckedContinuation<Void, Never>?

    func respond(_ reply: Reply) { self.reply = reply }
    func replace(_ status: Status) { self.status = status }
    func fail(_ code: Int?) { readError = code }
    func holdNext() { hold = true }
    func holdNextBootstrap() { holdBootstrap = true }
    func waitForRead() async {
        if held == nil { await withCheckedContinuation { waiting = $0 } }
    }
    func release() {
        held?.resume()
        held = nil
    }

    private func json(_ value: some Encodable, code: Int = 200) throws -> (HTTPResponse, HTTPBody?) {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .iso8601
        return (
            .init(status: .init(code: code), headerFields: [.contentType: "application/json"]),
            HTTPBody(try encoder.encode(value))
        )
    }

    func send(
        _ request: HTTPRequest, body: HTTPBody?, baseURL: URL, operationID: String
    ) async throws
        -> (HTTPResponse, HTTPBody?)
    {
        if operationID == "getSyncBootstrap", holdBootstrap {
            holdBootstrap = false
            await withCheckedContinuation {
                held = $0
                waiting?.resume()
                waiting = nil
            }
        }
        if operationID == "listAutomations", let status {
            reads += 1
            if hold {
                hold = false
                await withCheckedContinuation {
                    held = $0
                    waiting?.resume()
                    waiting = nil
                }
            }
            if let readError { return try json(["message": "failed"], code: readError) }
            return try json(status)
        }
        if operationID == "submitCommand", let body, let status {
            let command = try JSONDecoder().decode(Command.self, from: await Data(collecting: body, upTo: 8192))
            sent.append(command)
            guard case .control_automation(let p) = command.payload else { throw URLError(.badURL) }
            switch reply {
            case .deny: return try json(["message": "refused"], code: 400)
            case .forbidden: return try json(["message": "forbidden"], code: 403)
            case .conflict:
                return try json(
                    Components.Schemas.AutomationRejection(message: "stale", current_automations: status), code: 409)
            case .accept, .lose, .mismatch:
                effects.insert(command.command_id)
                if reply == .lose { throw URLError(.networkConnectionLost) }
                let record = Components.Schemas.AutomationControlRecord(
                    kind: .control_automation, command_id: command.command_id, device_id: command.device_id,
                    sync_epoch: p.sync_epoch, project_id: p.project_id, repository_id: p.repository_id,
                    role: .init(rawValue: p.role.rawValue) ?? .unknown, generation: p.generation,
                    control_revision: reply == .mismatch ? 99 : p.control_revision,
                    action: .init(rawValue: p.action.rawValue) ?? .unknown)
                return try json(
                    Components.Schemas.CommandResult(
                        record: .control_automation(record), revision: status.as_of_revision))
            }
        }
        return try await MockServerTransport(server: server).send(
            request, body: body, baseURL: baseURL, operationID: operationID)
    }
}

@MainActor private final class TestTime {
    var now = Date(timeIntervalSince1970: 1_800_000_000)
}

@Suite @MainActor struct AutomationsModelTests {
    private let time = TestTime()
    private let transport = AutomationTransport()
    private let cache = InMemoryCacheStore()

    private func coordinator(daemon: String = "test", device: DeviceIdentity = .mock) async throws -> SyncCoordinator {
        let client = Client(serverURL: try #require(URL(string: "https://freeside.invalid")), transport: transport)
        let sync = SyncCoordinator(
            client: client, device: device, cache: cache, submissionDaemonID: daemon, now: { time.now })
        await sync.refresh()
        return sync
    }

    private func fixture(_ sync: SyncCoordinator) throws -> Components.Schemas.AutomationStatus {
        let cursors = try #require(sync.cursors)
        let date = time.now
        var cleanup = AutomationFixtures.cleanup(at: date)
        cleanup.authority = .verified
        cleanup.available_controls = [.pause, .revoke, .reconcile, .unknown]
        var landing = cleanup
        landing.role = .land_hyphen_approved_hyphen_prs
        landing.attention = []
        landing.history = []
        landing.activity = .waiting
        return .init(
            sync_epoch: cursors.syncEpoch, as_of_revision: cursors.highestObservedServerRevision,
            read_at: date, roles: [cleanup, landing])
    }

    @Test func noticesStayScopedWithoutTasksAndDismissalLeavesTheHold() async throws {
        let sync = try await coordinator()
        var status = try fixture(sync)
        status.roles[0].attention += status.roles[0].attention
        await transport.replace(status)
        await sync.automations.refresh()
        let notices = sync.automations.notices
        #expect(notices.count == 1)
        let list = UnifiedList(open: [], closed: [], tasks: [], notices: notices, projectFilter: nil)
        #expect(list.needsYou.count == 1)
        #expect(list.needsYou[0].openItems.isEmpty)
        let navigation = NavigationModel(launchInputs: .init(colorSchemeRaw: nil, selectionRaw: nil))
        navigation.moveAttentionSelection(by: 1, list: list)
        #expect(navigation.selection(in: list) == list.needsYou[0].id)
        #expect(UnifiedList(open: [], closed: [], tasks: [], notices: notices, projectFilter: "elsewhere").rows.isEmpty)
        status.roles[0].attention = [try #require(status.roles[0].attention.first)]
        status.roles[0].attention[0].dismissed = true
        status.roles[0].guidance.rollback = .rolled_back
        status.roles[0].guidance.effective?.skill?.version = "3"
        await transport.replace(status)
        await sync.automations.refresh()
        let row = try #require(sync.automations.roles.first)
        #expect(sync.automations.notices.isEmpty && row.attention.first?.dismissed == true)
        #expect(row.history[0].pin.skill?.version == "1")
        #expect(row.history[0].effects.map(\.state) == [.confirmed, .pending])
        #expect(row.history[1].effects.isEmpty)
    }

    @Test func sameRevisionAndLateProjectReply() async throws {
        let sync = try await coordinator()
        let model = sync.automations
        var status = try fixture(sync)
        await transport.replace(status)
        await transport.holdNext()
        let late = Task { await model.refresh() }
        await transport.waitForRead()
        sync.store.selectProjectFilter("freeside")
        status.roles[1].activity = .pending
        await transport.replace(status)
        await model.refresh()
        await transport.release()
        await late.value
        #expect(model.roles.last?.activity == .pending)
        status.roles[1].activity = .waiting
        await transport.replace(status)
        await model.refresh()
        #expect(model.roles.last?.activity == .waiting)
        await transport.fail(500)
        await model.refresh()
        #expect(model.readAt != nil && !model.fresh)
        #expect(model.choices(status.roles[0]).isEmpty)
        await transport.fail(403)
        await model.refresh()
        #expect(model.roles.isEmpty && sync.store.freshness == .unauthenticated)
    }

    @Test func partialReadWaitsForFullSyncBeforeOfferingControls() async throws {
        let sync = try await coordinator()
        var status = try fixture(sync)
        let old = status.as_of_revision
        await transport.server.advance(itemID: "item-spec_approval")
        status.as_of_revision += 1
        await transport.replace(status)
        await transport.holdNextBootstrap()
        let reading = Task { await sync.automations.refresh() }
        await transport.waitForRead()
        #expect(sync.cursors?.highestObservedServerRevision == old + 1)
        #expect(cache.load()?.cursors?.lastFullSnapshotRevision == old)
        #expect(sync.automations.choices(status.roles[0]).isEmpty)
        await transport.release()
        await reading.value
        #expect(sync.cursors?.lastFullSnapshotRevision == old + 1)
        #expect(sync.automations.fresh)
    }

    @Test func ambiguousAndExpiredEvidenceCannotAuthorize() async throws {
        let sync = try await coordinator()
        var status = try fixture(sync)
        status.read_at = time.now.addingTimeInterval(-100)
        await transport.replace(status)
        await sync.automations.refresh()
        #expect(!sync.automations.fresh)
        status.read_at = time.now.addingTimeInterval(3600)
        await transport.replace(status)
        await sync.automations.refresh()
        #expect(!sync.automations.fresh)
        status.read_at = time.now
        status.roles.append(status.roles[0])
        status.roles[1].authority = .superseded
        await transport.replace(status)
        await sync.automations.refresh()
        #expect(sync.automations.fresh && sync.automations.roles.count == 3)
        #expect(sync.automations.roles.allSatisfy { sync.automations.choices($0).isEmpty })
    }

    @Test func offeredControlsExpireWithTheirStatus() async throws {
        let sync = try await coordinator()
        let model = sync.automations
        await transport.replace(try fixture(sync))
        await model.refresh()
        let row = try #require(model.roles.first)
        let choice = try #require(model.choices(row).first)
        #expect(model.fresh)
        time.now += 59
        await sync.refresh()
        #expect(model.fresh)
        time.now += 1
        #expect(!sync.isStale(at: time.now))
        #expect(!model.fresh && model.choices(row).isEmpty)
        await model.submit(choice, for: row)
        #expect(await transport.sent.isEmpty)
    }

    @Test func restoreRejectsForeignAndExtendedRequests() async throws {
        let sync = try await coordinator()
        let status = try fixture(sync)
        await transport.replace(status)
        await sync.automations.refresh()
        let row = try #require(sync.automations.roles.first)
        let command = try #require(sync.automations.choices(row).first)
        await transport.respond(.lose)
        await sync.automations.submit(command, for: row)
        let state = try #require(cache.load())
        let other = try await coordinator(daemon: "other")
        #expect(other.automationCommands.isEmpty)
        try cache.save(state)
        let rePaired = try await coordinator(device: .init(deviceID: "other"))
        #expect(rePaired.automationCommands.isEmpty)
        var changed = state
        changed.automationCommands?[0].expected_entity_version = 22
        try cache.save(changed)
        let tampered = try await coordinator()
        #expect(tampered.automationCommands.isEmpty)
    }

    @Test func featureEpochAndStaleConfirmation() async throws {
        let sync = try await coordinator()
        let model = sync.automations
        var status = try fixture(sync)
        await transport.replace(status)
        await model.refresh()
        let row = try #require(model.roles.first)
        let revoke = try #require(
            model.choices(row).first {
                if case .control_automation(let p) = $0.payload { return p.action == .revoke }
                return false
            })
        status.roles[0].generation = 4
        await transport.replace(status)
        await model.refresh()
        await model.submit(revoke, for: row)
        #expect(await transport.sent.isEmpty)
        #expect(model.choices(status.roles[0]).isEmpty)
        await transport.server.rotateEpoch()
        await sync.refresh()
        #expect(model.roles.isEmpty)
        await model.refresh()
        #expect(model.roles.isEmpty)
        await transport.server.setHealthFeatures([])
        await sync.refresh()
        let count = await transport.reads
        await model.refresh()
        #expect(await transport.reads == count && !model.served)
    }

    @Test func lostPauseAcrossRelaunchUsesOriginalBinding() async throws {
        let sync = try await coordinator()
        var status = try fixture(sync)
        await transport.replace(status)
        await sync.automations.refresh()
        let row = try #require(sync.automations.roles.first)
        let pause = try #require(sync.automations.choices(row).first)
        guard case .control_automation(let p) = pause.payload else {
            Issue.record("Wrong command")
            return
        }
        #expect(p.action == .pause && p.role == .merge_hyphen_cleanup && p.repository_id == 12)
        #expect(p.generation == 2 && p.control_revision == 3 && p.sync_epoch == status.sync_epoch)
        #expect(pause.expected_bindings == nil && pause.expected_entity_version == nil)
        await transport.respond(.lose)
        await sync.automations.submit(pause, for: row)
        #expect(cache.load()?.automationCommands == [pause])
        status.roles[0].paused = true
        status.roles[0].control_revision += 1
        status.roles[0].available_controls = [.revoke]
        await transport.replace(status)
        let relaunched = try await coordinator()
        let model = relaunched.automations
        await model.refresh()
        #expect(await transport.sent == [pause])
        let paused = try #require(model.roles.first)
        #expect(paused.grants.first?.in_flight == 1 && paused.paused)
        #expect(!model.choices(status.roles[1]).isEmpty)
        let retry = try #require(model.pending(paused).first)
        await transport.respond(.accept)
        await model.submit(retry, for: paused)
        #expect(await transport.sent == [pause, pause])
        #expect(await transport.effects.count == 1)
        #expect(model.pending(paused).isEmpty)
    }

    @Test func lostReconciliationLeavesPauseAvailableAndSurvivesWithoutSnapshot() async throws {
        let sync = try await coordinator()
        var status = try fixture(sync)
        await transport.replace(status)
        let model = sync.automations
        await model.refresh()
        let row = try #require(model.roles.first)
        let reconcile = try #require(
            model.choices(row).first {
                if case .control_automation(let p) = $0.payload { return p.action == .reconcile }
                return false
            })
        await transport.respond(.lose)
        status.roles[0].available_controls = [.pause, .revoke]
        await transport.replace(status)
        await model.submit(reconcile, for: row)
        let latest = try #require(model.roles.first)
        #expect(!model.canRetry(reconcile, for: latest))
        #expect(FreesideRootView.unsentActionCount(sync) == 1)
        let pause = try #require(model.choices(latest).first)
        await transport.respond(.accept)
        await model.submit(pause, for: latest)
        #expect(await transport.sent == [reconcile, pause])
        #expect(model.pending(latest) == [reconcile])
        try cache.save(
            .init(cursors: nil, attentionItems: [], automationCommands: [reconcile], automationDaemonID: "test"))
        let restored = SyncCoordinator(client: sync.store.client, cache: cache, submissionDaemonID: "test")
        await restored.refreshRuns()
        #expect(cache.load()?.automationCommands == [reconcile])
        #expect(restored.cursors == nil)
    }

    @Test func refusalConflictAndUnmatchedReceipts() async throws {
        let sync = try await coordinator()
        let model = sync.automations
        var status = try fixture(sync)
        status.roles[0].paused = true
        status.roles[0].available_controls = [.resume]
        await transport.replace(status)
        await model.refresh()
        #expect(model.choices(status.roles[0]).isEmpty)
        status.roles[0].guidance.source_hold = .clear
        await transport.replace(status)
        await model.refresh()
        let row = try #require(model.roles.first)
        let resume = try #require(model.choices(row).first)
        await transport.respond(.deny)
        await model.submit(resume, for: row)
        #expect(model.pending(row).isEmpty && model.roles[0].paused)
        let landing = try #require(model.roles.last)
        let pause = try #require(model.choices(landing).first)
        await transport.respond(.mismatch)
        await model.submit(pause, for: landing)
        #expect(model.pending(landing) == [pause])
        status.roles[1].revoked = true
        status.roles[1].control_revision += 1
        await transport.replace(status)
        await transport.respond(.conflict)
        await model.submit(pause, for: landing)
        #expect(model.pending(landing).isEmpty && model.roles[1].revoked)
        #expect(model.choices(model.roles[1]).isEmpty)
        await transport.respond(.forbidden)
        await model.submit(resume, for: row)
        #expect(model.roles.isEmpty)
    }
}
