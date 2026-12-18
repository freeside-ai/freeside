import Foundation

package enum FreesideFormat {
    package static func shortTime(
        _ date: Date,
        now: Date,
        locale: Locale = .current,
        timeZone: TimeZone = .current
    ) -> String {
        let day = shortDate(date, now: now, locale: locale, timeZone: timeZone)
        return "\(day), \(clockTime(date, locale: locale, timeZone: timeZone))"
    }

    package static func clockTime(
        _ date: Date,
        locale: Locale = .current,
        timeZone: TimeZone = .current
    ) -> String {
        var calendar = locale.calendar
        calendar.timeZone = timeZone
        return date.formatted(
            Date.FormatStyle(locale: locale, calendar: calendar, timeZone: timeZone).hour().minute())
    }

    package static func shortDate(
        _ date: Date,
        now: Date,
        locale: Locale = .current,
        timeZone: TimeZone = .current
    ) -> String {
        var calendar = locale.calendar
        calendar.timeZone = timeZone
        let style = Date.FormatStyle(locale: locale, calendar: calendar, timeZone: timeZone)
            .month(.abbreviated).day()
        let sameYear = calendar.component(.year, from: date) == calendar.component(.year, from: now)
        return date.formatted(sameYear ? style : style.year())
    }

    package static func weekdayTime(
        _ date: Date,
        locale: Locale = .current,
        timeZone: TimeZone = .current
    ) -> String {
        var calendar = locale.calendar
        calendar.timeZone = timeZone
        let style = Date.FormatStyle(locale: locale, calendar: calendar, timeZone: timeZone)
            .weekday(.abbreviated).hour().minute()
        return date.formatted(style)
    }

    package static func exactTime(_ date: Date) -> String {
        date.formatted(.iso8601)
    }
}
