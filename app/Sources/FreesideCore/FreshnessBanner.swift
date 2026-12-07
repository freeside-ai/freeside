import SwiftUI

struct FreshnessBanner: View {
    let freshness: InboxStore.Freshness
    let lastUpdatedAt: Date?
    let onRePair: (() -> Void)?
    let placement: StandingNoticePlacement

    init(
        freshness: InboxStore.Freshness, lastUpdatedAt: Date? = nil,
        onRePair: (() -> Void)? = nil, placement: StandingNoticePlacement = .window
    ) {
        self.freshness = freshness
        self.lastUpdatedAt = lastUpdatedAt
        self.onRePair = onRePair
        self.placement = placement
    }

    static func isShowing(
        freshness: InboxStore.Freshness, lastUpdatedAt: Date?, at now: Date
    ) -> Bool {
        switch freshness {
        case .fresh, .unvalidated:
            guard let lastUpdatedAt else { return false }
            return now.timeIntervalSince(lastUpdatedAt) >= SyncCoordinator.stalenessThreshold
        case .unreachable, .syncFailing, .incompatible, .unauthenticated:
            return true
        }
    }

    static func showsRePairAction(for freshness: InboxStore.Freshness, hasHandler: Bool) -> Bool {
        guard hasHandler else { return false }
        if case .unauthenticated = freshness { return true }
        return false
    }

    var body: some View {
        TimelineView(
            .periodic(from: lastUpdatedAt ?? .now, by: SyncCoordinator.stalenessThreshold)
        ) { context in
            banner(at: context.date)
        }
    }

    @ViewBuilder
    private func banner(at now: Date) -> some View {
        switch freshness {
        case .fresh, .unvalidated:
            if Self.isShowing(freshness: freshness, lastUpdatedAt: lastUpdatedAt, at: now) {
                Notice(
                    tone: .accent, keyword: "Stale",
                    sentence: "The last successful refresh is stale; actions revalidate before use."
                )
                .standingNoticeInset(placement)
            }
        case .unreachable:
            Notice(
                tone: .accent, keyword: "Unreachable",
                sentence: "Daemon unreachable. Showing cached items; actions are disabled."
            )
            .standingNoticeInset(placement)
        case .syncFailing:
            Notice(
                tone: .accent, keyword: "Sync failing",
                sentence:
                    "Daemon is reachable but sync is failing. Showing cached items; actions are disabled."
            )
            .standingNoticeInset(placement)
        case .incompatible(let incompatibility):
            Notice(
                tone: .accent, keyword: "Update needed",
                sentence: CompatibilityWords(incompatibility: incompatibility).notice
            )
            .standingNoticeInset(placement)
        case .unauthenticated:
            Notice(
                tone: .wax, keyword: "Revoked",
                sentence:
                    "This device's access was revoked. Cached items stay readable; actions are disabled.",
                action: Self.showsRePairAction(for: freshness, hasHandler: onRePair != nil)
                    ? .init(label: "Pair Again", handler: onRePair ?? {}) : nil
            )
            .standingNoticeInset(placement)
        }
    }
}

struct LastUpdatedLabel: View {
    let lastUpdatedAt: Date?

    var body: some View {
        TimelineView(.periodic(from: lastUpdatedAt ?? .now, by: 60)) { context in
            HStack(spacing: 4) {
                Image(systemName: "clock")
                    .accessibilityHidden(true)
                Text(Self.text(for: lastUpdatedAt, at: context.date))
            }
            .font(FreesideFont.caption)
            .foregroundStyle(Self.tint(for: lastUpdatedAt, at: context.date))
            .accessibilityElement(children: .combine)
        }
    }

    static func text(for lastUpdatedAt: Date?, at now: Date) -> String {
        guard let lastUpdatedAt else { return "Not updated yet" }
        guard now.timeIntervalSince(lastUpdatedAt) >= SyncCoordinator.stalenessThreshold
        else { return "Updated recently" }
        let formatter = RelativeDateTimeFormatter()
        formatter.unitsStyle = .abbreviated
        formatter.dateTimeStyle = .numeric
        return "Updated \(formatter.localizedString(for: lastUpdatedAt, relativeTo: now))"
    }

    static func tint(for lastUpdatedAt: Date?, at now: Date) -> Color {
        guard let lastUpdatedAt else { return .accentText }
        return now.timeIntervalSince(lastUpdatedAt) >= SyncCoordinator.stalenessThreshold
            ? .accentText : .inkDim
    }
}
