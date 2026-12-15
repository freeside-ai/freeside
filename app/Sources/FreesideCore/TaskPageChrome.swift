import FreesideAPI
import SwiftUI

struct PageHeader<Detail: View>: View {
    let identity: TaskDisplay.ContextLine
    let title: TaskNameLabel
    let status: TaskTimelinePresentation.StatusLine
    @ViewBuilder let detail: () -> Detail

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            PageIdentityLine(identity: identity)
            title
            statusLine
            detail()
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var statusLine: some View {
        WrappingHStack(horizontalSpacing: 7, verticalSpacing: 6) {
            StateChip(
                label: status.chipLabel, cut: status.cut, fill: status.cut == .attention ? .accentWash : nil)
            if let stage = status.stage {
                StateChip(label: stage, color: .waterText, fill: .waterWash)
            }
            if let remaining = status.remaining {
                Text(remaining)
                    .font(FreesideFont.factLabel)
                    .foregroundStyle(Color.ink)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityAddTraits(.isStaticText)
        .accessibilityLabel(status.spoken)
    }
}

private struct PageIdentityLine: View {
    let identity: TaskDisplay.ContextLine
    @ScaledMetric private var glyphSize: CGFloat

    init(identity: TaskDisplay.ContextLine) {
        self.identity = identity
        _glyphSize = ScaledMetric(
            wrappedValue: screenshotMetricBase(FreesideFont.keywordSize, relativeTo: .caption2),
            relativeTo: .caption2)
    }

    var body: some View {
        identity.references.reduce(Text(identity.project)) { drawn, reference in
            Text("\(drawn)  \(ForgeGlyph.text(reference, size: glyphSize))\u{2060}\(String(reference.number))")
        }
        .textCase(.uppercase)
        .font(FreesideFont.keyword)
        .tracking(FreesideFont.keywordTracking)
        .foregroundStyle(Color.inkDim)
        .spokenAs(identity.spoken)
        .accessibilityAddTraits(.isHeader)
    }
}

enum TaskPageSection: Hashable {
    case decisions
    case conversation
    case timeline
}

struct OutlineRow<Documents: View, Trailing: View>: View {
    @ViewBuilder let documents: () -> Documents
    @ViewBuilder let trailing: () -> Trailing

    var body: some View {
        HStack(alignment: .top, spacing: 8) {
            WrappingHStack(horizontalSpacing: 7, verticalSpacing: 6) {
                documents()
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            trailing()
        }
        .padding(.vertical, 6)
        .overlay(alignment: .bottom) {
            Color.rule.frame(height: 1)
        }
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Task documents and actions")
    }
}

struct PinnedRowButtonFrame: ViewModifier {
    var isDisabled = false

    static let cornerRadius: CGFloat = 5

    func body(content: Content) -> some View {
        content
            .padding(.vertical, 3)
            .padding(.leading, 10)
            .padding(.trailing, 9)
            .background(Color.ground2, in: RoundedRectangle(cornerRadius: Self.cornerRadius))
            .overlay(
                RoundedRectangle(cornerRadius: Self.cornerRadius)
                    .strokeBorder(isDisabled ? Color.rule : Color.secondaryBorder, lineWidth: 1)
            )
            .contentShape(Rectangle())
    }
}

struct OneLineItemRow: View {
    let ask: String
    let type: String
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            HStack(spacing: 12) {
                Text(ask)
                    .font(FreesideFont.rowTitle)
                    .foregroundStyle(Color.ink)
                    .lineLimit(1)
                    .truncationMode(.tail)
                Spacer(minLength: 0)
                StateChip(label: type, cut: .attention)
                    .fixedSize()
                Text("\u{203A}")
                    .font(FreesideFont.noticeAction)
                    .foregroundStyle(Color.accentText)
                    .accessibilityHidden(true)
            }
            .padding(.vertical, 9)
            .padding(.horizontal, 14)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Color.ground2, in: RoundedRectangle(cornerRadius: 8))
            .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Color.itemBorder, lineWidth: 1))
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 8)
        .accessibilityLabel("\(ask), \(type)")
        .accessibilityHint("Leads the page with this decision.")
    }
}
