import FreesideAPI
import SwiftUI

struct PageHeader<IssueLink: View, Actions: View, Documents: View, Detail: View>: View {
    let identity: TaskDisplay.ContextLine
    let title: TaskNameLabel
    let status: TaskTimelinePresentation.StatusLine
    @ViewBuilder let issueLink: () -> IssueLink
    @ViewBuilder let actions: () -> Actions
    @ViewBuilder let documents: () -> Documents
    @ViewBuilder let detail: () -> Detail

    var body: some View {
        VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
            HStack(alignment: .firstTextBaseline, spacing: 12) {
                WrappingHStack(horizontalSpacing: 14, verticalSpacing: 4) {
                    PageIdentityLine(identity: identity)
                    issueLink()
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                actions()
            }
            title
                .accessibilityAddTraits(.isHeader)
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: 16) {
                    PageStatusLine(status: status)
                    Spacer(minLength: 0)
                    documentRow
                }
                VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
                    PageStatusLine(status: status)
                        .fixedSize(horizontal: false, vertical: true)
                    documentRow
                }
            }
            detail()
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var documentRow: some View {
        WrappingHStack(horizontalSpacing: 16, verticalSpacing: 8) {
            documents()
        }
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Task documents")
    }
}

private struct PageStatusLine: View {
    let status: TaskTimelinePresentation.StatusLine

    var body: some View {
        Text("\(Text(status.lead).font(FreesideFont.readerHeading).foregroundStyle(leadColor))\(facts)")
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.inkDim)
            .accessibilityElement(children: .ignore)
            .accessibilityAddTraits(.isStaticText)
            .accessibilityLabel(status.spoken)
    }

    private var facts: String {
        status.facts.map { "  \u{00B7}  \($0)" }.joined()
    }

    private var leadColor: Color {
        switch status.cut {
        case .attention: .accentText
        case .faint: .inkDim
        default: .ink
        }
    }
}

private struct PageIdentityLine: View {
    let identity: TaskDisplay.ContextLine
    @ScaledMetric private var glyphSize: CGFloat

    init(identity: TaskDisplay.ContextLine) {
        self.identity = identity
        _glyphSize = ScaledMetric(
            wrappedValue: screenshotMetricBase(FreesideFont.readerContextSize, relativeTo: .callout),
            relativeTo: .callout)
    }

    var body: some View {
        identity.references.reduce(Text(identity.project)) { drawn, reference in
            Text("\(drawn)   \(ForgeGlyph.text(reference, size: glyphSize))\u{2060}\(String(reference.number))")
        }
        .font(FreesideFont.readerHeading)
        .foregroundStyle(Color.inkDim)
        .spokenAs(identity.spoken)
    }
}

enum TaskPageSection: Hashable {
    case decisions
    case conversation
    case times
    case timeline
}

struct PinnedRowButtonFrame: ViewModifier {
    static let cornerRadius: CGFloat = 5

    func body(content: Content) -> some View {
        content
            .padding(.vertical, 3)
            .padding(.leading, 10)
            .padding(.trailing, 9)
            .background(Color.ground2, in: RoundedRectangle(cornerRadius: Self.cornerRadius))
            .overlay(
                RoundedRectangle(cornerRadius: Self.cornerRadius)
                    .strokeBorder(Color.secondaryBorder, lineWidth: 1)
            )
            .contentShape(Rectangle())
    }
}

struct OneLineItemRow: View {
    let ask: String
    let type: String
    let action: () -> Void
    @State private var isHovered = false

    var body: some View {
        Button(action: action) {
            HStack(spacing: 12) {
                VStack(alignment: .leading, spacing: 2) {
                    Text(type)
                        .font(FreesideFont.readerContext)
                        .foregroundStyle(Color.inkDim)
                    Text(ask)
                        .font(FreesideFont.readerChoice)
                        .foregroundStyle(Color.ink)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }
                Spacer(minLength: 0)
                Text("\u{203A}")
                    .font(FreesideFont.readerHeading)
                    .foregroundStyle(Color.inkDim)
                    .accessibilityHidden(true)
            }
            .padding(.vertical, 10)
            .padding(.horizontal, 16)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(isHovered ? Color.hover : .clear)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { isHovered = $0 }
        .freesideFocusRing(cornerRadius: 8, outset: -2)
        .accessibilityLabel("\(ask), \(type)")
        .accessibilityHint("Leads the page with this decision.")
    }
}
