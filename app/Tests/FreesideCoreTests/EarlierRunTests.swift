import Foundation
import FreesideAPI
import Testing

@testable import FreesideCore

@Suite struct EarlierRunTests {
    @Test func aDayStartsWhereTheReadersCalendarTurnsAndAnUndatedRowKeepsTheDay() throws {
        let newYork = try #require(TimeZone(identifier: "America/New_York"))
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = newYork
        func at(_ day: Int, _ hour: Int) throws -> Date {
            var utc = Calendar(identifier: .gregorian)
            utc.timeZone = .gmt
            return try #require(utc.date(from: DateComponents(year: 2026, month: 8, day: day, hour: hour)))
        }
        func row(_ recordedAt: Date?) -> TimelineRail.Row {
            .init(kind: .event, label: "Run started", recordedAt: recordedAt)
        }
        let rows = [row(try at(14, 3)), row(nil), row(try at(13, 20)), row(try at(13, 3))]

        #expect(
            TimelineRail.dayStarts(rows, calendar: calendar) == [rows[0].recordedAt, nil, nil, rows[3].recordedAt])
        calendar.timeZone = .gmt
        #expect(
            TimelineRail.dayStarts(rows, calendar: calendar) == [
                rows[0].recordedAt, nil, rows[2].recordedAt, nil,
            ])
        #expect(
            TimelineRail.spokenLabel(
                rows[1], showsExplanation: true, now: try at(14, 4), locale: Locale(identifier: "en_US"),
                timeZone: newYork) == "Run started, Date not recorded")
    }
}
