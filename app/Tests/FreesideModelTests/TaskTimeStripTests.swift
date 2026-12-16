import Foundation
import FreesideAPI
import Testing

@testable import FreesideModel

@Suite struct TaskTimeStripTests {
    private static let base = Date(timeIntervalSince1970: 1_786_502_400)

    private static func at(_ minute: Int) -> Date {
        base.addingTimeInterval(TimeInterval(minute * 60))
    }

    private static func milestone(
        _ runID: String, _ kind: Components.Schemas.RunMilestoneKind, _ minute: Int, invocation: Int? = 1
    ) -> Components.Schemas.RunMilestone {
        .init(
            run_id: runID, kind: kind, invocation_id: invocation.map { "inv-\(runID)-\($0)" },
            recorded_at: at(minute))
    }

    private static func run(
        _ id: String, submitted: Int, working: Int, ended: Int? = nil, finished: Bool = true
    ) -> TaskTimeStrip.Run {
        var milestones = [
            milestone(id, .run_submitted, submitted, invocation: nil), milestone(id, .invocation_started, working),
        ]
        if let ended { milestones.append(milestone(id, .terminal_recorded, ended)) }
        return .init(runID: id, finished: finished, milestones: milestones.reversed())
    }

    private static func strip(
        _ runs: [TaskTimeStrip.Run], cards: [Components.Schemas.AttentionItemSnapshot] = [], now: Int
    ) -> TaskTimeStrip.Strip? {
        TaskTimeStrip.strip(runs: runs, attentionItems: cards, now: at(now))
    }

    private static func minute(_ date: Date) -> Int {
        Int(date.timeIntervalSince(base) / 60)
    }

    private static func name(_ kind: RunTimeStrip.Kind) -> String {
        switch kind {
        case .agentWorking: "agent"
        case .waitingOnYou: "waiting"
        case .held: "held"
        case .other: "other"
        }
    }

