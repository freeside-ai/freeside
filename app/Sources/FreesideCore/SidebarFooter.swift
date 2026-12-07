#if os(macOS)
    import SwiftUI

    struct SidebarFooter: View {
        let freshness: InboxStore.Freshness
        let lastUpdatedAt: Date?
        let onOpenSettings: () -> Void

        var body: some View {
            HStack(spacing: 8) {
                Button(action: onOpenSettings) {
                    Image(systemName: "gearshape")
                        .font(.system(size: 15, weight: .medium))
                        .foregroundStyle(Color.inkDim)
                        .frame(width: 28, height: 28)
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .help("Settings")
                .accessibilityLabel("Settings")
                .accessibilityIdentifier("settings-gear")
                Spacer(minLength: 8)
                SyncStatusDot(freshness: freshness, lastUpdatedAt: lastUpdatedAt)
            }
            .padding(.horizontal, 10)
            .padding(.vertical, 6)
            .background(Color.sidebarGround)
            .overlay(alignment: .top) {
                Rectangle().fill(Color.rule).frame(height: 1)
            }
        }
    }

    struct SyncStatusDot: View {
        let freshness: InboxStore.Freshness
        let lastUpdatedAt: Date?

        @Environment(\.accessibilityDifferentiateWithoutColor) private var differentiateWithoutColor

        enum Status: Equatable {
            case current
            case stale
            case failing
        }

        var body: some View {
            TimelineView(
                .periodic(from: lastUpdatedAt ?? .now, by: SyncCoordinator.stalenessThreshold)
            ) { context in
                let status = Self.status(
                    freshness: freshness, lastUpdatedAt: lastUpdatedAt, at: context.date)
                let summary = Self.summary(
                    freshness: freshness, lastUpdatedAt: lastUpdatedAt, at: context.date)
                mark(status)
                    .frame(width: 28, height: 28)
                    .contentShape(Rectangle())
                    .help(summary)
                    .accessibilityElement()
                    .accessibilityLabel("Sync")
                    .accessibilityValue(summary)
            }
        }

        @ViewBuilder
        private func mark(_ status: Status) -> some View {
            if differentiateWithoutColor, let symbol = Self.shapeSymbol(status) {
                Image(systemName: symbol)
                    .font(.system(size: 11, weight: .semibold))
                    .foregroundStyle(Self.tint(status))
            } else {
                Circle()
                    .fill(Self.tint(status))
                    .frame(width: 8, height: 8)
            }
        }

        static func status(
            freshness: InboxStore.Freshness, lastUpdatedAt: Date?, at now: Date
        ) -> Status {
            if freshness.isFailing { return .failing }
            guard let lastUpdatedAt,
                now.timeIntervalSince(lastUpdatedAt) < SyncCoordinator.stalenessThreshold
            else { return .stale }
            return .current
        }

        static func tint(_ status: Status) -> Color {
            switch status {
            case .current: .inkFaint
            case .stale: .accentText
            case .failing: .waxText
            }
        }

        static func shapeSymbol(_ status: Status) -> String? {
            switch status {
            case .current: nil
            case .stale: "clock.fill"
            case .failing: "exclamationmark.triangle.fill"
            }
        }

        static func summary(
            freshness: InboxStore.Freshness, lastUpdatedAt: Date?, at now: Date
        ) -> String {
            let updated = LastUpdatedLabel.text(for: lastUpdatedAt, at: now)
            guard let problem = freshness.problemLabel else { return updated }
            return "\(problem) · \(updated)"
        }
    }
#endif

extension InboxStore.Freshness {
    var problemLabel: String? {
        switch self {
        case .fresh, .unvalidated: nil
        case .unreachable: "Daemon unreachable"
        case .syncFailing: "Sync failing"
        case .incompatible(.appBelowFloor): "App needs an update"
        case .incompatible(.daemonBelowLevel): "Daemon needs an update"
        case .unauthenticated: "Device access revoked"
        }
    }

    var firstLoadFailureTitle: String? {
        switch self {
        case .fresh, .unvalidated: nil
        case .unreachable: "Can't reach the daemon"
        case .syncFailing, .incompatible, .unauthenticated: problemLabel
        }
    }
}
