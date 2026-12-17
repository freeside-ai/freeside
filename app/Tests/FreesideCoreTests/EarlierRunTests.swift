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

    @Test func aRunsFactsNameItsSuccessorAndSayWhatWasNotRecorded() throws {
        let history = TaskFixtures.taskStrip().history
        var run = try #require(
            history.sections.flatMap(\.runs).first { $0.run_id == RunFixtures.taskStripFirstRunID })
        let start = RunFixtures.taskStripInstant(minute: 31)
        let last = RunFixtures.taskStripInstant(minute: 140)
        run.clocks = nil
        let finished = TaskTimelinePresentation.runFacts(
            run, in: history, outcome: "Failed", span: DateInterval(start: start, end: last), finished: true)
        #expect(
            finished == [
                .init(label: "Outcome", value: .text("Failed")),
                .init(label: "Started", value: .instant(start)),
                .init(label: "Last Recorded", value: .instant(last)),
                .init(
                    label: "Superseded By",
                    value: .run(id: RunFixtures.taskStripRetryRunID, title: "Implementation · Attempt 2")),
            ])

        run.superseded_by = "run-not-in-this-history"
        let unrecorded = TaskTimelinePresentation.runFacts(
            run, in: history, outcome: nil, span: nil, finished: false)
        #expect(
            unrecorded == [
                .init(label: "Outcome", value: .text("Not recorded")),
                .init(label: "Started", value: .text("Not recorded")),
                .init(label: "Ended", value: .text("Not recorded")),
                .init(
                    label: "Superseded By", value: .text(ShortIdentifier.short("run-not-in-this-history"))),
            ])
    }
}