    private static func shape(_ strip: TaskTimeStrip.Strip?) -> [String] {
        guard let strip else { return [] }
        var cursor = strip.start
        for (index, part) in strip.parts.enumerated() {
            #expect(part.start == cursor && part.end > part.start)
            if index > 0 {
                switch (strip.parts[index - 1], part) {
                case (.betweenRuns, .betweenRuns): Issue.record("two between-runs parts touch")
                case (.run(let previous), .run(let run)) where previous.runID == run.runID:
                    Issue.record("two parts of \(run.runID) touch")
                default: break
                }
            }
            if case .run(let run) = part {
                #expect(run.segments.first?.start == run.start && run.segments.last?.end == run.end)
            }
            cursor = part.end
        }
        #expect(cursor == strip.end)
        #expect(
            RunTimeStrip.Kind.allCases.reduce(strip.betweenRuns) { $0 + strip.total($1) } == strip.elapsed)
        return strip.parts.map { part in
            switch part {
            case .run(let run):
                "\(run.runID): "
                    + run.segments.map { "\(name($0.kind)) \(minute($0.start))-\(minute($0.end))" }
                    .joined(separator: ", ")
            case .betweenRuns(let start, let end):
                "between \(minute(start))-\(minute(end))"
            }
        }
    }

    @Test func oneRunIsItsOwnRunStrip() {
        let strip = Self.strip([Self.run("a", submitted: 0, working: 2, ended: 10)], now: 60)
        #expect(Self.shape(strip) == ["a: other 0-2, agent 2-10"])
        #expect(strip?.runCount == 1)
        #expect(strip?.betweenRuns == 0)
    }

    @Test func publicationEndsWorkEvenBeforeTheCardAndFeedbackCanResumeIt() throws {
        let milestones = [
            Self.milestone("a", .publication_ready, 996, invocation: nil),
            Self.milestone("a", .terminal_recorded, 995, invocation: 2),
            Self.milestone("a", .invocation_started, 990, invocation: 2),
            Self.milestone("a", .verification_started, 30),
            Self.milestone("a", .verification_passed, 30),
            Self.milestone("a", .publication_ready, 30, invocation: nil),
            Self.milestone("a", .run_submitted, 0, invocation: nil),
        ]
        let run = TaskTimeStrip.Run(runID: "a", finished: false, milestones: milestones)
        var card = AttentionFixtures.taskStripItems()[0]
        card.item.subject = .run(.init(subject_type: .run, subject_id: "a", run_id: "a", task_id: "task"))
        card.item.created_at = Self.at(31)
        card.item.conclusion?.value1.concluded_at = Self.at(990)
        let strip = try #require(Self.strip([run], cards: [card], now: 1_000))
        let part = try #require(strip.runParts.first)
        let phases = part.phases(milestones: run.milestones, events: [])
        #expect(phases.map(\.phase) == [.work, .publication, .waitingOnYou, .work, .publication])
        #expect(part.phases(milestones: run.milestones.reversed(), events: []) == phases)
        #expect(phases.map { Self.minute($0.start) } == [0, 30, 31, 990, 996])
        #expect(phases.map(\.duration).reduce(0, +) == strip.elapsed)
        #expect(strip.total(.waitingOnYou) == 959 * 60)
        #expect(strip.runCount == 1)
    }

    @Test func reviewRoundsSurviveReviewerStartsAndClippingByAnotherRun() throws {
        func review(_ round: Int, at minute: Int) -> Components.Schemas.TaskEvent {
            .init(
                review: .init(
                    value1: .init(invocation_id: "inv-a-\(round)", round: round, head_sha: "h", base_sha: "b")),
                kind: .review_requested, recorded_at: Self.at(minute), run_id: "a")
        }
        let milestones = [
            Self.milestone("a", .run_submitted, 0, invocation: nil),
            Self.milestone("a", .invocation_started, 6),
            Self.milestone("a", .invocation_started, 12, invocation: 3),
            Self.milestone("a", .verification_started, 15, invocation: 4),
            Self.milestone("a", .verification_passed, 15, invocation: 4),
            Self.milestone("a", .verification_started, 20),
            Self.milestone("a", .publication_ready, 22),
        ]
        let run = TaskTimeStrip.Run(runID: "a", finished: false, milestones: milestones.reversed())
        let other = Self.run("b", submitted: 3, working: 4, ended: 8)
        let strip = try #require(Self.strip([run, other], now: 25))
        let part = try #require(strip.runParts.last)
        let phases = part.phases(milestones: run.milestones, events: [review(2, at: 15), review(1, at: 5)])
        #expect(phases.map(\.phase) == [.review(1), .work, .review(2), .verification, .publication])
        #expect(phases.map { Self.minute($0.start) } == [8, 12, 15, 20, 22])
        #expect(phases.map(\.duration).reduce(0, +) == part.duration)
    }

    @Test func aGapBetweenTwoRunsIsBetweenRuns() {
        let strip = Self.strip(
            [
                Self.run("b", submitted: 30, working: 31, ended: 40),
                Self.run("a", submitted: 0, working: 2, ended: 10),
            ], now: 60)
        #expect(Self.shape(strip) == ["a: other 0-2, agent 2-10", "between 10-30", "b: other 30-31, agent 31-40"])
        #expect(strip?.betweenRuns == TimeInterval(20 * 60))
        #expect(strip?.total(.agentWorking) == TimeInterval(17 * 60))
        #expect(strip?.elapsed == TimeInterval(40 * 60))
    }

    @Test func anOverlappingRunEndsWhereTheLaterOneStarts() {
        let strip = Self.strip(
            [
                Self.run("a", submitted: 0, working: 2, ended: 20),
                Self.run("b", submitted: 15, working: 16, ended: 30),
            ], now: 60)
        #expect(Self.shape(strip) == ["a: other 0-2, agent 2-15", "b: other 15-16, agent 16-30"])
        #expect(strip?.betweenRuns == 0)
    }

    @Test func aRunStartingOnASegmentEdgeCutsThere() {
        let strip = Self.strip(
            [
                Self.run("a", submitted: 0, working: 2, ended: 20),
                Self.run("b", submitted: 2, working: 3, ended: 30),
            ], now: 60)
        #expect(Self.shape(strip) == ["a: other 0-2", "b: other 2-3, agent 3-30"])
    }

    @Test func anEarlierRunOutlastingALaterOneResumesAfterIt() {
        let strip = Self.strip(
            [
                Self.run("a", submitted: 0, working: 2, ended: 30),
                Self.run("b", submitted: 5, working: 6, ended: 10),
            ], now: 60)
        #expect(
            Self.shape(strip) == ["a: other 0-2, agent 2-5", "b: other 5-6, agent 6-10", "a: agent 10-30"])
        #expect(strip?.runCount == 2)
        #expect(strip?.end == Self.at(30))
    }

    @Test func aContainedRunFollowedByAnotherLeavesNoFalseGap() {
        let strip = Self.strip(
            [
                Self.run("a", submitted: 0, working: 2, ended: 30),
                Self.run("b", submitted: 5, working: 6, ended: 10),
                Self.run("c", submitted: 40, working: 41, ended: 50),
            ], now: 60)
        #expect(
            Self.shape(strip) == [
                "a: other 0-2, agent 2-5", "b: other 5-6, agent 6-10", "a: agent 10-30", "between 30-40",
                "c: other 40-41, agent 41-50",
            ])
        #expect(strip?.betweenRuns == TimeInterval(10 * 60))
    }

    @Test func aRunStartingWithALongerOneIsDropped() {
        let strip = Self.strip(
            [
                Self.run("a", submitted: 0, working: 2, ended: 5),
                Self.run("b", submitted: 0, working: 1, ended: 30),
            ], now: 60)
        #expect(Self.shape(strip) == ["b: other 0-1, agent 1-30"])
    }

    @Test func noRunsOrNoMilestonesDrawNoStrip() {
        #expect(Self.strip([], now: 10) == nil)
        let empty: [TaskTimeStrip.Run] = [
            .init(runID: "a", finished: true, milestones: []),
            .init(runID: "b", finished: false, milestones: []),
        ]
        #expect(Self.strip(empty, now: 10) == nil)
    }

    @Test func aRunWithNoMilestonesIsSkipped() {
        let strip = Self.strip(
            [
                Self.run("a", submitted: 0, working: 2, ended: 10),
                .init(runID: "empty", finished: false, milestones: []),
                Self.run("b", submitted: 30, working: 31, ended: 40),
            ], now: 60)
        #expect(Self.shape(strip) == ["a: other 0-2, agent 2-10", "between 10-30", "b: other 30-31, agent 31-40"])
    }

    @Test func anUnfinishedLastRunEndsAtNow() {
        let strip = Self.strip(
            [
                Self.run("a", submitted: 0, working: 2, ended: 10),
                Self.run("b", submitted: 30, working: 31, finished: false),
            ], now: 60)
        #expect(Self.shape(strip) == ["a: other 0-2, agent 2-10", "between 10-30", "b: other 30-31, agent 31-60"])
        #expect(strip?.end == Self.at(60))
    }

    @Test func equalInstantsKeepRecordOrderBecauseDaemonSortsNewestFirst() {
        let id = "a"
        let served = [
            Self.milestone(id, .terminal_recorded, 15, invocation: nil),
            Self.milestone(id, .execution_export_recorded, 12, invocation: 2),
            Self.milestone(id, .invocation_started, 8, invocation: 2),
            Self.milestone(id, .invocation_started, 2, invocation: 1),
            Self.milestone(id, .execution_export_recorded, 2, invocation: 1),
            Self.milestone(id, .run_submitted, 0, invocation: nil),
        ]
        let strip = Self.strip([.init(runID: id, finished: true, milestones: served)], now: 60)
        #expect(Self.shape(strip) == ["a: other 0-8, agent 8-12, other 12-15"])
    }

    @Test func waitsOnARunCountInItsPart() {
        var card = AttentionFixtures.fixture(type: .agent_question)
        card.item.subject = .run(.init(subject_type: .run, subject_id: "b", run_id: "b", task_id: "task"))
        card.item.created_at = Self.at(35)
        let strip = Self.strip(
            [
                Self.run("a", submitted: 0, working: 2, ended: 10),
                .init(
                    runID: "b", finished: false,
                    milestones: [
                        Self.milestone("b", .execution_outcome_recorded, 35),
                        Self.milestone("b", .invocation_started, 31),
                        Self.milestone("b", .run_submitted, 30, invocation: nil),
                    ]),
            ], cards: [card], now: 50)
        #expect(
            Self.shape(strip) == [
                "a: other 0-2, agent 2-10", "between 10-30", "b: other 30-31, agent 31-35, waiting 35-50",
            ])
        #expect(strip?.total(.waitingOnYou) == TimeInterval(15 * 60))
    }

    private static func spans(_ runs: [TaskTimeStrip.Run], now: Int) -> [String: String] {
        TaskTimeStrip.runSpans(runs: runs, attentionItems: [], now: at(now)).mapValues {
            "\(minute($0.start))-\(minute($0.end))"
        }
    }

    @Test func eachRunSpansItsOwnStrip() {
        let runs = [
            Self.run("c", submitted: 40, working: 41, finished: false),
            Self.run("b", submitted: 5, working: 6, ended: 10),
            Self.run("a", submitted: 0, working: 2, ended: 30),
            .init(runID: "empty", finished: false, milestones: []),
        ]
        #expect(Self.spans(runs, now: 60) == ["a": "0-30", "b": "5-10", "c": "40-60"])
        #expect(Self.shape(Self.strip(runs, now: 60)).first == "a: other 0-2, agent 2-5")
    }

    @Test func aRunsHoldsAndClocksReachItsPart() {
        let milestones = [
            Self.milestone("a", .execution_export_recorded, 10), Self.milestone("a", .invocation_started, 6),
            Self.milestone("a", .run_submitted, 0, invocation: nil),
        ]
        let run = TaskTimeStrip.Run(
            runID: "a", finished: false, milestones: milestones,
            holdHistory: [
                .init(
                    run_id: "a", invocation_id: nil, reason: .machine_capacity, first_observed_at: Self.at(1),
                    last_observed_at: Self.at(5), cleared_at: Self.at(6))
            ],
            clocks: .init(
                started_at: Self.at(0), ended_at: Self.at(10), elapsed_seconds: 600, active_seconds: 240,
                active_intervals: [.init(invocation_id: "inv-a-1", started_at: Self.at(6), ended_at: Self.at(10))]))
        let strip = Self.strip([run], now: 60)
        #expect(Self.shape(strip) == ["a: other 0-1, held 1-6, agent 6-10"])
        #expect(strip?.runParts.first?.segments[1].holdReason == .machine_capacity)
    }
}
