import SwiftUI

enum EmptyStateGlyph {
    case inbox
    case tasks
    case incompatible

    var symbolName: String {
        switch self {
        case .inbox: "archivebox"
        case .tasks: "checklist.checked"
        case .incompatible: "arrow.down.app"
        }
    }
}

struct UnavailableStateView: View {
    enum Seat {
        case pane
        case detailColumn
    }

    let glyph: EmptyStateGlyph
    let title: String
    let description: String?
    var seat = Seat.pane

    var body: some View {
        EmptyStateBlock(glyph: glyph, title: title, description: description)
            .emptyStateSeat(seat)
    }
}

extension View {
    @ViewBuilder
    func emptyStateSeat(_ seat: UnavailableStateView.Seat) -> some View {
        switch seat {
        case .pane:
            padding(.horizontal, 24)
                .padding(.vertical, 40)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        case .detailColumn:
            padding(.vertical, 40)
                .frame(maxWidth: DecisionCardComposition.Scale.columnCap, maxHeight: .infinity)
                .padding(.horizontal, 24)
                .frame(maxWidth: .infinity, alignment: DecisionCardComposition.Scale.columnAlignment)
        }
    }

    func scrollingEmptyStateSeat(_ seat: UnavailableStateView.Seat) -> some View {
        ViewThatFits(in: .vertical) {
            emptyStateSeat(seat)
            ScrollView { emptyStateSeat(seat) }
        }
    }
}

struct EmptyStateBlock: View {
    let glyph: EmptyStateGlyph
    let title: String
    let description: String?

    @ScaledMetric(relativeTo: .body) private var glyphSize: CGFloat = screenshotMetricBase(
        28, relativeTo: .body)

    var body: some View {
        VStack(spacing: 6) {
            Image(systemName: glyph.symbolName)
                .font(.system(size: glyphSize))
                .foregroundStyle(Color.inkFaint)
                .padding(.bottom, 6)
                .accessibilityHidden(true)
            Text(title)
                .font(FreesideFont.statement)
                .foregroundStyle(Color.ink)
            if let description {
                Text(description)
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            }
        }
        .multilineTextAlignment(.center)
        .accessibilityElement(children: .combine)
    }
}
