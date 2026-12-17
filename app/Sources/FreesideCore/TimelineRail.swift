import FreesideAPI
import FreesideModel
import SwiftUI

struct TimelineRail: View {
    struct Row: Equatable {
        enum Kind: Equatable {
            case event
            case failure
            case stageStart(Components.Schemas.StageName?)
        }

        let kind: Kind
        let label: String
        let recordedAt: Date?
        var context: String?
        var explanation: String?
        var isNewest = false
        var itemID: String?

        init(
            kind: Kind, label: String, recordedAt: Date?, context: String? = nil, explanation: String? = nil,
            isNewest: Bool = false, itemID: String? = nil
        ) {
            self.kind = kind
            self.label = label
            self.recordedAt = recordedAt
            self.context = context
            self.explanation = explanation
            self.isNewest = isNewest
            self.itemID = itemID
        }

        var isStageStart: Bool {
            if case .stageStart = kind { true } else { false }
        }
    }

    let rows: [Row]
    var onOpenItem: ((String) -> Void)? = nil
    var rowMarker: ((String) -> AnyView)? = nil
    var identifiesRows = false
    var explanationFold: ((Row) -> Binding<Bool>)? = nil
    @State private var hoveredRow: Int?
    @Environment(\.timeZone) private var timeZone
    @Environment(\.locale) private var locale
    @Environment(\.pinnedNow) private var pinnedNow
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    private static let railGap: CGFloat = 10
    private static let railGapUnderStageStart: CGFloat = 18
    private static let connectorReach: CGFloat = 2000

    nonisolated static func holdKeys(_ rows: [Row]) -> [String] {
        var seen: [String: Int] = [:]
        return rows.reversed().map { row in
            let content = [
                "\(row.kind)", row.label, row.recordedAt.map { "\($0.timeIntervalSince1970)" } ?? "-",
                row.context ?? "-", row.explanation ?? "-",
            ].joined(separator: "|")
            let count = seen[content, default: 0]
            seen[content] = count + 1
            return "\(content)#\(count)"
        }.reversed()
    }

    nonisolated static func dayStarts(_ rows: [Row], calendar: Calendar) -> [Date?] {
        var day: Date?
        return rows.map { row in
            guard let recordedAt = row.recordedAt else { return nil }
            if let day, calendar.isDate(day, inSameDayAs: recordedAt) { return nil }
            day = recordedAt
            return recordedAt
        }
    }

    nonisolated static func spokenLabel(
        _ row: Row, showsExplanation: Bool, now: Date, locale: Locale, timeZone: TimeZone
    ) -> String {
        [
            row.label, row.context, showsExplanation ? row.explanation : nil,
            row.recordedAt.map { FreesideFormat.shortTime($0, now: now, locale: locale, timeZone: timeZone) }
                ?? "Date not recorded",
        ].compactMap { $0 }.joined(separator: ", ")
    }

    private var now: Date { pinnedNow ?? Date() }

    private var stacksTimes: Bool { dynamicTypeSize.isAccessibilitySize }

    private var calendar: Calendar {
        var calendar = locale.calendar
        calendar.timeZone = timeZone
        return calendar
    }

    var body: some View {
        let keys = rowMarker == nil && !identifiesRows ? [] : Self.holdKeys(rows)
        let days = Self.dayStarts(rows, calendar: calendar)
        let widestTime = rows.map(clock).max { $0.count < $1.count } ?? ""
        DatedRailLayout(stacksDays: stacksTimes) {
            ForEach(Array(rows.enumerated()), id: \.offset) { index, row in
                let endsDay = index == rows.count - 1 || days[index + 1] != nil
                let fold = explanationFold.flatMap { Self.folds(row) ? $0(row) : nil }
                if let day = days[index] {
                    Text(FreesideFormat.shortDate(day, now: now, locale: locale, timeZone: timeZone))
                        .font(FreesideFont.readerHeading)
                        .foregroundStyle(Color.ink)
                        .accessibilityAddTraits(.isHeader)
                        .layoutValue(key: DatedRailLayout.IsDay.self, value: true)
                }
                rowContent(
                    row, index: index, startsDay: index == 0 || days[index] != nil, endsDay: endsDay,
                    widestTime: widestTime, fold: fold
                )
                .padding(.bottom, endsDay ? 0 : row.isStageStart ? Self.railGapUnderStageStart : Self.railGap)
                .clipped()
                .background(alignment: .top) {
                    if let rowMarker, index < keys.count { rowMarker(keys[index]) }
                }
                .rowID(identifiesRows && index < keys.count ? keys[index] : nil)
            }
        }
    }

