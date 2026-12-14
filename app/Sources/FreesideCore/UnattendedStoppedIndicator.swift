import FreesideAPI
import SwiftUI

struct UnattendedStoppedPresentation: Equatable {
    enum Cause: Equatable {
        case operatorStop
        case blockingFinding
        case startChecks
        case unspecified
    }

    static let startChecksDiagnostic = "start_checks_running"

    let cause: Cause
    let itemID: String?
    let additionalStops: Int
    let isCurrent: Bool

    @MainActor
    static func make(
        operation: Components.Schemas.UnattendedOperationSnapshot?,
        freshness: InboxStore.Freshness,
        lastUpdatedAt: Date?,
        now: Date,
        reason: (String) -> String?,
        diagnosticCode: (String) -> String?
    ) -> Self? {
        guard let operation, operation.admission == .stopped || !operation.stops.isEmpty
        else { return nil }
        let first = operation.stops.first
        let cause: Cause
        switch first?.kind {
        case .operator_stop: cause = .operatorStop
        case .blocking_system_health:
            let runsStartChecks =
                operation.stops.count == 1
                && first?.item_id.flatMap(diagnosticCode) == startChecksDiagnostic
            cause = runsStartChecks ? .startChecks : .blockingFinding
        case .update_drain?, .unknown?, nil: cause = .unspecified
        }
        let itemIsOpen = first?.item_id.flatMap(reason) != nil
        return .init(
            cause: cause,
            itemID: itemIsOpen ? first?.item_id : nil,
            additionalStops: max(0, operation.stops.count - 1),
            isCurrent: isCurrent(freshness: freshness, lastUpdatedAt: lastUpdatedAt, now: now))
    }

    @MainActor
    static func isCurrent(freshness: InboxStore.Freshness, lastUpdatedAt: Date?, now: Date) -> Bool {
        let withinThreshold =
            lastUpdatedAt.map {
                now.timeIntervalSince($0) < SyncCoordinator.stalenessThreshold
            } ?? false
        return freshness == .fresh && withinThreshold
    }

    var keyword: String { cause == .startChecks ? "Checking" : "Stopped" }

    var tone: Notice.Tone { isCurrent && cause != .startChecks ? .wax : .neutral }

    var message: String {
        var text: String
        switch (cause, isCurrent) {
        case (.operatorStop, true):
            text = "Unattended operation is stopped by operator decision."
        case (.operatorStop, false):
            text =
                "At the last successful refresh, "
                + "unattended operation was stopped by operator decision."
        case (.blockingFinding, true):
            text = "Unattended operation is stopped by a system health finding."
        case (.blockingFinding, false):
            text =
                "At the last successful refresh, "
                + "unattended operation was stopped by a system health finding."
        case (.startChecks, true):
            text =
                "The daemon is running its start-up checks. "
                + "New work waits until they finish."
        case (.startChecks, false):
            text =
                "At the last successful refresh, "
                + "the daemon was running its start-up checks."
        case (.unspecified, true):
            text = "Unattended operation is stopped."
        case (.unspecified, false):
            text = "At the last successful refresh, unattended operation was stopped."
        }
        if additionalStops == 1 {
            text += " 1 other stop is in force."
        } else if additionalStops > 1 {
            text += " \(additionalStops) other stops are in force."
        }
        return text
    }

    var actionTitle: String? {
        guard cause != .startChecks else { return nil }
        guard itemID != nil else { return "Open System Health" }
        return cause == .operatorStop ? "Review to Resume" : "Open Finding"
    }
}

struct UnattendedStoppedIndicator: View {
    let operation: Components.Schemas.UnattendedOperationSnapshot?
    let freshness: InboxStore.Freshness
    let lastUpdatedAt: Date?
    let reason: (String) -> String?
    var diagnosticCode: (String) -> String? = { _ in nil }
    let onOpenSystemHealth: ((String?) -> Void)?
    var placement = StandingNoticePlacement.window

    var body: some View {
        TimelineView(
            .periodic(from: lastUpdatedAt ?? .now, by: SyncCoordinator.stalenessThreshold)
        ) { context in
            if let presentation = UnattendedStoppedPresentation.make(
                operation: operation, freshness: freshness,
                lastUpdatedAt: lastUpdatedAt, now: context.date, reason: reason,
                diagnosticCode: diagnosticCode)
            {
                row(presentation)
            }
        }
    }

    private func row(_ presentation: UnattendedStoppedPresentation) -> some View {
        Notice(
            tone: presentation.tone, keyword: presentation.keyword, sentence: presentation.message,
            action: action(for: presentation)
        )
        .standingNoticeInset(placement)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("unattended-stopped-indicator")
    }

    func action(for presentation: UnattendedStoppedPresentation) -> Notice.Action? {
        guard let onOpenSystemHealth, let title = presentation.actionTitle else { return nil }
        let itemID = presentation.itemID
        return .init(label: title) { onOpenSystemHealth(itemID) }
    }
}

extension InboxStore {
    func openItemReason(_ itemID: String) -> String? {
        guard let item = snapshotsByID[itemID]?.item, item.status == .open else { return nil }
        return item.reason
    }

    func openItemDiagnosticCode(_ itemID: String) -> String? {
        guard let item = snapshotsByID[itemID]?.item, item.status == .open else { return nil }
        return item.health_diagnostic?.value1.code
    }
}

extension SyncCoordinator {
    public var openFindingCount: Int? {
        guard store.loadState == .loaded else { return nil }
        return SystemHealthFindings(open: store.openSnapshots, closed: []).openCount
    }

    func unattendedStoppedPresentation(at now: Date) -> UnattendedStoppedPresentation? {
        UnattendedStoppedPresentation.make(
            operation: unattendedOperation, freshness: store.freshness,
            lastUpdatedAt: lastUpdatedAt, now: now,
            reason: { [store] in store.openItemReason($0) },
            diagnosticCode: { [store] in store.openItemDiagnosticCode($0) })
    }

    public func unattendedStoppedMessage(at now: Date = .now) -> String? {
        guard let presentation = unattendedStoppedPresentation(at: now),
            presentation.cause != .startChecks
        else { return nil }
        return presentation.message
    }
}

#if os(macOS)
    extension DaemonMenuPanel.StoppedNotice {
        @MainActor
        public init?(coordinator: SyncCoordinator, now: Date = .now) {
            guard let presentation = coordinator.unattendedStoppedPresentation(at: now) else { return nil }
            if presentation.cause == .startChecks {
                self.init(startChecksSentence: presentation.message)
            } else {
                self.init(
                    sentence: presentation.message,
                    actionTitle: presentation.actionTitle,
                    itemID: presentation.itemID)
            }
        }
    }
#endif
