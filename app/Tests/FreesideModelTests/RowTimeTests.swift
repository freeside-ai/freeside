import Foundation
import FreesideAPI
import Testing

@testable import FreesideModel

@Suite struct RowTimeTests {
    private typealias Schemas = Components.Schemas
    private typealias Item = Schemas.AttentionItemSnapshot

    private static func clock(_ time: String) throws -> Date {
        try Date("2026-12-17T\(time):00Z", strategy: .iso8601)
    }

    private static func task(
        _ id: String = "task", lifecycle: Schemas.Task.lifecyclePayload = .active,
        facts: [Schemas.TaskLifecycleFact] = []
    ) throws -> Schemas.TaskSnapshot {
        var snapshot = TaskFixtures.defaultTasks()[0]
        snapshot.task.id = id
        snapshot.task.created_at = try clock("09:00")
        snapshot.task.last_activity_at = try clock("12:00")
        snapshot.task.lifecycle = lifecycle
        snapshot.task.cancellation = nil
        snapshot.task.run_ids = ["run-1", "run-2"]
        snapshot.task.current_position = nil
        snapshot.task.lifecycle_facts = try [fact(.started, "09:00")] + facts
        return snapshot
    }

    private static func fact(
        _ kind: Schemas.TaskLifecycleFact.kindPayload, _ time: String, run: String = "run-1"
    ) throws -> Schemas.TaskLifecycleFact {
        .init(kind: kind, run_id: run, recorded_at: try clock(time))
    }

    private static func card(
        _ id: String = "card", task: String? = "task", asked: String, expires: String? = nil
    ) throws -> Item {
        var snapshot = AttentionFixtures.fixture(type: .spec_approval)
        snapshot.item.id = id
        snapshot.item.status = .open
        snapshot.item.created_at = try clock(asked)
        snapshot.item.decided_at = nil
        snapshot.item.expires_when = try expires.map(clock)
        snapshot.item.subject =
            task.map { .task(.init(subject_type: .task, subject_id: $0, task_id: $0)) }
            ?? .project(.init(subject_type: .project, subject_id: snapshot.item.project_id))
        return snapshot
    }

    private static func closed(
        _ card: Item, at time: String, _ action: Schemas.Action? = .approve, cause: Schemas.ConclusionCause = .decision,
        status: Schemas.ItemStatus = .resolved
    ) throws -> Item {
        var snapshot = card
        snapshot.item.status = status
        let instant = try clock(time)
        snapshot.item.decided_at = action == nil ? nil : instant
        snapshot.item.conclusion = .init(
            value1: .init(
                cause: cause, concluded_at: instant, reason: "",
                decision: action.map {
                    .init(
                        value1: .init(
                            command_id: "command", action: $0, device_id: "device", device_display_name: "Mac"))
                }))
        return snapshot
    }

    private static func list(
        open: [Item] = [], closed: [Item] = [], _ tasks: [Schemas.TaskSnapshot],
        runs: [Schemas.RunSnapshot] = [], history: [Schemas.TaskTimeline] = []
    ) -> UnifiedList {
        UnifiedList(
            open: open, closed: closed, tasks: tasks, runs: runs,
            taskTimelines: Dictionary(uniqueKeysWithValues: history.map { ($0.task_id, $0) }), projectFilter: nil)
    }

    private static func read(
        _ list: UnifiedList, _ id: UnifiedSelection = .task("task"), at now: String
    ) throws
        -> String?
    {
        let rows = [
            (RowTime.Section.needsYou, list.needsYou), (.working, list.working), (.finished, list.finished),
        ].flatMap { section, rows in rows.filter { $0.id == id }.map { (section, $0) } }
        try #require(rows.count == 1)
        let (section, row) = rows[0]
        guard let time = row.time else { return section.rawValue }
        #expect(time.section == section)
        return "\(time.section.rawValue) \(time.text(at: try clock(now)))"
    }

