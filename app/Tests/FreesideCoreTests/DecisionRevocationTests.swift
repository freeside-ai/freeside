import Foundation
import FreesideAPI
import FreesideCore
import Testing

@MainActor
private func pairedStore(server: MockServer) async throws -> InboxStore {
    await server.seedPairingCode("483911")
    let grant = try await APIClientFactory.mock(server: server).pairDevice(
        body: .json(.init(pairing_code: "483911", display_name: "Ben's iPhone"))
    ).created.body.json
    guard case .active(let active) = grant.device.device else {
        Issue.record("expected an active device")
        throw MockOutage()
    }
    let client = APIClientFactory.mock(server: server) { grant.device_token }
    let store = InboxStore(
        client: client, device: DeviceIdentity(deviceID: active.id))
    await store.refresh()
    return store
}

private struct MockOutage: Error {}

@Suite @MainActor struct DecisionRevocationTests {
    @Test func revokedDeviceCannotSubmitAPreparedCommand() async throws {
        let server = MockServer(authMode: .enforcing)
        let store = try await pairedStore(server: server)
        let model = DecisionModel(store: store, itemID: "item-spec_approval")
        await model.validate()
        #expect(model.actionsEnabled)
        let before = await server.snapshot(itemID: "item-spec_approval")

        _ = try await store.client.revokeDevice(path: .init(device_id: store.device.deviceID)).ok

        await model.submit(.approve)

        #expect(model.phase == .idle)
        #expect(model.appliedRecord == nil)
        #expect(model.submissionError != nil)
        #expect(store.pendingCommandsByItemID["item-spec_approval"] == nil)
        #expect(store.freshness == .unauthenticated)
        #expect(!model.actionsEnabled)
        #expect(await server.snapshot(itemID: "item-spec_approval") == before)
    }

    @Test func revokedRetryRendersTheRecordedResultWithoutNewSideEffect() async throws {
        let server = MockServer(authMode: .enforcing)
        let store = try await pairedStore(server: server)
        let model = DecisionModel(store: store, itemID: "item-spec_approval")
        await model.validate()

        await server.setAfterRespond { operationID in
            if operationID == "submitCommand" { throw MockOutage() }
        }
        await model.submit(.approve)
        #expect(store.pendingCommandsByItemID["item-spec_approval"]?.state == .unresolved)
        await server.setAfterRespond(nil)
        let committed = await server.snapshot(itemID: "item-spec_approval")
        #expect(committed?.item.status == .resolved)

        _ = try await store.client.revokeDevice(path: .init(device_id: store.device.deviceID)).ok

        #expect(model.canRetryLostResponse)
        await model.retryLostResponse()

        #expect(model.appliedRecord?.action == .approve)
        #expect(store.pendingCommandsByItemID["item-spec_approval"] == nil)
        #expect(await server.snapshot(itemID: "item-spec_approval") == committed)
        #expect(!model.actionsEnabled)
    }

    @Test func revokedRetryOfAnUncommittedCommandStaysAmbiguousNotFalselyRejected() async throws {
        let server = MockServer(authMode: .enforcing)
        let store = try await pairedStore(server: server)
        let model = DecisionModel(store: store, itemID: "item-spec_approval")
        await model.validate()
        let before = await server.snapshot(itemID: "item-spec_approval")

        await server.setBeforeRespond { operationID in
            if operationID == "submitCommand" { throw MockOutage() }
        }
        await model.submit(.approve)
        #expect(store.pendingCommandsByItemID["item-spec_approval"]?.state == .unresolved)
        await server.setBeforeRespond(nil)

        _ = try await store.client.revokeDevice(path: .init(device_id: store.device.deviceID)).ok

        #expect(model.canRetryLostResponse)
        await model.retryLostResponse()

        #expect(store.pendingCommandsByItemID["item-spec_approval"]?.state == .unresolved)
        #expect(model.appliedRecord == nil)
        #expect(store.freshness == .unauthenticated)
        #expect(!model.actionsEnabled)
        #expect(await server.snapshot(itemID: "item-spec_approval") == before)
    }

    @Test func actionsDisableWhileUnreachableAndRecover() async throws {
        let server = MockServer()
        let coordinator = SyncCoordinator(
            client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        await coordinator.bootstrap()
        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")
        await model.validate()
        #expect(model.actionsEnabled)

        await server.setBeforeRespond { _ in throw MockOutage() }
        await coordinator.heartbeat()
        #expect(coordinator.store.freshness == .unreachable)
        #expect(!model.actionsEnabled)

        await server.setBeforeRespond(nil)
        await coordinator.heartbeat()
        #expect(coordinator.store.freshness == .fresh)
        #expect(model.actionsEnabled)
    }

    @Test func actionsDisableWhileSyncFailingAndRecover() async throws {
        let server = MockServer()
        let coordinator = SyncCoordinator(
            client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        await coordinator.bootstrap()
        let model = DecisionModel(store: coordinator.store, itemID: "item-spec_approval")
        await model.validate()
        #expect(model.actionsEnabled)

        await server.setBeforeRespond { op in
            if op == "getSyncRevision" { throw MockServer.ForcedStatus(500) }
        }
        await coordinator.heartbeat()
        #expect(coordinator.store.freshness == .syncFailing)
        #expect(!model.actionsEnabled)

        await server.setBeforeRespond(nil)
        await coordinator.heartbeat()
        #expect(coordinator.store.freshness == .fresh)
        #expect(model.actionsEnabled)
    }
}
