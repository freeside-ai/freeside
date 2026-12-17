import SwiftUI

enum ReaderSheetScale {
    static let writingWidth: CGFloat = 720
    static let formWidth: CGFloat = 520
    static let confirmationWidth: CGFloat = 480
    static let minimumWidth: CGFloat = 380
    static let presenterMargin: CGFloat = 20
    static let inset: CGFloat = 20
    static let labelColumn: CGFloat = 132

    static func width(_ preferred: CGFloat, presenterWidth: CGFloat?) -> CGFloat {
        guard let presenterWidth else { return preferred }
        return min(preferred, max(minimumWidth, presenterWidth - 2 * presenterMargin))
    }
}

enum WritingFieldScale {
    static let tallest: CGFloat = 360
    static let shortest: CGFloat = 88
    static let roomBesideField: CGFloat = 220

    static func cap(available: CGFloat?) -> CGFloat {
        guard let available else { return tallest }
        return min(tallest, max(shortest, available - roomBesideField))
    }
}

struct ReaderSheetHeader: View {
    let title: String
    var context: String? = nil

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(title)
                .font(FreesideFont.readerTitle)
                .foregroundStyle(Color.ink)
                .accessibilityAddTraits(.isHeader)
            if let context {
                Text(context)
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
            }
        }
        .fixedSize(horizontal: false, vertical: true)
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, ReaderSheetScale.inset)
        .padding(.top, 20)
        .padding(.bottom, 14)
    }
}

struct ReaderSheetSubject: View {
    let name: String
    let context: String
    var reference: String? = nil
    var isAgentClaim = false

    var body: some View {
        VStack(alignment: .leading, spacing: 3) {
            Text(name)
                .font(FreesideFont.readerChoice)
                .foregroundStyle(Color.ink)
                .accessibilityLabel(isAgentClaim ? "\(name), Agent" : name)
            Text(context)
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
            if let reference {
                Text(reference)
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(Color.inkDim)
            }
        }
        .textSelection(.enabled)
        .fixedSize(horizontal: false, vertical: true)
        .padding(ReaderScale.blockPadding)
        .readerBlock()
        .accessibilityElement(children: .combine)
    }
}

struct ReaderSheetProse: View {
    let text: String
    var color: Color = .ink

    var body: some View {
        Text(text)
            .font(FreesideFont.readerBody)
            .foregroundStyle(color)
            .lineSpacing(2)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
    }
}

struct ReaderSheetNote: View {
    let text: String
    var color: Color = .inkDim

    var body: some View {
        Text(text)
            .font(FreesideFont.readerContext)
            .foregroundStyle(color)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
    }
}

struct ReaderSheetField<Value: View>: View {
    let label: String
    @ViewBuilder let value: Value
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        let layout =
            dynamicTypeSize.isAccessibilitySize
            ? AnyLayout(VStackLayout(alignment: .leading, spacing: 4))
            : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 12))
        layout {
            Text(label)
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
                .frame(
                    width: dynamicTypeSize.isAccessibilitySize ? nil : ReaderSheetScale.labelColumn,
                    alignment: .leading)
            value
                .font(FreesideFont.readerBody)
                .foregroundStyle(Color.ink)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 11)
    }
}

struct ReaderConfirmationSheet<Details: View>: View {
    let title: String
    let subject: ReaderSheetSubject
    let consequence: String
    let submitLabel: String
    var tone = FreesideActionButtonStyle.Tone.destructive
    var submitsOnReturn = false
    var cancelLabel = "Cancel"
    var rendersScrollableContent = true
    let submit: () -> Void
    let cancel: () -> Void
    @ViewBuilder let details: Details

    #if os(iOS)
        @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    #endif

    var body: some View {
        VStack(spacing: 0) {
            ReaderSheetScroll(scrolls: rendersScrollableContent) {
                VStack(alignment: .leading, spacing: 0) {
                    ReaderSheetHeader(title: title)
                    VStack(alignment: .leading, spacing: 14) {
                        subject
                        ReaderSheetProse(text: consequence)
                        details
                    }
                    .padding(.horizontal, ReaderSheetScale.inset)
                    .padding(.bottom, 20)
                }
            }
            FreesideSheetActionRow(
                submitLabel: submitLabel, tone: tone, submitHint: consequence, submitsOnReturn: submitsOnReturn,
                cancelLabel: cancelLabel, placement: .trailing, submit: submit, cancel: cancel)
        }
        .readerSheet(width: rendersScrollableContent ? ReaderSheetScale.confirmationWidth : nil)
        #if os(iOS)
            .presentationDetents(dynamicTypeSize.isAccessibilitySize ? [.large] : [.medium, .large])
        #endif
    }
}