    @Test func aRowCountsFromTheEventThatPutTheTaskWhereItIs() throws {
        let active = try Self.task()
        let first = try Self.card("first", asked: "09:30")
        let approved = try Self.closed(first, at: "09:45")
        let second = try Self.card("second", asked: "10:02")
        let answered = try Self.closed(second, at: "10:05", .request_changes)
        let done = try Self.task(lifecycle: .finished, facts: [Self.fact(.completed, "10:10")])

        #expect(try Self.read(Self.list([active]), at: "09:25") == "Working 25m")
        #expect(try Self.read(Self.list(open: [first], [active]), at: "09:40") == "Needs You 10m")
        #expect(try Self.read(Self.list(closed: [approved], [active]), at: "10:00") == "Working 15m")
        #expect(
            try Self.read(Self.list(open: [second], closed: [approved], [active]), at: "10:04") == "Needs You 2m")
        #expect(
            try Self.read(Self.list(closed: [approved, answered], [active]), at: "10:09") == "Working 4m")
        #expect(
            try Self.read(Self.list(closed: [answered, approved], [done]), at: "10:15") == "Finished 5m")
    }

    @Test func onlyAHumanReturningTheTaskRestartsWorking() throws {
        let card = try Self.card(asked: "09:30")
        var legacy = try Self.closed(card, at: "09:45")
        legacy.item.conclusion = nil
        let cases: [(String, Item, String)] = [
            (
                "return that supersedes", try Self.closed(card, at: "09:45", .return_to_agent, status: .superseded),
                "15m"
            ),
            ("retry", try Self.closed(card, at: "09:45", .retry), "15m"),
            ("scope conflict answered", try Self.closed(card, at: "09:45", .answer_without_retry), "15m"),
            ("before conclusions were recorded", legacy, "15m"),
            ("acknowledged", try Self.closed(card, at: "09:45", .acknowledge), "1h"),
            ("dismissed", try Self.closed(card, at: "09:45", .dismiss), "1h"),
            ("expired", try Self.closed(card, at: "09:45", nil, cause: .expired, status: .expired), "1h"),
            (
                "replaced by the daemon",
                try Self.closed(card, at: "09:45", nil, cause: .superseded, status: .superseded), "1h"
            ),
            ("resolved by the daemon", try Self.closed(card, at: "09:45", nil, cause: .resolved_by_daemon), "1h"),
            ("another task", try Self.closed(Self.card(task: "other", asked: "09:30"), at: "09:45"), "1h"),
        ]
        for (name, item, expected) in cases {
            let list = Self.list(closed: [item], [try Self.task(), try Self.task("other")])
            #expect(try Self.read(list, at: "10:00") == "Working \(expected)", "\(name)")
        }
    }

    @Test func workingCountsFromThePersonStartingOrReopeningTheTask() throws {
        var proposed = try Self.task()
        proposed.task.lifecycle_facts = []
        #expect(try Self.read(Self.list([proposed]), at: "09:50") == "Working 50m")
        proposed.task.lifecycle_facts = [try Self.fact(.started, "09:55")]
        let reopened = try Self.task(facts: [
            Self.fact(.abandoned, "09:30"), Self.fact(.started, "09:55", run: "run-2"),
        ])
        for task in [proposed, reopened] {
            #expect(try Self.read(Self.list([task]), at: "10:00") == "Working 5m")
        }
    }

    @Test func aNewRunOrAnAutomaticWaitKeepsTheWorkingClock() throws {
        var waiting = try Self.task()
        var run = RunFixtures.defaultRuns()[0]
        run.run.id = "run-2"
        run.run.task_id = "task"
        run.run.created_at = try Self.clock("09:08")
        run.run.hold_reason = .init(value1: .identity_parallelism)
        waiting.task.current_position = .init(
            value1: .init(
                run_id: "run-2", stage: "review", round: 2,
                hold_reason: .init(value1: .identity_parallelism)))
        #expect(try Self.read(Self.list([waiting], runs: [run]), at: "09:15") == "Working 15m")
    }

    @Test func aTaskWithSeveralCardsCountsFromTheOldestStillOpen() throws {
        let task = try Self.task()
        let older = try Self.card("older", asked: "09:10", expires: "11:00")
        let newer = try Self.card("newer", asked: "09:30", expires: "12:00")
        let both = Self.list(open: [newer, older], [task])
        #expect(both.needsYou.first?.destination == .attentionItem("newer"))
        #expect(both.needsYou.first?.otherOpenDecisionCount == 1)
        #expect(both.needsYou.first?.soonestDeadlineItem?.id == "older")
        #expect(try Self.read(both, at: "09:40") == "Needs You 30m")

        for (decided, remaining, expected) in [(older, newer, "10m"), (newer, older, "30m")] {
            let concluded = try Self.closed(decided, at: "09:35")
            for list in [
                Self.list(open: [concluded, remaining], [task]),
                Self.list(open: [remaining], closed: [concluded], [task]),
            ] {
                let row = try #require(list.needsYou.first)
                #expect(row.destination == .attentionItem(remaining.item.id))
                #expect(row.otherOpenDecisionCount == 0)
                #expect(try Self.read(list, at: "09:40") == "Needs You \(expected)")
            }
        }

        var undated = older
        undated.item.created_at = nil
        #expect(try Self.read(Self.list(open: [newer, undated], [task]), at: "09:40") == "Needs You")

        let answered = try Self.closed(newer, at: "09:38")
        let receipt = try #require(Self.list(open: [answered], [task]).needsYou.first)
        #expect(receipt.destination == .attentionItem("newer"))
        #expect(receipt.time == RowTime(.working, since: try Self.clock("09:38")))

        var replaced = try Self.closed(older, at: "09:30", nil, cause: .superseded, status: .superseded)
        replaced.item.conclusion?.value1.successor_item_id = "newer"
        #expect(try Self.read(Self.list(open: [newer], closed: [replaced], [task]), at: "09:40") == "Needs You 10m")
        #expect(
            try Self.read(
                Self.list(closed: [Self.closed(older, at: "09:35"), Self.closed(newer, at: "09:38")], [task]),
                at: "09:40") == "Working 2m")
    }

    @Test func aFinishedTaskOrAStandaloneCardCountsFromItsOpenRequest() throws {
        let done = try Self.task(lifecycle: .finished, facts: [Self.fact(.completed, "09:20")])
        #expect(
            try Self.read(Self.list(open: [Self.card(asked: "09:30")], [done]), at: "09:40") == "Needs You 10m")

        let alone = try Self.card("alone", task: nil, asked: "09:30")
        #expect(try Self.read(Self.list(open: [alone], []), .item("alone"), at: "09:40") == "Needs You 10m")
        let expired = try Self.closed(alone, at: "09:35", nil, cause: .expired, status: .expired)
        #expect(try Self.read(Self.list(closed: [expired], []), .item("alone"), at: "09:40") == "Finished 5m")
    }

    private static func stopped(
        _ state: Schemas.TaskCancellationState, requested: String, confirmed: String?, episode: Int = 1,
        merged: Bool? = nil
    ) throws -> Schemas.TaskCancellation {
        .init(
            request_id: "stop",
            target: .init(task_id: "task", project_id: "freeside", episode_ordinal: episode, runs: []),
            target_digest: "sha256:stop", sync_epoch: "epoch", fence_revision: 1, requested_at: try clock(requested),
            closed_pr_merged: merged, state: state,
            acknowledgement: try confirmed.map {
                .init(
                    value1: .init(
                        id: "ack", request_id: "stop", target_digest: "sha256:stop", state: state,
                        evidence_digest: "sha256:stop", recorded_at: try clock($0)))
            })
    }

    @Test func finishedCountsFromTheEventThatEndedTheCurrentEpisode() throws {
        let restarted = try [
            Self.fact(.completed, "09:10"), Self.fact(.started, "09:15", run: "run-2"), Self.fact(.completed, "09:50"),
            Self.fact(.completed, "09:55", run: "run-2"),
        ]
        var stoppedWithoutARun = try Self.task(lifecycle: .stopped)
        stoppedWithoutARun.task.run_ids = []
        stoppedWithoutARun.task.lifecycle_facts = []
        stoppedWithoutARun.task.cancellation = .init(
            value1: try Self.stopped(.confirmed, requested: "09:40", confirmed: "09:55", episode: 0))
        var closedPullRequest = try Self.task(lifecycle: .finished, facts: [Self.fact(.abandoned, "09:50")])
        closedPullRequest.task.cancellation = .init(
            value1: try Self.stopped(.confirmed, requested: "09:40", confirmed: "09:55", merged: false))
        let cases = [
            ("completed", try Self.task(lifecycle: .finished, facts: [Self.fact(.completed, "09:55")])),
            (
                "marked complete after a stop",
                try Self.task(
                    lifecycle: .finished,
                    facts: [Self.fact(.abandoned, "09:30"), Self.fact(.operator_completed, "09:55")])
            ),
            ("an earlier episode reports late", try Self.task(lifecycle: .finished, facts: restarted)),
            ("abandoned", try Self.task(lifecycle: .abandoned, facts: [Self.fact(.abandoned, "09:55")])),
            ("stopped without a run", stoppedWithoutARun), ("pull request closed", closedPullRequest),
        ]
        for (name, task) in cases {
            #expect(try Self.read(Self.list([task]), at: "10:00") == "Finished 5m", "\(name)")
        }

        for state in [Schemas.TaskCancellationState.requested, .failed_to_stop] {
            var stopping = try Self.task()
            stopping.task.cancellation = .init(
                value1: try Self.stopped(state, requested: "09:40", confirmed: state == .failed_to_stop ? "09:55" : nil)
            )
            #expect(try Self.read(Self.list([stopping]), at: "10:00") == "Working 1h", "\(state)")
        }
    }

    @Test func aRunThatEndedWithoutATaskFactIsDatedByItsHistory() throws {
        var failed = try Self.task(lifecycle: .finished)
        failed.task.current_position = .init(value1: .init(run_id: "run-2", stage: "implementation"))
        var run = RunFixtures.defaultRuns()[0]
        run.run.id = "run-2"
        run.run.task_id = "task"
        run.run.outcome = .failed
        let history = Schemas.TaskTimeline(
            as_of_revision: 1, as_of: try Self.clock("12:00"), task_id: "task", project_id: failed.task.project_id,
            name: failed.task.display_names.task, events: [],
            sections: [
                .init(
                    events: [],
                    runs: [
                        .init(
                            run_id: "run-2",
                            milestones: [
                                .init(
                                    run_id: "run-2", kind: .terminal_recorded, terminal: .init(value1: .failed),
                                    recorded_at: try Self.clock("09:55")),
                                .init(
                                    run_id: "run-2", kind: .terminal_recorded, terminal: .init(value1: .completed),
                                    recorded_at: try Self.clock("09:20")),
                            ], events: [])
                    ])
            ])
        let later = try Self.task("later", lifecycle: .finished, facts: [Self.fact(.completed, "09:58")])
        let dated = Self.list([failed, later], runs: [run], history: [history])
        #expect(dated.finished.map(\.id) == [.task("later"), .task("task")])
        #expect(try Self.read(dated, at: "10:00") == "Finished 5m")

        let cached = RowTimeEvidence(items: [], runs: [run], timelines: ["task": history])
        #expect(cached.needsHistory(failed.task))
        #expect(!cached.needsHistory(later.task))

        let early = try Self.task("early", lifecycle: .finished, facts: [Self.fact(.completed, "09:01")])
        let undated = Self.list([failed, early], runs: [run])
        #expect(undated.finished.map(\.id) == [.task("early"), .task("task")])
        #expect(try Self.read(undated, at: "10:00") == "Finished")
    }

    @Test func finishedRowsThatEndedTogetherKeepOneOrder() throws {
        let tasks = try ["b", "a", "c"].map {
            try Self.task($0, lifecycle: .finished, facts: [Self.fact(.completed, "09:55")])
        }
        let expected: [UnifiedSelection] = [.task("a"), .task("b"), .task("c")]
        #expect(Self.list(tasks).finished.map(\.id) == expected)
        #expect(Self.list(tasks.reversed()).finished.map(\.id) == expected)
    }

    @Test func changingTheAgentRestartsWorkingOnlyWhenItReleasedTheTask() throws {
        func changed(_ source: Schemas.TaskLineSource, version: Int = 2) throws -> Schemas.TaskSnapshot {
            var snapshot = try Self.task()
            snapshot.task.task_lines = [
                .init(
                    id: "sha256:line", task_id: "task", role: .implementer, version: version, source: source,
                    set_by: "device", set_at: try Self.clock("09:45"))
            ]
            return snapshot
        }
        func history(_ reason: Schemas.RunHoldReason, cleared: String?) throws -> Schemas.TaskTimeline {
            let task = try Self.task().task
            return .init(
                as_of_revision: 1, as_of: try Self.clock("12:00"), task_id: "task", project_id: task.project_id,
                name: task.display_names.task, events: [],
                sections: [
                    .init(
                        events: [],
                        runs: [
                            .init(
                                run_id: "run-2", role: .init(value1: .implementation), milestones: [], events: [],
                                hold_history: [
                                    .init(
                                        run_id: "run-2", reason: reason, first_observed_at: try Self.clock("09:30"),
                                        last_observed_at: try Self.clock("09:44"),
                                        cleared_at: try cleared.map(Self.clock))
                                ])
                        ])
                ])
        }
        let refused = try history(.admission_policy_refused, cleared: "09:46")
        let client = try changed(.client_line_change)
        #expect(try Self.read(Self.list([client], history: [refused]), at: "10:00") == "Working 15m")
        #expect(try Self.read(Self.list([client]), at: "10:00") == "Working 1h")
        let optional = try history(.quota_window_exhausted, cleared: "09:46")
        #expect(try Self.read(Self.list([client], history: [optional]), at: "10:00") == "Working 1h")
        #expect(
            try Self.read(Self.list([changed(.router)], history: [refused]), at: "10:00") == "Working 1h")
        #expect(try Self.read(Self.list([changed(.alternate_agent_move)]), at: "10:00") == "Working 15m")

        let evidence = RowTimeEvidence(items: [], runs: [], timelines: [:])
        #expect(try evidence.needsHistory(changed(.client_line_change, version: 1).task))
        #expect(try evidence.needsHistory(changed(.router).task))
        #expect(try !evidence.needsHistory(changed(.router, version: 1).task))
        #expect(try !evidence.needsHistory(changed(.alternate_agent_move).task))
    }

    @Test(arguments: [
        (-600.0, "<1m", "less than a minute"), (59, "<1m", "less than a minute"), (60, "1m", "1 minute"),
        (3_599, "59m", "59 minutes"), (3_600, "1h", "1 hour"), (86_399, "23h", "23 hours"), (86_400, "1d", "1 day"),
        (172_800, "2d", "2 days"),
    ])
    func elapsedTimeRoundsDownToOneUnit(elapsed: TimeInterval, text: String, spoken: String) throws {
        let time = RowTime(.needsYou, since: try Self.clock("09:00"))
        let now = time.since.addingTimeInterval(elapsed)
        #expect(time.text(at: now) == text)
        #expect(time.spoken(at: now) == "In Needs You for \(spoken)")
        #expect(time.exact == "2026-12-17T09:00:00Z")
    }
}
