import Foundation
import FreesideAPI

package struct CalendarDate: Hashable, Comparable, Sendable {
    package let year: Int
    package let month: Int
    package let day: Int

    package init?(_ text: String) {
        let fields = text.split(separator: "-", omittingEmptySubsequences: false)
        guard fields.map(\.count) == [4, 2, 2], fields.allSatisfy({ $0.allSatisfy(\.isASCII) }),
            let year = Int(fields[0]), let month = Int(fields[1]), let day = Int(fields[2]),
            DateComponents(year: year, month: month, day: day).isValidDate(in: Self.utc)
        else { return nil }
        self.year = year
        self.month = month
        self.day = day
    }

    package init(containing instant: Date, in zone: TimeZone) {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = zone
        let parts = calendar.dateComponents([.year, .month, .day], from: instant)
        year = parts.year ?? 0
        month = parts.month ?? 0
        day = parts.day ?? 0
    }

    package func adding(days: Int) -> CalendarDate {
        let shifted = Self.utc.date(byAdding: .day, value: days, to: noonUTC) ?? noonUTC
        return CalendarDate(containing: shifted, in: .gmt)
    }

    package var text: String { String(format: "%04d-%02d-%02d", year, month, day) }

    package var noonUTC: Date {
        Self.utc.date(from: DateComponents(year: year, month: month, day: day, hour: 12)) ?? .distantPast
    }

    package static func < (lhs: CalendarDate, rhs: CalendarDate) -> Bool {
        (lhs.year, lhs.month, lhs.day) < (rhs.year, rhs.month, rhs.day)
    }

    private static let utc: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }()
}

package struct WorkHoursPeriod: Hashable, Sendable {
    package static let length = 7

    package let last: CalendarDate
    package var first: CalendarDate { last.adding(days: 1 - Self.length) }
    package var dates: [CalendarDate] { (0..<Self.length).map { first.adding(days: $0) } }

    package init(endingOn today: CalendarDate, periodsBack: Int = 0) {
        last = today.adding(days: -periodsBack * Self.length)
    }
}

package struct WorkHoursChart: Equatable {
    package struct ClassTime: Equatable {
        package let kind: RunTimeStrip.Kind
        package let seconds: TimeInterval
    }

    package struct HeldTime: Equatable {
        package let reason: Components.Schemas.RunHoldReason
        package let seconds: TimeInterval
    }

    package struct TaskTime: Identifiable, Equatable {
        package let id: String
        package let name: String?
        package let seconds: TimeInterval
    }

    package enum HoldHistory: Equatable {
        case recorded
        case began(Date)
        case none
    }

    package struct Day: Identifiable, Equatable {
        package let date: CalendarDate
        package let elapsed: TimeInterval
        package let classes: [ClassTime]
        package let held: [HeldTime]
        package let tasks: [TaskTime]
        package let holdHistory: HoldHistory
        package let isPartial: Bool

        package var id: CalendarDate { date }

        package var reportedClasses: [ClassTime] {
            holdHistory == .none ? classes.filter { $0.kind != .held } : classes
        }
    }

    package let days: [Day]
    package let elapsed: TimeInterval
    package let classes: [ClassTime]
    package let taskCount: Int
    package let holdHistorySince: Date
    package let skippedRunCount: Int

    package var scale: TimeInterval { days.map(\.elapsed).max() ?? 0 }
    package var isEmpty: Bool { days.allSatisfy { $0.elapsed == 0 } }
    package var startsBeforeHoldHistory: Bool { days.contains { $0.holdHistory != .recorded } }

    package init?(_ hours: Components.Schemas.WorkHours, tasks: [Components.Schemas.TaskSnapshot]) {
        let names = Dictionary(
            tasks.map { ($0.task.id, $0.task.display_names.task.text) }, uniquingKeysWith: { first, _ in first })
        var days: [Day] = []
        for day in hours.days {
            guard let date = CalendarDate(day.date) else { return nil }
            days.append(
                Day(
                    date: date, elapsed: TimeInterval(day.elapsed_seconds),
                    classes: Self.classes(
                        working: day.agent_working_seconds, waiting: day.waiting_on_you_seconds,
                        held: day.held_seconds, other: day.other_seconds),
                    held: day.held_by_reason.map { .init(reason: $0.reason, seconds: TimeInterval($0.seconds)) },
                    tasks: day.tasks.map {
                        .init(id: $0.task_id, name: names[$0.task_id], seconds: TimeInterval($0.elapsed_seconds))
                    },
                    holdHistory: Self.holdHistory(
                        since: hours.hold_history_since, starts: day.starts_at, ends: day.ends_at),
                    isPartial: day.starts_at <= hours.as_of && hours.as_of < day.ends_at))
        }
        self.days = days
        elapsed = TimeInterval(hours.totals.elapsed_seconds)
        classes = Self.classes(
            working: hours.totals.agent_working_seconds, waiting: hours.totals.waiting_on_you_seconds,
            held: hours.totals.held_seconds, other: hours.totals.other_seconds)
        taskCount = hours.totals.task_count
        holdHistorySince = hours.hold_history_since
        skippedRunCount = hours.skipped_run_count
    }

    private static func classes(working: Int64, waiting: Int64, held: Int64, other: Int64) -> [ClassTime] {
        RunTimeStrip.Kind.allCases.map { kind in
            let seconds =
                switch kind {
                case .agentWorking: working
                case .waitingOnYou: waiting
                case .held: held
                case .other: other
                }
            return ClassTime(kind: kind, seconds: TimeInterval(seconds))
        }
    }

    private static func holdHistory(since: Date, starts: Date, ends: Date) -> HoldHistory {
        if since <= starts { return .recorded }
        return since < ends ? .began(since) : .none
    }
}