    nonisolated static func folds(_ row: Row) -> Bool {
        row.explanation != nil && row.kind != .failure
    }

    @ViewBuilder
    private func rowContent(
        _ row: Row, index: Int, startsDay: Bool, endsDay: Bool, widestTime: String, fold: Binding<Bool>?
    ) -> some View {
        if let fold {
            Button {
                fold.wrappedValue.toggle()
            } label: {
                line(
                    row, startsDay: startsDay, endsDay: endsDay, widestTime: widestTime,
                    disclosure: fold.wrappedValue ? .open : .closed
                )
                .contentShape(Rectangle())
                .background {
                    RoundedRectangle(cornerRadius: 4)
                        .fill(Color.hover)
                        .opacity(hoveredRow == index ? 1 : 0)
                }
            }
            .buttonStyle(.plain)
            .freesideFocusRing(cornerRadius: 4)
            .copyMenu {
                Button("Copy event") { Clipboard.copy(row.label) }
                if let explanation = row.explanation {
                    Button("Copy reason") { Clipboard.copy(explanation) }
                }
            }
            .onHover { hovering in
                if hovering {
                    hoveredRow = index
                } else if hoveredRow == index {
                    hoveredRow = nil
                }
            }
            .accessibilityElement(children: .combine)
            .accessibilityLabel(spokenLabel(row, showsExplanation: fold.wrappedValue))
            .accessibilityValue(fold.wrappedValue ? "Expanded" : "Collapsed")
            .accessibilityHint(fold.wrappedValue ? "Hides why it happened." : "Shows why it happened.")
        } else {
            line(row, startsDay: startsDay, endsDay: endsDay, widestTime: widestTime, disclosure: nil)
                .accessibilityElement(children: .combine)
                .accessibilityLabel(spokenLabel(row, showsExplanation: true))
        }
    }

    private func spokenLabel(_ row: Row, showsExplanation: Bool) -> String {
        Self.spokenLabel(row, showsExplanation: showsExplanation, now: now, locale: locale, timeZone: timeZone)
    }

