#if os(macOS)
    import Foundation
    import Observation

    public enum ReleaseUpdateAction: Hashable, Sendable {
        case check
        case update
        case cancel
        case askToForce
        case keepWaiting
        case confirmForce
        case finishChecking
        case follow(ReleaseChannel)
    }

    public struct ReleaseUpdateState: Equatable, Sendable {
        public enum Phase: Equatable, Sendable {
            case idle
            case checking
            case upToDate
            case offered(ReleaseOffer)
            case preparing(ReleaseOffer, ReleasePreparation)
            case updating(ReleaseOperationStatus?)
            case interrupted(ReleaseOperationStatus?)
            case ended(ReleaseOperationStatus)
        }

        public let installed: InstalledRelease
        public var channel: ReleaseChannel
        public var phase: Phase
        public var problem: String?
        public var isConfirmingForce: Bool
        public var isCanceling: Bool
        public var hasUnliftedDrain: Bool

        public init(
            installed: InstalledRelease, channel: ReleaseChannel, phase: Phase = .idle, problem: String? = nil,
            isConfirmingForce: Bool = false, isCanceling: Bool = false, hasUnliftedDrain: Bool = false
        ) {
            self.installed = installed
            self.channel = channel
            self.phase = phase
            self.problem = problem
            self.isConfirmingForce = isConfirmingForce
            self.isCanceling = isCanceling
            self.hasUnliftedDrain = hasUnliftedDrain
        }

        public var isBusy: Bool {
            switch phase {
            case .checking, .preparing, .updating: true
            case .idle, .upToDate, .offered, .interrupted, .ended: false
            }
        }

        public var canCancel: Bool {
            guard !isCanceling else { return false }
            switch phase {
            case .preparing: return true
            case .updating(let status?):
                switch status.phase {
                case .verifying, .checkingDatabase, .draining, .drained: return true
                case .starting, .recovering, .checkpointing, .replacing, .restarting, .restoring, .finished:
                    return false
                }
            case .idle, .checking, .upToDate, .offered, .updating, .interrupted, .ended: return false
            }
        }

        public var canForce: Bool {
            guard case .updating(let status?) = phase, !isCanceling else { return false }
            return status.phase == .draining && !status.forced
        }
    }

    @MainActor
    @Observable
    public final class ReleaseUpdateModel {
        public static let channelKey = "FreesideReleaseChannelChoice"

        public private(set) var state: ReleaseUpdateState

        private let feed: any ReleaseFeedReading
        private let operation: any ReleaseOperating
        private let defaults: UserDefaults
        private let pollingInterval: Duration
        private var work: Task<Void, Never>?
        private var hasBegun = false

        public init(
            installed: InstalledRelease, feed: any ReleaseFeedReading, operation: any ReleaseOperating,
            defaults: UserDefaults = .standard, pollingInterval: Duration = .seconds(1)
        ) {
            self.feed = feed
            self.operation = operation
            self.defaults = defaults
            self.pollingInterval = pollingInterval
            state = ReleaseUpdateState(
                installed: installed,
                channel: defaults.string(forKey: Self.channelKey).flatMap(ReleaseChannel.init(rawValue:)) ?? .stable)
            adoptOperation()
        }

        isolated deinit {
            work?.cancel()
        }

        public func perform(_ action: ReleaseUpdateAction) {
            switch action {
            case .check: begin { await $0.check() }
            case .update: begin { await $0.update() }
            case .finishChecking: begin { await $0.finishChecking() }
            case .cancel: cancel()
            case .askToForce: state.isConfirmingForce = state.canForce
            case .keepWaiting: state.isConfirmingForce = false
            case .confirmForce: confirmForce()
            case .follow(let channel): follow(channel)
            }
        }

        public func waitUntilSettled() async {
            while let work {
                await work.value
                if self.work == work { self.work = nil }
            }
        }

        private func begin(_ body: @escaping (ReleaseUpdateModel) async -> Void) {
            guard !state.isBusy, !hasBegun else { return }
            hasBegun = true
            run { model in
                await body(model)
                model.hasBegun = false
            }
        }

        private func run(_ body: @escaping (ReleaseUpdateModel) async -> Void) {
            work = Task { [weak self] in
                guard let self else { return }
                await body(self)
            }
        }

        private func follow(_ channel: ReleaseChannel) {
            guard !state.isBusy, channel != state.channel else { return }
            state.channel = channel
            defaults.set(channel.rawValue, forKey: Self.channelKey)
            state.problem = nil
            switch state.phase {
            case .offered, .upToDate: state.phase = .idle
            case .idle, .checking, .preparing, .updating, .interrupted, .ended: break
            }
        }

        private func check() async {
            guard blocksOnRecovery() == false else { return }
            _ = await readOffer()
        }

        private func readOffer() async -> ReleaseOffer? {
            state.problem = nil
            state.phase = .checking
            do {
                let entries = try await feed.readFeed()
                let offer = try ReleaseOffer.newer(than: state.installed, on: state.channel, in: entries)
                state.phase = offer.map(ReleaseUpdateState.Phase.offered) ?? .upToDate
                return offer
            } catch {
                state.phase = .idle
                state.problem = error.localizedDescription
                return nil
            }
        }

        private func update() async {
            guard case .offered(let chosen) = state.phase, blocksOnRecovery() == false else { return }
            guard let current = await readOffer() else { return }
            guard current == chosen else {
                state.problem = "The offered release changed since you last checked. Review it, then choose Update."
                return
            }
            state.phase = .preparing(chosen, .downloading(0))
            do {
                try await operation.prepare(chosen, for: state.installed) { [weak self] step in
                    Task { @MainActor in self?.advance(chosen, to: step) }
                }
                try Task.checkCancellation()
                state.phase = .updating(nil)
                try await operation.start()
            } catch {
                let canceled = state.isCanceling
                state.isCanceling = false
                adoptOperation()
                if !state.isBusy {
                    if !operation.state().needsRecovery { state.phase = .offered(chosen) }
                    state.problem = canceled ? nil : error.localizedDescription
                }
                return
            }
            await followOperation()
        }

        private func advance(_ offer: ReleaseOffer, to step: ReleasePreparation) {
            guard case .preparing(offer, let current) = state.phase else { return }
            if case (.downloading(let before), .downloading(let now)) = (current, step), now < before { return }
            if case (.verifying, .downloading) = (current, step) { return }
            state.phase = .preparing(offer, step)
        }

        private func finishChecking() async {
            state.problem = nil
            state.phase = .updating(nil)
            do {
                try await operation.resume()
            } catch {
                adoptOperation()
                state.problem = error.localizedDescription
                return
            }
            await followOperation()
        }

        private func blocksOnRecovery() -> Bool {
            let current = operation.state()
            switch current {
            case .none: return false
            case .finished where !current.needsRecovery: return false
            case .running, .interrupted, .finished:
                adoptOperation()
                return true
            }
        }

        private func adoptOperation() {
            state.hasUnliftedDrain = operation.hasUnliftedDrain()
            switch operation.state() {
            case .none:
                state.phase = .idle
            case .running(let status):
                state.phase = .updating(status)
                run { await $0.followOperation() }
            case .interrupted(let status):
                state.phase = .interrupted(status)
            case .finished(let status):
                state.phase = .ended(status)
            }
        }

        private func followOperation() async {
            while !Task.isCancelled {
                switch operation.state() {
                case .running(let status):
                    state.phase = .updating(status)
                    if !state.canForce { state.isConfirmingForce = false }
                case .none, .interrupted, .finished:
                    state.isCanceling = false
                    state.isConfirmingForce = false
                    adoptOperation()
                    return
                }
                try? await Task.sleep(for: pollingInterval)
            }
        }

        private func cancel() {
            guard state.canCancel else { return }
            state.isCanceling = true
            state.isConfirmingForce = false
            if case .preparing = state.phase {
                work?.cancel()
                return
            }
            request(operation.requestCancel)
        }

        private func confirmForce() {
            guard state.isConfirmingForce, state.canForce else { return }
            state.isConfirmingForce = false
            request(operation.requestForce)
        }

        private func request(_ body: () throws -> Void) {
            do {
                try body()
            } catch {
                state.isCanceling = false
                state.problem = error.localizedDescription
            }
        }
    }
#endif
