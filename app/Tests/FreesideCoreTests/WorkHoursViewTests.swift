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

    @Test func aShortHoldStaysVisibleAndTheDayStillFitsItsTrack() {
        let widths = WorkHoursView.segmentWidths([36_000, 30, 0, 3_600], scale: 39_630, width: 100, minimum: 3)
        #expect(widths[1] >= 3)
        #expect(widths[2] == 0)
        #expect(widths.reduce(0, +) <= 100.000_1)
        #expect(widths[0] > widths[3])
    }
}
