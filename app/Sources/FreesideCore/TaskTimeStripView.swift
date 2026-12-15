import FreesideAPI
import SwiftUI

struct TaskTimeStripView: View {
    let strip: TaskTimeStrip.Strip
    let titles: [String: String]
    let stages: [String: String]
    var onOpenRun: ((String) -> Void)? = nil
    @Environment(\.locale) private var locale
    @Environment(\.timeZone) private var timeZone
    @Environment(\.pinnedNow) private var pinnedNow
    @ScaledMetric(relativeTo: .callout) private var swatch: CGFloat = 9

    private static let barHeight: CGFloat = 12
    private static let hitPadding: CGFloat = 8
    private static let betweenRunsHeight: CGFloat = 2
    private static let stageGap: CGFloat = 2

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            heading
            let now = pinnedNow ?? Date()
            let items = Self.items(strip, titles: titles, now: now, locale: locale, timeZone: timeZone)
            VStack(alignment: .leading, spacing: 0) {
                stageStrip(items)
                bar(items, now: now)
                    .padding(.top, Self.stageGap - Self.hitPadding)
            }
            .padding(.top, 8)
            WrappingHStack(horizontalSpacing: 14, verticalSpacing: 4) {
                ForEach(Self.legendKinds(strip, locale: locale), id: \.self) { kind in
                    legendEntry(
                        swatch: RoundedRectangle(cornerRadius: 2).fill(RunTimeStripView.color(kind))
                            .frame(width: swatch, height: swatch),
                        label: RunTimeStripView.label(kind), total: strip.total(kind))
                }
                if Self.showsBetweenRuns(strip, locale: locale) {
                    legendEntry(
                        swatch: Capsule().fill(Color.ruleStrong)
                            .frame(width: swatch, height: Self.betweenRunsHeight)
                            .frame(height: swatch),
                        label: Self.betweenRunsLabel, total: strip.betweenRuns)
                }
            }
            .accessibilityHidden(true)
        }
    }

    private var heading: some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            KeywordLabel(text: "Elapsed")
            Text(RunTimeStripView.duration(strip.elapsed, locale: locale))
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.ink)
            Text(Self.runCount(strip.runCount))
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.inkDim)
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(Self.summary(strip, locale: locale))
        .accessibilityAddTraits(.isHeader)
    }

    static func legendKinds(_ strip: TaskTimeStrip.Strip, locale: Locale) -> [RunTimeStrip.Kind] {
        RunTimeStripView.legendKinds(locale: locale, total: strip.total)
    }

    static func showsBetweenRuns(_ strip: TaskTimeStrip.Strip, locale: Locale) -> Bool {
        RunTimeStripView.showsTime(strip.betweenRuns, locale: locale)
    }

    struct Item {
        let part: TaskTimeStrip.Part
        let label: String
        let opensRunID: String?
    }

    static func items(
        _ strip: TaskTimeStrip.Strip, titles: [String: String], now: Date, locale: Locale, timeZone: TimeZone
    ) -> [Item] {
        strip.parts.map { part in
            let name: String
            let opens: String?
            switch part {
            case .run(let run):
                name = titles[run.runID] ?? "Run \(ShortIdentifier.short(run.runID))"
                opens = run.runID
            case .betweenRuns:
                name = betweenRunsLabel
                opens = nil
            }
            let from = FreesideFormat.shortTime(part.start, now: now, locale: locale, timeZone: timeZone)
            let to = FreesideFormat.shortTime(part.end, now: now, locale: locale, timeZone: timeZone)
            let length = RunTimeStripView.duration(part.duration, locale: locale, width: .wide)
            return Item(part: part, label: "\(name), \(length), \(from) to \(to)", opensRunID: opens)
        }
    }

    private func span(_ index: Int, _ part: TaskTimeStrip.Part, total: CGFloat) -> (width: CGFloat, gap: CGFloat) {
        let width = total * CGFloat(part.duration / strip.elapsed)
        return (width, index > 0 && width > 6 ? 3 : 0)
    }

    private func stageStrip(_ items: [Item]) -> some View {
        stageText(" ", color: .clear)
            .padding(.vertical, 2)
            .hidden()
            .frame(maxWidth: .infinity)
            .overlay { stageBlocks(items) }
            .accessibilityHidden(true)
    }

    private func stageBlocks(_ items: [Item]) -> some View {
        GeometryReader { proxy in
            HStack(spacing: 0) {
                ForEach(Array(items.enumerated()), id: \.offset) { index, item in
                    let span = span(index, item.part, total: proxy.size.width)
                    Group {
                        if case .run(let run) = item.part {
                            stageBlock(
                                stages[run.runID],
                                duration: RunTimeStripView.duration(run.duration, locale: locale),
                                width: max(span.width - span.gap, 0))
                        } else {
                            Color.clear
                        }
                    }
                    .padding(.leading, span.gap)
                    .frame(width: span.width, alignment: .leading)
                }
            }
        }
    }

    private func stageBlock(_ name: String?, duration: String, width: CGFloat) -> some View {
        RoundedRectangle(cornerRadius: 2)
            .fill(Color.ground3)
            .frame(width: width)
            .overlay(alignment: .leading) {
                ViewThatFits(in: .horizontal) {
                    if let name {
                        HStack(spacing: 8) {
                            stageText(name, color: .ink)
                            stageText(duration, color: .inkDim)
                        }
                        .padding(.horizontal, 6)
                        stageText(name, color: .ink)
                            .padding(.horizontal, 6)
                    }
                    stageText(duration, color: .inkDim)
                        .padding(.horizontal, 6)
                    Color.clear.frame(width: 0)
                }
                .frame(width: width, alignment: .leading)
            }
    }

    private func stageText(_ text: String, color: Color) -> some View {
        Text(text)
            .font(FreesideFont.stageName)
            .foregroundStyle(color)
            .lineLimit(1)
            .fixedSize()
    }

    private func bar(_ items: [Item], now: Date) -> some View {
        GeometryReader { proxy in
            HStack(spacing: 0) {
                ForEach(Array(items.enumerated()), id: \.offset) { index, item in
                    let (width, gap) = span(index, item.part, total: proxy.size.width)
                    if case .run(let run) = item.part, let runID = item.opensRunID {
                        Button {
                            onOpenRun?(runID)
                        } label: {
                            segments(run, width: width, gap: gap, now: now)
                        }
                        .buttonStyle(.plain)
                        .accessibilityLabel(item.label)
                        .accessibilityHint("Opens its run history.")
                    } else {
                        Capsule()
                            .fill(Color.ruleStrong)
                            .frame(height: Self.betweenRunsHeight)
                            .padding(.leading, gap)
                            .frame(width: width, height: Self.barHeight + 2 * Self.hitPadding)
                            .accessibilityElement()
                            .accessibilityLabel(item.label)
                            .help(item.label)
                    }
                }
            }
            .mask {
                RoundedRectangle(cornerRadius: 3).frame(height: Self.barHeight)
            }
        }
        .frame(height: Self.barHeight + 2 * Self.hitPadding)
    }

    private func segments(_ run: TaskTimeStrip.RunPart, width: CGFloat, gap: CGFloat, now: Date) -> some View {
        let fill = max(width - gap, 0)
        return HStack(spacing: 0) {
            ForEach(Array(run.segments.enumerated()), id: \.offset) { index, segment in
                let segmentWidth = fill * CGFloat(segment.duration / run.duration)
                Rectangle()
                    .fill(RunTimeStripView.color(segment.kind))
                    .padding(.leading, index > 0 && segmentWidth > 3 ? 1 : 0)
                    .frame(width: segmentWidth, height: Self.barHeight)
                    .help(
                        RunTimeStripView.segmentLabel(segment, now: now, locale: locale, timeZone: timeZone))
            }
        }
        .padding(.leading, gap)
        .frame(width: width, alignment: .leading)
        .padding(.vertical, Self.hitPadding)
        .contentShape(Rectangle())
    }

    private func legendEntry(swatch: some View, label: String, total: TimeInterval) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 6) {
            swatch
            Text(label)
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.inkDim)
            Text(RunTimeStripView.duration(total, locale: locale))
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.ink)
        }
    }

    static let betweenRunsLabel = "Between runs"

    static func runCount(_ count: Int) -> String {
        count == 1 ? "across 1 run" : "across \(count) runs"
    }

    static func summary(_ strip: TaskTimeStrip.Strip, locale: Locale) -> String {
        let kinds = RunTimeStrip.Kind.allCases.map { kind in
            (RunTimeStripView.label(kind), strip.total(kind))
        }
        let between = strip.runCount > 1 ? [(betweenRunsLabel, strip.betweenRuns)] : []
        let totals = (kinds + between).map { label, total in
            "\(label.lowercased()) \(RunTimeStripView.duration(total, locale: locale, width: .wide))"
        }
        return "Elapsed \(RunTimeStripView.duration(strip.elapsed, locale: locale, width: .wide)) "
            + "\(runCount(strip.runCount)): " + totals.joined(separator: ", ") + "."
    }
}
