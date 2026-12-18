import FreesideAPI
import SwiftUI

struct UnattendedGatePresentation: Equatable {
    enum Chip: Equatable {
        case open
        case stopped
        case checking
        case unknown
    }

    let chip: Chip
    let isWax: Bool
    let line: String

    var wordColor: Color {
        switch chip {
        case .open: .waterText
        case .stopped: isWax ? .waxText : .ink
        case .checking, .unknown: .inkDim
        }
    }

    var chipLabel: String {
        switch chip {
        case .open: "Open"
        case .stopped: "Stopped"
        case .checking: "Checking"
        case .unknown: "Unknown"
        }
    }

    @MainActor
    static func make(
        operation: Components.Schemas.UnattendedOperationSnapshot?,
        freshness: InboxStore.Freshness,
        lastUpdatedAt: Date?,
        now: Date,
        updateDrainProgress: UpdateDrainProgress? = nil,
        diagnosticCode: (String) -> String?
    ) -> Self {
        guard let operation else {
            return .init(chip: .unknown, isWax: false, line: "The daemon hasn't reported it yet.")
        }
        guard
            let stop = UnattendedStoppedPresentation.make(
                operation: operation, freshness: freshness, lastUpdatedAt: lastUpdatedAt, now: now,
                updateDrainProgress: updateDrainProgress, reason: { _ in nil }, diagnosticCode: diagnosticCode)
        else {
            let isCurrent = UnattendedStoppedPresentation.isCurrent(
                freshness: freshness, lastUpdatedAt: lastUpdatedAt, now: now)
            return .init(
                chip: .open, isWax: false,
                line: isCurrent
                    ? "New unattended work is admitted."
                    : "At the last successful refresh, new unattended work was admitted.")
        }
        let lead = stop.isCurrent ? "Stopped" : "At the last successful refresh, stopped"
        func age(_ since: Date?) -> String {
            since.map { " " + AttentionDisplay.relativeRowTime($0, now: now) + " ago" } ?? ""
        }
        let line: String
        var otherStops = stop.additionalStops
        switch stop.cause {
        case .blockingFinding:
            let blocking = operation.stops.filter { $0.kind == .blocking_system_health }
            let findings = blocking.count == 1 ? "finding" : "findings"
            line = lead + age(blocking.compactMap(\.since).min()) + " by \(blocking.count) blocking \(findings) below."
            otherStops -= blocking.count - 1
        case .operatorStop:
            line = lead + " by operator decision" + age(stop.since) + "."
        case .startChecks:
            return .init(chip: .checking, isWax: false, line: stop.message)
        case .updateDrain:
            line =
                lead + age(stop.since)
                + ": the daemon \(stop.isCurrent ? "has" : "had") paused new launches for an update."
                + stop.drainDetail
        case .unspecified:
            line = lead + age(stop.since) + "."
        }
        return .init(
            chip: .stopped, isWax: stop.isCurrent, line: line + stop.trailingSentences(otherStops: otherStops))
    }
}

struct SystemHealthPane: View {
    let findings: SystemHealthFindings
    let operation: Components.Schemas.UnattendedOperationSnapshot?
    let updateDrainProgress: UpdateDrainProgress?
    let freshness: InboxStore.Freshness
    let lastUpdatedAt: Date?
    var client: SettingsClient = .current
    let openFinding: (String) -> Void
    @State private var preferences: ListSectionPreferences
    @Environment(\.pinnedNow) private var pinnedNow

    init(
        findings: SystemHealthFindings, operation: Components.Schemas.UnattendedOperationSnapshot?,
        updateDrainProgress: UpdateDrainProgress?,
        freshness: InboxStore.Freshness, lastUpdatedAt: Date?, client: SettingsClient = .current,
        openFinding: @escaping (String) -> Void, preferences: ListSectionPreferences
    ) {
        self.findings = findings
        self.operation = operation
        self.updateDrainProgress = updateDrainProgress
        self.freshness = freshness
        self.lastUpdatedAt = lastUpdatedAt
        self.client = client
        self.openFinding = openFinding
        _preferences = State(initialValue: preferences)
    }

    var body: some View {
        if let pinnedNow {
            content(at: pinnedNow)
        } else {
            TimelineView(.periodic(from: .now, by: 60)) { context in
                content(at: context.date)
            }
        }
    }

    private func content(at now: Date) -> some View {
        VStack(alignment: .leading, spacing: SettingsPaneInsets.sectionSpacing(client)) {
            SettingsPaneHead(title: "System Health", line: "Findings about this daemon.")
            gateSection(at: now)
            SettingsSection(keyword: "Open Findings") {
                if findings.open.isEmpty {
                    Text("No open findings.")
                        .font(FreesideFont.readerContext)
                        .foregroundStyle(Color.inkDim)
                } else {
                    findingGroup(findings.open, now: now)
                }
            }
            if !findings.closed.isEmpty {
                history(at: now)
            }
        }
    }

    private func gateSection(at now: Date) -> some View {
        let gate = UnattendedGatePresentation.make(
            operation: operation, freshness: freshness, lastUpdatedAt: lastUpdatedAt, now: now,
            updateDrainProgress: updateDrainProgress,
            diagnosticCode: { itemID in
                findings.open.first(where: { $0.id == itemID })?.health_diagnostic?.value1.code
            })
        return SettingsSection(keyword: "Unattended Operation") {
            SettingsGroup(["gate"]) { _ in
                SettingsRow(label: "Admission", line: gate.line) {
                    Text(gate.chipLabel)
                        .font(FreesideFont.readerHeading)
                        .foregroundStyle(gate.wordColor)
                }
            }
        }
    }

