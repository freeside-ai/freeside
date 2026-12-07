import Foundation
import FreesideAPI

package enum RunTimeStrip {
    package enum Kind: CaseIterable, Equatable, Sendable {
        case agentWorking
        case waitingOnYou
        case held
        case other
    }

    package struct Segment: Equatable, Sendable {
        package let kind: Kind
        package let start: Date
        package let end: Date
        package let holdReason: Components.Schemas.RunHoldReason?

        package init(
            kind: Kind, start: Date, end: Date, holdReason: Components.Schemas.RunHoldReason? = nil
        ) {
            self.kind = kind
            self.start = start
            self.end = end
            self.holdReason = holdReason
        }

        package var duration: TimeInterval { end.timeIntervalSince(start) }
    }

    package struct Strip: Equatable, Sendable {
        package let start: Date
        package let end: Date
        package let segments: [Segment]

        package var elapsed: TimeInterval { end.timeIntervalSince(start) }

        package func total(_ kind: Kind) -> TimeInterval {
            segments.filter { $0.kind == kind }.reduce(0) { $0 + $1.duration }
        }
    }

    package static func strip(
        run: Components.Schemas.Run,
        milestones: [Components.Schemas.RunMilestone],
        attentionItems: [Components.Schemas.AttentionItemSnapshot],
        holdHistory: [Components.Schemas.RunHoldSpan] = [],
        clocks: Components.Schemas.RunClocks? = nil,
        now: Date
    ) -> Strip? {
        strip(
            runID: run.id, finished: run.lifecycle == .finished, milestones: milestones,
            attentionItems: attentionItems, holdHistory: holdHistory, clocks: clocks, now: now)
    }

    package static func strip(
        runID: String,
        finished: Bool,
        milestones: [Components.Schemas.RunMilestone],
        attentionItems: [Components.Schemas.AttentionItemSnapshot],
        holdHistory: [Components.Schemas.RunHoldSpan] = [],
        clocks: Components.Schemas.RunClocks? = nil,
        now: Date
    ) -> Strip? {
        guard let newest = milestones.map(\.recorded_at).max(),
            let earliest = milestones.map(\.recorded_at).min()
        else { return nil }
        let start: Date
        let end: Date
        if let clocks {
            start = clocks.started_at
            end = clocks.ended_at ?? max(now, newest)
        } else {
            start = milestones.first { $0.kind == .run_submitted }?.recorded_at ?? earliest
            end = finished ? newest : max(now, newest)
        }
        guard end > start else { return nil }

        let agent =
            clocks.map { clocks in
                clocks.active_intervals.map { Span(start: $0.started_at, end: $0.ended_at ?? end) }
            } ?? agentSpans(milestones, barEnd: end)
        let waiting = waitingSpans(runID: runID, attentionItems, now: end)
        let holds = holdHistory.map { hold in
            (span: Span(start: hold.first_observed_at, end: hold.cleared_at ?? end), reason: hold.reason)
        }
        .sorted { $0.span.start < $1.span.start }

        let edges = (agent + waiting + holds.map(\.span)).flatMap { [$0.start, $0.end] }
            .filter { $0 > start && $0 < end }
        let cuts = Array(Set(edges + [start, end])).sorted()
        var segments: [Segment] = []
        for (pieceStart, pieceEnd) in zip(cuts, cuts.dropFirst()) {
            let covers = { (span: Span) in span.start <= pieceStart && span.end >= pieceEnd }
            let kind: Kind
            var reason: Components.Schemas.RunHoldReason?
            if agent.contains(where: covers) {
                kind = .agentWorking
            } else if waiting.contains(where: covers) {
                kind = .waitingOnYou
            } else if let hold = holds.last(where: { covers($0.span) }) {
                kind = .held
                reason = hold.reason
            } else {
                kind = .other
            }
            if let last = segments.last, last.kind == kind, last.holdReason == reason {
                segments[segments.count - 1] = Segment(kind: kind, start: last.start, end: pieceEnd, holdReason: reason)
            } else {
                segments.append(Segment(kind: kind, start: pieceStart, end: pieceEnd, holdReason: reason))
            }
        }
        return Strip(start: start, end: end, segments: segments)
    }

    private struct Span {
        let start: Date
        let end: Date
    }

    private static func agentSpans(_ milestones: [Components.Schemas.RunMilestone], barEnd: Date) -> [Span] {
        milestones.indices.compactMap { index in
            guard RunWorkSpan.startsWork(milestones[index].kind) else { return nil }
            let ending = RunWorkSpan.ending(of: index, in: milestones)
            return Span(start: milestones[index].recorded_at, end: ending?.recorded_at ?? barEnd)
        }
    }

    package static func invocationDuration(
        _ invocationID: String, milestones: [Components.Schemas.RunMilestone],
        clocks: Components.Schemas.RunClocks? = nil
    ) -> TimeInterval? {
        if let clocks {
            guard let interval = clocks.active_intervals.first(where: { $0.invocation_id == invocationID }),
                let ended = interval.ended_at
            else { return nil }
            return ended.timeIntervalSince(interval.started_at)
        }
        guard
            let index = milestones.firstIndex(where: {
                $0.kind == .invocation_started && $0.invocation_id == invocationID
            }),
            let ending = RunWorkSpan.ownEnding(of: index, in: milestones)
        else { return nil }
        return ending.recorded_at.timeIntervalSince(milestones[index].recorded_at)
    }

    package static func invocationStart(
        _ invocationID: String, milestones: [Components.Schemas.RunMilestone],
        clocks: Components.Schemas.RunClocks? = nil
    ) -> Date? {
        if let clocks {
            return clocks.active_intervals.first(where: { $0.invocation_id == invocationID })?.started_at
        }
        return milestones.first(where: {
            $0.kind == .invocation_started && $0.invocation_id == invocationID
        })?.recorded_at
    }

    private static func waitingSpans(
        runID: String, _ items: [Components.Schemas.AttentionItemSnapshot], now: Date
    ) -> [Span] {
        items.compactMap { snapshot in
            let item = snapshot.item
            guard DecisionModel.runID(of: item.subject) == runID, let created = item.created_at else { return nil }
            let closed = item.status == .open ? now : item.conclusion?.value1.concluded_at ?? item.decided_at
            return closed.map { Span(start: created, end: $0) }
        }
    }
}