    private func line(
        _ row: Row, startsDay: Bool, endsDay: Bool, widestTime: String, disclosure: ChronologyMarker.Disclosure?
    ) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 10) {
            if !stacksTimes {
                ZStack(alignment: .trailing) {
                    Text(widestTime)
                        .font(FreesideFont.trailingSummary)
                        .hidden()
                        .accessibilityHidden(true)
                    time(row)
                }
                .fixedSize()
            }
            ChronologyMarker(kind: Self.marker(row), disclosure: disclosure)
                .background { connector(above: !startsDay, below: !endsDay) }
                .alignmentGuide(.firstTextBaseline) { $0[.bottom] - 1 }
            VStack(alignment: .leading, spacing: 2) {
                label(row)
                if stacksTimes { time(row) }
                if disclosure != .closed, let explanation = row.explanation {
                    Text(explanation)
                        .font(FreesideFont.readerContext)
                        .foregroundStyle(Color.inkDim)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    nonisolated static func marker(_ row: Row) -> ChronologyMarker.Kind {
        switch row.kind {
        case .stageStart: .stageStart
        case .failure: .failure
        case .event: row.isNewest ? .current : .prior
        }
    }

    private func connector(above: Bool, below: Bool) -> some View {
        let offset = (Self.connectorReach + ChronologyMarker.diameter) / 2
        return ZStack {
            if above { connectorHalf.offset(y: -offset) }
            if below { connectorHalf.offset(y: offset) }
        }
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }

    private var connectorHalf: some View {
        Rectangle()
            .fill(Color.milestoneConnector)
            .frame(width: 2, height: Self.connectorReach)
    }

    private func label(_ row: Row) -> some View {
        VStack(alignment: .leading, spacing: 2) {
            if let itemID = row.itemID, let onOpenItem {
                Button {
                    onOpenItem(itemID)
                } label: {
                    Text("\(row.label) \(Text("\u{203A}").foregroundStyle(Color.inkDim))")
                        .font(FreesideFont.eventTitle)
                        .foregroundStyle(row.kind == .failure ? Color.waxText : .ink)
                        .accessibilityLabel(row.label)
                        .multilineTextAlignment(.leading)
                        .fixedSize(horizontal: false, vertical: true)
                }
                .buttonStyle(.plain)
            } else {
                Text(row.label)
                    .font(FreesideFont.eventTitle)
                    .foregroundStyle(Self.labelColor(row))
                    .fixedSize(horizontal: false, vertical: true)
            }
            if let context = row.context {
                Text(context)
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    private static func labelColor(_ row: Row) -> Color {
        switch row.kind {
        case .failure: .waxText
        case .stageStart: .ink
        case .event: row.isNewest ? .ink : .inkDim
        }
    }

    private func clock(_ row: Row) -> String {
        row.recordedAt.map { FreesideFormat.clockTime($0, locale: locale, timeZone: timeZone) } ?? "Undated"
    }

    @ViewBuilder
    private func time(_ row: Row) -> some View {
        let text = Text(clock(row))
            .font(FreesideFont.trailingSummary)
            .foregroundStyle(Color.inkDim)
        if let recordedAt = row.recordedAt {
            text.exactInstant(recordedAt)
        } else {
            text
        }
    }
}

private struct DatedRailLayout: Layout {
    struct IsDay: LayoutValueKey {
        static let defaultValue = false
    }

    private static let dayColumnFrom: CGFloat = 520
    private static let columnGap: CGFloat = 14
    private static let headingGap: CGFloat = 8
    private static let dayGap: CGFloat = 18

    let stacksDays: Bool

    private struct Plan {
        var origins: [CGPoint] = []
        var size = CGSize.zero
        var contentWidth: CGFloat?
    }

    private func plan(_ proposal: ProposedViewSize, _ subviews: Subviews) -> Plan {
        let dayWidth = subviews.filter { $0[IsDay.self] }.map { $0.sizeThatFits(.unspecified).width }.max()
        let besideDays = !stacksDays && (proposal.width ?? .infinity) >= Self.dayColumnFrom
        let indent = besideDays ? dayWidth.map { $0 + Self.columnGap } ?? 0 : 0
        var plan = Plan()
        plan.contentWidth = proposal.width.map { max(0, $0 - indent) }
        let content = ProposedViewSize(width: plan.contentWidth, height: nil)
        var y: CGFloat = 0
        for index in subviews.indices {
            let subview = subviews[index]
            if subview[IsDay.self] {
                if index > 0 { y += Self.dayGap }
                let day = subview.dimensions(in: besideDays ? .unspecified : content)
                if besideDays, index + 1 < subviews.endIndex {
                    let row = subviews[index + 1].dimensions(in: content)
                    let drop = row[.firstTextBaseline] - day[.firstTextBaseline]
                    plan.origins.append(CGPoint(x: 0, y: y + max(0, drop)))
                    y += max(0, -drop)
                } else {
                    plan.origins.append(CGPoint(x: 0, y: y))
                    y += day.height + Self.headingGap
                }
                plan.size.width = max(plan.size.width, day.width)
            } else {
                let size = subview.sizeThatFits(content)
                plan.origins.append(CGPoint(x: indent, y: y))
                y += size.height
                plan.size.width = max(plan.size.width, indent + size.width)
            }
        }
        plan.size.height = y
        return plan
    }

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        plan(proposal, subviews).size
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        let plan = plan(ProposedViewSize(width: bounds.width, height: nil), subviews)
        for (subview, origin) in zip(subviews, plan.origins) {
            subview.place(
                at: CGPoint(x: bounds.minX + origin.x, y: bounds.minY + origin.y), anchor: .topLeading,
                proposal: subview[IsDay.self]
                    ? .unspecified : ProposedViewSize(width: plan.contentWidth, height: nil))
        }
    }
}

extension View {
    @ViewBuilder
    fileprivate func rowID(_ id: String?) -> some View {
        if let id { self.id(id) } else { self }
    }
}
