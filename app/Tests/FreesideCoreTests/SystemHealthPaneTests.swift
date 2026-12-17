import Foundation
import FreesideAPI
import Testing

@testable import FreesideCore

@MainActor
struct UnattendedGatePresentationTests {
    private static let now = Date(timeIntervalSince1970: 1_786_502_645)

    private func make(
        _ stops: [Components.Schemas.UnattendedStop],
        admission: Components.Schemas.UnattendedAdmission = .stopped,
        freshness: InboxStore.Freshness = .fresh,
        age: TimeInterval = 5,
        updateDrainProgress: UpdateDrainProgress? = nil,
        diagnosticCode: String? = nil
    ) -> UnattendedGatePresentation {
        .make(
            operation: .init(admission: admission, stops: stops), freshness: freshness,
            lastUpdatedAt: Self.now.addingTimeInterval(-age), now: Self.now,
            updateDrainProgress: updateDrainProgress, diagnosticCode: { _ in diagnosticCode })
    }

    @Test func startChecksReadAsCheckingInNeutral() {
        let checks = Components.Schemas.UnattendedStop(
            kind: .blocking_system_health, item_id: "checks", command_id: nil, since: Self.now)
        let gate = make([checks], diagnosticCode: "start_checks_running")
        #expect(
            gate
                == .init(
                    chip: .checking, isWax: false,
                    line: "The daemon is running its start-up checks. New work waits until they finish."))
        #expect(gate.chipLabel == "Checking")
    }

    @Test func anOpenGateReadsNeutral() {
        let gate = make([], admission: .open)
        #expect(gate == .init(chip: .open, isWax: false, line: "New unattended work is admitted."))
        #expect(gate.chipLabel == "Open")
    }

    @Test func anOperatorStopNamesItsCauseAndAge() {
        let gate = make([
            .init(
                kind: .operator_stop, item_id: "notice", command_id: "cmd",
                since: Self.now.addingTimeInterval(-2 * 3_600))
        ])
        #expect(gate == .init(chip: .stopped, isWax: true, line: "Stopped by operator decision 2h ago."))
        #expect(gate.chipLabel == "Stopped")
    }

    @Test func aBlockingStopCountsTheBlockingFindingsBelow() {
        let first = Components.Schemas.UnattendedStop(
            kind: .blocking_system_health, item_id: "finding-a", command_id: nil,
            since: Self.now.addingTimeInterval(-30 * 60))
        let older = Components.Schemas.UnattendedStop(
            kind: .blocking_system_health, item_id: "finding-b", command_id: nil,
            since: Self.now.addingTimeInterval(-2 * 3_600))
        let drain = Components.Schemas.UnattendedStop(
            kind: .update_drain, item_id: nil, command_id: nil, since: Self.now.addingTimeInterval(-86_400))

        #expect(make([first]).line == "Stopped 30m ago by 1 blocking finding below.")
        #expect(make([first, older]).line == "Stopped 2h ago by 2 blocking findings below.")
        #expect(
            make([first, drain], updateDrainProgress: .workRunning)
                == .init(
                    chip: .stopped, isWax: true,
                    line: "Stopped 30m ago by 1 blocking finding below. "
                        + "The daemon has also paused new launches for an update. Work is still running."))
        let operatorStop = Components.Schemas.UnattendedStop(
            kind: .operator_stop, item_id: "notice", command_id: "cmd",
            since: Self.now.addingTimeInterval(-3_600))
        #expect(
            make([operatorStop, first, older, drain]).line
                == "Stopped by operator decision 1h ago. "
                + "The daemon has also paused new launches for an update. 2 other stops are in force.")
        #expect(
            make([first], age: SyncCoordinator.stalenessThreshold + 1)
                == .init(
                    chip: .stopped, isWax: false,
                    line: "At the last successful refresh, stopped 30m ago by 1 blocking finding below."))
    }

    @Test func aNonCurrentSnapshotReportsTheLastKnownStateInNeutral() {
        let stale = SyncCoordinator.stalenessThreshold + 1
        let stopped = make(
            [
                .init(
                    kind: .operator_stop, item_id: "notice", command_id: "cmd",
                    since: Self.now.addingTimeInterval(-3 * 86_400))
            ],
            age: stale)
        #expect(
            stopped
                == .init(
                    chip: .stopped, isWax: false,
                    line: "At the last successful refresh, stopped by operator decision 3d ago."))

        let open = make([], admission: .open, freshness: .unreachable)
        #expect(
            open
                == .init(
                    chip: .open, isWax: false,
                    line: "At the last successful refresh, new unattended work was admitted."))
    }

    @Test func aLoneDrainNamesTheUpdateItsAgeAndItsProgress() {
        let drain = Components.Schemas.UnattendedStop(
            kind: .update_drain, item_id: nil, command_id: nil, since: Self.now.addingTimeInterval(-3_600))
        #expect(
            make([drain], updateDrainProgress: .noWorkReported)
                == .init(
                    chip: .stopped, isWax: true,
                    line: "Stopped 1h ago: the daemon has paused new launches for an update. "
                        + "It reports no running work. You can still submit tasks."))
        #expect(
            make([drain], age: SyncCoordinator.stalenessThreshold + 1, updateDrainProgress: .noWorkReported)
                == .init(
                    chip: .stopped, isWax: false,
                    line: "At the last successful refresh, stopped 1h ago: "
                        + "the daemon had paused new launches for an update."))
    }

    @Test func noSnapshotYetReadsUnknown() {
        let gate = UnattendedGatePresentation.make(
            operation: nil, freshness: .fresh, lastUpdatedAt: Self.now, now: Self.now,
            diagnosticCode: { _ in nil })
        #expect(gate == .init(chip: .unknown, isWax: false, line: "The daemon hasn't reported it yet."))
        #expect(gate.chipLabel == "Unknown")
    }
}

struct FindingRowContextTests {
    @Test func aTaskFindingNamesItsTask() {
        #expect(FindingRow.context(AttentionFixtures.heldWorkSystemHealth().item) == "Time grammar for inbox rows")
    }

    @Test func aSystemFindingNamesItsProject() {
        let item = AttentionFixtures.blockingSystemHealth().item
        #expect(FindingRow.context(item) == "owner/repo")
        #expect(FindingRow.context(item) != item.health_diagnostic?.value1.code)
    }
}

struct FindingRowMarkTests {
    @Test func onlyAnOpenBlockingFindingIsMarked() {
        let blocking = AttentionFixtures.blockingSystemHealth().item
        var unknown = blocking
        unknown.posture = .init(value1: .unknown)
        var closedBlocking = AttentionFixtures.resolvedSystemHealth().item
        closedBlocking.posture = .init(value1: .blocking)

        #expect(FindingRow.isMarkedBlocking(blocking))
        #expect(FindingRow.isMarkedBlocking(unknown))
        #expect(!FindingRow.isMarkedBlocking(AttentionFixtures.heldWorkSystemHealth().item))
        #expect(!FindingRow.isMarkedBlocking(closedBlocking))
    }
}
