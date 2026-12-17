import SwiftUI

@MainActor enum FreshnessBanner {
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

    static func title(_ freshness: InboxStore.Freshness) -> String {
        switch freshness {
        case .fresh, .unvalidated: "Out of Date"
        case .unreachable: "Daemon Unreachable"
        case .syncFailing: "Couldn't Refresh"
        case .incompatible(let incompatibility): CompatibilityWords(incompatibility: incompatibility).title
        case .unauthenticated: "Device Access Revoked"
        }
    }

    static func sentence(_ freshness: InboxStore.Freshness) -> String {
        switch freshness {
        case .fresh, .unvalidated:
            "The last successful refresh is stale. Freeside rechecks before applying an action."
        case .unreachable:
            "Showing your last saved tasks. Actions are off until the daemon answers."
        case .syncFailing:
            "The daemon answers, but syncing failed. Showing your last saved tasks; actions are off until it works."
        case .incompatible(let incompatibility):
            CompatibilityWords(incompatibility: incompatibility).notice
        case .unauthenticated:
            "Saved tasks stay readable. Actions are off until you pair this device again."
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
