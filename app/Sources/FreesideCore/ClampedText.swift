import SwiftUI

struct ProbeBoundedLayout: Layout {
    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        subviews[1].sizeThatFits(bounded(width: proposal.width, subviews))
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        subviews[0].place(at: bounds.origin, proposal: ProposedViewSize(width: bounds.width, height: nil))
        subviews[1].place(at: bounds.origin, proposal: bounded(width: bounds.width, subviews))
    }

    private func bounded(width: CGFloat?, _ subviews: Subviews) -> ProposedViewSize {
        let probe = subviews[0].sizeThatFits(ProposedViewSize(width: width, height: nil))
        return ProposedViewSize(width: width, height: probe.height)
    }
}

struct ClampedText: View {
    static let moreTitle = "More"
    static let lessTitle = "Less"

    let text: String
    let font: Font
    let lineLimit: Int
    @Binding var isExpanded: Bool
    let spokenName: String

    static func controlTitle(isExpanded: Bool) -> String {
        isExpanded ? lessTitle : moreTitle
    }

    static func controlAccessibilityLabel(isExpanded: Bool, spokenName: String) -> String {
        "\(controlTitle(isExpanded: isExpanded)), \(spokenName)"
    }

    var body: some View {
        ProbeBoundedLayout {
            prose(bounded: true)
                .hidden()
                .accessibilityHidden(true)
            ViewThatFits(in: .vertical) {
                prose(bounded: false)
                HStack(alignment: .lastTextBaseline, spacing: 6) {
                    prose(bounded: !isExpanded)
                        .accessibilityAction(named: Text(Self.controlTitle(isExpanded: isExpanded))) {
                            isExpanded.toggle()
                        }
                    control
                }
            }
        }
    }

    private func prose(bounded: Bool) -> some View {
        Text(text)
            .font(font)
            .foregroundStyle(Color.ink)
            .lineLimit(bounded ? lineLimit : nil)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
            .accessibilityElement(children: .ignore)
            .accessibilityAddTraits(.isStaticText)
            .accessibilityLabel(Text(text))
    }

    private var control: some View {
        Button {
            isExpanded.toggle()
        } label: {
            Text(Self.controlTitle(isExpanded: isExpanded))
                .font(font)
                .foregroundStyle(Color.accentText)
                .padding(.vertical, 8)
                .contentShape(Rectangle())
                .padding(.vertical, -8)
        }
        .buttonStyle(.plain)
        .fixedSize()
        .freesideFocusRing(cornerRadius: 4)
        .accessibilityLabel(
            Text(Self.controlAccessibilityLabel(isExpanded: isExpanded, spokenName: spokenName)))
    }
}
