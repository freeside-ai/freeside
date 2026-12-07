import FreesideAPI
import SwiftUI

struct DecisionReviewGuideView: View {
    let guide: Components.Schemas.ReviewGuide
    let trims: [Components.Schemas.ReviewGuideTrim]
    let producerInvocationID: String?
    let carriesInfo: Bool
    let rendersInteractiveControls: Bool
    let openAtStop: ((_ path: String, _ line: Int) -> Void)?
    let actionsEnabled: Bool

    private typealias CardScale = DecisionCardComposition.Scale

    var body: some View {
        VStack(alignment: .leading, spacing: CardScale.sectionGap) {
            VStack(alignment: .leading, spacing: CardScale.controlGap) {
                UnverifiedLabel(
                    text: "Review Guide", carriesInfo: carriesInfo,
                    rendersInteractiveControls: rendersInteractiveControls)
                if let producerInvocationID {
                    Text(
                        "Source: agent invocation \(Text(verbatim: producerInvocationID).font(FreesideFont.monoValue))"
                    )
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                    .textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
                }
            }
            if !trims.isEmpty {
                VStack(alignment: .leading, spacing: 4) {
                    KeywordLabel(text: "Trimmed to Fit")
                    ForEach(Array(trims.enumerated()), id: \.offset) { _, trim in
                        Text(verbatim: AttentionDisplay.reviewGuideTrim(trim))
                            .font(FreesideFont.cardBody)
                            .foregroundStyle(Color.ink)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                .accessibilityElement(children: .combine)
            }
            ForEach(Array(guide.stops.enumerated()), id: \.offset) { index, stop in
                stopView(stop, number: index + 1)
            }
            if !guide.questions.isEmpty {
                VStack(alignment: .leading, spacing: 6) {
                    KeywordLabel(text: guide.questions.count == 1 ? "Question" : "Questions")
                    QuoteBlock {
                        VStack(alignment: .leading, spacing: 6) {
                            ForEach(Array(guide.questions.enumerated()), id: \.offset) { _, question in
                                prose(question)
                            }
                        }
                        .proseMeasure()
                    }
                }
            }
            if let notes = guide.notes, !notes.isEmpty {
                VStack(alignment: .leading, spacing: 6) {
                    KeywordLabel(text: "Notes")
                    QuoteBlock { prose(notes).proseMeasure() }
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func stopView(_ stop: Components.Schemas.ReviewStop, number: Int) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            VStack(alignment: .leading, spacing: 4) {
                HStack(alignment: .firstTextBaseline, spacing: 8) {
                    Text(verbatim: "\(number)")
                        .font(FreesideFont.monoValue)
                        .foregroundStyle(Color.inkDim)
                    KeywordLabel(text: AttentionDisplay.label(stop.attention))
                }
                Text(verbatim: stop.title)
                    .font(FreesideFont.factLabel)
                    .foregroundStyle(Color.ink)
                    .fixedSize(horizontal: false, vertical: true)
                QuoteBlock { prose(stop.summary).proseMeasure() }
            }
            .accessibilityElement(children: .combine)
            .accessibilityLabel(
                AttentionDisplay.reviewStopAccessibilityLabel(
                    stop, number: number, of: guide.stops.count))
            ForEach(Array(stop.excerpts.enumerated()), id: \.offset) { _, excerpt in
                excerptView(excerpt)
            }
            if let openAtStop, let excerpt = DecisionCardComposition.openingExcerpt(stop) {
                Button {
                    openAtStop(excerpt.path, excerpt.start_line)
                } label: {
                    Text("Open in Pull Request")
                }
                .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
                .disabled(!actionsEnabled)
                .accessibilityLabel("Open stop \(number) in the pull request")
                .accessibilityHint(Text(verbatim: AttentionDisplay.excerptSpokenRange(excerpt)))
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func excerptView(_ excerpt: Components.Schemas.ReviewExcerpt) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                if excerpt.side == .base {
                    KeywordLabel(text: AttentionDisplay.label(excerpt.side))
                }
                Text(verbatim: AttentionDisplay.excerptRange(excerpt))
                    .font(FreesideFont.factLabel)
                    .foregroundStyle(Color.inkDim)
                    .textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityElement(children: .ignore)
                    .accessibilityAddTraits(.isStaticText)
                    .accessibilityLabel(Text(verbatim: AttentionDisplay.excerptSpokenRange(excerpt)))
            }
            if let text = excerpt.text {
                excerptText(text, startLine: excerpt.start_line)
            } else if let reason = excerpt.unresolved_reason?.value1 {
                Text(AttentionDisplay.label(reason, side: excerpt.side))
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.ink)
                    .fixedSize(horizontal: false, vertical: true)
            }
            QuoteBlock { prose(excerpt.caption).proseMeasure() }
        }
    }

    @ViewBuilder
    private func excerptText(_ text: String, startLine: Int) -> some View {
        let lines = Self.lines(text)
        let block = Grid(alignment: .leading, horizontalSpacing: 12, verticalSpacing: 0) {
            ForEach(lines.indices, id: \.self) { index in
                GridRow(alignment: .firstTextBaseline) {
                    Text(verbatim: "\(startLine + index)")
                        .foregroundStyle(Color.inkDim)
                        .fixedSize()
                        .gridColumnAlignment(.trailing)
                        .accessibilityHidden(true)
                    Text(verbatim: lines[index].isEmpty ? " " : lines[index])
                        .foregroundStyle(Color.ink)
                        .fixedSize()
                        .textSelection(.enabled)
                }
            }
        }
        .font(FreesideFont.monoValue)
        .padding(10)
        Group {
            if rendersInteractiveControls {
                ScrollView(.horizontal) { block }
            } else {
                block.frame(minWidth: 0, maxWidth: .infinity, alignment: .leading).clipped()
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color.ground2, in: RoundedRectangle(cornerRadius: 6))
    }

    nonisolated static func lines(_ text: String) -> [String] {
        var lines = text.split(omittingEmptySubsequences: false) { $0 == "\n" || $0 == "\r\n" }
            .map(String.init)
        if lines.count > 1, lines.last == "" { lines.removeLast() }
        return lines
    }

    private func prose(_ text: String) -> some View {
        Text(verbatim: text)
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.ink)
            .textSelection(.enabled)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
    }
}

struct DecisionReviewGuideOmissionView: View {
    let omission: Components.Schemas.ReviewGuideOmission

    private typealias CardScale = DecisionCardComposition.Scale

    var body: some View {
        VStack(alignment: .leading, spacing: CardScale.controlGap) {
            KeywordLabel(text: "Review Guide")
            Text(verbatim: AttentionDisplay.label(omission))
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.ink)
                .fixedSize(horizontal: false, vertical: true)
        }
        .accessibilityElement(children: .combine)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}