extension ReaderConfirmationSheet where Details == EmptyView {
    init(
        title: String, subject: ReaderSheetSubject, consequence: String, submitLabel: String,
        tone: FreesideActionButtonStyle.Tone = .destructive, cancelLabel: String = "Cancel",
        rendersScrollableContent: Bool = true, submit: @escaping () -> Void, cancel: @escaping () -> Void
    ) {
        self.init(
            title: title, subject: subject, consequence: consequence, submitLabel: submitLabel, tone: tone,
            cancelLabel: cancelLabel, rendersScrollableContent: rendersScrollableContent, submit: submit,
            cancel: cancel
        ) { EmptyView() }
    }
}

struct ReaderSheetScroll<Content: View>: View {
    var scrolls = true
    @ViewBuilder let content: Content

    var body: some View {
        if scrolls {
            ScrollView { content }
                .scrollBounceBehavior(.basedOnSize)
        } else {
            content
        }
    }
}

struct TrailingActionsLayout: Layout {
    static let compactWidth: CGFloat = 440

    var spacing: CGFloat = 10

    static func widths(ideal: [CGFloat], available: CGFloat, spacing: CGFloat) -> [CGFloat] {
        let gaps = spacing * CGFloat(max(ideal.count - 1, 0))
        let room = max(available - gaps, 0)
        guard ideal.count == 2 else { return ideal.map { min($0, room) } }
        if available >= compactWidth, ideal.reduce(0, +) <= room { return ideal }
        let half = room / 2
        guard ideal[1] > half, ideal[0] < half else { return [half, half] }
        return [ideal[0], room - ideal[0]]
    }

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        let ideal = subviews.map { $0.sizeThatFits(.unspecified).width }
        let total = ideal.reduce(0, +) + spacing * CGFloat(max(ideal.count - 1, 0))
        let available = proposal.width ?? total
        let widths = Self.widths(ideal: ideal, available: available, spacing: spacing)
        let heights = zip(subviews, widths).map { $0.sizeThatFits(ProposedViewSize(width: $1, height: nil)).height }
        return CGSize(width: available, height: heights.max() ?? 0)
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        let widths = Self.widths(
            ideal: subviews.map { $0.sizeThatFits(.unspecified).width }, available: bounds.width, spacing: spacing)
        let used = widths.reduce(0, +) + spacing * CGFloat(max(widths.count - 1, 0))
        var x = bounds.maxX - used
        for (subview, width) in zip(subviews, widths) {
            subview.place(
                at: CGPoint(x: x, y: bounds.midY), anchor: .leading,
                proposal: ProposedViewSize(width: width, height: nil))
            x += width + spacing
        }
    }
}

struct CappedHeightLayout: Layout {
    let cap: CGFloat?

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        guard let content = subviews.first else { return .zero }
        let ideal = content.sizeThatFits(ProposedViewSize(width: proposal.width, height: nil))
        return CGSize(width: proposal.width ?? ideal.width, height: min(ideal.height, cap ?? ideal.height))
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        subviews.first?.place(at: bounds.origin, proposal: ProposedViewSize(bounds.size))
    }
}

extension EnvironmentValues {
    @Entry var sheetPresenterSize: CGSize?
}

extension View {
    func readerSheet(width: CGFloat?) -> some View {
        modifier(ReaderSheetPresentation(preferredWidth: width))
    }

    func measuresSheetPresenter() -> some View {
        modifier(SheetPresenterMeasure())
    }
}

private struct SheetPresenterMeasure: ViewModifier {
    @State private var size: CGSize?

    func body(content: Content) -> some View {
        #if os(macOS)
            content
                .environment(\.sheetPresenterSize, size)
                .onGeometryChange(for: CGSize.self) {
                    $0.size
                } action: {
                    size = $0
                }
        #else
            content
        #endif
    }
}

private struct ReaderSheetPresentation: ViewModifier {
    let preferredWidth: CGFloat?
    @Environment(\.sheetPresenterSize) private var presenterSize

    func body(content: Content) -> some View {
        #if os(macOS)
            if let preferredWidth {
                CappedHeightLayout(cap: presenterSize.map { $0.height - 2 * ReaderSheetScale.presenterMargin }) {
                    content
                }
                .frame(width: ReaderSheetScale.width(preferredWidth, presenterWidth: presenterSize?.width))
                .background(Color.ground)
                .readerTreatment()
            } else {
                content.background(Color.ground).readerTreatment()
            }
        #else
            content
                .background(Color.ground)
                .readerTreatment()
                .freesideSheetPresentation()
        #endif
    }
}
