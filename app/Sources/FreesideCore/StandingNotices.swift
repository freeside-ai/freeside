import FreesideAPI
import SwiftUI

enum StandingNoticePlacement {
    case window
    case detailColumn
}

extension View {
    @ViewBuilder
    func standingNoticeInset(_ placement: StandingNoticePlacement = .window) -> some View {
        switch placement {
        case .window:
            padding(.horizontal, 16).padding(.vertical, 4)
        case .detailColumn:
            let margin = DecisionCardComposition.Scale.paneMargin(compact: false)
            frame(maxWidth: DecisionCardComposition.Scale.columnCap, alignment: .leading)
                .padding(.leading, margin.leading)
                .padding(.trailing, margin.trailing)
                .padding(.top, DecisionCardComposition.Scale.moduleGap)
                .frame(maxWidth: .infinity, alignment: DecisionCardComposition.Scale.columnAlignment)
        }
    }
}

struct StandingNotices: View {
    let saveWarning: String?
    let onDismissSaveWarning: () -> Void
    let freshness: InboxStore.Freshness
    let lastUpdatedAt: Date?
    let onRePair: (() -> Void)?
    let operation: Components.Schemas.UnattendedOperationSnapshot?
    var updateDrainProgress: UpdateDrainProgress?
    let reason: (String) -> String?
    var diagnosticCode: (String) -> String? = { _ in nil }
    let onOpenSystemHealth: ((String?) -> Void)?
    var placement = StandingNoticePlacement.window

    var body: some View {
        VStack(spacing: 0) {
            if let saveWarning {
                Notice(
                    tone: .wax, keyword: "Not saved", sentence: saveWarning,
                    action: .init(label: "Dismiss", handler: onDismissSaveWarning)
                )
                .standingNoticeInset(placement)
                .accessibilityElement(children: .contain)
            }
            FreshnessBanner(
                freshness: freshness, lastUpdatedAt: lastUpdatedAt, onRePair: onRePair,
                placement: placement)
            UnattendedStoppedIndicator(
                operation: operation, freshness: freshness, lastUpdatedAt: lastUpdatedAt,
                updateDrainProgress: updateDrainProgress,
                reason: reason, diagnosticCode: diagnosticCode, onOpenSystemHealth: onOpenSystemHealth,
                placement: placement)
        }
    }

    func isShowing(at now: Date) -> Bool {
        saveWarning != nil
            || FreshnessBanner.isShowing(freshness: freshness, lastUpdatedAt: lastUpdatedAt, at: now)
            || UnattendedStoppedPresentation.make(
                operation: operation, freshness: freshness, lastUpdatedAt: lastUpdatedAt,
                now: now, reason: reason, diagnosticCode: diagnosticCode) != nil
    }
}

struct StandingDetailColumn<Content: View>: View {
    let notices: StandingNotices?
    @ViewBuilder let content: (CGFloat?) -> Content

    var body: some View {
        TimelineView(
            .periodic(from: notices?.lastUpdatedAt ?? .now, by: SyncCoordinator.stalenessThreshold)
        ) { context in
            let scale = DecisionCardComposition.Scale.self
            let showing = notices?.isShowing(at: context.date) ?? false
            VStack(spacing: 0) {
                if let notices {
                    notices
                        .padding(
                            .top,
                            showing ? scale.paneMargin(compact: false).top - scale.moduleGap : 0)
                }
                content(showing ? scale.moduleGap : nil)
            }
        }
    }
}
