import SwiftUI

struct DecisionSummaryText: View {
    let blocks: [SpecificationBlock]
    var color: Color = .ink
    var size: Size = .statement

    enum Size {
        case statement
        case body

        func font(strong: Bool = false, code: Bool = false) -> Font {
            switch self {
            case .statement: FreesideFont.summary(strong: strong, code: code)
            case .body: FreesideFont.cardBody(strong: strong, code: code)
            }
        }
    }

    @ScaledMetric(relativeTo: .body) private var statementEmphasisSize = FreesideLadder.current.statement
    @ScaledMetric(relativeTo: .body) private var bodyEmphasisSize = FreesideLadder.current.body

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            ForEach(blocks.indices, id: \.self) { index in
                blockView(blocks[index])
                    .padding(.top, gap(before: index))
            }
        }
        .foregroundStyle(color)
        .textSelection(.enabled)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func gap(before index: Int) -> CGFloat {
        guard index > 0 else { return 0 }
        return blocks[index].isListLine && blocks[index - 1].isListLine ? 3 : 8
    }

    @ViewBuilder private func blockView(_ block: SpecificationBlock) -> some View {
        switch block {
        case .heading(_, let text):
            prose(inline(text, heading: true))
        case .paragraph(let text):
            prose(inline(text))
        case .plainText(let text), .raw(let text):
            literal(text, font: size.font())
        case .listItem(let ordinal, let depth, let text):
            listLine(marker: ordinal.map { "\($0)." } ?? "•", depth: depth) { prose(inline(text)) }
        case .listContinuation(let depth, let text):
            listLine(marker: "", depth: depth) { prose(inline(text)) }
        case .listBlock(let marker, let depth, let block):
            listLine(marker: marker, depth: depth) { AnyView(blockView(block)) }
        case .codeBlock(let text):
            literal(text, font: size.font(code: true))
        case .quote(let block):
            AnyView(blockView(block))
                .padding(.leading, 10)
                .overlay(alignment: .leading) { Rectangle().fill(Color.inkDim).frame(width: 2) }
        case .thematicBreak:
            Rectangle().fill(Color.rule).frame(height: 1).accessibilityHidden(true)
        }
    }

    private func prose(_ text: AttributedString) -> some View {
        Text(text)
            .font(size.font())
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func literal(_ text: String, font: Font) -> some View {
        Text(verbatim: text)
            .font(font)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func listLine(
        marker: String, depth: Int, @ViewBuilder content: () -> some View
    ) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 6) {
            Text(marker)
                .font(size.font())
                .frame(minWidth: 12, alignment: .trailing)
                .accessibilityHidden(marker == "•")
            content()
        }
        .padding(.leading, CGFloat(14 * depth))
    }

    private func inline(_ text: AttributedString, heading: Bool = false) -> AttributedString {
        let emphasisSize =
            switch size {
            case .statement: statementEmphasisSize
            case .body: bodyEmphasisSize
            }
        return Self.inline(text, size: size, emphasisSize: emphasisSize, heading: heading)
    }

    static func inline(
        _ text: AttributedString, size: Size, emphasisSize: CGFloat, heading: Bool = false
    ) -> AttributedString {
        var result = text
        for run in text.runs {
            let intent = run.inlinePresentationIntent ?? []
            let strong = heading || intent.contains(.stronglyEmphasized)
            let code = intent.contains(.code)
            if intent.contains(.emphasized) {
                result[run.range].font = Font.system(
                    size: screenshotMetricBase(emphasisSize, relativeTo: .body),
                    weight: strong ? .semibold : .regular,
                    design: code ? .monospaced : .default
                ).italic()
            } else if strong || code {
                result[run.range].font = size.font(strong: strong, code: code)
            }
        }
        return result
    }
}

extension SpecificationBlock {
    fileprivate var isListLine: Bool {
        switch self {
        case .listItem, .listContinuation, .listBlock: true
        case .heading, .paragraph, .codeBlock, .quote, .thematicBreak, .raw, .plainText: false
        }
    }
}
