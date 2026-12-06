import Foundation
import Testing

@testable import FreesideModel

@Suite struct FreesideFormatTests {
    private let utc = TimeZone.gmt
    private let enUS = Locale(identifier: "en_US")

    private func instant(_ iso: String) throws -> Date {
        try Date(iso, strategy: .iso8601)
    }

    @Test func omitsTheYearWhenItIsTheCurrentYear() throws {
        let text = FreesideFormat.shortTime(
            try instant("2026-09-12T09:41:27Z"), now: try instant("2026-09-18T12:00:00Z"),
            locale: enUS, timeZone: utc)
        #expect(!text.contains("2026"))
        #expect(text.contains("Sep 12"))
        #expect(text.contains("9:41"))
    }

    /// A prior-year instant keeps its year in the date half, and the same
    /// comma joins the time.
    @Test func aDifferentYearKeepsTheYearAheadOfTheComma() throws {
        let date = try instant("2025-12-31T18:05:00Z")
        let now = try instant("2026-01-02T00:00:00Z")
        let expected = [
            "en_US": "Dec 31, 2025, 6:05 PM", "en_GB": "31 Dec 2025, 18:05",
            "de_DE": "31. Dez. 2025, 18:05", "ja_JP": "2025年12月31日, 18:05",
        ]
        for (identifier, text) in expected {
            let short = FreesideFormat.shortTime(
                date, now: now, locale: Locale(identifier: identifier), timeZone: utc)
            #expect(short.replacing("\u{202F}", with: " ") == text, "locale \(identifier)")
        }
    }

    /// The year is compared in the display time zone: 23:30 UTC on
    /// New Year's Eve is already next year in Tokyo.
    @Test func comparesTheYearInTheDisplayTimeZone() throws {
        let date = try instant("2025-12-31T23:30:00Z")
        let now = try instant("2026-01-01T00:30:00Z")
        let tokyo = try #require(TimeZone(identifier: "Asia/Tokyo"))
        #expect(
            !FreesideFormat.shortTime(date, now: now, locale: enUS, timeZone: tokyo).contains("2026"))
        #expect(FreesideFormat.shortTime(date, now: now, locale: enUS, timeZone: utc).contains("2025"))
    }
}
