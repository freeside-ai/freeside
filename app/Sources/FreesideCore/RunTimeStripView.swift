import FreesideAPI
import SwiftUI

struct RunTimeStripView: View {
    let strip: RunTimeStrip.Strip
    var onSelect: ((RunTimeStrip.Segment) -> Void)?
    @State private var selectedStart: Date?
    @Environment(\.locale) private var locale
    @Environment(\.timeZone) private var timeZone
    @Environment(\.pinnedNow) private var pinnedNow
    @ScaledMetric(relativeTo: .callout) private var swatch: CGFloat = 9

    private static let barHeight: CGFloat = 12
    private static let hitPadding: CGFloat = 8

    init(
        strip: RunTimeStrip.Strip, onSelect: ((RunTimeStrip.Segment) -> Void)? = nil, selectedStart: Date? = nil
    ) {
        self.strip = strip
        self.onSelect = onSelect
        _selectedStart = State(initialValue: selectedStart)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                KeywordLabel(text: "Elapsed")
                Text(Self.duration(strip.elapsed, locale: locale))
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(Color.ink)
            }
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(Self.summary(strip, locale: locale))
            .accessibilityAddTraits(.isHeader)
            bar
            if let selected = strip.segments.first(where: { $0.start == selectedStart }) {
                Text(segmentLabel(selected))
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityHidden(true)
            }
            WrappingHStack(horizontalSpacing: 14, verticalSpacing: 4) {
                ForEach(Self.legendKinds(strip, locale: locale), id: \.self) { kind in
                    legendEntry(kind)
                }
            }
            .accessibilityHidden(true)
        }
    }

    private var bar: some View {
        GeometryReader { proxy in
            HStack(spacing: 0) {
                ForEach(Array(strip.segments.enumerated()), id: \.offset) { index, segment in
                    let label = segmentLabel(segment)
                    let width = proxy.size.width * CGFloat(segment.duration / strip.elapsed)
                    Button {
                        selectedStart = segment.start
                        onSelect?(segment)
                    } label: {
                        Rectangle()
                            .fill(Self.color(segment.kind))
                            .padding(.leading, index > 0 && width > 3 ? 1 : 0)
                            .frame(width: width, height: Self.barHeight)
                            .padding(.vertical, Self.hitPadding)
                            .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel(label)
                    .accessibilityAddTraits(segment.start == selectedStart ? .isSelected : [])
                    .help(label)
                }
            }
            .mask {
                RoundedRectangle(cornerRadius: 3).frame(height: Self.barHeight)
            }
        }
        .frame(height: Self.barHeight + 2 * Self.hitPadding)
    }

    private func legendEntry(_ kind: RunTimeStrip.Kind) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 6) {
            RoundedRectangle(cornerRadius: 2)
                .fill(Self.color(kind))
                .frame(width: swatch, height: swatch)
            Text(Self.label(kind))
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.inkDim)
            Text(Self.duration(strip.total(kind), locale: locale))
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.ink)
        }
    }

    private func segmentLabel(_ segment: RunTimeStrip.Segment) -> String {
        Self.segmentLabel(segment, now: pinnedNow ?? Date(), locale: locale, timeZone: timeZone)
    }

    static func segmentLabel(
        _ segment: RunTimeStrip.Segment, now: Date, locale: Locale, timeZone: TimeZone
    ) -> String {
        let from = FreesideFormat.shortTime(segment.start, now: now, locale: locale, timeZone: timeZone)
        let to = FreesideFormat.shortTime(segment.end, now: now, locale: locale, timeZone: timeZone)
        let name = [label(segment.kind), segment.holdReason.map(RunDisplay.label)].compactMap { $0 }
        return (name + [duration(segment.duration, locale: locale, width: .wide), "\(from) to \(to)"])
            .joined(separator: ", ")
    }

    static func color(_ kind: RunTimeStrip.Kind) -> Color {
        switch kind {
        case .agentWorking: .waterText
        case .waitingOnYou: .accentBorder
        case .held: .inkDim
        case .other: .ruleStrong
        }
    }

    static func label(_ kind: RunTimeStrip.Kind) -> String {
        switch kind {
        case .agentWorking: "Agent working"
        case .waitingOnYou: "Waiting on you"
        case .held: "Held"
        case .other: "Other"
        }
    }

    static func legendKinds(_ strip: RunTimeStrip.Strip, locale: Locale) -> [RunTimeStrip.Kind] {
        legendKinds(locale: locale, total: strip.total)
    }

    static func legendKinds(
        locale: Locale, total: (RunTimeStrip.Kind) -> TimeInterval
    ) -> [RunTimeStrip.Kind] {
        let kinds = RunTimeStrip.Kind.allCases.filter { showsTime(total($0), locale: locale) }
        return kinds.isEmpty ? [.other] : kinds
    }

    static func showsTime(_ total: TimeInterval, locale: Locale) -> Bool {
        duration(total, locale: locale) != duration(0, locale: locale)
    }

    static func duration(
        _ interval: TimeInterval, locale: Locale, width: Duration.UnitsFormatStyle.UnitWidth = .narrow
    ) -> String {
        Duration.seconds(interval.rounded())
            .formatted(.units(allowed: [.hours, .minutes], width: width).locale(locale))
    }

    static func summary(_ strip: RunTimeStrip.Strip, locale: Locale) -> String {
        let totals = RunTimeStrip.Kind.allCases.map { kind in
            "\(label(kind).lowercased()) \(duration(strip.total(kind), locale: locale, width: .wide))"
        }
        return "Elapsed \(duration(strip.elapsed, locale: locale, width: .wide)): "
            + totals.joined(separator: ", ") + "."
    }
}
