import Foundation

enum MockRunTime {
    static func holdHistory(_ timeline: Components.Schemas.RunTimeline) -> [Components.Schemas.RunHoldSpan] {
        let cleared = (timeline.hold_history ?? []).filter { $0.cleared_at != nil }
        guard let hold = timeline.hold?.value1 else { return cleared }
        return cleared + [
            .init(
                run_id: hold.run_id, invocation_id: hold.invocation_id, reason: hold.reason,
                first_observed_at: hold.first_observed_at, last_observed_at: hold.last_observed_at,
                cleared_at: nil)
        ]
    }

    static func clocks(
        _ milestones: [Components.Schemas.RunMilestone], finished: Bool, asOf: Date
    ) -> Components.Schemas.RunClocks? {
        let instants = milestones.map(\.recorded_at)
        guard let earliest = instants.min(), let newest = instants.max() else { return nil }
        let start = milestones.first { $0.kind == .run_submitted }?.recorded_at ?? earliest
        let end = finished ? newest : max(asOf, newest)
        let intervals: [Components.Schemas.RunActiveInterval] = milestones.indices.compactMap { index in
            let started = milestones[index]
            guard RunWorkSpan.startsWork(started.kind), let invocation = started.invocation_id else { return nil }
            let ending = RunWorkSpan.ending(of: index, in: milestones)
            return .init(
                invocation_id: invocation, started_at: started.recorded_at,
                ended_at: ending.map { max($0.recorded_at, started.recorded_at) } ?? (finished ? end : nil))
        }
        let spans = intervals.compactMap { interval -> (from: Date, to: Date)? in
            let from = max(interval.started_at, start)
            let to = min(interval.ended_at ?? end, end)
            return from < to ? (from, to) : nil
        }.sorted { $0.from < $1.from }
        var active: TimeInterval = 0
        var reached = Date.distantPast
        for span in spans where max(span.from, reached) < span.to {
            active += span.to.timeIntervalSince(max(span.from, reached))
            reached = span.to
        }
        return .init(
            started_at: start, ended_at: finished ? end : nil,
            elapsed_seconds: Int64(end.timeIntervalSince(start).rounded(.down)),
            active_seconds: Int64(active.rounded(.down)), active_intervals: intervals)
    }
}
