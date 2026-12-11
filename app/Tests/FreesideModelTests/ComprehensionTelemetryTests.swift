import Foundation
import FreesideAPI
import HTTPTypes
import OpenAPIRuntime
import Testing

@testable import FreesideModel

private final class StoreBox: @unchecked Sendable {
    var store: InboxStore?
}

private final class CountingCacheStore: CacheStore, @unchecked Sendable {
    private let wrapped = InMemoryCacheStore()
    private let lock = NSLock()
    private var _saveCount = 0
    private var _saveSnapshotCount = 0

    var saveCount: Int {
        lock.withLock { _saveCount }
    }

    var saveSnapshotCount: Int {
        lock.withLock { _saveSnapshotCount }
    }

    func load() -> CachedState? {
        wrapped.load()
    }

    func save(_ state: CachedState) throws {
        lock.withLock { _saveCount += 1 }
        try wrapped.save(state)
    }

    func saveSnapshot(_ state: CachedState) {
        lock.withLock { _saveSnapshotCount += 1 }
        try? wrapped.save(state)
    }

    func discard() {
        wrapped.discard()
    }
}

private struct EnqueueDuringRecordTransport: ClientTransport {
    let base: MockServerTransport
    let onRecord: @Sendable () async -> Void

    func send(
        _ request: HTTPRequest, body: HTTPBody?, baseURL: URL, operationID: String
    ) async throws -> (HTTPResponse, HTTPBody?) {
        if operationID == "recordComprehensionEvent" {
            await onRecord()
        }
        return try await base.send(
            request, body: body, baseURL: baseURL, operationID: operationID)
    }
}

private struct RecordStatusTransport: ClientTransport {
    let status: HTTPResponse.Status
    let body: HTTPBody?

    func send(
        _ request: HTTPRequest, body: HTTPBody?, baseURL: URL, operationID: String
    ) async throws -> (HTTPResponse, HTTPBody?) {
        if operationID == "recordComprehensionEvent" {
            let response = HTTPResponse(
                status: status,
                headerFields: self.body == nil ? [:] : [.contentType: "application/json"])
            return (response, self.body)
        }
        return (HTTPResponse(status: .ok), nil)
    }
}

@Suite @MainActor struct ComprehensionTelemetryTests {
    private let surfaceDigest = "sha256:" + String(repeating: "a", count: 64)

    private func storeWithRecordStatus(
        _ status: HTTPResponse.Status, body: HTTPBody? = nil
    ) -> InboxStore {
        // swift-format-ignore: NeverForceUnwrap
        let client = APIClientFactory.live(
            serverURL: URL(string: "https://freeside.invalid")!,
            transport: RecordStatusTransport(status: status, body: body))
        return InboxStore(client: client)
    }

    @Test func drainRetainsAnEventAfterATransient5xx() async {
        let store = storeWithRecordStatus(.internalServerError)
        store.enqueueComprehensionEvent(
            kind: .card_opened, itemID: "item-1", itemDecisionSurfaceDigest: surfaceDigest,
            decisionActionSurfaceDigest: nil, commandID: nil)
        await store.drainComprehensionEvents()
        #expect(store.comprehensionQueue.count == 1)
    }

