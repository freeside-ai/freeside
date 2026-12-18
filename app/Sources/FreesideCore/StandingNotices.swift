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
    enum Entry: Equatable {
        case connection(InboxStore.Freshness)
        case stopped(UnattendedStoppedPresentation)
        case outOfDate
        case historyNotSaved(String)

        private var consequence: Int {
            switch self {
            case .connection: 0
            case .stopped(let stop) where stop.isCurrent && stop.cause != .startChecks: 1
            case .outOfDate: 2
            case .historyNotSaved: 3
            case .stopped: 4
            }
        }

        static func mostConsequentialFirst(_ entries: [Entry]) -> [Entry] {
            entries.sorted { $0.consequence < $1.consequence }
        }
    }

    var saveWarning: String?
    var onDismissSaveWarning: () -> Void = {}
    let freshness: InboxStore.Freshness
    let lastUpdatedAt: Date?
    var onRefresh: (@MainActor () async -> Void)?
    var onRePair: (() -> Void)?
    var operation: Components.Schemas.UnattendedOperationSnapshot?
    var updateDrainProgress: UpdateDrainProgress?
    var reason: (String) -> String? = { _ in nil }
    var diagnosticCode: (String) -> String? = { _ in nil }
    var onOpenSystemHealth: ((String?) -> Void)?
    var placement = StandingNoticePlacement.window
    @State private var isRefreshing = false
    @State var isExpanded = false
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        TimelineView(
            .periodic(from: lastUpdatedAt ?? .now, by: SyncCoordinator.stalenessThreshold)
        ) { context in
            let entries = entries(at: context.date)
            if !entries.isEmpty {
                Group {
                    if condensesToOne(entries) {
                        ViewThatFits(in: .vertical) {
                            block(entries)
                            ScrollView { block(entries) }
                        }
                    } else {
                        block(entries)
                    }
                }
                .background(
                    entries.count == 1 ? tone(entries[0]).wash : .ground2,
                    in: RoundedRectangle(cornerRadius: ReaderScale.blockRadius)
                )
                .clipShape(RoundedRectangle(cornerRadius: ReaderScale.blockRadius))
                .standingNoticeInset(placement)
                .readerTreatment()
            }
        }
    }

    private func condensesToOne(_ entries: [Entry]) -> Bool {
        placement == .window
            && (dynamicTypeSize.isAccessibilitySize || (entries.count > 1 && dynamicTypeSize >= .xLarge))
    }

    private func block(_ entries: [Entry]) -> some View {
        let condensesToOne = condensesToOne(entries)
        let shown = condensesToOne && !isExpanded ? Array(entries.prefix(1)) : entries
        return VStack(spacing: 0) {
            ForEach(Array(shown.enumerated()), id: \.offset) { index, entry in
                if index > 0 { ReaderRule().padding(.horizontal, 14) }
                notice(
                    entry, isAlone: entries.count == 1,
                    disclosure: condensesToOne && index == 0 ? disclosure(of: entries) : nil)
            }
        }
    }

    private func disclosure(of entries: [Entry]) -> StandingNotice.Disclosure {
        .init(hiddenCount: entries.count - 1, isExpanded: isExpanded) { isExpanded.toggle() }
    }

    func entries(at now: Date) -> [Entry] {
        var entries: [Entry] = []
        if FreshnessBanner.isShowing(freshness: freshness, lastUpdatedAt: lastUpdatedAt, at: now) {
            entries.append(freshness.isFailing ? .connection(freshness) : .outOfDate)
        }
        if let stop = UnattendedStoppedPresentation.make(
            operation: operation, freshness: freshness, lastUpdatedAt: lastUpdatedAt, now: now,
            updateDrainProgress: updateDrainProgress, reason: reason, diagnosticCode: diagnosticCode)
        {
            entries.append(.stopped(stop))
        }
        if let saveWarning { entries.append(.historyNotSaved(saveWarning)) }
        return Entry.mostConsequentialFirst(entries)
    }

    func isShowing(at now: Date) -> Bool { !entries(at: now).isEmpty }

    private func tone(_ entry: Entry) -> Notice.Tone {
        switch entry {
        case .connection(.unauthenticated), .historyNotSaved: .wax
        case .connection, .outOfDate: .accent
        case .stopped(let stop): stop.noticeTone
        }
    }

    private func notice(
        _ entry: Entry, isAlone: Bool, disclosure: StandingNotice.Disclosure?
    ) -> StandingNotice {
        let tone = tone(entry)
        let titleTone = isAlone || tone == .wax ? tone : .neutral
        switch entry {
        case .connection, .outOfDate:
            return StandingNotice(
                tone: titleTone, title: FreshnessBanner.title(freshness),
                sentence: FreshnessBanner.sentence(freshness), action: freshnessAction,
                disclosure: disclosure)
        case .stopped(let stop):
            return StandingNotice(
                tone: titleTone, title: stop.title, brief: stop.brief, sentence: stop.message,
                action: action(for: stop), opensPlace: true, identifier: "unattended-stopped-indicator",
                disclosure: disclosure)
        case .historyNotSaved(let warning):
            return StandingNotice(
                tone: titleTone, title: "Prompt History Wasn't Saved", sentence: warning,
                action: .init(
                    label: "Dismiss", accessibilityLabel: "Dismiss prompt history notice",
                    handler: onDismissSaveWarning),
                disclosure: disclosure)
        }
    }

    var freshnessAction: Notice.Action? {
        switch freshness {
        case .fresh, .unvalidated: refreshAction("Refresh")
        case .unreachable, .syncFailing: refreshAction("Try Again")
        case .incompatible: nil
        case .unauthenticated: onRePair.map { .init(label: "Pair Again", handler: $0) }
        }
    }

    private func refreshAction(_ label: String) -> Notice.Action? {
        onRefresh.map { refresh in
            .init(label: isRefreshing ? "Refreshing…" : label, isEnabled: !isRefreshing) {
                Task {
                    isRefreshing = true
                    await refresh()
                    isRefreshing = false
                }
            }
        }
    }

    func action(for presentation: UnattendedStoppedPresentation) -> Notice.Action? {
        guard let onOpenSystemHealth, let title = presentation.actionTitle else { return nil }
        let itemID = presentation.itemID
        return .init(label: title) { onOpenSystemHealth(itemID) }
    }
}

struct StandingDetailColumn<Content: View>: View {
    let makeNotices: () -> StandingNotices?
    let content: (CGFloat?) -> Content

    init(
        notices: @escaping @autoclosure () -> StandingNotices?,
        @ViewBuilder content: @escaping (CGFloat?) -> Content
    ) {
        makeNotices = notices
        self.content = content
    }

    var body: some View {
        let notices = makeNotices()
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
                            showing ? scale.paneMargin(compact: false).top - scale.moduleGap : 0
                        )
                        .layoutPriority(1)
                }
                content(showing ? scale.moduleGap : nil)
            }
        }
    }
}
