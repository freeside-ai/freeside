import FreesideAPI
import SwiftUI

struct WorkHoursView: View {
    let display: WorkHoursModel.Display
    let period: WorkHoursPeriod
    let canGoLater: Bool
    let onEarlier: () -> Void
    let onLater: () -> Void
    let onRetry: () -> Void
    let onOpenTask: (String) -> Void
    @State private var selectedDate: CalendarDate?
    @Environment(\.locale) private var locale
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Environment(\.timeZone) private var timeZone
    @Environment(\.pinnedNow) private var pinnedNow
    @ScaledMetric(relativeTo: .callout) private var swatch: CGFloat = 9
    @ScaledMetric(relativeTo: .body) private var dayColumn: CGFloat = screenshotMetricBase(120, relativeTo: .body)
    @ScaledMetric(relativeTo: .body) private var durationColumn: CGFloat = screenshotMetricBase(
        56, relativeTo: .body)

    private static let barHeight: CGFloat = 10

    init(
        display: WorkHoursModel.Display, period: WorkHoursPeriod, canGoLater: Bool,
        onEarlier: @escaping () -> Void = {}, onLater: @escaping () -> Void = {},
        onRetry: @escaping () -> Void = {}, onOpenTask: @escaping (String) -> Void = { _ in },
        selectedDate: CalendarDate? = nil
    ) {
        self.display = display
        self.period = period
        self.canGoLater = canGoLater
        self.onEarlier = onEarlier
        self.onLater = onLater
        self.onRetry = onRetry
        self.onOpenTask = onOpenTask
        _selectedDate = State(initialValue: selectedDate)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            periodControls
            switch display {
            case .loading:
                Text("Loading hours…")
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
            case .failed(let message):
                ReaderEmptyState(title: "Couldn't Load Work Hours", description: message) {
                    Button("Retry", action: onRetry)
                        .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
                        .accessibilityLabel("Retry loading these seven days")
                }
                .padding(.vertical, 24)
                .frame(maxWidth: .infinity)
            case .loaded(let chart):
                loaded(chart)
            }
        }
    }

    private var now: Date { pinnedNow ?? Date() }

    private var periodControls: some View {
        ViewThatFits(in: .horizontal) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                rangeText
                Spacer(minLength: 8)
                stepButtons
            }
            VStack(alignment: .leading, spacing: 8) {
                rangeText.fixedSize(horizontal: false, vertical: true)
                stepButtons
            }
        }
    }

    private var rangeText: some View {
        Text("\(dayName(period.first, weekday: false)) to \(dayName(period.last, weekday: false))")
            .font(FreesideFont.readerRowTitle)
            .foregroundStyle(Color.ink)
            .accessibilityAddTraits(.isHeader)
    }

    private var stepButtons: some View {
        HStack(spacing: 4) {
            Button("\u{2039} Earlier", action: onEarlier)
                .buttonStyle(FreesideActionButtonStyle(tone: .tertiary, expands: false))
                .accessibilityLabel("Earlier seven days")
            Button("Later \u{203A}", action: onLater)
                .buttonStyle(FreesideActionButtonStyle(tone: .tertiary, expands: false))
                .disabled(!canGoLater)
                .accessibilityLabel("Later seven days")
        }
    }

    @ViewBuilder
    private func loaded(_ chart: WorkHoursChart) -> some View {
        if !chart.isEmpty {
            totals(chart)
        }
        if chart.skippedRunCount > 0 {
            Notice(
                tone: .accent, keyword: "Incomplete Totals", sentence: Self.incompleteSentence(chart.skippedRunCount)
            )
            .accessibilityElement(children: .combine)
        }
        if chart.startsBeforeHoldHistory {
            Notice(
                tone: .neutral, keyword: "Partial Hold History",
                sentence:
                    "Freeside began recording holds on \(FreesideFormat.shortTime(chart.holdHistorySince, now: now, locale: locale, timeZone: timeZone)). Held time before then counts as Other."
            )
            .accessibilityElement(children: .combine)
        }
        if chart.isEmpty {
            ReaderEmptyState(title: "No Time Recorded", description: "No run had time on these days.")
                .padding(.vertical, 24)
                .frame(maxWidth: .infinity)
        } else {
            VStack(alignment: .leading, spacing: 2) {
                ForEach(chart.days) { dayRow($0, scale: chart.scale) }
            }
            WrappingHStack(horizontalSpacing: 14, verticalSpacing: 4) {
                ForEach(chart.classes, id: \.kind) { legendEntry($0) }
            }
            .accessibilityHidden(true)
            if let day = chart.days.first(where: { $0.date == selectedDate }) {
                ReaderRule()
                detail(day)
            }
        }
    }

    private func totals(_ chart: WorkHoursChart) -> some View {
        ViewThatFits(in: .horizontal) {
            HStack(alignment: .firstTextBaseline, spacing: 12) {
                elapsedText(chart)
                Spacer(minLength: 8)
                totalsContext(chart)
            }
            VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                elapsedText(chart)
                totalsContext(chart)
            }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(Self.summary(chart, locale: locale) + " \(Self.zoneName(timeZone, locale: locale)).")
        .accessibilityAddTraits(.isHeader)
    }

    private func elapsedText(_ chart: WorkHoursChart) -> some View {
        Text("\(RunTimeStripView.duration(chart.elapsed, locale: locale)) elapsed")
            .font(FreesideFont.readerQuestion)
            .foregroundStyle(Color.ink)
    }

    private func totalsContext(_ chart: WorkHoursChart) -> some View {
        Text("\(Self.taskCount(chart.taskCount)) · \(Self.zoneName(timeZone, locale: locale))")
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
    }

    private func dayRow(_ day: WorkHoursChart.Day, scale: TimeInterval) -> some View {
        let isSelected = day.date == selectedDate
        let marks = Self.marks(day, locale: locale, timeZone: timeZone)
        return Button {
            selectedDate = day.date
        } label: {
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .center, spacing: 12) {
                    dayText(day, marks: marks)
                        .frame(width: dayColumn, alignment: .leading)
                    bar(day, scale: scale)
                        .frame(minWidth: 150)
                    duration(day)
                        .frame(minWidth: durationColumn, alignment: .trailing)
                }
                VStack(alignment: .leading, spacing: 6) {
                    HStack(alignment: .firstTextBaseline, spacing: 8) {
                        dayText(day, marks: marks)
                        Spacer(minLength: 8)
                        duration(day)
                    }
                    bar(day, scale: scale)
                }
            }
            .modifier(ReaderRowSurface(isSelected: isSelected))
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 8)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(Self.dayLabel(day, marks: marks, now: now, locale: locale, timeZone: timeZone))
        .accessibilityHint("Shows this day's tasks")
        .accessibilityAddTraits(isSelected ? [.isButton, .isSelected] : .isButton)
    }

    private func dayText(_ day: WorkHoursChart.Day, marks: [String]) -> some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(dayName(day.date))
                .font(FreesideFont.readerRowTitle)
                .foregroundStyle(Color.ink)
            if !marks.isEmpty {
                Text(marks.joined(separator: " · "))
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
            }
        }
        .fixedSize(horizontal: false, vertical: true)
    }

    private func duration(_ day: WorkHoursChart.Day) -> some View {
        Text(RunTimeStripView.duration(day.elapsed, locale: locale))
            .font(FreesideFont.readerRowTitle)
            .foregroundStyle(Color.ink)
            .monospacedDigit()
            .fixedSize()
    }

    private func bar(_ day: WorkHoursChart.Day, scale: TimeInterval) -> some View {
        GeometryReader { proxy in
            let drawn = day.classes.filter { $0.seconds > 0 }
            let layout = Self.segmentLayout(
                drawn.map(\.seconds), scale: scale, width: proxy.size.width, minimum: Self.segmentMinimum,
                gap: Self.segmentGap)
            HStack(spacing: 0) {
                ForEach(Array(drawn.enumerated()), id: \.element.kind) { index, entry in
                    Rectangle()
                        .fill(RunTimeStripView.color(entry.kind))
                        .frame(width: layout.widths[index])
                        .padding(.leading, index > 0 ? layout.gap : 0)
                }
                Spacer(minLength: 0)
            }
            .frame(width: proxy.size.width, height: proxy.size.height, alignment: .leading)
            .background(Color.ground3)
            .mask { RoundedRectangle(cornerRadius: 3) }
        }
        .frame(height: Self.barHeight)
        .accessibilityHidden(true)
    }

    static let segmentMinimum: CGFloat = 3
    private static let segmentGap: CGFloat = 1

    static func segmentLayout(
        _ seconds: [TimeInterval], scale: TimeInterval, width: CGFloat, minimum: CGFloat, gap: CGFloat
    ) -> (widths: [CGFloat], gap: CGFloat) {
        let total = seconds.reduce(0, +)
        let count = seconds.filter { $0 > 0 }.count
        guard scale > 0, width > 0, total > 0 else { return (seconds.map { _ in 0 }, 0) }
        let occupied = min(width, width * CGFloat(total / scale))
        let fitsGaps = CGFloat(count) * minimum + CGFloat(count - 1) * gap <= occupied
        let drawnGap = fitsGaps ? gap : 0
        let content = occupied - CGFloat(count - 1) * drawnGap
        let floor = min(minimum, content / CGFloat(count))
        let proportional = seconds.map { content * CGFloat($0 / total) }
        let deficit = proportional.filter { $0 > 0 && $0 < floor }.map { floor - $0 }.reduce(0, +)
        let surplus = proportional.filter { $0 > floor }.map { $0 - floor }.reduce(0, +)
        let widths = proportional.map { share -> CGFloat in
            guard share > 0 else { return 0 }
            guard share > floor else { return floor }
            return surplus > 0 ? share - deficit * (share - floor) / surplus : share
        }
        return (widths, drawnGap)
    }

    private func legendEntry(_ entry: WorkHoursChart.ClassTime) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 6) {
            RoundedRectangle(cornerRadius: 2)
                .fill(RunTimeStripView.color(entry.kind))
                .frame(width: swatch, height: swatch)
            Text(RunTimeStripView.label(entry.kind))
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
            Text(RunTimeStripView.duration(entry.seconds, locale: locale))
                .font(FreesideFont.readerHeading)
                .foregroundStyle(Color.ink)
        }
    }

    private func detail(_ day: WorkHoursChart.Day) -> some View {
        let marks = Self.marks(day, locale: locale, timeZone: timeZone)
        return VStack(alignment: .leading, spacing: 10) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                Text(dayName(day.date))
                    .font(FreesideFont.readerQuestion)
                    .foregroundStyle(Color.ink)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 8)
                Text(RunTimeStripView.duration(day.elapsed, locale: locale))
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
            }
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(
                "\(dayName(day.date)), elapsed \(RunTimeStripView.duration(day.elapsed, locale: locale, width: .wide))"
            )
            .accessibilityAddTraits(.isHeader)
            if !marks.isEmpty {
                Text(marks.joined(separator: " · "))
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
            }
            VStack(alignment: .leading, spacing: 4) {
                ForEach(day.reportedClasses, id: \.kind) { entry in
                    figure(
                        RunTimeStripView.label(entry.kind), seconds: entry.seconds,
                        swatch: RunTimeStripView.color(entry.kind))
                    if entry.kind == .held {
                        ForEach(day.held, id: \.reason) { held in
                            figure(RunDisplay.label(held.reason), seconds: held.seconds, swatch: nil)
                                .padding(.leading, swatch + 6)
                        }
                    }
                }
            }
            if day.tasks.isEmpty {
                Text("No task had time this day.")
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
            } else {
                VStack(alignment: .leading, spacing: 0) {
                    ReaderHeading(title: "Tasks")
                        .padding(.top, ReaderScale.lineGap)
                        .padding(.bottom, 2)
                    ForEach(Array(day.tasks.enumerated()), id: \.element.id) { index, task in
                        if index > 0 { ReaderRule() }
                        taskRow(task)
                    }
                }
            }
        }
    }

    private func figure(_ label: String, seconds: TimeInterval, swatch color: Color?) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 6) {
            if let color {
                RoundedRectangle(cornerRadius: 2)
                    .fill(color)
                    .frame(width: swatch, height: swatch)
            }
            Text(label)
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 8)
            Text(RunTimeStripView.duration(seconds, locale: locale))
                .font(FreesideFont.readerHeading)
                .foregroundStyle(Color.ink)
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(label), \(RunTimeStripView.duration(seconds, locale: locale, width: .wide))")
    }

    @ViewBuilder
    private func taskRow(_ task: WorkHoursChart.TaskTime) -> some View {
        let duration = RunTimeStripView.duration(task.seconds, locale: locale)
        let spoken = RunTimeStripView.duration(task.seconds, locale: locale, width: .wide)
        if let name = task.name {
            Button {
                onOpenTask(task.id)
            } label: {
                taskLine(Text(name).font(FreesideFont.readerRowTitle), duration: duration, opens: true)
                    .padding(.vertical, 10)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .freesideFocusRing(cornerRadius: 4)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel("\(name), \(spoken)")
            .accessibilityHint("Opens the task")
            .accessibilityAddTraits(.isButton)
        } else {
            taskLine(Text(task.id).font(FreesideFont.monoValue), duration: duration, opens: false)
                .padding(.vertical, 10)
                .accessibilityElement(children: .ignore)
                .accessibilityLabel("Task \(task.id), \(spoken)")
        }
    }

    @ViewBuilder
    private func taskLine(_ title: Text, duration: String, opens: Bool) -> some View {
        let name = title.foregroundStyle(Color.ink).fixedSize(horizontal: false, vertical: true)
        let trail = HStack(alignment: .firstTextBaseline, spacing: 8) {
            Text(duration)
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
            if opens {
                Text("\u{203A}")
                    .font(FreesideFont.readerHeading)
                    .foregroundStyle(Color.inkDim)
            }
        }
        if dynamicTypeSize.isAccessibilitySize {
            VStack(alignment: .leading, spacing: 4) {
                name
                trail
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        } else {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                name
                Spacer(minLength: 8)
                trail
            }
        }
    }

    private func dayName(_ date: CalendarDate, weekday: Bool = true) -> String {
        Self.dayName(date, weekday: weekday, now: now, locale: locale, timeZone: timeZone)
    }

    static func dayName(
        _ date: CalendarDate, weekday: Bool, now: Date, locale: Locale, timeZone: TimeZone
    ) -> String {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        var style = Date.FormatStyle(locale: locale, calendar: calendar, timeZone: .gmt).month(.abbreviated).day()
        if weekday { style = style.weekday(.abbreviated) }
        if date.year != CalendarDate(containing: now, in: timeZone).year { style = style.year() }
        return date.noonUTC.formatted(style)
    }

    static func marks(_ day: WorkHoursChart.Day, locale: Locale, timeZone: TimeZone) -> [String] {
        var marks: [String] = []
        if day.isPartial { marks.append("So far today") }
        switch day.holdHistory {
        case .recorded: break
        case .none: marks.append("No hold history")
        case .began(let since):
            let style = Date.FormatStyle(locale: locale, timeZone: timeZone).hour().minute()
            marks.append("Hold history from \(since.formatted(style))")
        }
        return marks
    }

    static func dayLabel(
        _ day: WorkHoursChart.Day, marks: [String], now: Date, locale: Locale, timeZone: TimeZone
    ) -> String {
        let classes = day.reportedClasses.map { entry in
            "\(RunTimeStripView.label(entry.kind).lowercased()) \(RunTimeStripView.duration(entry.seconds, locale: locale, width: .wide))"
        }
        let elapsed = RunTimeStripView.duration(day.elapsed, locale: locale, width: .wide)
        return
            "\(dayName(day.date, weekday: true, now: now, locale: locale, timeZone: timeZone)), elapsed \(elapsed): \(classes.joined(separator: ", "))."
            + marks.map { " \($0)." }.joined()
    }

    static func summary(_ chart: WorkHoursChart, locale: Locale) -> String {
        let classes = chart.classes.map { entry in
            "\(RunTimeStripView.label(entry.kind).lowercased()) \(RunTimeStripView.duration(entry.seconds, locale: locale, width: .wide))"
        }
        return
            "Elapsed \(RunTimeStripView.duration(chart.elapsed, locale: locale, width: .wide)) across \(taskCount(chart.taskCount)): "
            + classes.joined(separator: ", ") + "."
    }

    static func zoneName(_ timeZone: TimeZone, locale: Locale) -> String {
        let parts = timeZone.identifier.split(separator: "/")
        guard parts.count > 1, let city = parts.last else {
            return timeZone.localizedName(for: .shortStandard, locale: locale) ?? timeZone.identifier
        }
        return "\(city.replacingOccurrences(of: "_", with: " ")) time"
    }

    static func taskCount(_ count: Int) -> String {
        count == 1 ? "1 task" : "\(count) tasks"
    }

    static func incompleteSentence(_ skipped: Int) -> String {
        skipped == 1
            ? "1 run was left out because its record failed the daemon's check, so these figures are incomplete."
            : "\(skipped) runs were left out because their records failed the daemon's check, so these figures are incomplete."
    }
}
