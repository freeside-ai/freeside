import Foundation
import FreesideAPI
import FreesideTestSupport
import Testing

@testable import FreesideCore
@testable import FreesideModel

@Suite @MainActor struct TaskReviewLoadingTests {
    private func server() -> MockServer {
        let timelines = RunFixtures.defaultTimelines().map { timeline in
            var timeline = timeline
            var round = RunFixtures.reviewRound(.completed, availability: .available)
            round.invocation_id = "review-\(timeline.run_id)"
            if timeline.run_id == "run-freeside-656" {
                round = RunFixtures.reviewRound(.completed, round: 2, findings: true, availability: .available)
                round.invocation_id = "review-superseded"
            }
            timeline.review = .init(value1: .init(rounds: [round]))
            return timeline
        }
        return MockServer(timelines: timelines)
    }

    private func loadTask(_ coordinator: SyncCoordinator, id: String = TaskFixtures.retryTaskID) async {
        await coordinator.bootstrap()
        await coordinator.refreshTaskTimeline(for: id)
    }

    @Test func publishedTaskLoadsReviewAndAuthenticatedOutputWithoutOpeningRun() async throws {
        let server = server()
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        let run = try #require(RunFixtures.defaultRuns().first { $0.run.id == RunFixtures.completedRunID })
        await loadTask(coordinator, id: run.run.task_id)
        let fullRevision = coordinator.cursors?.lastFullSnapshotRevision
        await coordinator.refreshTaskReviews(for: run.run.task_id)
        let round = try #require(coordinator.timelinesByRunID[run.run.id]?.review?.value1.rounds.first)
        #expect(round.outcome?.value1 == .clean)
        let evidence = try await coordinator.reviewEvidence(for: run.run.id, round: round)
        #expect(evidence.run_id == run.run.id)
        #expect(evidence.invocation_id == round.invocation_id)
        #expect(evidence.source_head_sha == round.head_sha)
        #expect(!evidence.publish_eligible)
        #expect(coordinator.cursors?.lastFullSnapshotRevision == fullRevision)
        var wrong = round
        wrong.head_sha = String(repeating: "d", count: 40)
        var wrongInvocation = round
        wrongInvocation.invocation_id = "another-review"
        var wrongSource = round
        wrongSource.source = .init(kind: "github")
        for selected in [wrong, wrongInvocation, wrongSource] {
            await #expect(throws: SyncCoordinator.ReviewEvidenceReadError.self) {
                try await coordinator.reviewEvidence(for: run.run.id, round: selected)
            }
        }
    }

    @Test func twoRunsKeepDistinctReviewsAndUnchangedReadsAreDeduplicated() async throws {
        let server = server()
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        let calls = Counter()
        await loadTask(coordinator)
        await server.setBeforeRespond { operation in
            if operation == "getRunTimeline" { await calls.increment() }
        }
        let key = try #require(coordinator.taskReviewRequestKey(for: TaskFixtures.retryTaskID))
        #expect(Set(key.runIDs) == [RunFixtures.activeRunID, "run-freeside-656"])
        await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID)
        await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID)
        #expect(await calls.count == 2)
        #expect(coordinator.timelinesByRunID.count == 2)
        let newest = try #require(coordinator.timelinesByRunID[RunFixtures.activeRunID]?.review?.value1.rounds.first)
        let older = try #require(coordinator.timelinesByRunID["run-freeside-656"]?.review?.value1.rounds.first)
        #expect(newest.head_sha != older.head_sha)
        #expect(newest.outcome?.value1 == .clean)
        #expect(older.outcome?.value1 == .findings)
        #expect(
            try await coordinator.reviewEvidence(for: "run-freeside-656", round: older).invocation_id
                == older.invocation_id)
        await #expect(throws: SyncCoordinator.ReviewEvidenceReadError.self) {
            try await coordinator.reviewEvidence(for: RunFixtures.activeRunID, round: older)
        }
        await coordinator.bootstrap()
        await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID)
        #expect(await calls.count == 2)
        await server.advanceRun(id: RunFixtures.activeRunID)
        await server.advanceRun(id: "run-freeside-656")
        await coordinator.bootstrap()
        await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID)
        #expect(await calls.count == 4)
        await server.rotateEpoch()
        await coordinator.bootstrap()
        await coordinator.refreshTaskTimeline(for: TaskFixtures.retryTaskID)
        await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID)
        #expect(await calls.count == 6)
    }

    @Test func bootstrapChangingOnlyOneRunDigestRefetchesOnlyThatRun() async throws {
        let server = server()
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        let calls = Counter()
        await loadTask(coordinator)
        func runKey(_ runID: String) throws -> RunTimelineView.TimelineRequestKey {
            let snapshot = try #require(coordinator.runs.first { $0.run.id == runID })
            return RunTimelineView.TimelineRequestKey(
                snapshot: snapshot, cursors: coordinator.cursors,
                discardGeneration: coordinator.cacheDiscardGeneration,
                retry: coordinator.runTimelineRetries[runID])
        }
        await server.setBeforeRespond { operation in
            if operation == "getRunTimeline" { await calls.increment() }
        }
        await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID)
        #expect(await calls.count == 2)
        let activeBefore = try runKey(RunFixtures.activeRunID)
        let olderBefore = try runKey("run-freeside-656")
        let reviewBefore = try #require(coordinator.taskReviewRequestKey(for: TaskFixtures.retryTaskID))

        await server.advanceRun(id: RunFixtures.activeRunID)
        await coordinator.heartbeat()

        #expect(try runKey(RunFixtures.activeRunID) != activeBefore)
        #expect(try runKey("run-freeside-656") == olderBefore)
        #expect(try #require(coordinator.taskReviewRequestKey(for: TaskFixtures.retryTaskID)) != reviewBefore)

        await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID)
        #expect(await calls.count == 3)
    }

    @Test func legacyTaskLoadsRecordedReviewAndAuthenticatedOutputWithoutInventingRole() async throws {
        let server = server()
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        await loadTask(coordinator, id: TaskFixtures.legacyTaskID)
        let history = try #require(coordinator.taskTimelinesByTaskID[TaskFixtures.legacyTaskID])
        let run = try #require(history.sections.flatMap(\.runs).first)
        #expect(run.role == nil)
        await coordinator.refreshTaskReviews(for: history.task_id)
        let round = try #require(coordinator.timelinesByRunID[run.run_id]?.review?.value1.rounds.first)
        #expect(round.outcome?.value1 == .clean)
        let evidence = try await coordinator.reviewEvidence(for: run.run_id, round: round)
        #expect(evidence.run_id == run.run_id)
        #expect(evidence.invocation_id == round.invocation_id)
        #expect(evidence.source_head_sha == round.head_sha)
        #expect(!evidence.publish_eligible)
        #expect(coordinator.taskTimelinesByTaskID[history.task_id]?.sections.flatMap(\.runs).first?.role == nil)
    }

    @Test func aRetriedSpecificationKeepsItsAgentLine() async throws {
        var run = try #require(RunFixtures.defaultRuns().first { $0.run.id == "run-freeside-specification" })
        run.run.campaign_id = "campaign-specification"
        run.run.attempt_number = 1
        var task = try #require(TaskFixtures.defaultTasks().first { $0.task.id == run.run.task_id })
        task.task.campaign_ids = ["campaign-specification"]
        var timeline = try #require(RunFixtures.defaultTimelines().first { $0.run_id == run.run.id })
        let at = Date(timeIntervalSinceReferenceDate: 1_000)
        var retried = RunFixtures.writerAdmission(
            "inv-specification-2", role: .specifier, at: at.addingTimeInterval(60))
        retried.model = "claude-fable-5-2"
        timeline.admissions = [RunFixtures.writerAdmission("inv-specification-1", role: .specifier, at: at), retried]
        let server = MockServer(runs: [run], tasks: [task], timelines: [timeline])
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        await loadTask(coordinator, id: run.run.task_id)
        let history = try #require(coordinator.taskTimelinesByTaskID[run.run.task_id])
        let member = try #require(history.sections.flatMap(\.runs).first { $0.run_id == run.run.id })
        #expect(member.role?.value1 == .specification)
        let calls = Counter()
        await server.setBeforeRespond { operation in
            if operation == "getRunTimeline" { await calls.increment() }
        }
        await coordinator.refreshTaskReviews(for: run.run.task_id)
        #expect(await calls.count == 1)
        let current = try #require(
            TaskTimelinePresentation.currentRunSection(
                task.task, timeline: history, runTimelines: coordinator.timelinesByRunID))
        #expect(current.line == "Claude Code · claude-fable-5-2 · effort high · unattended")

        task.task.current_position = nil
        let finished = MockServer(runs: [run], tasks: [task], timelines: [timeline])
        let other = SyncCoordinator(client: APIClientFactory.mock(server: finished), cache: InMemoryCacheStore())
        await loadTask(other, id: run.run.task_id)
        await other.refreshTaskReviews(for: run.run.task_id)
        #expect(other.timelinesByRunID.isEmpty)
    }

    @Test func repeatedMembershipReadsEachRunOnceAndMissingHistoryReadsNothing() async throws {
        let server = server()
        let cache = InMemoryCacheStore()
        let client = APIClientFactory.mock(server: server)
        let coordinator = SyncCoordinator(client: client, cache: cache)
        await loadTask(coordinator)
        var saved = try #require(cache.load())
        saved.taskTimelines[0].sections.append(saved.taskTimelines[0].sections[0])
        try cache.save(saved)
        let relaunched = SyncCoordinator(client: client, cache: cache)
        let calls = Counter()
        await server.setBeforeRespond { operation in
            if operation == "getRunTimeline" { await calls.increment() }
        }
        await relaunched.refreshTaskReviews(for: "not-fetched")
        #expect(await calls.count == 0)
        await relaunched.refreshTaskReviews(for: TaskFixtures.retryTaskID)
        #expect(await calls.count == 2)
    }

    @Test(arguments: [false, true])
    func failedReadsPreserveCachedFactsAndRemainRetryable(preload: Bool) async throws {
        let server = server()
        let cache = InMemoryCacheStore()
        let client = APIClientFactory.mock(server: server)
        let coordinator = SyncCoordinator(client: client, cache: cache)
        await loadTask(coordinator)
        if preload { await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID) }
        let relaunched = SyncCoordinator(client: client, cache: cache)
        #expect(relaunched.timelinesByRunID.count == (preload ? 2 : 0))
        await server.setBeforeRespond { _ in throw InjectedFailure() }
        await relaunched.refreshTaskReviews(for: TaskFixtures.retryTaskID)
        #expect(relaunched.timelinesByRunID.count == (preload ? 2 : 0))
        #expect(relaunched.timelineLoadStates[RunFixtures.activeRunID] == .unavailable)
        #expect(
            RunReviewSection.availabilityMessage(
                hasTimeline: preload, state: .unavailable,
                answered: relaunched.answeredRunTimelineIDs.contains(RunFixtures.activeRunID),
                freshness: relaunched.store.freshness) != nil)
        await server.setBeforeRespond(nil)
        await relaunched.refreshTaskReviews(for: TaskFixtures.retryTaskID)
        #expect(relaunched.timelineLoadStates[RunFixtures.activeRunID] == .loaded)
        #expect(relaunched.timelinesByRunID.count == 2)
        await server.rotateEpoch()
        await relaunched.heartbeat()
        #expect(relaunched.timelinesByRunID.isEmpty)
        #expect(relaunched.taskTimelinesByTaskID.isEmpty)
        #expect(relaunched.answeredRunTimelineIDs.isEmpty)
        #expect(relaunched.answeredTaskTimelineIDs.isEmpty)
    }

    @Test func aVerificationPollAdoptsTheNextStepThatMovesNoRevision() async throws {
        let server = server()
        let cache = InMemoryCacheStore()
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: cache)
        let runID = RunFixtures.activeRunID
        await coordinator.refresh()
        await coordinator.refreshTimeline(for: runID)
        let revision = try #require(coordinator.timelinesByRunID[runID]).as_of_revision
        let step = Components.Schemas.CurrentVerificationStep(
            ordinal: 2, step_count: 3, argv: ["go", "test", "./..."], started_at: RunFixtures.screenshotInstant)
        await server.setCurrentVerificationStep(runID: runID, step)

        await coordinator.pollTimeline(for: runID)
        #expect(coordinator.timelinesByRunID[runID]?.current_verification_step?.value1 == step)
        #expect(coordinator.timelinesByRunID[runID]?.as_of_revision == revision)
        #expect(coordinator.timelineLoadStates[runID] == .loaded)

        await coordinator.refreshTimeline(for: runID)
        #expect(coordinator.timelinesByRunID[runID]?.current_verification_step?.value1 == step)
        let cached = try #require(cache.load()?.runTimelines.first { $0.run_id == runID })
        #expect(cached.current_verification_step == nil)

        await server.setCurrentVerificationStep(runID: runID, nil)
        await coordinator.pollTimeline(for: runID)
        #expect(coordinator.timelinesByRunID[runID]?.current_verification_step == nil)
    }

    @Test func loadedSectionsStayQuietUntilSyncFails() async throws {
        let server = server()
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        let taskID = TaskFixtures.retryTaskID
        let runID = RunFixtures.activeRunID
        await coordinator.refresh()
        await coordinator.refreshTaskTimeline(for: taskID)
        await coordinator.refreshTaskReviews(for: taskID)
        func history() -> String? {
            TaskTimelinePresentation.availabilityMessage(
                state: coordinator.taskTimelineLoadStates[taskID],
                answered: coordinator.answeredTaskTimelineIDs.contains(taskID), freshness: coordinator.store.freshness)
        }
        func review() -> String? {
            RunReviewSection.availabilityMessage(
                hasTimeline: coordinator.timelinesByRunID[runID] != nil,
                state: coordinator.timelineLoadStates[runID],
                answered: coordinator.answeredRunTimelineIDs.contains(runID), freshness: coordinator.store.freshness)
        }
        func banner() throws -> Bool {
            let updatedAt = try #require(coordinator.lastUpdatedAt)
            return FreshnessBanner.isShowing(
                freshness: coordinator.store.freshness, lastUpdatedAt: updatedAt, at: updatedAt)
        }

        await server.advanceRun(id: runID)
        await coordinator.refreshTimeline(for: runID)
        #expect(coordinator.store.freshness == .unvalidated)
        #expect(history() == nil)
        #expect(review() == nil)
        #expect(!RunReviewSection.showsRetry(state: coordinator.timelineLoadStates[runID]))
        #expect(coordinator.taskStop.unavailableReason == nil)
        #expect(coordinator.taskStop.prepare(taskID: taskID) != nil)
        #expect(try !banner())

        await server.setBeforeRespond { _ in throw InjectedFailure() }
        await coordinator.refresh()
        #expect(coordinator.store.freshness == .unreachable)
        #expect(history() == "Saved task history. Freshness unconfirmed.")
        #expect(review() == "Saved review details. Freshness unconfirmed.")
        #expect(coordinator.answeredRunTimelineIDs.contains(runID))
        await coordinator.refreshTimeline(for: runID)
        #expect(coordinator.timelineLoadStates[runID] == .unavailable)
        #expect(!coordinator.answeredRunTimelineIDs.contains(runID))
        #expect(coordinator.taskStop.unavailableReason == "Offline. Connect to the daemon before sending Stop.")
        #expect(try banner())
    }

    @MainActor private final class Notices {
        var states: [SyncCoordinator.TimelineLoadState?] = []
        var messages: [String?] = []
    }

    private static func notices(
        _ coordinator: SyncCoordinator, taskID: String, runID: String
    ) -> (history: String?, review: String?) {
        (
            TaskTimelinePresentation.availabilityMessage(
                state: coordinator.taskTimelineLoadStates[taskID],
                answered: coordinator.answeredTaskTimelineIDs.contains(taskID), freshness: coordinator.store.freshness),
            RunReviewSection.availabilityMessage(
                hasTimeline: coordinator.timelinesByRunID[runID] != nil, state: coordinator.timelineLoadStates[runID],
                answered: coordinator.answeredRunTimelineIDs.contains(runID), freshness: coordinator.store.freshness)
        )
    }

    private func sampleNotices(
        _ server: MockServer, _ coordinator: SyncCoordinator, taskID: String, runID: String
    ) async -> Notices {
        let notices = Notices()
        await server.setBeforeRespond { operation in
            guard operation == "getTaskTimeline" || operation == "getRunTimeline" else { return }
            await MainActor.run {
                let now = Self.notices(coordinator, taskID: taskID, runID: runID)
                notices.states += [coordinator.taskTimelineLoadStates[taskID], coordinator.timelineLoadStates[runID]]
                notices.messages += [now.history, now.review]
            }
        }
        return notices
    }

    @Test func aRoutineRefetchOfAnsweredHistoryShowsNoNotice() async throws {
        let server = server()
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        let taskID = TaskFixtures.retryTaskID
        let runID = RunFixtures.activeRunID
        await loadTask(coordinator)
        await coordinator.refreshTaskReviews(for: taskID)
        #expect(coordinator.answeredTaskTimelineIDs.contains(taskID))
        #expect(coordinator.answeredRunTimelineIDs.contains(runID))
        let notices = await sampleNotices(server, coordinator, taskID: taskID, runID: runID)

        await server.advanceTask(id: taskID)
        await coordinator.bootstrap()
        #expect(!coordinator.store.freshness.isFailing)
        var now = Self.notices(coordinator, taskID: taskID, runID: runID)
        #expect(now.history == nil)
        #expect(now.review == nil)
        await coordinator.refreshTaskTimeline(for: taskID)
        await coordinator.refreshTimeline(for: runID)
        now = Self.notices(coordinator, taskID: taskID, runID: runID)
        #expect(now.history == nil)
        #expect(now.review == nil)

        #expect(notices.states.contains(.loading))
        #expect(!notices.messages.isEmpty)
        #expect(notices.messages.allSatisfy { $0 == nil })

        await server.setBeforeRespond { operation in
            if operation == "getTaskTimeline" || operation == "getRunTimeline" { throw InjectedFailure() }
        }
        await server.advanceTask(id: taskID)
        await coordinator.bootstrap()
        await coordinator.refreshTaskTimeline(for: taskID)
        await coordinator.refreshTimeline(for: runID)
        now = Self.notices(coordinator, taskID: taskID, runID: runID)
        #expect(now.history?.contains("failed") == true)
        #expect(now.review?.contains("failed") == true)
    }

    @Test func historyFromDiskReadsAsSavedUntilTheDaemonAnswers() async throws {
        let server = server()
        let cache = InMemoryCacheStore()
        let client = APIClientFactory.mock(server: server)
        let taskID = TaskFixtures.retryTaskID
        let runID = RunFixtures.activeRunID
        let first = SyncCoordinator(client: client, cache: cache)
        await loadTask(first)
        await first.refreshTaskReviews(for: taskID)

        let relaunched = SyncCoordinator(client: client, cache: cache)
        #expect(relaunched.taskTimelinesByTaskID[taskID] != nil)
        #expect(relaunched.timelinesByRunID[runID] != nil)
        #expect(relaunched.answeredTaskTimelineIDs.isEmpty)
        #expect(relaunched.answeredRunTimelineIDs.isEmpty)
        let saved = Self.notices(relaunched, taskID: taskID, runID: runID)
        #expect(saved.history == "Saved task history. Freshness unconfirmed.")
        #expect(saved.review == "Saved review details. Freshness unconfirmed.")

        let notices = await sampleNotices(server, relaunched, taskID: taskID, runID: runID)
        await relaunched.refreshTaskTimeline(for: taskID)
        #expect(notices.messages.first == "Showing saved task history while refreshing…")
        await relaunched.refreshTimeline(for: runID)
        #expect(notices.messages.last == "Showing saved review details while refreshing…")
    }

    @Test func aPartialReadKeepsSectionsNotingAFailingSync() async throws {
        let server = server()
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        let taskID = TaskFixtures.retryTaskID
        let runID = RunFixtures.activeRunID
        await coordinator.refresh()
        await coordinator.refreshTaskTimeline(for: taskID)
        await coordinator.refreshTaskReviews(for: taskID)
        func history() -> String? {
            TaskTimelinePresentation.availabilityMessage(
                state: coordinator.taskTimelineLoadStates[taskID],
                answered: coordinator.answeredTaskTimelineIDs.contains(taskID), freshness: coordinator.store.freshness)
        }
        func review() -> String? {
            RunReviewSection.availabilityMessage(
                hasTimeline: coordinator.timelinesByRunID[runID] != nil,
                state: coordinator.timelineLoadStates[runID],
                answered: coordinator.answeredRunTimelineIDs.contains(runID), freshness: coordinator.store.freshness)
        }
        func banner() throws -> Bool {
            let updatedAt = try #require(coordinator.lastUpdatedAt)
            return FreshnessBanner.isShowing(
                freshness: coordinator.store.freshness, lastUpdatedAt: updatedAt, at: updatedAt)
        }
        func expectFailureShown() throws {
            #expect(coordinator.store.freshness == .unreachable)
            #expect(history() == "Saved task history. Freshness unconfirmed.")
            #expect(review() == "Saved review details. Freshness unconfirmed.")
            #expect(coordinator.taskStop.unavailableReason == "Offline. Connect to the daemon before sending Stop.")
            #expect(try banner())
        }

        await server.setBeforeRespond { operation in
            if operation == "getSyncRevision" || operation == "getSyncBootstrap" { throw InjectedFailure() }
        }
        await coordinator.refresh()
        try expectFailureShown()

        await server.advanceRun(id: runID)
        await coordinator.refreshTimeline(for: runID)
        #expect(coordinator.timelineLoadStates[runID] == .loaded)
        try expectFailureShown()
    }

    @Test func overlappingRequestsCoalesceAndCancelledNavigationDoesNotAdopt() async throws {
        let server = server()
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        await loadTask(coordinator)
        let calls = Counter()
        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operation in
            if operation == "getRunTimeline" {
                await calls.increment()
                await reached.open()
                await release.wait()
            }
        }
        let first = Task { await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID) }
        await reached.wait()
        let second = Task { await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID) }
        first.cancel()
        second.cancel()
        await release.open()
        await first.value
        await second.value
        #expect(await calls.count <= 2)
        #expect(coordinator.timelinesByRunID.isEmpty)
        await server.setBeforeRespond(nil)
        await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID)
        #expect(coordinator.timelinesByRunID.count == 2)
    }

    @Test(arguments: [false, true])
    func bootstrapOrEpochChangeDoesNotLetAnOldRequestSuppressFreshReads(rotate: Bool) async throws {
        let server = server()
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        await loadTask(coordinator)
        let calls = Counter()
        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operation in
            if operation == "getRunTimeline" {
                let count = await calls.incrementAndGet()
                if count <= 2 {
                    if count == 2 { await reached.open() }
                    await release.wait()
                }
            }
        }
        let old = Task { await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID) }
        await reached.wait()
        if rotate {
            await server.rotateEpoch()
        } else {
            await server.advanceRun(id: RunFixtures.activeRunID)
            await server.advanceRun(id: "run-freeside-656")
        }
        await coordinator.bootstrap()
        await coordinator.refreshTaskTimeline(for: TaskFixtures.retryTaskID)
        await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID)
        let current = coordinator.timelinesByRunID
        #expect(current.count == 2)
        await release.open()
        await old.value
        #expect(coordinator.timelinesByRunID == current)
        #expect(await calls.count == 4)
    }

    @Test func reopeningWhileACancelledReadFinishesRetriesWithoutAnotherUserAction() async throws {
        let server = server()
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        await loadTask(coordinator)
        let calls = Counter()
        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operation in
            if operation == "getRunTimeline" {
                let count = await calls.incrementAndGet()
                if count <= 2 {
                    if count == 2 { await reached.open() }
                    await release.wait()
                }
            }
        }
        let old = Task { await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID) }
        await reached.wait()
        old.cancel()
        let entered = AsyncGate()
        let replacement = Task {
            await entered.open()
            await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID)
        }
        await entered.wait()
        await Task.yield()
        await release.open()
        await old.value
        await replacement.value
        #expect(coordinator.timelinesByRunID.count == 2)
        #expect(await calls.count == 4)
    }

    @Test func simultaneousUncancelledCallersShareTheWholeReadSequence() async throws {
        let server = server()
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        await loadTask(coordinator)
        let calls = Counter()
        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operation in
            if operation == "getRunTimeline" {
                await calls.increment()
                await reached.open()
                await release.wait()
            }
        }
        let first = Task { await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID) }
        await reached.wait()
        let second = Task { await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID) }
        let third = Task { await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID) }
        await Task.yield()
        await release.open()
        await first.value
        await second.value
        await third.value
        #expect(await calls.count == 2)
        #expect(coordinator.timelinesByRunID.count == 2)
    }

    @Test func missingRunDetailsCannotBecomeAnEmptyReview() async {
        let server = server()
        let coordinator = SyncCoordinator(
            client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        await loadTask(coordinator)
        await server.setBeforeRespond { operation in
            if operation == "getRunTimeline" { throw MockServer.ForcedStatus(404) }
        }
        await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID)
        #expect(coordinator.timelinesByRunID.isEmpty)
        #expect(coordinator.timelineLoadStates[RunFixtures.activeRunID] == .unavailable)
    }

    @Test func evidenceFromAnEarlierEpochFailsClosed() async throws {
        let server = server()
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        await loadTask(coordinator)
        await coordinator.refreshTaskReviews(for: TaskFixtures.retryTaskID)
        let round = try #require(coordinator.timelinesByRunID[RunFixtures.activeRunID]?.review?.value1.rounds.first)
        let reached = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operation in
            if operation == "getReviewEvidence" {
                await reached.open()
                await release.wait()
            }
        }
        let read = Task { try await coordinator.reviewEvidence(for: RunFixtures.activeRunID, round: round) }
        await reached.wait()
        await server.rotateEpoch()
        await coordinator.bootstrap()
        await release.open()
        await #expect(throws: CancellationError.self) { try await read.value }
    }

    private actor ReviewFlightTracker {
        private(set) var total = 0
        private(set) var inFlight = 0
        private(set) var peak = 0
        private var targetCount = 0
        private var targetWaiter: CheckedContinuation<Void, Never>?
        private var releaseWaiters: [CheckedContinuation<Void, Never>] = []
        private var released = false

        func enter() async {
            total += 1
            inFlight += 1
            if inFlight > peak { peak = inFlight }
            if targetCount > 0, inFlight >= targetCount, let waiter = targetWaiter {
                targetWaiter = nil
                waiter.resume()
            }
            if !released {
                await withCheckedContinuation { releaseWaiters.append($0) }
            }
            inFlight -= 1
        }

        func waitUntilInFlight(_ count: Int) async {
            if inFlight >= count { return }
            targetCount = count
            await withCheckedContinuation { targetWaiter = $0 }
        }

        func releaseAll() {
            released = true
            let waiters = releaseWaiters
            releaseWaiters.removeAll()
            for waiter in waiters { waiter.resume() }
        }
    }

    private func multiRunReviewServer(count: Int = 6) throws -> (MockServer, taskID: String, runIDs: [String]) {
        let baseTimeline = try #require(RunFixtures.defaultTimelines().first)
        let retryTask = try #require(TaskFixtures.defaultTasks().first { $0.task.id == TaskFixtures.retryTaskID })
        let runIDs = (1...count).map { "run-review-\($0)" }
        let timelines = runIDs.map { runID in
            Components.Schemas.RunTimeline(
                as_of_revision: baseTimeline.as_of_revision,
                as_of: baseTimeline.as_of,
                run_id: runID,
                milestones: [],
                invocations: [],
                review: .init(
                    value1: .init(rounds: [RunFixtures.reviewRound(.completed, availability: .available)])),
                admissions: [],
                outcomes: .init(posts: [], findings: [], complete: true))
        }
        let taskID = retryTask.task.id
        let sections: [Components.Schemas.TaskTimelineSection] = [
            .init(
                campaign_id: "campaign-many-reviews",
                events: [],
                runs: runIDs.enumerated().map { index, runID in
                    .init(
                        run_id: runID,
                        role: .init(value1: .implementation),
                        attempt_number: index + 1,
                        milestones: [],
                        events: [])
                })
        ]
        let taskTimeline = Components.Schemas.TaskTimeline(
            as_of_revision: baseTimeline.as_of_revision,
            as_of: baseTimeline.as_of,
            task_id: taskID,
            project_id: retryTask.task.project_id,
            name: .init(text: "Many review runs", source: ._operator),
            events: [],
            sections: sections)
        return (MockServer(timelines: timelines, taskTimelines: [taskTimeline]), taskID, runIDs)
    }

    @Test func reviewFetchesRunConcurrentlyWithBoundedConcurrency() async throws {
        let (server, taskID, runIDs) = try multiRunReviewServer(count: 6)
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        await loadTask(coordinator, id: taskID)
        let tracker = ReviewFlightTracker()
        await server.setBeforeRespond { operation in
            if operation == "getRunTimeline" {
                await tracker.enter()
            }
        }

        let refresh = Task { await coordinator.refreshTaskReviews(for: taskID) }
        await tracker.waitUntilInFlight(4)
        await Task.yield()
        #expect(await tracker.inFlight == 4)
        #expect(await tracker.total == 4)
        await tracker.releaseAll()
        await refresh.value

        #expect(await tracker.peak == 4)
        #expect(await tracker.total == 6)
        for runID in runIDs {
            #expect(coordinator.timelineLoadStates[runID] == .loaded)
        }
    }

    @Test func cancellingReviewFetchStopsSchedulingAndLeavesNoRunLoading() async throws {
        let (server, taskID, runIDs) = try multiRunReviewServer(count: 6)
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        await loadTask(coordinator, id: taskID)
        let tracker = ReviewFlightTracker()
        await server.setBeforeRespond { operation in
            if operation == "getRunTimeline" {
                await tracker.enter()
            }
        }

        let refresh = Task { await coordinator.refreshTaskReviews(for: taskID) }
        await tracker.waitUntilInFlight(4)
        refresh.cancel()
        await tracker.releaseAll()
        await refresh.value

        #expect(await tracker.total == 4)
        for runID in runIDs {
            #expect(coordinator.timelineLoadStates[runID] != .loading)
        }
    }
}

