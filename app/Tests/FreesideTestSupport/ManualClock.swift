import Foundation

public final class ManualClock: Clock, @unchecked Sendable {
    public struct Instant: InstantProtocol {
        public let offset: Duration

        public init(offset: Duration) {
            self.offset = offset
        }

        public func advanced(by duration: Duration) -> Instant {
            Instant(offset: offset + duration)
        }

        public func duration(to other: Instant) -> Duration {
            other.offset - offset
        }

        public static func < (lhs: Instant, rhs: Instant) -> Bool {
            lhs.offset < rhs.offset
        }
    }

    private struct Sleeper {
        let id: UUID
        let deadline: Instant
        let continuation: CheckedContinuation<Void, any Error>
    }

    private let lock = NSLock()
    private var current = Instant(offset: .zero)
    private var pending: [Sleeper] = []
    private var requested: [Instant] = []
    private var requestWaiters: [(count: Int, continuation: CheckedContinuation<Void, Never>)] = []

    public init() {}

    public var now: Instant { lock.withLock { current } }

    public var minimumResolution: Duration { .zero }

    public func sleep(until deadline: Instant, tolerance: Duration? = nil) async throws {
        let id = UUID()
        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, any Error>) in
                let (outcome, arrived): (Result<Void, any Error>?, [CheckedContinuation<Void, Never>]) =
                    lock.withLock {
                        requested.append(deadline)
                        let arrived = takeArrivedRequestWaiters()
                        if Task.isCancelled { return (.failure(CancellationError()), arrived) }
                        if deadline <= current { return (.success(()), arrived) }
                        pending.append(Sleeper(id: id, deadline: deadline, continuation: continuation))
                        return (nil, arrived)
                    }
                for waiter in arrived { waiter.resume() }
                if let outcome { continuation.resume(with: outcome) }
            }
        } onCancel: {
            let cancelled = lock.withLock { () -> Sleeper? in
                guard let index = pending.firstIndex(where: { $0.id == id }) else { return nil }
                return pending.remove(at: index)
            }
            cancelled?.continuation.resume(throwing: CancellationError())
        }
    }

    public func sleepRequest(_ number: Int) async -> Instant {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            let ready = lock.withLock {
                if requested.count >= number { return true }
                requestWaiters.append((number, continuation))
                return false
            }
            if ready { continuation.resume() }
        }
        return lock.withLock { requested[number - 1] }
    }

    public func advance(by duration: Duration) {
        precondition(duration >= .zero, "a clock never moves backward")
        let due = lock.withLock {
            current = current.advanced(by: duration)
            let now = current
            let due = pending.filter { $0.deadline <= now }
            pending.removeAll { $0.deadline <= now }
            return due
        }
        for sleeper in due { sleeper.continuation.resume() }
    }

    public func advance(to instant: Instant) {
        advance(by: now.duration(to: instant))
    }

    private func takeArrivedRequestWaiters() -> [CheckedContinuation<Void, Never>] {
        let count = requested.count
        let arrived = requestWaiters.filter { $0.count <= count }.map(\.continuation)
        requestWaiters.removeAll { $0.count <= count }
        return arrived
    }
}
