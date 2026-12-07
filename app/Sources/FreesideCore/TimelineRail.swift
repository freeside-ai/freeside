import FreesideAPI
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

    var body: some View {
        let keys = rowMarker == nil && !identifiesRows ? [] : Self.holdKeys(rows)
        VStack(alignment: .leading, spacing: 0) {
            ForEach(Array(rows.enumerated()), id: \.offset) { index, row in
                let isLast = index == rows.count - 1
                let fold = explanationFold.flatMap { Self.folds(row) ? $0(row) : nil }
                rowContent(row, index: index, isLast: isLast, fold: fold)
                    .padding(.bottom, isLast ? 0 : row.isStageStart ? Self.railGapUnderStageStart : Self.railGap)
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
    private func rowContent(_ row: Row, index: Int, isLast: Bool, fold: Binding<Bool>?) -> some View {
        if let fold {
            Button {
                fold.wrappedValue.toggle()
            } label: {
                line(row, index: index, isLast: isLast, disclosure: fold.wrappedValue ? .open : .closed)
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
            .accessibilityValue(fold.wrappedValue ? "Expanded" : "Collapsed")
            .accessibilityHint(fold.wrappedValue ? "Hides why it happened." : "Shows why it happened.")
        } else {
            line(row, index: index, isLast: isLast, disclosure: nil)
                .accessibilityElement(children: .combine)
        }
    }

    private func line(
        _ row: Row, index: Int, isLast: Bool, disclosure: ChronologyMarker.Disclosure?
    ) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            ChronologyMarker(kind: Self.marker(row), disclosure: disclosure)
                .background { connector(above: index > 0, below: !isLast) }
                .alignmentGuide(.firstTextBaseline) { $0[.bottom] - 1 }
            VStack(alignment: .leading, spacing: 2) {
                ViewThatFits(in: .horizontal) {
                    HStack(alignment: .firstTextBaseline, spacing: 8) {
                        label(row)
                        Spacer(minLength: 8)
                        time(row)
                    }
                    VStack(alignment: .leading, spacing: 4) {
                        label(row)
                        time(row)
                    }
                }
                if disclosure != .closed, let explanation = row.explanation {
                    Text(explanation)
                        .font(FreesideFont.trailingSummary)
                        .foregroundStyle(Color.inkDim)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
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
                    FreesideLink(
                        title: row.label,
                        face: FreesideFont.eventTitle
                    )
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
                    .font(FreesideFont.trailingSummary)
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

    @ViewBuilder
    private func time(_ row: Row) -> some View {
        if let recordedAt = row.recordedAt {
            Text(
                FreesideFormat.shortTime(
                    recordedAt, now: pinnedNow ?? Date(), locale: locale, timeZone: timeZone)
            )
            .font(FreesideFont.trailingSummary)
            .foregroundStyle(Color.inkDim)
            .exactInstant(recordedAt)
        }
    }
}

extension View {
    @ViewBuilder
    fileprivate func rowID(_ id: String?) -> some View {
        if let id { self.id(id) } else { self }
    }
}