@Suite struct TaskPageViewTests {
    @Test(arguments: TaskHistoryFixtures.Scenario.allCases)
    func completeHistoryRetainsEveryPartition(scenario: TaskHistoryFixtures.Scenario) throws {
        let history = TaskHistoryFixtures.history(scenario)
        let task = TaskHistoryFixtures.snapshot(history).task
        let entries = TaskTimelinePresentation.entries(history, task: task)
        #expect(history.events.last?.kind == .task_created)
        let current = TaskTimelinePresentation.currentRunSection(task, timeline: history, runTimelines: [:])
        let runs = history.sections.flatMap(\.runs)
        let leading: [TaskTimelinePresentation.Entry] =
            (current.map { [.run($0.run.run_id)] } ?? [])
            + runs.filter { $0.run_id != current?.run.run_id }.map { .runsRow($0.run_id) }
        #expect(Array(entries.prefix(leading.count)) == leading)
        let rows = TaskTimelinePresentation.rows(history)
        #expect(Array(entries.dropFirst(leading.count).prefix(rows.count)) == rows.map { .row($0.label) })
        #expect(rows.last?.label == "Task created")
        #expect(
            entries.dropFirst(leading.count + rows.count).allSatisfy { if case .row = $0 { false } else { true } })
        let drawn = entries.compactMap { if case .run(let id) = $0 { id } else { nil } }
        let listed = entries.compactMap { if case .runsRow(let id) = $0 { id } else { nil } }
        #expect(Set(listed + (current.map { [$0.run.run_id] } ?? [])) == Set(runs.map(\.run_id)))
        #expect(Set(drawn).count == drawn.count)
        #expect(Set(drawn).isSubset(of: runs.map(\.run_id)))
        #expect(TaskHistoryFixtures.snapshot(history).task.run_ids.count == runs.count)
        for section in history.sections {
            for event in section.events where event.kind == .specification_approved {
                let specification = try #require(section.runs.first { $0.run_id == event.specification_run_id })
                let implementation = try #require(section.runs.first { $0.run_id == event.run_id })
                #expect(specification.role?.value1 == .specification)
                #expect(implementation.role?.value1 == .implementation)
                #expect(event.campaign_id == section.campaign_id)
                #expect(event.approved_spec_digest != nil)
                #expect(specification.run_id != implementation.run_id)
            }
        }
        switch scenario {
        case .creation:
            #expect(history.sections.isEmpty)
            #expect(entries == [.row("Task created")])
        case .approved:
            #expect(runs.count == 2)
            #expect(!entries.contains(.row("PR opened · #110")))
        case .published:
            #expect(entries.contains(.row("PR opened · #110")))
            #expect(!entries.contains(.row("PR merged · #110")))
        case .retry:
            #expect(runs[1].superseded_by == runs[0].run_id)
            #expect(runs[0].parent_run_id == runs[1].run_id)
            #expect(history.sections[0].events.filter { $0.kind == .specification_approved }.count == 1)
        case .revised:
            #expect(history.sections[0].campaign_id != history.sections[1].campaign_id)
            #expect(history.sections[0].events.allSatisfy { $0.kind != .specification_approved })
            #expect(history.sections[1].events.contains { $0.kind == .specification_approved })
        case .legacy:
            #expect(history.sections[0].campaign_id == nil)
            #expect(runs.allSatisfy { $0.role == nil })
        }
    }

    @Test func savedHistoryNeverReadsAsAnEmptyOrCurrentResult() {
        #expect(TaskTimelinePresentation.availabilityMessage(state: .loaded, answered: false, freshness: .fresh) == nil)
        #expect(
            TaskTimelinePresentation.availabilityMessage(state: .loading, answered: false, freshness: .fresh)?
                .contains("refreshing") == true)
        #expect(TaskTimelinePresentation.availabilityMessage(state: .loading, answered: true, freshness: .fresh) == nil)
        #expect(
            TaskTimelinePresentation.availabilityMessage(state: .unavailable, answered: false, freshness: .fresh)?
                .contains("failed")
                == true)
        for state: SyncCoordinator.TimelineLoadState? in [nil, .idle, .loaded] {
            #expect(
                TaskTimelinePresentation.availabilityMessage(state: state, answered: false, freshness: .unreachable)?
                    .contains("Saved")
                    == true)
        }
        #expect(TaskTimelinePresentation.availabilityMessage(state: nil, answered: false, freshness: .fresh) != nil)
        #expect(
            TaskTimelinePresentation.availabilityMessage(state: .loaded, answered: false, freshness: .unvalidated)
                == nil)
        #expect(
            TaskTimelinePresentation.availabilityMessage(state: nil, answered: false, freshness: .unvalidated) != nil)
        let failing: [InboxStore.Freshness] = [
            .unreachable, .syncFailing, .incompatible(.appBelowFloor(floor: 1, daemonVersion: "other")),
            .unauthenticated,
        ]
        for freshness in failing {
            #expect(
                TaskTimelinePresentation.availabilityMessage(state: .loaded, answered: false, freshness: freshness)
                    != nil)
        }
    }

    @Test(arguments: [false, true]) @MainActor
    func savedCompleteHistorySurvivesFailureButNotAnEpochReset(legacy: Bool) async throws {
        var history = TaskHistoryFixtures.history(.published)
        if legacy { history.events = history.events.filter { $0.kind == .task_created } }
        let expectedEvents = TaskTimelinePresentation.events(history)
        #expect(expectedEvents.contains { $0.kind == .pr_opened })
        let cache = InMemoryCacheStore()
        try cache.save(
            .init(
                cursors: .init(
                    syncEpoch: "history-epoch", lastFullSnapshotRevision: 12, highestObservedServerRevision: 12),
                attentionItems: [], tasks: [TaskHistoryFixtures.snapshot(history)], taskTimelines: [history]))
        let server = MockServer()
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: cache)
        #expect(coordinator.taskTimelinesByTaskID[history.task_id] == history)
        let entered = AsyncGate()
        let release = AsyncGate()
        await server.setBeforeRespond { operation in
            if operation == "getTaskTimeline" {
                await entered.open()
                await release.wait()
                throw MockServer.ForcedStatus(500)
            }
        }
        let read = Task { await coordinator.refreshTaskTimeline(for: history.task_id) }
        await entered.wait()
        #expect(coordinator.taskTimelineLoadStates[history.task_id] == .loading)
        #expect(coordinator.taskTimelinesByTaskID[history.task_id] == history)
        await release.open()
        await read.value
        #expect(coordinator.taskTimelineLoadStates[history.task_id] == .unavailable)
        #expect(coordinator.taskTimelinesByTaskID[history.task_id] == history)
        #expect(coordinator.cursors?.lastFullSnapshotRevision == 12)
        #expect(cache.load()?.taskTimelines == [history])
        let saved = try #require(coordinator.taskTimelinesByTaskID[history.task_id])
        #expect(TaskTimelinePresentation.events(saved) == expectedEvents)
        await server.setBeforeRespond(nil)
        await server.rotateEpoch()
        await coordinator.bootstrap()
        #expect(coordinator.taskTimelinesByTaskID[history.task_id] == nil)
        #expect(coordinator.taskTimelineLoadStates[history.task_id] == nil)
    }

    @Test func legacyEventsKeepRecordedFactsWithoutDuplicates() {
        var history = TaskHistoryFixtures.history(.published)
        let currentEvents = history.events
        #expect(TaskTimelinePresentation.events(history) == currentEvents)
        history.events = currentEvents.filter { $0.kind == .task_created }
        history.sections += history.sections
        let events = TaskTimelinePresentation.events(history)
        #expect(events.contains { $0.kind == .campaign_allocated })
        #expect(events.contains { $0.kind == .pr_opened })
        #expect(events.filter { $0.kind == .pr_opened }.count == 1)
        #expect(!events.contains { $0.kind == .verification_recorded })
        #expect(events.map(\.recorded_at) == events.map(\.recorded_at).sorted(by: >))
        #expect(TaskTimelinePresentation.events(history) == events)
    }

    private static let instants = (0..<4).map {
        Date(timeIntervalSince1970: 1_700_000_000 + TimeInterval($0 * 60))
    }

    private static func milestone(
        _ kind: Components.Schemas.RunMilestoneKind, at instant: Date
    ) -> Components.Schemas.RunMilestone {
        .init(run_id: "run-1", kind: kind, recorded_at: instant)
    }

    private static func timeline() -> Components.Schemas.TaskTimeline {
        let t = instants
        return .init(
            as_of_revision: 1, as_of: t[3], task_id: "task-1", project_id: "freeside",
            name: .init(text: "Named", source: ._operator),
            events: [
                .init(kind: .task_created, recorded_at: t[0]),
                .init(kind: .specification_approved, recorded_at: t[1]),
            ],
            sections: [
                .init(
                    campaign_id: "campaign-a",
                    events: [.init(kind: .campaign_allocated, recorded_at: t[0])],
                    runs: [
                        .init(
                            run_id: "run-1", attempt_number: 1,
                            milestones: [
                                milestone(.run_submitted, at: t[0]),
                                milestone(.invocation_started, at: t[1]),
                            ],
                            events: [.init(kind: .pr_opened, recorded_at: t[2], pr_number: 5)]),
                        .init(run_id: "run-2", attempt_number: 2, milestones: [], events: []),
                    ]),
                .init(campaign_id: nil, events: [], runs: [.init(run_id: "run-0", milestones: [], events: [])]),
            ])
    }

    private static func emptyTimeline() -> Components.Schemas.TaskTimeline {
        .init(
            as_of_revision: 1, as_of: instants[0], task_id: "task-1", project_id: "freeside",
            name: .init(text: "Named", source: ._operator), events: [], sections: [])
    }

    @Test func entriesLeadWithEventsAndKeepTheDaemonsOrder() {
        let timeline = Self.timeline()
        let task = TaskHistoryFixtures.snapshot(timeline).task

        #expect(
            TaskTimelinePresentation.entries(timeline, task: task) == [
                .run("run-1"),
                .runsRow("run-2"), .runsRow("run-0"),
                .row("Task created"),
                .row("Specification approved"),
                .section(campaignID: nil),
                .run("run-0"),
            ])

        var reversed = timeline
        reversed.events.reverse()
        reversed.sections.reverse()
        reversed.sections[1].runs.reverse()
        #expect(
            TaskTimelinePresentation.entries(reversed, task: task) == [
                .run("run-0"),
                .runsRow("run-2"), .runsRow("run-1"),
                .row("Specification approved"),
                .row("Task created"),
                .section(campaignID: "campaign-a"),
                .run("run-2"),
                .run("run-1"),
            ])
    }

    @Test func retryTaskTimelineListsBothAttemptsNewestFirst() throws {
        let timeline = try #require(
            TaskFixtures.defaultTimelines().first { $0.task_id == TaskFixtures.retryTaskID })

        let runs = timeline.sections.flatMap(\.runs)

        #expect(timeline.name == RunFixtures.retryTaskName)
        #expect(timeline.sections.map(\.campaign_id) == [RunFixtures.retryCampaignID])
        #expect(runs.map(\.run_id) == [RunFixtures.activeRunID, "run-freeside-656"])
        #expect(
            runs.map(TaskTimelinePresentation.runTitle) == ["Implementation · Attempt 2", "Implementation · Attempt 1"])
        #expect(runs.map { $0.role?.value1 } == [.implementation, .implementation])
        #expect(runs[0].hold?.value1.reason == .verification_findings)
        #expect(runs[1].superseded_by == RunFixtures.activeRunID)
    }

    @Test func historicalResultsReadInWordsAndKeepTheirCommitsInTechnicalDetails() {
        let failed = Components.Schemas.TaskEvent(
            review: .init(
                value1: .init(
                    invocation_id: "review-old", round: 2, head_sha: "old-head", base_sha: "old-base",
                    failure: "provider_error")),
            kind: .review_failed, recorded_at: Self.instants[1], run_id: "run-old")
        let verification = Components.Schemas.TaskEvent(
            verification: .init(
                value1: .init(item_id: "ready-old", _class: .ready_degraded, head_sha: "old-head", base_sha: "old-base")
            ),
            kind: .verification_recorded, recorded_at: Self.instants[0], run_id: "run-old")
        var timeline = Self.emptyTimeline()
        timeline.events = [failed, verification]
        timeline.sections = [
            .init(campaign_id: "campaign-old", events: [], runs: [.init(run_id: "run-old", milestones: [], events: [])])
        ]
        let rows = TaskTimelinePresentation.rows(timeline)
        #expect(rows.map(\.label) == ["Round 2 failed", "Verification started · Verification recorded · Degraded"])
        #expect(rows.map(\.kind) == [.failure, .stageStart(.verification)])
        for value in ["run-old", "campaign-old", "old-head", "old-base", "ready-old", "review-old"] {
            #expect(!rows.contains { $0.label.contains(value) })
        }
        let technical = TaskTimelinePresentation.technicalRows(run: timeline.sections[0].runs[0], in: timeline)
        #expect(
            technical.map(\.label) == ["Run ID", "Verification Inbox Item ID", "Verified Head", "Verified Base"])
        #expect(technical.map(\.value) == ["run-old", "ready-old", "old-head", "old-base"])
        #expect(TaskTimelinePresentation.label(Components.Schemas.TaskEventKind.stop_failed) == "Stop failed")
        #expect(TaskTimelinePresentation.label(Components.Schemas.TaskEventKind.task_stopped) == "Task stopped")
    }

    @Test func runReferenceNamesAttemptWithinTheTimelineElseShortId() {
        let timeline = Self.timeline()
        #expect(TaskTimelinePresentation.runReference("run-2", in: timeline) == "attempt 2")
        #expect(TaskTimelinePresentation.runReference("run-0", in: timeline) == "run-0")
        let long = "run-\(String(repeating: "a", count: 64))"
        #expect(TaskTimelinePresentation.runReference(long, in: timeline) == "run-aaaaaaaa…")
        #expect(TaskTimelinePresentation.runLinkTitle("run-2", in: timeline) == "Attempt 2")
        #expect(TaskTimelinePresentation.runLinkTitle("run-0", in: timeline) == "run-0")
        #expect(TaskTimelinePresentation.runLinkTitle("run-absent", in: timeline) == nil)
    }

    @Test func runReferenceRoleQualifiesAttemptOneWithinACampaign() {
        let timeline = Components.Schemas.TaskTimeline(
            as_of_revision: 1, as_of: Self.instants[0], task_id: "t", project_id: "p",
            name: .init(text: "n", source: ._operator), events: [],
            sections: [
                .init(
                    campaign_id: "campaign-a", events: [],
                    runs: [
                        .init(
                            run_id: "run-spec", role: .init(value1: .specification), attempt_number: 1,
                            superseded_by: "run-impl", milestones: [], events: []),
                        .init(
                            run_id: "run-impl", role: .init(value1: .implementation), attempt_number: 1,
                            milestones: [], events: []),
                    ])
            ])
        #expect(TaskTimelinePresentation.runReference("run-impl", in: timeline) == "implementation attempt 1")
        #expect(TaskTimelinePresentation.runReference("run-spec", in: timeline) == "specification run")
    }

    @Test func runCardsNameThePhaseSoASpecificationAndItsImplementationDiffer() {
        let specification = Components.Schemas.TaskTimelineRun(
            run_id: "run-spec", role: .init(value1: .specification), attempt_number: 1,
            superseded_by: "run-impl", milestones: [], events: [])
        let implementation = Components.Schemas.TaskTimelineRun(
            run_id: "run-impl", role: .init(value1: .implementation), attempt_number: 1, milestones: [], events: [])
        let timeline = Components.Schemas.TaskTimeline(
            as_of_revision: 1, as_of: Self.instants[0], task_id: "t", project_id: "p",
            name: .init(text: "n", source: ._operator), events: [],
            sections: [.init(campaign_id: "campaign-a", events: [], runs: [specification, implementation])])
        #expect(TaskTimelinePresentation.runTitle(specification) == "Specification")
        #expect(TaskTimelinePresentation.runTitle(implementation) == "Implementation · Attempt 1")
        #expect(
            TaskTimelinePresentation.runCardAccessibilityLabel(specification, in: timeline)
                == "Open detailed run history for Specification")
        #expect(
            TaskTimelinePresentation.runCardAccessibilityLabel(implementation, in: timeline)
                == "Open detailed run history for Implementation · Attempt 1")
    }

    @Test func runCardAccessibilityLabelNamesTheCampaignWhenAttemptsRestart() {
        func specRun() -> Components.Schemas.TaskTimelineRun {
            .init(
                run_id: "run-spec", role: .init(value1: .specification), attempt_number: 1, milestones: [], events: [])
        }
        let a = specRun()
        var b = specRun()
        b.run_id = "run-spec-2"
        let timeline = Components.Schemas.TaskTimeline(
            as_of_revision: 1, as_of: Self.instants[0], task_id: "t", project_id: "p",
            name: .init(text: "n", source: ._operator), events: [],
            sections: [
                .init(campaign_id: "campaign-a", events: [], runs: [a]),
                .init(campaign_id: "campaign-b", events: [], runs: [b]),
            ])
        #expect(
            TaskTimelinePresentation.runCardAccessibilityLabel(a, in: timeline)
                == "Open detailed run history for Specification, campaign campaign-a")
        #expect(
            TaskTimelinePresentation.runCardAccessibilityLabel(b, in: timeline)
                == "Open detailed run history for Specification, campaign campaign-b")
    }

    @Test func technicalRowsCarryTheExactSourceValues() {
        let t = Self.instants
        let campaignID = "campaign-\(String(repeating: "c", count: 64))"
        let digest = "sha256:\(String(repeating: "d", count: 64))"
        let runID = "run-\(String(repeating: "e", count: 64))"
        let parentID = "run-\(String(repeating: "f", count: 64))"
        let successorID = "run-\(String(repeating: "0", count: 64))"

        let section = Components.Schemas.TaskTimelineSection(
            campaign_id: campaignID,
            events: [
                .init(
                    kind: .specification_approved, recorded_at: t[0],
                    approved_spec_digest: .init(value1: digest))
            ],
            runs: [])
        let sectionRows = TaskTimelinePresentation.technicalRows(section: section)
        #expect(sectionRows.map(\.label) == ["Campaign ID", "Approved Specification Digest"])
        #expect(sectionRows.map(\.value) == [campaignID, digest])

        let timeline = Components.Schemas.TaskTimeline(
            as_of_revision: 1, as_of: t[0], task_id: "task-x", project_id: "p",
            name: .init(text: "n", source: ._operator),
            events: [
                .init(
                    verification: .init(
                        value1: .init(item_id: "item-ready", _class: .ready_clean, head_sha: "h", base_sha: "b")),
                    kind: .verification_recorded, recorded_at: t[0], run_id: runID)
            ],
            sections: [
                .init(
                    campaign_id: campaignID, events: [],
                    runs: [
                        .init(
                            run_id: runID, parent_run_id: parentID, superseded_by: successorID,
                            milestones: [], events: [])
                    ])
            ])
        let run = timeline.sections[0].runs[0]
        let runRows = TaskTimelinePresentation.technicalRows(run: run, in: timeline)
        #expect(
            runRows.map(\.label) == [
                "Run ID", "Parent Run ID", "Superseded by Run ID", "Verification Inbox Item ID", "Verified Head",
                "Verified Base",
            ])
        #expect(runRows.map(\.value) == [runID, parentID, successorID, "item-ready", "h", "b"])
        #expect(TaskTimelinePresentation.technicalRows(task: .init(taskID: "task-x")).map(\.value) == ["task-x"])
    }

    @Test func identifierGroupsFollowPageOrder() {
        let t = Self.instants
        let timeline = Components.Schemas.TaskTimeline(
            as_of_revision: 1, as_of: t[0], task_id: "task-x", project_id: "p",
            name: .init(text: "n", source: ._operator),
            events: [],
            sections: [
                .init(
                    campaign_id: "campaign-new", events: [],
                    runs: [
                        .init(run_id: "run-2", attempt_number: 2, parent_run_id: "run-1", milestones: [], events: []),
                        .init(run_id: "run-1", attempt_number: 1, milestones: [], events: []),
                    ]),
                .init(campaign_id: "campaign-old", events: [], runs: []),
                .init(events: [], runs: [.init(run_id: "run-legacy", milestones: [], events: [])]),
            ])
        let groups = TaskTimelinePresentation.identifierGroups(timeline, task: .init(taskID: "task-x"))

        #expect(
            groups.map(\.owner) == [
                "Task", "Campaign campaign-new", "Attempt 2", "Attempt 1", "Campaign campaign-old", "Run run-legacy",
            ])
        #expect(groups[0].rows == TaskTimelinePresentation.technicalRows(task: .init(taskID: "task-x")))
        #expect(groups[1].rows == TaskTimelinePresentation.technicalRows(section: timeline.sections[0]))
        #expect(
            groups[2].rows == TaskTimelinePresentation.technicalRows(run: timeline.sections[0].runs[0], in: timeline))
        #expect(!groups.map(\.owner).contains("Outside a Campaign"))
        #expect(
            TaskTimelinePresentation.identifiersSummary(timeline, task: .init(taskID: "task-x"))
                == "task · 2 campaigns · 3 runs")

        let single = Components.Schemas.TaskTimeline(
            as_of_revision: 1, as_of: t[0], task_id: "task-x", project_id: "p",
            name: .init(text: "n", source: ._operator), events: [],
            sections: [
                .init(campaign_id: "campaign-a", events: [], runs: [.init(run_id: "run-a", milestones: [], events: [])])
            ])
        #expect(
            TaskTimelinePresentation.identifierGroups(single, task: .init(taskID: "task-x")).map(\.owner)
                == ["Task", "Campaign", "Run run-a"])
        #expect(
            TaskTimelinePresentation.identifiersSummary(single, task: .init(taskID: "task-x"))
                == "task · campaign · 1 run")
    }

    @Test func aSeatedDecisionsIdentifiersFollowTheTask() {
        let t = Self.instants
        let timeline = Components.Schemas.TaskTimeline(
            as_of_revision: 1, as_of: t[0], task_id: "task-x", project_id: "p",
            name: .init(text: "n", source: ._operator), events: [],
            sections: [
                .init(campaign_id: "campaign-a", events: [], runs: [.init(run_id: "run-a", milestones: [], events: [])])
            ])
        let decision: [AttentionDisplay.BindingRow] = [
            .init(label: "Item Version", value: "2"), .init(label: "PR Head", value: "cafebabe"),
        ]

        let groups = TaskTimelinePresentation.identifierGroups(
            timeline, task: .init(taskID: "task-x"), decision: decision)
        #expect(groups.map(\.owner) == ["Task", "Decision", "Campaign", "Run run-a"])
        #expect(groups[1].rows == decision)
        #expect(
            TaskTimelinePresentation.identifiersSummary(timeline, task: .init(taskID: "task-x"), hasDecision: true)
                == "task · decision · campaign · 1 run")
        #expect(
            TaskTimelinePresentation.allIdentifiersText(Array(groups.prefix(2)))
                == "Task\nTask ID: task-x\n\nDecision\nItem Version: 2\nPR Head: cafebabe")

        let beforeTimeline = TaskTimelinePresentation.identifierGroups(
            nil, task: .init(taskID: "task-x"), decision: decision)
        #expect(beforeTimeline.map(\.owner) == ["Task", "Decision"])
        #expect(
            TaskTimelinePresentation.identifiersSummary(nil, task: .init(taskID: "task-x"), hasDecision: true)
                == "task · decision")
        let withoutCard = TaskTimelinePresentation.identifierGroups(timeline, task: .init(taskID: "task-x"))
        #expect(!withoutCard.map(\.owner).contains("Decision"))
    }

    @Test func identifierOwnersTellSharedAttemptNumbersApart() {
        let t = Self.instants
        func run(
            _ id: String, _ role: Components.Schemas.TaskRunRole, attempt: Int
        ) -> Components.Schemas.TaskTimelineRun {
            .init(run_id: id, role: .init(value1: role), attempt_number: attempt, milestones: [], events: [])
        }
        let timeline = Components.Schemas.TaskTimeline(
            as_of_revision: 1, as_of: t[0], task_id: "task-x", project_id: "p",
            name: .init(text: "n", source: ._operator), events: [],
            sections: [
                .init(
                    campaign_id: "campaign-new", events: [],
                    runs: [run("run-b1", .implementation, attempt: 1), run("run-bs", .specification, attempt: 1)]),
                .init(
                    campaign_id: "campaign-old", events: [],
                    runs: [run("run-a2", .implementation, attempt: 2), run("run-a1", .implementation, attempt: 1)]),
            ])
        let owners = TaskTimelinePresentation.identifierGroups(timeline, task: .init(taskID: "task-x")).map(\.owner)

        #expect(
            owners == [
                "Task", "Campaign campaign-new", "Implementation attempt 1, campaign campaign-new", "Specification run",
                "Campaign campaign-old", "Implementation attempt 2", "Implementation attempt 1, campaign campaign-old",
            ])
        #expect(Set(owners).count == owners.count)
    }

    @Test func runCopyItemsFollowTheRunsRows() {
        let t = Self.instants
        func verification(_ item: String, at instant: Date) -> Components.Schemas.TaskEvent {
            .init(
                verification: .init(value1: .init(item_id: item, _class: .ready_clean, head_sha: "h", base_sha: "b")),
                kind: .verification_recorded, recorded_at: instant, run_id: "run-x")
        }
        let timeline = Components.Schemas.TaskTimeline(
            as_of_revision: 1, as_of: t[0], task_id: "task-x", project_id: "p",
            name: .init(text: "n", source: ._operator),
            events: [verification("item-1", at: t[0]), verification("item-2", at: t[1])],
            sections: [
                .init(campaign_id: "campaign-a", events: [], runs: [.init(run_id: "run-x", milestones: [], events: [])])
            ])
        let titles = TaskTimelinePresentation.technicalRows(run: timeline.sections[0].runs[0], in: timeline)
            .map { TaskTimelinePresentation.copyMenuTitle(for: $0.label) }
        #expect(!titles.contains("Copy parent run ID"))
        #expect(
            titles == [
                "Copy run ID", "Copy verification Inbox item ID 1", "Copy verified head 1", "Copy verified base 1",
                "Copy verification Inbox item ID 2", "Copy verified head 2", "Copy verified base 2",
            ])
    }

    @Test func allIdentifiersTextIsOneBlockPerOwner() {
        let text = TaskTimelinePresentation.allIdentifiersText([
            .init(owner: "Task", rows: [.init(label: "Task ID", value: "task-x")]),
            .init(
                owner: "Attempt 1",
                rows: [.init(label: "Run ID", value: "run-1"), .init(label: "Parent Run ID", value: "run-0")]),
        ])
        #expect(text == "Task\nTask ID: task-x\n\nAttempt 1\nRun ID: run-1\nParent Run ID: run-0")
    }

    @Test func runTechnicalRowsKeepEveryVerificationItemID() {
        let t = Self.instants
        let runID = "run-x"
        func verification(_ item: String, at instant: Date) -> Components.Schemas.TaskEvent {
            .init(
                verification: .init(value1: .init(item_id: item, _class: .ready_clean, head_sha: "h", base_sha: "b")),
                kind: .verification_recorded, recorded_at: instant, run_id: runID)
        }
        let timeline = Components.Schemas.TaskTimeline(
            as_of_revision: 1, as_of: t[0], task_id: "task-x", project_id: "p",
            name: .init(text: "n", source: ._operator),
            events: [verification("item-1", at: t[0]), verification("item-2", at: t[1])],
            sections: [
                .init(campaign_id: "campaign-a", events: [], runs: [.init(run_id: runID, milestones: [], events: [])])
            ])
        let rows = TaskTimelinePresentation.technicalRows(run: timeline.sections[0].runs[0], in: timeline)
        #expect(
            rows.map(\.label) == [
                "Run ID", "Verification Inbox Item ID 1", "Verified Head 1", "Verified Base 1",
                "Verification Inbox Item ID 2", "Verified Head 2", "Verified Base 2",
            ])
        #expect(rows.map(\.value) == [runID, "item-1", "h", "b", "item-2", "h", "b"])
    }

    @Test func headerNamePrefersTheFetchedTimelineOverTheSnapshot() throws {
        let snapshot = try #require(
            TaskFixtures.defaultTasks().first { $0.task.id == TaskFixtures.retryTaskID })
        var timeline = try #require(
            TaskFixtures.defaultTimelines().first { $0.task_id == TaskFixtures.retryTaskID })
        timeline.name = .init(text: "Renamed after the bootstrap", source: ._operator)

        #expect(TaskTimelinePresentation.headerName(timeline: timeline, snapshot: snapshot) == timeline.name)
        #expect(
            TaskTimelinePresentation.headerName(timeline: nil, snapshot: snapshot)
                == snapshot.task.display_names.task)
    }

    @Test func requestKeyChangesOnContentEpochAndDiscard() throws {
        var snapshot = try #require(
            TaskFixtures.defaultTasks().first { $0.task.id == TaskFixtures.retryTaskID })
        snapshot.content_digest = "sha256:" + String(repeating: "a", count: 64)
        let cursors = SyncCursors(
            syncEpoch: "epoch-1", lastFullSnapshotRevision: 10, highestObservedServerRevision: 10)
        func key(
            _ snapshot: Components.Schemas.TaskSnapshot, cursors: SyncCursors,
            discardGeneration: Int = 1, retry: Int? = nil
        ) -> TaskPageView.TimelineRequestKey {
            TaskPageView.TimelineRequestKey(
                snapshot: snapshot, cursors: cursors, discardGeneration: discardGeneration, retry: retry)
        }
        let original = key(snapshot, cursors: cursors)

        #expect(original == key(snapshot, cursors: cursors))
        let afterBootstrap = SyncCursors(
            syncEpoch: "epoch-1", lastFullSnapshotRevision: 11, highestObservedServerRevision: 11)
        #expect(original == key(snapshot, cursors: afterBootstrap))
        var sameDigestNewRevision = snapshot
        sameDigestNewRevision.as_of_revision += 1
        #expect(original == key(sameDigestNewRevision, cursors: cursors))
        var changedDigest = snapshot
        changedDigest.content_digest = "sha256:" + String(repeating: "b", count: 64)
        #expect(original != key(changedDigest, cursors: cursors))
        let afterEpoch = SyncCursors(
            syncEpoch: "epoch-2", lastFullSnapshotRevision: 10, highestObservedServerRevision: 10)
        #expect(original != key(snapshot, cursors: afterEpoch))
        #expect(original != key(snapshot, cursors: cursors, discardGeneration: 2))

        var withoutDigest = snapshot
        withoutDigest.content_digest = nil
        var revisedWithoutDigest = withoutDigest
        revisedWithoutDigest.as_of_revision += 1
        #expect(key(withoutDigest, cursors: cursors) != key(revisedWithoutDigest, cursors: cursors))
    }
}

