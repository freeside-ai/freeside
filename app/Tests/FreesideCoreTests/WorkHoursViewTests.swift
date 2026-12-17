import Foundation
import FreesideAPI
import Testing

@testable import FreesideCore
@testable import FreesideModel

@Suite @MainActor struct WorkHoursViewTests {
    private let locale = Locale(identifier: "en_US_POSIX")

    private func chart(holdHistorySince: Date? = nil) throws -> WorkHoursChart {
        let hours =
            holdHistorySince.map { WorkStatusFixtures.workHoursWeek(holdHistorySince: $0) }
            ?? WorkStatusFixtures.workHoursWeek()
        return try #require(WorkHoursChart(hours, tasks: WorkStatusFixtures.tasks()))
    }

    private func label(_ day: WorkHoursChart.Day) -> String {
        WorkHoursView.dayLabel(
            day, marks: WorkHoursView.marks(day, locale: locale, timeZone: .gmt), now: RunFixtures.screenshotInstant,
            locale: locale, timeZone: .gmt)
    }

    @Test func aDayReadsItsHoldHistoryAndTodayMarks() throws {
        let since = try #require(ISO8601DateFormatter().date(from: "2026-08-09T14:00:00Z"))
        let chart = try chart(holdHistorySince: since)
        #expect(label(chart.days[0]).hasSuffix(" No hold history."))
        #expect(!label(chart.days[0]).contains("held"))
        #expect(label(chart.days[3]).hasSuffix(" Hold history from 2:00\u{202F}PM."))
        #expect(label(chart.days[6]).hasSuffix(" So far today."))
        #expect(!label(chart.days[5]).contains("hold history"))
    }

    @Test func aDateInTheReadersOwnYearOmitsTheYear() throws {
        let newYork = try #require(TimeZone(identifier: "America/New_York"))
        let now = try #require(ISO8601DateFormatter().date(from: "2027-01-01T01:00:00Z"))
        let date = try #require(CalendarDate("2026-12-31"))
        #expect(WorkHoursView.dayName(date, weekday: false, now: now, locale: locale, timeZone: newYork) == "Dec 31")
        #expect(
            WorkHoursView.dayName(date, weekday: false, now: now, locale: locale, timeZone: .gmt) == "Dec 31, 2026")
    }

    private func layout(
        _ seconds: [TimeInterval], scale: TimeInterval, width: CGFloat
    ) -> (
        widths: [CGFloat], gap: CGFloat
    ) {
        WorkHoursView.segmentLayout(seconds, scale: scale, width: width, minimum: 3, gap: 1)
    }

    private func occupied(_ layout: (widths: [CGFloat], gap: CGFloat)) -> CGFloat {
        let drawn = layout.widths.filter { $0 > 0 }
        return drawn.reduce(0, +) + CGFloat(max(0, drawn.count - 1)) * layout.gap
    }

    @Test func aShortHoldStaysVisibleAndTheDayStillFitsItsTrack() {
        let widths = layout([36_000, 30, 0, 3_600], scale: 39_630, width: 100).widths
        #expect(widths[1] >= 3)
        #expect(widths[2] == 0)
        #expect(widths.reduce(0, +) <= 100.000_1)
        #expect(widths[0] > widths[3])
    }

    @Test func equalTimeOccupiesEqualWidthHoweverItSplits() {
        let split = layout([3_600, 60, 60, 60], scale: 28_800, width: 150)
        let whole = layout([3_780], scale: 28_800, width: 150)
        #expect(abs(occupied(split) - 19.6875) < 0.000_1)
        #expect(abs(occupied(whole) - 19.6875) < 0.000_1)
        #expect(split.widths.allSatisfy { $0 >= 3 })
    }

    @Test func aShortSplitDayNeverOutgrowsALongerDay() {
        let minute = layout([15, 15, 15, 15], scale: 28_800, width: 150)
        let quarterHour = layout([900], scale: 28_800, width: 150)
        #expect(abs(occupied(minute) - 0.3125) < 0.000_1)
        #expect(abs(occupied(quarterHour) - 4.6875) < 0.000_1)
        #expect(minute.gap == 0)
        #expect(minute.widths.allSatisfy { $0 > 0 })
    }

    @Test func aFullDayKeepsEveryShortSegmentAtTheMinimum() {
        let full = layout([577, 1, 1, 28_221], scale: 28_800, width: 150)
        #expect(full.widths.allSatisfy { $0 >= 3 })
        #expect(abs(occupied(full) - 150) < 0.000_1)
    }
}