    @Test func drainDropsAnEventAfterADefinitive4xx() async {
        let store = storeWithRecordStatus(
            .badRequest, body: HTTPBody(#"{"message":"unbacked event"}"#))
        store.enqueueComprehensionEvent(
            kind: .card_opened, itemID: "item-1", itemDecisionSurfaceDigest: surfaceDigest,
            decisionActionSurfaceDigest: nil, commandID: nil)
        await store.drainComprehensionEvents()
        #expect(store.comprehensionQueue.isEmpty)
    }

    @Test func enqueueIncrementsTheSequenceAndQueues() async {
        let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
        store.enqueueComprehensionEvent(
            kind: .card_opened, itemID: "item-1", itemDecisionSurfaceDigest: surfaceDigest,
            decisionActionSurfaceDigest: nil, commandID: nil)
        store.enqueueComprehensionEvent(
            kind: .not_decidable_here_shown, itemID: "item-1",
            itemDecisionSurfaceDigest: surfaceDigest, decisionActionSurfaceDigest: nil,
            commandID: nil)
        #expect(store.comprehensionQueue.count == 2)
        #expect(store.comprehensionQueue.map(\.input.sequence) == [1, 2])
        #expect(Set(store.comprehensionQueue.map(\.eventID)).count == 2)
    }

    @Test func drainClearsTheQueueOnSuccess() async {
        let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
        await store.refresh()
        let itemID = store.rows.first?.item.id ?? "item-spec_approval"
        store.enqueueComprehensionEvent(
            kind: .card_opened, itemID: itemID, itemDecisionSurfaceDigest: surfaceDigest,
            decisionActionSurfaceDigest: nil, commandID: nil)
        await store.drainComprehensionEvents()
        #expect(store.comprehensionQueue.isEmpty)
    }

    @Test func queueAndFingerprintSurviveRelaunchThroughTheCache() async {
        let cache = InMemoryCacheStore()
        let first = SyncCoordinator(
            client: APIClientFactory.mock(server: MockServer()), cache: cache)
        first.store.registeredCapabilityFingerprint = "approve,discuss"
        first.store.enqueueComprehensionEvent(
            kind: .card_opened, itemID: "item-1", itemDecisionSurfaceDigest: surfaceDigest,
            decisionActionSurfaceDigest: nil, commandID: nil)
        #expect(cache.load()?.comprehensionQueue?.isEmpty == false)

        let second = SyncCoordinator(
            client: APIClientFactory.mock(server: MockServer()), cache: cache)
        #expect(second.store.comprehensionQueue.count == 1)
        #expect(second.store.registeredCapabilityFingerprint == "approve,discuss")
    }

    @Test func repairDropsAnotherDevicesQueueAndFingerprint() async {
        let cache = InMemoryCacheStore()
        let first = SyncCoordinator(
            client: APIClientFactory.mock(server: MockServer()),
            device: DeviceIdentity(deviceID: "device-A"), cache: cache)
        first.store.registeredCapabilityFingerprint = "approve,discuss"
        first.store.enqueueComprehensionEvent(
            kind: .card_opened, itemID: "item-1", itemDecisionSurfaceDigest: surfaceDigest,
            decisionActionSurfaceDigest: nil, commandID: nil)
        #expect(cache.load()?.comprehensionQueue?.isEmpty == false)
        #expect(cache.load()?.comprehensionDeviceID == "device-A")

        let second = SyncCoordinator(
            client: APIClientFactory.mock(server: MockServer()),
            device: DeviceIdentity(deviceID: "device-B"), cache: cache)
        #expect(second.store.comprehensionQueue.isEmpty)
        #expect(second.store.registeredCapabilityFingerprint == nil)
    }

    @Test func sameDeviceRelaunchStillRestoresItsOwnState() async {
        let cache = InMemoryCacheStore()
        let device = DeviceIdentity(deviceID: "device-1")
        let first = SyncCoordinator(
            client: APIClientFactory.mock(server: MockServer()), device: device, cache: cache)
        first.store.registeredCapabilityFingerprint = "approve,discuss"
        first.store.enqueueComprehensionEvent(
            kind: .card_opened, itemID: "item-1", itemDecisionSurfaceDigest: surfaceDigest,
            decisionActionSurfaceDigest: nil, commandID: nil)

        let second = SyncCoordinator(
            client: APIClientFactory.mock(server: MockServer()), device: device, cache: cache)
        #expect(second.store.comprehensionQueue.count == 1)
        #expect(second.store.registeredCapabilityFingerprint == "approve,discuss")
    }

    @Test func epochEvictionClearsTheRegisteredFingerprint() async {
        let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
        store.registeredCapabilityFingerprint = "approve,discuss"
        store.discardSnapshots()
        #expect(store.registeredCapabilityFingerprint == nil)
    }

    @Test func drainKeepsAnEventEnqueuedWhileAnotherWasInFlight() async {
        let itemID = "item-spec_approval"
        let digest = surfaceDigest
        let box = StoreBox()
        let transport = EnqueueDuringRecordTransport(
            base: MockServerTransport(server: MockServer()),
            onRecord: {
                await MainActor.run {
                    box.store?.enqueueComprehensionEvent(
                        kind: .card_opened, itemID: itemID, itemDecisionSurfaceDigest: digest,
                        decisionActionSurfaceDigest: nil, commandID: nil)
                }
            })
        // swift-format-ignore: NeverForceUnwrap
        let client = APIClientFactory.live(
            serverURL: URL(string: "https://freeside.invalid")!, transport: transport)
        let store = InboxStore(client: client)
        box.store = store
        await store.refresh()
        store.enqueueComprehensionEvent(
            kind: .card_opened, itemID: itemID, itemDecisionSurfaceDigest: digest,
            decisionActionSurfaceDigest: nil, commandID: nil)
        #expect(store.comprehensionQueue.count == 1)

        await store.drainComprehensionEvents()
        #expect(store.comprehensionQueue.map(\.input.sequence) == [2])
    }

    @Test func capabilityRegistersAtSessionStart() async throws {
        let server = MockServer(authMode: .enforcing, pairingCodes: ["483911": .valid])
        let anon = APIClientFactory.mock(server: server)
        let grant = try await anon.pairDevice(
            body: .json(.init(pairing_code: "483911", display_name: "d"))
        ).created.body.json
        let client = APIClientFactory.mock(server: server, token: { grant.device_token })
        let coordinator = SyncCoordinator(
            client: client, device: DeviceIdentity(deviceID: "device-1"),
            cache: InMemoryCacheStore())
        await coordinator.bootstrap()
        #expect(coordinator.store.registeredCapabilityFingerprint != nil)
        let itemID = coordinator.store.rows.first?.item.id ?? "item-spec_approval"
        let surface = try await client.getActionSurface(path: .init(item_id: itemID))
        if case .ok = surface {
        } else {
            Issue.record("action surface did not derive after session-start registration")
        }
    }

    @Test func comprehensionObserverUsesSnapshotPersistForEnqueueAndDrain() async {
        let cache = CountingCacheStore()
        let coordinator = SyncCoordinator(
            client: APIClientFactory.mock(server: MockServer()), cache: cache)
        await coordinator.bootstrap()
        let itemID = coordinator.store.rows.first?.item.id ?? "item-spec_approval"
        let savesBefore = cache.saveCount
        let snapshotsBefore = cache.saveSnapshotCount

        coordinator.store.enqueueComprehensionEvent(
            kind: .card_opened, itemID: itemID, itemDecisionSurfaceDigest: surfaceDigest,
            decisionActionSurfaceDigest: nil, commandID: nil)
        #expect(cache.saveSnapshotCount == snapshotsBefore + 1)
        #expect(cache.saveCount == savesBefore)

        await coordinator.store.drainComprehensionEvents()
        #expect(coordinator.store.comprehensionQueue.isEmpty)
        #expect(cache.saveSnapshotCount == snapshotsBefore + 2)
        #expect(cache.saveCount == savesBefore)
    }
}
