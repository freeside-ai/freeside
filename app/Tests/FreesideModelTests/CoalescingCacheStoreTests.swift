import Dispatch
import Foundation
import FreesideTestSupport
import Testing

@testable import FreesideModel

private final class BlockingCacheStore: CacheStore, @unchecked Sendable {
    struct SaveFailure: Error {}

    private let lock = NSLock()
    private var current: CachedState?
    private var _savedRevisions: [Int64] = []
    private var _savedOnMainThread: [Bool] = []
    private var _discardCount = 0
    private var holdNextSave = false
    private var failRevision: Int64?
    private let enteredHeldSave = AsyncStream.makeStream(of: Void.self)
    private let releaseHeldSave = DispatchSemaphore(value: 0)

    var savedRevisions: [Int64] {
        lock.withLock { _savedRevisions }
    }

    var savedOnMainThread: [Bool] {
        lock.withLock { _savedOnMainThread }
    }

    var discardCount: Int {
        lock.withLock { _discardCount }
    }

    func holdFirstSave() {
        lock.withLock { holdNextSave = true }
    }

    func failWrites(forRevision revision: Int64?) {
        lock.withLock { failRevision = revision }
    }

    func heldSaveEntered() async {
        await firstSignal(enteredHeldSave.stream)
    }

    func releaseHeldWrite() {
        releaseHeldSave.signal()
    }

    func load() -> CachedState? {
        lock.withLock { current }
    }

    func save(_ state: CachedState) throws {
        let shouldHold: Bool = lock.withLock {
            let value = holdNextSave
            holdNextSave = false
            return value
        }
        if shouldHold {
            enteredHeldSave.continuation.yield()
            releaseHeldSave.wait()
        }
        let revision = state.cursors?.highestObservedServerRevision ?? -1
        let shouldFail = lock.withLock { failRevision == revision }
        if shouldFail { throw SaveFailure() }
        let onMain = Thread.isMainThread
        lock.withLock {
            current = state
            _savedRevisions.append(revision)
            _savedOnMainThread.append(onMain)
        }
    }

    func discard() {
        lock.withLock {
            current = nil
            _discardCount += 1
        }
    }
}

private struct CallOffTheCooperativePool: Sendable {
    private let outcome: AsyncStream<(any Error)?>

    init(_ body: @escaping @Sendable () throws -> Void) {
        let (outcome, continuation) = AsyncStream.makeStream(of: (any Error)?.self)
        self.outcome = outcome
        DispatchQueue.global().async {
            do {
                try body()
                continuation.yield(nil)
            } catch {
                continuation.yield(error)
            }
            continuation.finish()
        }
    }

    func thrownError() async -> (any Error)? {
        for await thrown in outcome {
            return thrown
        }
        return nil
    }
}

private func firstSignal(_ signals: AsyncStream<Void>) async {
    for await _ in signals {
        return
    }
}

private func snapshotState(revision: Int64) -> CachedState {
    CachedState(
        cursors: SyncCursors(
            syncEpoch: "epoch-1",
            lastFullSnapshotRevision: revision,
            highestObservedServerRevision: revision
        ),
        attentionItems: []
    )
}

@Suite struct CoalescingCacheStoreTests {
    @Test @MainActor func coalescesQueuedSnapshotsOffMainActor() async {
        let backing = BlockingCacheStore()
        backing.holdFirstSave()
        let store = CoalescingCacheStore(wrapping: backing)

        store.saveSnapshot(snapshotState(revision: 1))
        await backing.heldSaveEntered()

        for revision in Int64(2)...Int64(5) {
            store.saveSnapshot(snapshotState(revision: revision))
        }

        backing.releaseHeldWrite()
        await store.waitForPendingWrites()

        #expect(backing.savedRevisions == [1, 5])
        #expect(backing.savedOnMainThread == [false, false])
        #expect(store.load()?.cursors?.highestObservedServerRevision == 5)
    }

