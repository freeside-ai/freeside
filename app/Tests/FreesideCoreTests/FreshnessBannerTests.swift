import Foundation
import FreesideAPI
import SwiftUI
import Testing

@testable import FreesideCore

@Suite @MainActor struct FreshnessBannerTests {
    @Test func rePairActionShowsOnlyForRevokedWithAHandler() {
        let states: [InboxStore.Freshness] = [
            .unvalidated,
            .fresh,
            .unreachable,
            .syncFailing,
            .incompatible(.appBelowFloor(floor: 1, daemonVersion: "1.0.0")),
            .incompatible(.daemonBelowLevel(reportedLevel: 0, daemonVersion: "1.0.0")),
            .unauthenticated,
        ]
        for state in states {
            let isRevoked: Bool
            if case .unauthenticated = state { isRevoked = true } else { isRevoked = false }

            #expect(FreshnessBanner.showsRePairAction(for: state, hasHandler: true) == isRevoked)
            #expect(!FreshnessBanner.showsRePairAction(for: state, hasHandler: false))
        }
    }

    @Test func concurrentNoticesComeInOrderOfConsequence() {
        let updated = Date(timeIntervalSince1970: 1_795_120_200)
        func titles(_ freshness: InboxStore.Freshness, after elapsed: TimeInterval) -> [String] {
            StandingNotices(
                saveWarning: "The history wasn't saved.", freshness: freshness, lastUpdatedAt: updated,
                operation: .init(
                    admission: .stopped,
                    stops: [.init(kind: .operator_stop, item_id: nil, command_id: "cmd", since: updated)])
            ).entries(at: updated.addingTimeInterval(elapsed)).map {
                switch $0 {
                case .connection, .outOfDate: FreshnessBanner.title(freshness)
                case .stopped(let stop): stop.title
                case .historyNotSaved: "History"
                }
            }
        }
        #expect(titles(.fresh, after: 1) == ["Unattended Work Paused", "History"])
        #expect(titles(.fresh, after: 120) == ["Out of Date", "History", "Unattended Work Was Paused"])
        #expect(titles(.unreachable, after: 1) == ["Daemon Unreachable", "History", "Unattended Work Was Paused"])
        #expect(titles(.unauthenticated, after: 1).first == "Device Access Revoked")
    }

    #if os(macOS)
        @Test func noticesLeaveMostOfASmallPhoneToItsContentAtTheLargestText() {
            let updated = Date()
            func height(_ freshness: InboxStore.Freshness, warning: String?, text: DynamicTypeSize) -> CGFloat {
                let host = NSHostingView(
                    rootView: StandingNotices(
                        saveWarning: warning, freshness: freshness, lastUpdatedAt: updated, onRefresh: {},
                        onRePair: {},
                        operation: .init(
                            admission: .stopped,
                            stops: [
                                .init(
                                    kind: .blocking_system_health, item_id: "item", command_id: nil,
                                    since: updated)
                            ]),
                        reason: { _ in "A finding" }, onOpenSystemHealth: { _ in }
                    )
                    .dynamicTypeSize(text)
                    .frame(width: 375))
                host.layoutSubtreeIfNeeded()
                return host.fittingSize.height
            }
            let third: CGFloat = 667 / 3
            #expect(height(.fresh, warning: nil, text: .accessibility5) < third)
            #expect(height(.unauthenticated, warning: "History wasn't saved.", text: .accessibility5) < third)
        }
    #endif

    @Test func theRevokedPaneReplacesOnlyAnEmptyDetailPane() {
        func shows(
            freshness: InboxStore.Freshness = .unauthenticated, path: [NavigationModel.Destination] = []
        ) -> Bool {
            FreesideRootView.showsRevokedPane(freshness: freshness, path: path)
        }
        #expect(shows())
        #expect(!shows(path: [.attentionItem("item-spec_approval")]))
        #expect(!shows(path: [.task("task-1")]))
        #expect(!shows(path: [.task("task-1"), .run(taskID: "task-1", runID: "run-1")]))
        for fresh in [InboxStore.Freshness.fresh, .unreachable, .syncFailing, .unvalidated] {
            #expect(!shows(freshness: fresh))
        }
    }