@Suite @MainActor struct TaskPagePresentationTests {
    private let now = Date(timeIntervalSince1970: 1_800_000_000)
    private let locale = Locale(identifier: "en_US_POSIX")
    private let timeZone = TimeZone(identifier: "UTC") ?? .gmt

    private func status(
        _ page: TaskProgressFixtures.Case,
        stage: TaskDisplay.CurrentStage? = nil,
        open: [Components.Schemas.AttentionItemSnapshot] = [],
        completion: Components.Schemas.WorkUnitCompletionFacts? = nil
    ) -> TaskTimelinePresentation.StatusLine {
        TaskTimelinePresentation.statusLine(
            page.task, position: page.position, stage: stage, openItems: open.map(\.item),
            completion: completion, now: now, locale: locale, timeZone: timeZone)
    }

    private func question(_ id: String, hoursOld: Double) -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = TaskStageFixtures.item(.agent_question, id: id, hoursOld: 0)
        snapshot.item.created_at = now.addingTimeInterval(-3600 * hoursOld)
        return snapshot
    }

    @Test func aWaitingStatusLineLeadsWithTheWaitThenTheDecisionsAndStage() {
        let page = TaskStageFixtures.page(.review)
        let review = TaskDisplay.CurrentStage(stage: .review, round: "Round 1")
        let line = { (open: [Components.Schemas.AttentionItemSnapshot]) in
            TaskTimelinePresentation.statusLine(
                page.task,
                position: TaskDisplay.position(page.task, runs: page.runs, history: page.history, stage: review),
                stage: review, openItems: open.map(\.item), completion: nil, now: now, locale: locale,
                timeZone: timeZone)
        }

        let several = line([question("newest", hoursOld: 1), question("oldest", hoursOld: 6)])
        #expect(
            several
                == .init(
                    state: "Waiting on You", cut: .attention, stage: "Review · Round 1", remaining: "for 6h",
                    decisions: "2 decisions"))
        #expect(several.lead == "Waiting on You for 6h")
        #expect(several.facts == ["2 decisions", "Review · Round 1"])
        #expect(several.spoken == "Waiting on You, 2 decisions, Review · Round 1, for 6h")

        let one = line([question("only", hoursOld: 6)])
        #expect(one.decisions == nil)
        #expect(one.lead == "Waiting on You for 6h")
        #expect(one.facts == ["Review · Round 1"])
        #expect(one.spoken == "Waiting on You, Review · Round 1, for 6h")
    }

    @Test func aWorkingStatusLineLeavesTheRunToCurrentRun() {
        var page = TaskStageFixtures.page(.implementation)
        page.task.task_lines = [
            TaskStageFixtures.line(.implementer, agent: "claude", pool: "A"),
            TaskStageFixtures.line(.reviewer, agent: "codex", pool: "B"),
        ]
        let line = status(page, stage: TaskDisplay.CurrentStage(stage: .implementation, round: nil))
        #expect(
            line == .init(state: "Implementing", cut: .ink, stage: "Implementation · Round 1", remaining: nil))
        #expect(line.spoken == "Implementing, Implementation · Round 1")
    }

    @Test func aParkedStatusLineNamesWhatParkedIt() {
        let line = status(TaskStageFixtures.page(.verification))
        #expect(
            line
                == .init(
                    state: "Parked", cut: .ink, stage: "Verification · Round 1",
                    remaining: "Verification findings block publication"))
        #expect(line.spoken == "Parked, Verification · Round 1, Verification findings block publication")
    }

    @Test func aMergedTaskNamesItsPullRequest() {
        var page = TaskStageFixtures.page(.review)
        page.task.lifecycle = .finished
        let completion = Components.Schemas.WorkUnitCompletionFacts(
            pr_number: 2431, merge_commit_sha: "4be1d0a7", recorded_at: now.addingTimeInterval(-3600))
        let merged = FreesideFormat.shortTime(
            completion.recorded_at, now: now, locale: locale, timeZone: timeZone)
        let line = status(page, completion: completion)
        #expect(line == .init(state: "Merged", cut: .faint, stage: nil, remaining: "PR #2431 · \(merged)"))
        #expect(line.spoken == "Merged, PR #2431 · \(merged)")
    }

    @Test func aTaskFinishedAnotherWayReadsItsRowKeywordAndLastActivity() {
        var page = TaskStageFixtures.page(.review)
        page.task.lifecycle = .finished
        let keyword = TaskDisplay.finishedRow(page.task, position: page.position).keyword
        let finished = FreesideFormat.shortTime(
            page.task.last_activity_at, now: now, locale: locale, timeZone: timeZone)
        let line = status(page)
        #expect(line == .init(state: keyword, cut: .faint, stage: nil, remaining: finished))
        #expect(line.spoken == "\(keyword), \(finished)")
        #expect(status(page, open: [question("open", hoursOld: 2)]).stage == nil)
    }

    @Test func currentRunShowsTheVerificationStepOnlyWhileVerificationRunsOne() throws {
        let page = TaskStageFixtures.page(.implementation)
        let run = try #require(TaskTimelinePresentation.currentRun(page.task, in: page.history))
        let started = RunFixtures.screenshotInstant
        var timeline = RunFixtures.verifyingTimeline(runID: run.run_id, stepStartedAt: started)
        let current = try #require(
            TaskTimelinePresentation.currentRunSection(
                page.task, timeline: page.history, runTimelines: [run.run_id: timeline]))
        #expect(current.verifying)
        #expect(
            current.verificationStep
                == .init(number: 2, count: 3, command: "bash scripts/check.sh daemon test", startedAt: started))

        timeline.current_verification_step = nil
        timeline.milestones.append(
            .init(
                run_id: run.run_id, kind: .verification_passed, invocation_id: "verify-\(run.run_id)-1",
                recorded_at: started.addingTimeInterval(60)))
        let finished = try #require(
            TaskTimelinePresentation.currentRunSection(
                page.task, timeline: page.history, runTimelines: [run.run_id: timeline]))
        #expect(!finished.verifying)
        #expect(finished.verificationStep == nil)
    }

    @Test func currentRunsLineReadsTheAdmissionThenThePool() throws {
        var page = TaskStageFixtures.page(.implementation)
        page.task.task_lines = [
            TaskStageFixtures.line(.specifier, agent: "codex", pool: "S"),
            TaskStageFixtures.line(.implementer, agent: "claude", pool: "A"),
        ]
        let run = try #require(TaskTimelinePresentation.currentRun(page.task, in: page.history))
        #expect(run.role?.value1 == .implementation)
        #expect(TaskTimelinePresentation.currentRunLine(page.task, run: run, runTimeline: nil) == "claude · pool A")

        var timeline = Components.Schemas.RunTimeline(
            as_of_revision: 1, as_of: now, run_id: run.run_id, milestones: [], invocations: [], admissions: [],
            outcomes: RunFixtures.noOutcomes)
        timeline.admissions = [RunFixtures.writerAdmission("inv-spec", role: .specifier, at: now)]
        #expect(
            TaskTimelinePresentation.currentRunLine(page.task, run: run, runTimeline: timeline) == "claude · pool A")
        timeline.admissions.append(RunFixtures.writerAdmission("inv-impl", at: now))
        #expect(
            TaskTimelinePresentation.currentRunLine(page.task, run: run, runTimeline: timeline)
                == "Claude Code · claude-opus-5-5 · effort high · pool A · unattended")
        let hosts = ExecutionHostNames(ExecutionHostFixtures.hosts())
        timeline.admissions[1].execution_host_id = ExecutionHostFixtures.studioID
        #expect(
            TaskTimelinePresentation.currentRunLine(page.task, run: run, runTimeline: timeline, hosts: hosts)
                == "Claude Code · claude-opus-5-5 · effort high · host studio · pool A · unattended")
        var bare = RunFixtures.writerAdmission("inv-bare", at: now)
        bare.harness = nil
        bare.model = nil
        bare.requested_effort = nil
        bare.operating_mode = nil
        timeline.admissions.append(bare)
        #expect(TaskTimelinePresentation.currentRunLine(page.task, run: run, runTimeline: timeline) == "pool A")

        let specification = try #require(
            TaskTimelinePresentation.currentRun(
                page.task, in: TaskStageFixtures.page(.specification).history))
        #expect(
            TaskTimelinePresentation.currentRunLine(page.task, run: specification, runTimeline: nil)
                == "codex · pool S")
        #expect(
            TaskTimelinePresentation.currentRunLine(page.task, run: specification, runTimeline: timeline)
                == "Claude Code · claude-opus-5-5 · effort high · pool S · unattended")
        page.task.task_lines[1].agent = nil
        page.task.task_lines[1].selection = .init(
            value1: .init(enrollment_id: "claude-a/claude_code", model_id: "opus", effort: "high"))
        #expect(
            TaskTimelinePresentation.currentRunLine(page.task, run: run, runTimeline: nil)
                == "claude-a/claude_code · opus · high · pool A")
        page.task.task_lines = []
        #expect(TaskTimelinePresentation.currentRunLine(page.task, run: run, runTimeline: nil) == nil)
    }

    @Test func aSpecificationRunListsItsTriageAndLaterStepsNewestFirst() throws {
        var script = TaskStageFixtures.script(.specification)
        script.wait()
        script.result(TaskStageFixtures.specificationRun, .failed)
        script.wait()
        script.milestone(
            TaskStageFixtures.specificationRun, .invocation_started,
            invocation: "\(TaskStageFixtures.specificationRun)-invocation-2")
        let page = TaskStageFixtures.page(script.timeline)
        let current = try #require(
            TaskTimelinePresentation.currentRunSection(page.task, timeline: page.history, runTimelines: [:]))
        let steps = current.specificationSteps
        #expect(
            steps.map(\.label) == [
                "Invocation Started", "Invocation Ended · Failed", "Invocation Started", "Run Submitted",
                "Specifying tier · Escalated",
            ])
        #expect(steps.map(\.kind) == [.event, .failure, .event, .event, .event])
        #expect(steps.first?.isNewest == true)
        #expect(steps.last?.explanation == "Changes the API schema and its generated clients.")

        let implementation = TaskStageFixtures.page(.implementation)
        let implementing = try #require(
            TaskTimelinePresentation.currentRunSection(
                implementation.task, timeline: implementation.history, runTimelines: [:]))
        #expect(implementing.specificationSteps.isEmpty)
    }

    @Test func theTaskGroupHoldsTheRepositoryAndPolicyDigest() throws {
        let retry = try #require(
            TaskFixtures.defaultTasks().first { $0.task.id == TaskFixtures.retryTaskID }
        ).task
        let digest = "sha256:\(String(repeating: "a", count: 64))"
        let task = TaskTimelinePresentation.TaskIdentifiers(retry, policyDigest: digest)
        #expect(task.repository == "freeside-ai/freeside")
        #expect(
            TaskTimelinePresentation.technicalRows(task: task).map(\.label)
                == ["Task ID", "Repository", "Policy Digest"])
        #expect(TaskTimelinePresentation.technicalRows(task: task).last?.value == digest)
        let history = TaskHistoryFixtures.history(.approved)
        let groups = TaskTimelinePresentation.identifierGroups(history, task: task)
        #expect(groups.first?.owner == "Task")
        #expect(groups.first?.rows == TaskTimelinePresentation.technicalRows(task: task))
        #expect(
            TaskTimelinePresentation.identifiersSummary(history, task: task).hasPrefix("task · repo · policy · "))

        let legacy = try #require(
            TaskFixtures.defaultTasks().first { $0.task.id == TaskFixtures.legacyTaskID }
        ).task
        let bare = TaskTimelinePresentation.TaskIdentifiers(legacy, policyDigest: nil)
        #expect(bare.repository == nil)
        #expect(TaskTimelinePresentation.technicalRows(task: bare).map(\.label) == ["Task ID"])
    }

    private func thread(_ id: String, messages: Int) -> Components.Schemas.ConversationSnapshot {
        var thread = AttentionFixtures.defaultConversations()[0]
        thread.conversation.id = id
        let first = thread.conversation.messages[0]
        thread.conversation.messages = (0..<messages).map { index in
            var message = first
            message.id = "\(id)-\(index)"
            message.sequence = index + 1
            message.created_at = Date(timeIntervalSince1970: 1_799_000_000 - 60 * Double(messages - 1 - index))
            return message
        }
        return thread
    }

    private func item(
        _ id: String, _ conversation: String?, hoursOld: Double, status: Components.Schemas.ItemStatus = .resolved
    ) -> Components.Schemas.AttentionItem {
        var item = question(id, hoursOld: hoursOld).item
        item.conversation_id = conversation
        item.status = status
        return item
    }

    @Test func earlierThreadsListClosedItemsNewestFirstOnce() {
        let held = [
            "conv-lead": thread("conv-lead", messages: 2), "conv-a": thread("conv-a", messages: 2),
            "conv-b": thread("conv-b", messages: 1), "conv-open": thread("conv-open", messages: 3),
            "conv-empty": thread("conv-empty", messages: 0),
        ]
        func earlier(leadStatus: Components.Schemas.ItemStatus) -> [TaskTimelinePresentation.EarlierConversation] {
            TaskTimelinePresentation.earlierConversations(
                [
                    item("lead", "conv-lead", hoursOld: 0, status: leadStatus),
                    item("closed-lead", "conv-lead", hoursOld: 8),
                    item("a-older", "conv-a", hoursOld: 9),
                    item("b", "conv-b", hoursOld: 1),
                    item("a", "conv-a", hoursOld: 2),
                    item("open", "conv-open", hoursOld: 3, status: .open),
                    item("open-older", "conv-open", hoursOld: 7),
                    item("empty", "conv-empty", hoursOld: 4),
                    item("unheld", "conv-unheld", hoursOld: 5),
                    item("none", nil, hoursOld: 6),
                ], leadingItemID: "lead"
            ) { held[$0] }
        }
        for leadStatus in [Components.Schemas.ItemStatus.open, .resolved] {
            let listed = earlier(leadStatus: leadStatus)
            #expect(listed.map(\.conversation.conversation.id) == ["conv-b", "conv-a"])
            #expect(listed.map(\.item.id) == ["b", "a"])
        }
    }

    @Test func anEarlierThreadsFoldSaysWhichDecisionAndWhen() {
        func summary(_ status: Components.Schemas.ItemStatus, messages: Int) -> String {
            var approval = TaskStageFixtures.item(.spec_approval, id: "approval", hoursOld: 0).item
            approval.status = status
            return TaskTimelinePresentation.earlierConversationSummary(
                .init(item: approval, conversation: thread("conv", messages: messages)),
                now: now, locale: locale, timeZone: timeZone)
        }
        let approval = TaskStageFixtures.item(.spec_approval, id: "approval", hoursOld: 0).item
        #expect(AttentionDisplay.title(approval) == "Spec Approval")
        #expect(summary(.resolved, messages: 6) == "Resolved · 6 messages · Jan 3, 6:13\u{202F}PM")
        #expect(summary(.superseded, messages: 1) == "Superseded · 1 message · Jan 3, 6:13\u{202F}PM")
        #expect(summary(.dismissed, messages: 2).hasPrefix("Dismissed · 2 messages · "))
        #expect(summary(.expired, messages: 2).hasPrefix("Expired · 2 messages · "))
    }

    @Test func aRecordedDecisionLinksToItsItemOnlyWhenTheClientHoldsIt() throws {
        let script = TaskStageFixtures.script(.remediation)
        let decidedRow = { (rows: [TimelineRail.Row]) in rows.first { $0.label.contains("findings decided") } }
        let approvedRow = { (rows: [TimelineRail.Row]) in rows.first { $0.label == "Specification approved" } }

        let plain = TaskTimelinePresentation.rows(script.timeline, reviewRounds: script.reviewRounds)
        #expect(try #require(decidedRow(plain)).itemID == nil)
        #expect(try #require(approvedRow(plain)).itemID == nil)

        let decidedAt = try #require(
            script.reviewRounds[TaskStageFixtures.implementationRun]?.first?.remediation?.value1.decided_at)
        var adjudication = TaskStageFixtures.item(.finding_adjudication, id: "decided", hoursOld: 0).item
        adjudication.decided_at = decidedAt
        var approval = TaskStageFixtures.item(.spec_approval, id: "approved", hoursOld: 0).item
        approval.status = .resolved
        approval.decided_at = decidedAt
        approval.subject = .run(
            .init(
                subject_type: .run, subject_id: TaskStageFixtures.specificationRun,
                run_id: TaskStageFixtures.specificationRun, task_id: TaskStageFixtures.taskID))

        var replaced = approval
        replaced.id = "replaced"
        replaced.status = .superseded

        let linked = TaskTimelinePresentation.rows(
            script.timeline, reviewRounds: script.reviewRounds, items: [replaced, adjudication, approval])
        #expect(try #require(decidedRow(linked)).itemID == "decided")
        #expect(try #require(approvedRow(linked)).itemID == "approved")
    }

    @Test func anEventThatNamesAnItemLinksToIt() throws {
        let timeline = TaskHistoryFixtures.externallyReviewed(requested: false)
        let held = TaskStageFixtures.item(.ready_for_final_review, id: "history-ready", hoursOld: 0).item

        let linked = TaskTimelinePresentation.rows(timeline, items: [held])
        #expect(linked.contains { $0.itemID == "history-ready" })
        #expect(!TaskTimelinePresentation.rows(timeline).contains { $0.itemID != nil })
    }
}
