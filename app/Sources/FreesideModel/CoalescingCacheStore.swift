import Dispatch
import Foundation

public final class CoalescingCacheStore: CacheStore, @unchecked Sendable {
    private final class Registry: @unchecked Sendable {
        private let lock = NSLock()
        private var stores: [URL: CoalescingCacheStore] = [:]

        func store(for directory: URL) -> CoalescingCacheStore {
            let key = directory.appendingPathComponent("cache.json").standardizedFileURL
            return lock.withLock {
                if let existing = stores[key] { return existing }
                let created = CoalescingCacheStore(wrapping: DiskCacheStore(directory: directory))
                stores[key] = created
                return created
            }
        }
    }

    private static let registry = Registry()

    private let wrapped: any CacheStore
    private let queue = DispatchQueue(label: "ai.freeside.cache-writer", qos: .utility)
    private let stateLock = NSLock()
    private let onDurableQueued: (@Sendable () -> Void)?

    private var nextSequence: UInt64 = 0
    private var writtenSequence: UInt64 = 0
    private var pending: (sequence: UInt64, state: CachedState)?
    private var drainScheduled = false
    private var pendingDurable = 0

    package init(wrapping: any CacheStore, onDurableQueued: (@Sendable () -> Void)? = nil) {
        self.wrapped = wrapping
        self.onDurableQueued = onDurableQueued
    }

    public static func disk(directory: URL) -> CoalescingCacheStore {
        registry.store(for: directory)
    }

    public func load() -> CachedState? {
        FreesideSignposts.cache.interval("cache.load") {
            queue.sync {
                wrapped.load()
            }
        }
    }

    public func saveSnapshot(_ state: CachedState) {
        let shouldSchedule: Bool = stateLock.withLock {
            nextSequence += 1
            pending = (nextSequence, state)
            guard pendingDurable == 0, !drainScheduled else { return false }
            drainScheduled = true
            return true
        }
        if shouldSchedule {
            queue.async { [self] in
                drainPendingSnapshots()
            }
        }
    }

    public func save(_ state: CachedState) throws {
        let sequence: UInt64 = stateLock.withLock {
            nextSequence += 1
            pendingDurable += 1
            return nextSequence
        }
        onDurableQueued?()
        try queue.sync {
            var succeeded = false
            defer {
                finishDurableOperation(sequence: sequence, succeeded: succeeded)
            }
            try wrapped.save(state)
            succeeded = true
        }
    }

    public func discard() {
        let sequence: UInt64 = stateLock.withLock {
            nextSequence += 1
            pendingDurable += 1
            return nextSequence
        }
        onDurableQueued?()
        queue.sync {
            defer {
                finishDurableOperation(sequence: sequence, succeeded: true)
            }
            wrapped.discard()
        }
    }

    package func waitForPendingWrites() async {
        await withCheckedContinuation { continuation in
            queue.async { continuation.resume() }
        }
    }

    private func finishDurableOperation(sequence: UInt64, succeeded: Bool) {
        let shouldSchedule: Bool = stateLock.withLock {
            if succeeded, sequence > writtenSequence {
                writtenSequence = sequence
            }
            if let candidate = pending, candidate.sequence <= writtenSequence {
                pending = nil
            }
            pendingDurable -= 1
            guard pendingDurable == 0, pending != nil, !drainScheduled else { return false }
            drainScheduled = true
            return true
        }
        if shouldSchedule {
            queue.async { [self] in
                drainPendingSnapshots()
            }
        }
    }

    private func drainPendingSnapshots() {
        while true {
            let next: (sequence: UInt64, state: CachedState)? = stateLock.withLock {
                if pendingDurable > 0 {
                    drainScheduled = false
                    return nil
                }
                guard let candidate = pending else {
                    drainScheduled = false
                    return nil
                }
                pending = nil
                guard candidate.sequence > writtenSequence else {
                    drainScheduled = false
                    return nil
                }
                return candidate
            }
            guard let (sequence, state) = next else { return }
            let saved = FreesideSignposts.cache.interval("cache.write") {
                (try? wrapped.save(state)) != nil
            }
            if saved {
                stateLock.withLock {
                    if sequence > writtenSequence {
                        writtenSequence = sequence
                    }
                }
            }
        }
    }
}