    private func history(at now: Date) -> some View {
        VStack(alignment: .leading, spacing: 9) {
            ListSectionHead(
                title: "History", count: findings.closed.count,
                isExpanded: Bindable(preferences).systemHealthHistoryExpanded)
            if preferences.systemHealthHistoryExpanded {
                findingGroup(findings.closed, now: now)
            }
        }
    }

    private func findingGroup(_ items: [Components.Schemas.AttentionItem], now: Date) -> some View {
        SettingsGroup(elements: items, id: \.id) { item in
            Button {
                openFinding(item.id)
            } label: {
                FindingRow(
                    item: item, now: now, isFirst: item.id == items.first?.id,
                    isLast: item.id == items.last?.id)
            }
            .buttonStyle(.plain)
        }
    }
}

struct FindingRow: View {
    static let ruleWidth: CGFloat = 3
    static let ruleInset: CGFloat = 1
    static let chevronTrailingPadding: CGFloat = 14
    static let groupCornerRadius: CGFloat = 8

    let item: Components.Schemas.AttentionItem
    let now: Date
    var isFirst = false
    var isLast = false
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Environment(\.readerTreatment) private var readerTreatment

    static func isMarkedBlocking(_ item: Components.Schemas.AttentionItem) -> Bool {
        item.status == .open && SystemHealthFindings.isBlocking(item)
    }

    var body: some View {
        let marked = Self.isMarkedBlocking(item)
        HStack(alignment: .center, spacing: 0) {
            row(marked: marked)
            Text("›")
                .font(readerTreatment ? FreesideFont.readerBody : FreesideFont.factLabel)
                .foregroundStyle(readerTreatment ? Color.inkDim : Color.accentText)
                .padding(.trailing, readerTreatment ? 0 : Self.chevronTrailingPadding)
                .accessibilityHidden(true)
        }
        .background {
            if marked, !readerTreatment {
                Rectangle()
                    .fill(Color.waxText)
                    .frame(width: Self.ruleWidth)
                    .padding(.leading, Self.ruleInset)
                    .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .leading)
                    .clipShape(
                        UnevenRoundedRectangle(
                            topLeadingRadius: isFirst ? Self.groupCornerRadius : 0,
                            bottomLeadingRadius: isLast ? Self.groupCornerRadius : 0)
                    )
                    .accessibilityHidden(true)
            }
        }
        .contentShape(Rectangle())
    }

    private func row(marked: Bool) -> some View {
        SidebarRow(
            keyword: .init(
                text: SystemHealthFindings.keyword(item), color: marked ? .waxText : .inkDim, isStrong: marked,
                effect: SystemHealthFindings.effect(item)),
            time: time, grouped: !readerTreatment
        ) {
            EmptyView()
        } title: {
            VStack(alignment: .leading, spacing: 3) {
                Text(AttentionDisplay.findingName(item))
                    .font(FreesideFont.rowTitle)
                    .foregroundStyle(Color.ink)
                    .lineLimit(dynamicTypeSize.isAccessibilitySize ? nil : 2)
                if !item.reason.isEmpty {
                    Text(item.reason)
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.inkDim)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        } context: {
            SidebarRowContext(text: Self.context(item))
        } closing: {
            EmptyView()
        }
    }

    static func context(_ item: Components.Schemas.AttentionItem) -> String {
        let context = AttentionDisplay.rowContext(item)
        return (context.workUnit ?? context.project).value
    }

    private var time: SidebarRowTime? {
        if item.status == .open {
            return AttentionDisplay.relativeRowTime(item, now: now).map {
                SidebarRowTime(text: $0, exact: AttentionDisplay.exactRowTimestamp(item, now: now))
            }
        }
        return SystemHealthFindings.closedAt(item).map {
            SidebarRowTime(
                text: AttentionDisplay.relativeRowTime($0, now: now), exact: $0.formatted(.iso8601))
        }
    }
}

struct SystemHealthCardSeat: View {
    static let cardTopMargin: CGFloat = 10

    let itemID: String
    let store: InboxStore
    let onBack: () -> Void
    var onSelectItem: (String) -> Void = { _ in }
    var tasks: [Components.Schemas.TaskSnapshot] = []
    var onSelectTask: (String) -> Void = { _ in }
    var rendersInteractiveControls = true
    @Environment(\.pinnedNow) private var pinnedNow
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Button(action: onBack) {
                Text("‹ System Health")
                    .font(FreesideFont.readerHeading)
                    .foregroundStyle(Color.ink)
                    .readerTapTarget()
            }
            .buttonStyle(.plain)
            .freesideFocusRing(cornerRadius: 4)
            .accessibilityLabel("Back to System Health")
            .padding(.top, SettingsPaneInsets.grammar(.mac).top)
            .padding(.leading, DecisionCardComposition.Scale.paneMargin(compact: false).leading)
            card
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
    }

    @ViewBuilder private var card: some View {
        if rendersInteractiveControls {
            DecisionDetailView(
                store: store, itemID: itemID, findingReasonPreferences: .shared,
                topMargin: Self.cardTopMargin, onSelectItem: onSelectItem, tasks: tasks,
                onSelectTask: onSelectTask
            )
            .id(itemID)
        } else if let item = store.snapshotsByID[itemID]?.item {
            DecisionDetailView(
                store: store, itemID: itemID, loadsAttachments: false, showsValidationProgress: false,
                now: pinnedNow ?? .now, tasks: tasks
            )
            .screenshotCard(item, at: dynamicTypeSize, topMargin: Self.cardTopMargin)
        }
    }
}
