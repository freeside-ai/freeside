import Foundation
import FreesideAPI
import Testing

@testable import FreesideCore
@testable import FreesideModel

@MainActor
@Suite struct TaskTimeStripViewTests {
    private let utc = TimeZone.gmt
    private let enUS = Locale(identifier: "en_US")

    private func strip() throws -> TaskTimeStrip.Strip {
        let fixture = TaskFixtures.taskStrip()
        return try #require(
            TaskTimeStrip.strip(
                runs: TaskTimelinePresentation.timeStripRuns(
                    fixture.history, task: fixture.task.task, synced: fixture.runs),
                attentionItems: AttentionFixtures.taskStripItems(), now: RunFixtures.taskStripNow))
    }

    @Test func theSummaryNamesTheElapsedTimeTheRunsAndEachTotal() throws {
        #expect(
            TaskTimeStripView.summary(try strip(), locale: enUS)
                == "Elapsed 4 hours, 50 minutes across 3 runs: agent working 2 hours, 3 minutes, "
                + "waiting on you 57 minutes, held 20 minutes, other 15 minutes, between runs 1 hour, 15 minutes.")
    }

    @Test func aSingleRunsSummaryNamesNoTimeBetweenRuns() throws {
        let fixture = TaskFixtures.taskStrip()
        let retry = try #require(
            TaskTimelinePresentation.timeStripRuns(fixture.history, task: fixture.task.task, synced: fixture.runs)
                .first { $0.runID == RunFixtures.taskStripRetryRunID })
        let strip = try #require(
            TaskTimeStrip.strip(
                runs: [retry], attentionItems: AttentionFixtures.taskStripItems(), now: RunFixtures.taskStripNow))
        #expect(
            TaskTimeStripView.summary(strip, locale: enUS)
                == "Elapsed 1 hour, 15 minutes across 1 run: agent working 24 minutes, "
                + "waiting on you 26 minutes, held 20 minutes, other 5 minutes.")
    }

    private func oneRun(_ segments: [(RunTimeStrip.Kind, TimeInterval)]) -> TaskTimeStrip.Strip {
        let start = RunFixtures.taskStripNow
        var cuts: [RunTimeStrip.Segment] = []
        var at = start
        for (kind, seconds) in segments {
            cuts.append(.init(kind: kind, start: at, end: at.addingTimeInterval(seconds)))
            at = at.addingTimeInterval(seconds)
        }
        return TaskTimeStrip.Strip(parts: [
            .run(.init(runID: RunFixtures.taskStripRetryRunID, start: start, end: at, segments: cuts))
        ])
    }

    @Test func theLegendNamesOnlyTheKindsWhoseTotalShowsAsMoreThanNothing() throws {
        #expect(TaskTimeStripView.legendKinds(try strip(), locale: enUS) == RunTimeStrip.Kind.allCases)
        let strip = oneRun([(.agentWorking, 1_800), (.waitingOnYou, 20), (.held, 40)])
        #expect(TaskTimeStripView.legendKinds(strip, locale: enUS) == [.agentWorking, .held])
    }

    @Test func aStripWithNoTimeToShowKeepsOther() {
        #expect(TaskTimeStripView.legendKinds(oneRun([(.agentWorking, 20)]), locale: enUS) == [.other])
    }

    @Test func briefStagesShowSecondsEvenWhenTheLegendRoundsToZero() {
        let stage = TaskTimeStripView.Stage(name: "Verification", duration: 20)
        #expect(stage.description(locale: enUS) == "Verification, 20 seconds")
    }

    @Test func betweenRunsShowsOnlyWithTimeBetweenRuns() throws {
        #expect(TaskTimeStripView.showsBetweenRuns(try strip(), locale: enUS))
        #expect(!TaskTimeStripView.showsBetweenRuns(oneRun([(.agentWorking, 1_800)]), locale: enUS))
    }

    @Test func eachRunsPartOpensItsRunAndBetweenRunsOpensNothing() throws {
        let fixture = TaskFixtures.taskStrip()
        let items = TaskTimeStripView.items(
            try strip(), timeline: fixture.history, now: RunFixtures.taskStripNow, locale: enUS, timeZone: utc)
        #expect(items[1].stages.map(\.name) == ["Implementation · 1", "Waiting on you", "Implementation · 1"])
        #expect(items[1].stages.map { $0.duration / 60 } == [39, 31, 39])
        #expect(items[2].stages.isEmpty)
        #expect(items[3].stages.map(\.name) == ["Implementation · 2", "Held", "Implementation · 2", "Waiting on you"])
        #expect(
            items.map(\.opensRunID) == [
                RunFixtures.taskStripSpecificationRunID, RunFixtures.taskStripFirstRunID, nil,
                RunFixtures.taskStripRetryRunID,
            ])
        #expect(
            items.map(\.label) == [
                "Specification, 31 minutes, Aug 12, 2:40\u{202F}AM to Aug 12, 3:11\u{202F}AM",
                "Implementation · Attempt 1, 1 hour, 49 minutes, Aug 12, 3:11\u{202F}AM to Aug 12, 5:00\u{202F}AM",
                "Between runs, 1 hour, 15 minutes, Aug 12, 5:00\u{202F}AM to Aug 12, 6:15\u{202F}AM",
                "Implementation · Attempt 2, 1 hour, 15 minutes, Aug 12, 6:15\u{202F}AM to Aug 12, 7:30\u{202F}AM",
            ])
    }

    @Test func aRunWithServedClocksIsFinishedByTheirEnd() throws {
        let fixture = TaskFixtures.taskStrip()
        let task = fixture.task.task
        let runs = fixture.history.sections.flatMap(\.runs)
        var retry = try #require(runs.first { $0.run_id == RunFixtures.taskStripRetryRunID })
        var first = try #require(runs.first { $0.run_id == RunFixtures.taskStripFirstRunID })
        var synced = try #require(fixture.runs.first { $0.run.id == retry.run_id }).run
        synced.lifecycle = .finished
        #expect(!TaskTimelinePresentation.runIsFinished(retry, task: task, synced: synced))
        #expect(TaskTimelinePresentation.runIsFinished(first, task: task, synced: nil))

        retry.clocks?.value1.ended_at = RunFixtures.taskStripInstant(minute: 262)
        #expect(TaskTimelinePresentation.runIsFinished(retry, task: task, synced: nil))
        first.clocks?.value1.ended_at = nil
        #expect(!TaskTimelinePresentation.runIsFinished(first, task: task, synced: nil))
    }

    @Test func aRunIsFinishedByItsSyncedLifecycleElseTheRunChipsRule() throws {
        let fixture = TaskFixtures.taskStrip()
        let task = fixture.task.task
        let runs = fixture.history.sections.flatMap(\.runs)
        var retry = try #require(runs.first { $0.run_id == RunFixtures.taskStripRetryRunID })
        var first = try #require(runs.first { $0.run_id == RunFixtures.taskStripFirstRunID })
        retry.clocks = nil
        first.clocks = nil
        var synced = try #require(fixture.runs.first { $0.run.id == retry.run_id }).run

        #expect(!TaskTimelinePresentation.runIsFinished(retry, task: task, synced: synced))
        synced.lifecycle = .finished
        #expect(TaskTimelinePresentation.runIsFinished(retry, task: task, synced: synced))
        var supersededButActive = synced
        supersededButActive.lifecycle = .active
        #expect(!TaskTimelinePresentation.runIsFinished(first, task: task, synced: supersededButActive))

        synced.lifecycle = .unknown
        #expect(!TaskTimelinePresentation.runIsFinished(retry, task: task, synced: synced))
        #expect(!TaskTimelinePresentation.runIsFinished(retry, task: task, synced: nil))
        #expect(TaskTimelinePresentation.runIsFinished(first, task: task, synced: nil))
        let stopped = TaskFixtures.confirmedStopped(fixture.task).task
        #expect(TaskTimelinePresentation.runIsFinished(retry, task: stopped, synced: nil))

        #expect(
            TaskTimelinePresentation.timeStripRuns(fixture.history, task: task, synced: []).map(\.finished)
                == TaskTimelinePresentation.timeStripRuns(fixture.history, task: task, synced: fixture.runs)
                .map(\.finished))
    }
}
