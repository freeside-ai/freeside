import Foundation
import FreesideAPI

package enum TaskTimeStrip {
    package struct Run: Equatable, Sendable {
        package let runID: String
        package let finished: Bool
        package let milestones: [Components.Schemas.RunMilestone]
        package let holdHistory: [Components.Schemas.RunHoldSpan]
        package let clocks: Components.Schemas.RunClocks?

        package init(
            runID: String, finished: Bool, milestones: [Components.Schemas.RunMilestone],
            holdHistory: [Components.Schemas.RunHoldSpan] = [], clocks: Components.Schemas.RunClocks? = nil
        ) {
            self.runID = runID
            self.finished = finished
            self.milestones = milestones
            self.holdHistory = holdHistory
            self.clocks = clocks
        }
    }

    package enum Phase: Comparable, Sendable {
        case work
        case review(Int)
        case verification
        case publication
        case waitingOnYou
        case held
    }

    package struct PhaseSpan: Equatable, Sendable {
        package let phase: Phase
        package let start: Date
        package var end: Date

        package var duration: TimeInterval { end.timeIntervalSince(start) }
    }

    package struct RunPart: Equatable, Sendable {
        package let runID: String
        package let start: Date
        package let end: Date
        package let segments: [RunTimeStrip.Segment]

        package var duration: TimeInterval { end.timeIntervalSince(start) }

        func slice(from: Date, to: Date) -> RunPart {
            let kept = segments.filter { $0.end > from && $0.start < to }.map { segment in
                RunTimeStrip.Segment(
                    kind: segment.kind, start: max(segment.start, from), end: min(segment.end, to),
                    holdReason: segment.holdReason)
            }
            return RunPart(runID: runID, start: from, end: to, segments: kept)
        }

        package func phases(
            milestones: [Components.Schemas.RunMilestone], events: [Components.Schemas.TaskEvent]
        ) -> [PhaseSpan] {
            let reviews = events.filter { $0.run_id == runID && ($0.review != nil || $0.external_review != nil) }
            let reviewers = Set(reviews.compactMap { $0.review?.value1.invocation_id })
            var changes: [Date: Phase] = [:]
            func record(_ phase: Phase, at time: Date) {
                changes[time] = max(changes[time] ?? .work, phase)
            }
            for event in reviews where event.kind == .review_requested || event.kind == .external_review_reentered {
                guard let round = event.review?.value1.round ?? event.external_review?.value1.round else { continue }
                record(.review(round), at: event.recorded_at)
            }
            for milestone in milestones {
                switch milestone.kind {
                case .invocation_started:
                    if let id = milestone.invocation_id, !reviewers.contains(id) {
                        record(.work, at: milestone.recorded_at)
                    }
                case .verification_started:
                    if case .review = changes[milestone.recorded_at],
                        milestones.contains(where: {
                            $0.kind == .verification_passed && $0.invocation_id == milestone.invocation_id
                                && $0.recorded_at == milestone.recorded_at
                        })
                    {
                        continue
                    }
                    record(.verification, at: milestone.recorded_at)
                case .publication_ready, .publication_blocked:
                    record(.publication, at: milestone.recorded_at)
                default: break
                }
            }
            var spans: [PhaseSpan] = []
            var pending = changes.sorted { $0.key < $1.key }[...]
            var phase = Phase.work
            for segment in segments {
                var from = segment.start
                while from < segment.end {
                    while let change = pending.first, change.key <= from {
                        phase = change.value
                        pending.removeFirst()
                    }
                    let to = min(segment.end, pending.first?.key ?? segment.end)
                    let visible: Phase =
                        switch segment.kind {
                        case .waitingOnYou: .waitingOnYou
                        case .held: .held
                        case .agentWorking, .other: phase
                        }
                    if spans.last?.phase == visible {
                        spans[spans.count - 1].end = to
                    } else {
                        spans.append(PhaseSpan(phase: visible, start: from, end: to))
                    }
                    from = to
                }
            }
            return spans
        }
    }

    package enum Part: Equatable, Sendable {
        case run(RunPart)
        case betweenRuns(start: Date, end: Date)

        package var start: Date {
            switch self {
            case .run(let part): part.start
            case .betweenRuns(let start, _): start
            }
        }

        package var end: Date {
            switch self {
            case .run(let part): part.end
            case .betweenRuns(_, let end): end
            }
        }

        package var duration: TimeInterval { end.timeIntervalSince(start) }
    }

    package struct Strip: Equatable, Sendable {
        package let parts: [Part]

        package var start: Date { parts[0].start }
        package var end: Date { parts[parts.count - 1].end }
        package var elapsed: TimeInterval { end.timeIntervalSince(start) }

        package var runParts: [RunPart] {
            parts.compactMap { part in
                if case .run(let run) = part { run } else { nil }
            }
        }

        package var runCount: Int { Set(runParts.map(\.runID)).count }

        package func total(_ kind: RunTimeStrip.Kind) -> TimeInterval {
            runParts.flatMap(\.segments).filter { $0.kind == kind }.reduce(0) { $0 + $1.duration }
        }

        package var betweenRuns: TimeInterval {
            parts.reduce(0) { total, part in
                if case .betweenRuns = part { total + part.duration } else { total }
            }
        }
    }

    package static func strip(
        runs: [Run],
        attentionItems: [Components.Schemas.AttentionItemSnapshot],
        now: Date
    ) -> Strip? {
        let ordered = wholeRuns(runs, attentionItems: attentionItems, now: now)
            .sorted { ($0.start, $0.end, $0.runID) < ($1.start, $1.end, $1.runID) }

        let cuts = Set(ordered.flatMap { [$0.start, $0.end] }).sorted()
        var parts: [Part] = []
        for (from, to) in zip(cuts, cuts.dropFirst()) {
            let owner = ordered.last { $0.start <= from && $0.end >= to }
            switch (owner, parts.last) {
            case (let owner?, .run(let previous)?) where previous.runID == owner.runID:
                parts[parts.count - 1] = .run(owner.slice(from: previous.start, to: to))
            case (let owner?, _):
                parts.append(.run(owner.slice(from: from, to: to)))
            case (nil, .betweenRuns(let start, _)?):
                parts[parts.count - 1] = .betweenRuns(start: start, end: to)
            case (nil, _):
                parts.append(.betweenRuns(start: from, end: to))
            }
        }
        return parts.isEmpty ? nil : Strip(parts: parts)
    }

    package static func runSpans(
        runs: [Run],
        attentionItems: [Components.Schemas.AttentionItemSnapshot],
        now: Date
    ) -> [String: DateInterval] {
        Dictionary(
            wholeRuns(runs, attentionItems: attentionItems, now: now).map {
                ($0.runID, DateInterval(start: $0.start, end: $0.end))
            },
            uniquingKeysWith: { first, _ in first })
    }

    private static func wholeRuns(
        _ runs: [Run], attentionItems: [Components.Schemas.AttentionItemSnapshot], now: Date
    ) -> [RunPart] {
        runs.compactMap { run in
            RunTimeStrip.strip(
                runID: run.runID, finished: run.finished, milestones: oldestFirst(run.milestones),
                attentionItems: attentionItems, holdHistory: run.holdHistory, clocks: run.clocks, now: now
            ).map { RunPart(runID: run.runID, start: $0.start, end: $0.end, segments: $0.segments) }
        }
    }

    static func oldestFirst(_ milestones: [Components.Schemas.RunMilestone]) -> [Components.Schemas.RunMilestone] {
        milestones.enumerated()
            .sorted { ($0.element.recorded_at, $0.offset) < ($1.element.recorded_at, $1.offset) }
            .map(\.element)
    }
}
