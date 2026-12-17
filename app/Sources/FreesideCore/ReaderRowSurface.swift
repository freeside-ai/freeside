import SwiftUI

extension EnvironmentValues {
    @Entry var listShowsKeyboardFocus = false
}

struct ReaderRowSurface: ViewModifier {
    let isSelected: Bool
    var isDraft = false
    @Environment(\.listShowsKeyboardFocus) private var listShowsKeyboardFocus

    #if os(macOS)
        static let padding = CGSize(width: 12, height: 7)
        static let controlHeight: CGFloat = 28
    #else
        static let padding = CGSize(width: 12, height: 10)
        static let controlHeight: CGFloat = 44
    #endif
    static let lineGap: CGFloat = 4
    static let stripeWidth: CGFloat = 4
    static let listInset: CGFloat = 10
    static let textInset = listInset + padding.width

    private let shape = RoundedRectangle(cornerRadius: 8)

    func body(content: Content) -> some View {
        hoverable(
            content
                .padding(.horizontal, Self.padding.width)
                .padding(.vertical, Self.padding.height)
                .frame(maxWidth: .infinity, alignment: .leading)
        )
        .background(shape.fill(isSelected ? Color.neutralWash : .clear))
        .overlay(alignment: .leading) {
            if isSelected {
                Rectangle()
                    .fill(Color.accentText)
                    .frame(width: Self.stripeWidth)
                    .accessibilityHidden(true)
            }
        }
        .overlay {
            if isDraft {
                shape.strokeBorder(Color.ruleStrong, style: StrokeStyle(lineWidth: 1, dash: [4, 3]))
            } else {
                shape.strokeBorder(Color.increasedContrastRowOutline, lineWidth: 1)
            }
        }
        .clipShape(shape)
        .readerFocusRing(isSelected && listShowsKeyboardFocus)
    }

    @ViewBuilder
    private func hoverable(_ row: some View) -> some View {
        #if os(macOS)
            if isSelected {
                row
            } else {
                row.freesideHover(cornerRadius: 8)
            }
        #else
            row
        #endif
    }
}

extension View {
    func readerFocusRing(_ isVisible: Bool, inset: CGFloat = 0) -> some View {
        overlay {
            if isVisible {
                RoundedRectangle(cornerRadius: 8)
                    .inset(by: inset)
                    .strokeBorder(Color.accentText, lineWidth: 2)
                    .allowsHitTesting(false)
                    .accessibilityHidden(true)
            }
        }
    }
}
