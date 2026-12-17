#if os(macOS)
    import Foundation
    import Synchronization
    import Testing

    @testable import FreesideCore

    @Suite @MainActor struct ReleaseUpdateModelTests {
        private let feed = FakeFeed()
        private let operation = FakeOperation()
        private let defaults = UserDefaults(suiteName: "ReleaseUpdateModelTests-\(UUID().uuidString)")!

        private func model() -> ReleaseUpdateModel {
            ReleaseUpdateModel(
                installed: ReleaseFixtures.installed(), feed: feed, operation: operation, defaults: defaults,
                pollingInterval: .milliseconds(1))
        }

        private func labels(_ model: ReleaseUpdateModel) -> [String] {
            ReleaseUpdateSummary(model.state).controls.map(\.label)
        }

        private func until(_ condition: () -> Bool) async throws {
            let deadline = ContinuousClock.now + .seconds(20)
            while !condition() {
                try #require(ContinuousClock.now < deadline)
                try await Task.sleep(for: .milliseconds(1))
            }
        }

        private func status(
            _ phase: ReleaseOperationStatus.Phase, _ outcome: ReleaseOperationStatus.Outcome? = nil,
            forced: Bool = false, recoveryPending: Bool = false
        ) -> ReleaseOperationStatus {
            ReleaseOperationStatus(
                target: .init(channel: .stable, sequence: 8, version: "0.3.0"), phase: phase, outcome: outcome,
                recoveryPending: recoveryPending, forced: forced, blockers: [.init(kind: "execution_launch", id: "e1")])
        }

        private func offered() async -> ReleaseUpdateModel {
            let model = model()
            model.perform(.check)
            model.perform(.check)
            await model.waitUntilSettled()
            return model
        }

        private func draining() async throws -> ReleaseUpdateModel {
            let model = await offered()
            operation.onStart = .running(status(.draining))
            model.perform(.update)
            try await until { model.state.phase == .updating(status(.draining)) }
            return model
        }

        @Test func checkingNeverStartsAnUpdate() async throws {
            let model = await offered()
            #expect(model.state.phase == .offered(try ReleaseFixtures.offer()))
            #expect(labels(model) == ["Update", "Check Again"])
            #expect(operation.calls.isEmpty && feed.reads == 1)
        }

        @Test func aFailedCheckClearsTheOffer() async {
            let model = await offered()
            feed.result = .failure(ReleaseFeedError.unverifiedFeed)
            model.perform(.check)
            await model.waitUntilSettled()
            #expect(model.state.phase == .idle)
            #expect(model.state.problem == ReleaseFeedError.unverifiedFeed.errorDescription)
            #expect(labels(model) == ["Check for Updates"])
        }

        @Test func updatingRechecksAndStopsWhenTheOfferChanged() async throws {
            let model = await offered()
            feed.result = .success([ReleaseFixtures.item(sequence: "9")])
            model.perform(.update)
            await model.waitUntilSettled()
            #expect(model.state.phase == .offered(try ReleaseFixtures.offer(sequence: "9")))
            #expect(model.state.problem != nil)
            #expect(operation.calls.isEmpty)

            feed.result = .failure(ReleaseFeedError.unverifiedFeed)
            model.perform(.update)
            await model.waitUntilSettled()
            #expect(model.state.phase == .idle && operation.calls.isEmpty)
        }

        @Test func changingChannelDropsTheOfferAndIsRemembered() async {
            let model = await offered()
            #expect(model.state.channel == .stable)
            model.perform(.follow(.main))
            #expect(model.state.phase == .idle)
            model.perform(.update)
            await model.waitUntilSettled()
            #expect(operation.calls.isEmpty)
            #expect(self.model().state.channel == .main)
        }

        @Test func anUpdateRunsToItsVerifiedEnd() async throws {
            let model = try await draining()
            #expect(operation.calls == ["prepare 8", "start"])
            model.perform(.check)
            model.perform(.update)
            model.perform(.follow(.main))
            #expect(model.state.channel == .stable && operation.calls == ["prepare 8", "start"])
            operation.current = .finished(status(.finished, .ready))
            await model.waitUntilSettled()
            #expect(model.state.phase == .ended(status(.finished, .ready)))
            #expect(ReleaseUpdateSummary(model.state).word == "Updated")
        }

        @Test func aFailedDownloadKeepsTheOfferAndSaysWhy() async throws {
            let model = await offered()
            operation.prepareError = ReleaseArchiveError.wrongSignature
            model.perform(.update)
            await model.waitUntilSettled()
            #expect(model.state.phase == .offered(try ReleaseFixtures.offer()))
            #expect(model.state.problem == ReleaseArchiveError.wrongSignature.errorDescription)
            #expect(operation.calls == ["prepare 8"])
        }

        @Test func cancelingADownloadStartsNothing() async throws {
            let model = await offered()
            operation.holdsPreparation = true
            model.perform(.update)
            try await until { operation.calls == ["prepare 8"] }
            #expect(labels(model) == ["Cancel Update"])
            model.perform(.cancel)
            await model.waitUntilSettled()
            #expect(model.state.phase == .offered(try ReleaseFixtures.offer()))
            #expect(model.state.problem == nil && !model.state.isCanceling && operation.calls == ["prepare 8"])
        }

        @Test func forceIsSentOnlyAfterItsConfirmation() async throws {
            let model = try await draining()
            model.perform(.confirmForce)
            model.perform(.askToForce)
            #expect(labels(model) == ["Keep Waiting", "Cancel Work and Update"])
            model.perform(.keepWaiting)
            #expect(labels(model) == ["Update Now…", "Cancel Update"])
            #expect(!operation.calls.contains("force"))

            model.perform(.askToForce)
            model.perform(.confirmForce)
            #expect(operation.calls.filter { $0 == "force" }.count == 1)
            operation.current = .running(status(.draining, forced: true))
            try await until { !model.state.canForce }
            #expect(labels(model) == ["Cancel Update"])
            operation.current = .finished(status(.finished, .ready))
            await model.waitUntilSettled()
        }

        @Test func aForceConfirmationEndsWithTheDrain() async throws {
            let model = try await draining()
            model.perform(.askToForce)
            operation.current = .running(status(.replacing))
            try await until { !model.state.isConfirmingForce }
            model.perform(.confirmForce)
            model.perform(.cancel)
            #expect(!operation.calls.contains("force") && !operation.calls.contains("cancel"))
            operation.current = .finished(status(.finished, .ready))
            await model.waitUntilSettled()
        }

        @Test func cancelingADrainAsksTheHelperOnce() async throws {
            let model = try await draining()
            model.perform(.cancel)
            model.perform(.cancel)
            #expect(operation.calls.filter { $0 == "cancel" }.count == 1)
            #expect(labels(model).isEmpty)
            operation.current = .finished(status(.finished, .canceled))
            await model.waitUntilSettled()
            #expect(labels(model) == ["Check for Updates"] && !model.state.isCanceling)
        }

        @Test func aRelaunchedAppFollowsTheUpdateThatStartedIt() async throws {
            operation.current = .running(status(.restarting))
            let model = model()
            #expect(model.state.phase == .updating(status(.restarting)))
            operation.current = .finished(status(.finished, .stillChecking))
            await model.waitUntilSettled()
            #expect(labels(model) == ["Finish Checking", "Check for Updates"])
        }

        @Test(arguments: [true, false])
        func anUnresolvedUpdateOffersOnlyRecovery(interrupted: Bool) async {
            let pending = status(
                interrupted ? .replacing : .finished, interrupted ? nil : .failed, recoveryPending: true)
            operation.current = interrupted ? .interrupted(pending) : .finished(pending)
            let model = model()
            #expect(labels(model) == ["Finish Checking"])
            model.perform(.check)
            await model.waitUntilSettled()
            #expect(feed.reads == 0)

            operation.onStart = .finished(status(.finished, .undone))
            model.perform(.finishChecking)
            await model.waitUntilSettled()
            #expect(operation.calls == ["resume"])
            #expect(model.state.phase == .ended(status(.finished, .undone)))
            #expect(labels(model) == ["Check for Updates"])
        }

        @Test func anUndoThatDiscardedDataSaysSo() {
            var undone = status(.finished, .undone)
            undone.message = "Changes made after 09:54 were discarded."
            operation.current = .finished(undone)
            let summary = ReleaseUpdateSummary(model().state)
            #expect(summary.lines == [undone.message])
            #expect(summary.tone == .attention)
            #expect(summary.controls.map(\.label) == ["Check for Updates"])
        }

        @Test func aLeftDrainKeepsItsRemedyThroughChecksAndFailedUpdates() async throws {
            operation.current = .finished(status(.finished, .canceled))
            operation.leavesDrain = true
            let model = model()
            #expect(labels(model) == ["Finish Checking", "Check for Updates"])
            model.perform(.check)
            await model.waitUntilSettled()
            #expect(labels(model) == ["Update", "Finish Checking"])

            operation.current = .none
            operation.prepareError = ReleaseArchiveError.wrongSignature
            model.perform(.update)
            await model.waitUntilSettled()
            #expect(labels(model) == ["Update", "Finish Checking"])
            feed.result = .success([ReleaseFixtures.item(sequence: "7")])
            model.perform(.check)
            await model.waitUntilSettled()
            #expect(labels(model) == ["Check Again", "Finish Checking"])
            #expect(labels(self.model()) == ["Check for Updates", "Finish Checking"])

            operation.onStart = .finished(status(.finished, .undone))
            operation.leavesDrain = false
            model.perform(.finishChecking)
            await model.waitUntilSettled()
            #expect(labels(model) == ["Check for Updates"])
        }

        @Test func theMenuListsBlockersAndReachesEachControlByKeyboard() async throws {
            let model = try await draining()
            let summary = ReleaseUpdateSummary(model.state)
            #expect(summary.lines == ["Waiting for:", "• Agent run e1"])
            let panel = DaemonMenuPanel(
                state: .stopped, actionError: nil, needsYou: nil, release: summary,
                actions: .init(
                    openApp: {}, showNeedsYou: {}, showSystemHealth: {}, openStopItem: { _ in }, pairDevice: {},
                    start: {}, stop: {}, openApprovalSettings: {}, quit: {}))
            #expect(
                panel.keyboardOrder == [.openApp, .control, .release(.askToForce), .release(.cancel), .quit])
            operation.current = .finished(status(.finished, .ready))
            await model.waitUntilSettled()
        }
    }

    @MainActor
    private final class FakeFeed: ReleaseFeedReading {
        var result: Result<[ReleaseFeedItem], any Error> = .success([ReleaseFixtures.item()])
        var reads = 0

        func readFeed() async throws -> [ReleaseFeedItem] {
            reads += 1
            return try result.get()
        }
    }

    private final class FakeOperation: ReleaseOperating {
        private struct Script {
            var current = ReleaseOperationState.none
            var onStart = ReleaseOperationState.none
            var hasUnliftedDrain = false
            var prepareError: (any Error)?
            var holdsPreparation = false
            var calls: [String] = []
        }

        private let script = Mutex(Script())

        var current: ReleaseOperationState {
            get { script.withLock { $0.current } }
            set { script.withLock { $0.current = newValue } }
        }
        var onStart: ReleaseOperationState {
            get { script.withLock { $0.onStart } }
            set { script.withLock { $0.onStart = newValue } }
        }
        var leavesDrain: Bool {
            get { script.withLock { $0.hasUnliftedDrain } }
            set { script.withLock { $0.hasUnliftedDrain = newValue } }
        }
        var prepareError: (any Error)? {
            get { script.withLock { $0.prepareError } }
            set { script.withLock { $0.prepareError = newValue } }
        }
        var holdsPreparation: Bool {
            get { script.withLock { $0.holdsPreparation } }
            set { script.withLock { $0.holdsPreparation = newValue } }
        }
        var calls: [String] { script.withLock { $0.calls } }

        func state() -> ReleaseOperationState { current }
        func hasUnliftedDrain() -> Bool { leavesDrain }

        func prepare(
            _ offer: ReleaseOffer, for installed: InstalledRelease,
            progress: @escaping @Sendable (ReleasePreparation) -> Void
        ) async throws {
            script.withLock { $0.calls.append("prepare \(offer.sequence)") }
            if let prepareError { throw prepareError }
            while holdsPreparation { try await Task.sleep(for: .milliseconds(1)) }
        }

        func start() async throws { record("start", becoming: onStart) }
        func resume() async throws { record("resume", becoming: onStart) }
        func requestCancel() throws { record("cancel") }
        func requestForce() throws { record("force") }

        private func record(_ call: String, becoming state: ReleaseOperationState? = nil) {
            script.withLock {
                $0.calls.append(call)
                if let state { $0.current = state }
            }
        }
    }
#endif