    @Test func durableSaveSkipsOlderQueuedSnapshot() async {
        let backing = BlockingCacheStore()
        backing.holdFirstSave()
        let durableQueued = AsyncStream.makeStream(of: Void.self)
        let store = CoalescingCacheStore(
            wrapping: backing, onDurableQueued: { durableQueued.continuation.yield() })

        store.saveSnapshot(snapshotState(revision: 1))
        await backing.heldSaveEntered()
        store.saveSnapshot(snapshotState(revision: 2))

        let durable = CallOffTheCooperativePool { try store.save(snapshotState(revision: 99)) }
        await firstSignal(durableQueued.stream)
        backing.releaseHeldWrite()

        #expect(await durable.thrownError() == nil)
        await store.waitForPendingWrites()

        #expect(backing.savedRevisions == [1, 99])
        #expect(store.load()?.cursors?.highestObservedServerRevision == 99)
    }

    @Test func failedDurableSaveLeavesOlderQueuedSnapshotEligible() async {
        let backing = BlockingCacheStore()
        backing.holdFirstSave()
        backing.failWrites(forRevision: 99)
        let durableQueued = AsyncStream.makeStream(of: Void.self)
        let store = CoalescingCacheStore(
            wrapping: backing, onDurableQueued: { durableQueued.continuation.yield() })

        store.saveSnapshot(snapshotState(revision: 1))
        await backing.heldSaveEntered()
        store.saveSnapshot(snapshotState(revision: 2))

        let durable = CallOffTheCooperativePool { try store.save(snapshotState(revision: 99)) }
        await firstSignal(durableQueued.stream)
        backing.releaseHeldWrite()

        #expect(await durable.thrownError() is BlockingCacheStore.SaveFailure)
        await store.waitForPendingWrites()

        #expect(backing.savedRevisions == [1, 2])
        #expect(store.load()?.cursors?.highestObservedServerRevision == 2)
    }

    @Test func discardSkipsOlderQueuedSnapshot() async {
        let backing = BlockingCacheStore()
        backing.holdFirstSave()
        let durableQueued = AsyncStream.makeStream(of: Void.self)
        let store = CoalescingCacheStore(
            wrapping: backing, onDurableQueued: { durableQueued.continuation.yield() })

        store.saveSnapshot(snapshotState(revision: 1))
        await backing.heldSaveEntered()
        store.saveSnapshot(snapshotState(revision: 2))

        let discard = CallOffTheCooperativePool { store.discard() }
        await firstSignal(durableQueued.stream)
        backing.releaseHeldWrite()

        #expect(await discard.thrownError() == nil)
        await store.waitForPendingWrites()

        #expect(backing.savedRevisions == [1])
        #expect(backing.discardCount == 1)
        #expect(store.load() == nil)
    }

    @Test func diskFactorySharesOneWriterPerCacheDirectory() {
        let root = FileManager.default.temporaryDirectory
            .appendingPathComponent("freeside-coalesce-tests-\(UUID().uuidString)")
        let first = CoalescingCacheStore.disk(directory: root)
        let equivalent = CoalescingCacheStore.disk(
            directory: root.appendingPathComponent("nested").appendingPathComponent(".."))
        let other = CoalescingCacheStore.disk(
            directory: root.appendingPathComponent("sibling"))

        #expect(first === equivalent)
        #expect(first !== other)
    }

    @Test @MainActor func liveSessionsForTheSameServerShareOneWriter() throws {
        let root = FileManager.default.temporaryDirectory
            .appendingPathComponent("freeside-live-session-writer-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        let serverURL = try #require(URL(string: "http://127.0.0.1:7331"))
        let credential = try #require(
            DeviceCredential(
                deviceID: "device-1",
                token: testDeviceToken(for: "device-1"),
                ntfySubscription: .mock))

        let first = AppSession.live(
            serverURL: serverURL,
            cacheRoot: root,
            credentialStore: { _ in InMemoryCredentialStore(credential: credential) },
            persistServerURL: { _ in })
        let second = AppSession.live(
            serverURL: serverURL,
            cacheRoot: root,
            credentialStore: { _ in InMemoryCredentialStore(credential: credential) },
            persistServerURL: { _ in })

        guard case .ready(let firstCoordinator) = first.phase,
            case .ready(let secondCoordinator) = second.phase
        else {
            Issue.record("expected both live sessions to be ready")
            return
        }
        let firstWriter = try #require(firstCoordinator.cache as? CoalescingCacheStore)
        let secondWriter = try #require(secondCoordinator.cache as? CoalescingCacheStore)
        #expect(firstWriter === secondWriter)
    }
}