    @Test func confirmationNamesUnresolvedActionsMadeUnderTheOldPairing() {
        #expect(
            !FreesideRootView.rePairConfirmationMessage(pendingUnderOldPairing: 0)
                .contains("won't be retried"))
        #expect(
            FreesideRootView.rePairConfirmationMessage(pendingUnderOldPairing: 1)
                .contains("1 unresolved action made under the old pairing won't be retried"))
        #expect(
            FreesideRootView.rePairConfirmationMessage(pendingUnderOldPairing: 3)
                .contains("3 unresolved actions made under the old pairing won't be retried"))
    }

    @Test func failureCopyReportsUnconfirmedRemovalNotStillPaired() {
        #expect(FreesideRootView.rePairFailureMessage.contains("removal isn't confirmed"))
        #expect(!FreesideRootView.rePairFailureMessage.contains("so it's still paired"))
    }

    @Test func unsentActionCountExcludesAcceptedTaskStops() async throws {
        let coordinator = SyncCoordinator(
            client: APIClientFactory.mock(server: MockServer()),
            device: DeviceIdentity(deviceID: "device-mock"),
            cache: InMemoryCacheStore(), submissionDaemonID: "mock")
        await coordinator.refresh()
        let task = try #require(coordinator.tasks.first { $0.task.cancellation == nil })
        let prepared = try #require(coordinator.taskStop.prepare(taskID: task.task.id))
        let unsent = prepared.entry
        let output = try await coordinator.store.client.submitCommand(
            body: .json(prepared.entry.command))
        var accepted = prepared.entry
        accepted.receipt = try output.ok.body.json

        let completionTask = try #require(coordinator.tasks.first { TaskDisplay.offersCompletion($0.task) })
        let preparedCompletion = try #require(coordinator.taskCompletion.prepare(taskID: completionTask.task.id))
        let unsentCompletion = preparedCompletion.entry
        let completionOutput = try await coordinator.store.client.submitCommand(
            body: .json(preparedCompletion.entry.command))
        var acceptedCompletion = preparedCompletion.entry
        acceptedCompletion.receipt = try completionOutput.ok.body.json

        let deletionTask = try #require(coordinator.tasks.first { $0.task.lifecycle == .finished })
        let preparedDeletion = try #require(coordinator.taskDeletion.prepare(taskID: deletionTask.task.id))
        let unsentDeletion = preparedDeletion.entry
        let deletionOutput = try await coordinator.store.client.submitCommand(
            body: .json(preparedDeletion.entry.command))
        var acceptedDeletion = preparedDeletion.entry
        acceptedDeletion.receipt = try deletionOutput.ok.body.json

        #expect(
            FreesideRootView.unsentActionCount(
                pendingCommands: 0, pendingTaskSubmissions: 0, taskStops: [accepted],
                taskCompletions: [acceptedCompletion], taskDeletions: [acceptedDeletion]) == 0)
        #expect(
            FreesideRootView.unsentActionCount(
                pendingCommands: 0, pendingTaskSubmissions: 0, taskStops: [unsent],
                taskCompletions: [], taskDeletions: []) == 1)
        #expect(
            FreesideRootView.unsentActionCount(
                pendingCommands: 0, pendingTaskSubmissions: 0, taskStops: [],
                taskCompletions: [unsentCompletion], taskDeletions: []) == 1)
        #expect(
            FreesideRootView.unsentActionCount(
                pendingCommands: 0, pendingTaskSubmissions: 0, taskStops: [],
                taskCompletions: [], taskDeletions: [unsentDeletion]) == 1)
        #expect(
            FreesideRootView.unsentActionCount(
                pendingCommands: 2, pendingTaskSubmissions: 1, taskStops: [accepted, unsent],
                taskCompletions: [acceptedCompletion, unsentCompletion],
                taskDeletions: [acceptedDeletion, unsentDeletion]) == 6)
    }
}
