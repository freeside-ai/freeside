import Foundation
import FreesideAPI
import Testing

@testable import FreesideCore
@testable import FreesideModel

@Suite struct TaskDetailStageTests {
    private typealias Stage = Components.Schemas.StageName

    private func stage(
        _ page: TaskProgressFixtures.Case, reviewRounds: [String: [Components.Schemas.RunReviewRound]] = [:]
    ) -> Stage? {
        TaskDisplay.detailStage(page.task, runs: page.runs, history: page.history, reviewRounds: reviewRounds)
    }

    private func chip(
        _ page: TaskProgressFixtures.Case, reviewRounds: [String: [Components.Schemas.RunReviewRound]] = [:]
    ) -> String {
        TaskDisplay.detailStatus(
            TaskDisplay.rowLines(page.task, position: page.position).status,
            stage: stage(page, reviewRounds: reviewRounds))
    }

    private func holdCallout(_ page: TaskProgressFixtures.Case) -> TaskDisplay.HoldCallout? {
        TaskDisplay.holdCallout(page.task, position: page.position, stage: stage(page))
    }

    private func held(
        _ page: TaskProgressFixtures.Case, on reason: Components.Schemas.RunHoldReason = .input_unavailable
    ) -> TaskProgressFixtures.Case {
        var page = page
        page.runs[0].run.hold_reason = .init(value1: reason)
        page.task.current_position?.value1.hold_reason = .init(value1: reason)
        return page
    }

    private var verifying: TaskProgressFixtures.Case {
        var page = TaskStageFixtures.page(.verification)
        page.runs[0].run.hold_reason = nil
        page.runs[0].run.latest_milestone = .init(value1: .publication_ready)
        return page
    }

    private var unknown: TaskProgressFixtures.Case {
        var page = TaskStageFixtures.page(.implementation)
        page.history = nil
        page.task.current_position?.value1.stage = nil
        return page
    }

    @Test func aWorkingTasksChipNamesItsStage() {
        #expect(chip(TaskStageFixtures.page(.specification)) == "In Specification")
        #expect(chip(TaskStageFixtures.page(.implementation)) == "In Implementation")
        #expect(chip(TaskStageFixtures.page(.review)) == "In Review")
        #expect(chip(verifying) == "In Verification")
        #expect(chip(TaskStageFixtures.page(.returned)) == "In Implementation")
        #expect(chip(TaskStageFixtures.page(.secondCampaign)) == "In Specification")
        let remediation = TaskStageFixtures.page(.remediation)
        let rounds = TaskStageFixtures.script(.remediation).reviewRounds
        #expect(chip(remediation, reviewRounds: rounds) == "In Implementation")
        #expect(chip(remediation) == "In Review")
        let review = TaskStageFixtures.page(.review)
        #expect(TaskDisplay.rowLines(review.task, position: review.position).status == "In Progress")
    }

    @Test func anUnknownStageKeepsInProgress() {
        #expect(stage(unknown) == nil)
        #expect(chip(unknown) == "In Progress")
        var unnamed = unknown
        unnamed.task.current_position?.value1.stage = "triage"
        #expect(chip(unnamed) == "In Progress")
        var noRole = TaskStageFixtures.page(.noRole)
        noRole.history?.events.removeAll { $0.kind == .review_requested }
        #expect(stage(noRole) == .implementation)
        noRole.task.current_position?.value1.stage = nil
        #expect(chip(noRole) == "In Progress")
    }

    @Test func theHeaderReadsTheNewestStartPointElseThePosition() {
        let review = TaskStageFixtures.page(.review)
        #expect(review.task.current_position?.value1.stage.map(RunDisplay.canonicalStageName) == "implementation")
        #expect(stage(review) == .review)
        var unloaded = review
        unloaded.history = nil
        #expect(stage(unloaded) == .implementation)
        #expect(chip(unloaded) == "In Implementation")
        let verification = TaskStageFixtures.page(.verification)
        let rows = TaskTimelinePresentation.rows(TaskStageFixtures.history(.verification))
        #expect(TaskTimelinePresentation.newestStage(rows) == .verification)
        #expect(stage(verification) == .verification)
        var runless = verification
        runless.runs = []
        #expect(stage(runless) == .verification)
        #expect(stage(TaskProgressFixtures.make("No position")) == nil)
    }

    @Test func theRowAndHeaderAgreeThroughAnExternalReviewReEntry() throws {
        func page(
            _ history: Components.Schemas.TaskTimeline, outcome: Components.Schemas.RunOutcome,
            milestone: Components.Schemas.RunMilestoneKind
        ) -> TaskProgressFixtures.Case {
            var page = TaskStageFixtures.page(history)
            page.runs[0].run.outcome = outcome
            page.runs[0].run.latest_milestone = .init(value1: milestone)
            return page
        }
        let windows: [(String, TaskProgressFixtures.Case, Stage, String?)] = [
            (
                "published",
                page(TaskHistoryFixtures.history(.published), outcome: .published, milestone: .publication_ready),
                .verification, nil
            ),
            (
                "withdrawn, publication newest",
                page(
                    TaskHistoryFixtures.externallyReviewed(requested: false), outcome: .pending,
                    milestone: .publication_ready),
                .review, "Round 2"
            ),
            (
                "withdrawn, a later milestone",
                page(
                    TaskHistoryFixtures.externallyReviewed(requested: false), outcome: .pending,
                    milestone: .invocation_started),
                .review, "Round 2"
            ),
            (
                "round 2 requested",
                page(
                    TaskHistoryFixtures.externallyReviewed(requested: true), outcome: .pending,
                    milestone: .invocation_started),
                .review, "Round 2"
            ),
            (
                "round 2 verifying",
                page(
                    TaskHistoryFixtures.externalRoundVerifying(), outcome: .pending,
                    milestone: .verification_started),
                .verification, nil
            ),
        ]
        for (name, page, expected, round) in windows {
            let history = try #require(page.history)
            let rail = TaskTimelinePresentation.newestStage(TaskTimelinePresentation.rows(history))
            let current = TaskDisplay.currentStage(page.task, runs: page.runs, history: history)
            let position = TaskDisplay.position(
                page.task, runs: page.runs, attentionItems: page.items, history: history, stage: current)
            let heading = try #require(position?.heading)
            #expect(rail == expected, "\(name)")
            #expect(stage(page) == expected, "\(name)")
            #expect(heading.label == AttentionDisplay.label(expected), "\(name)")
            if let round { #expect(heading.round == round, "\(name)") }
            if expected == .review {
                #expect(position?.rail.entries.first { $0.state == .current }?.id == expected.rawValue, "\(name)")
            }
        }
        var unloaded = windows[2].1
        unloaded.history = nil
        #expect(TaskDisplay.currentStage(unloaded.task, runs: unloaded.runs, history: nil) == nil)
    }

    @Test func aPublicationHoldNewerThanTheRailsStartSaysVerification() {
        var page = TaskStageFixtures.page(.review)
        page.runs[0].run.hold_reason = .init(value1: .verification_findings)
        let requested = page.history?.events.first?.recorded_at ?? .distantPast
        page.history?.sections[0].runs[0].hold = .init(
            value1: .init(
                run_id: page.runs[0].run.id, reason: .verification_findings,
                first_observed_at: requested.addingTimeInterval(60), last_observed_at: requested.addingTimeInterval(60))
        )
        #expect(stage(page) == .verification)
        #expect(TaskDisplay.currentStage(page.task, runs: page.runs, history: page.history)?.stage == .verification)
    }

    @Test func aHoldOutsidePublicationLeavesAReEntrysReview() throws {
        var page = TaskStageFixtures.page(TaskHistoryFixtures.externallyReviewed(requested: false))
        page.runs[0].run.outcome = .pending
        page.runs[0].run.latest_milestone = .init(value1: .publication_ready)
        page.runs[0].run.hold_reason = .init(value1: .attended_mode_active)
        let reentered = try #require(page.history?.events.first?.recorded_at)
        page.history?.sections[0].runs[0].hold = .init(
            value1: .init(
                run_id: page.runs[0].run.id, reason: .attended_mode_active,
                first_observed_at: reentered.addingTimeInterval(60), last_observed_at: reentered.addingTimeInterval(60))
        )
        #expect(stage(page) == .review)
        #expect(
            TaskDisplay.currentStage(page.task, runs: page.runs, history: page.history)
                == .init(stage: .review, round: "Round 2"))
    }

    @Test func aRoundRequestedAfterPublicationSaysReviewWithoutExternalReview() throws {
        var history = TaskHistoryFixtures.history(.published)
        let published = try #require(history.events.first?.recorded_at)
        let head = String(repeating: "a", count: 40)
        history.events.insert(
            .init(
                review: .init(
                    value1: .init(
                        invocation_id: "review-history-implementation-1-2", round: 2, head_sha: head, base_sha: head)),
                kind: .review_requested, recorded_at: published.addingTimeInterval(60),
                run_id: "history-implementation-1"),
            at: 0)
        var page = TaskStageFixtures.page(history)
        page.runs[0].run.outcome = .pending
        page.runs[0].run.latest_milestone = .init(value1: .publication_ready)
        let current = TaskDisplay.currentStage(page.task, runs: page.runs, history: page.history)
        #expect(current == .init(stage: .review, round: "Round 2"))
        #expect(stage(page) == .review)
        let position = TaskDisplay.position(
            page.task, runs: page.runs, attentionItems: page.items, history: page.history, stage: current)
        #expect(position?.heading?.text == "Review · Round 2")
    }

    @Test func everyOtherStatusKeepsItsWords() {
        for stage in Stage.allCases {
            for status in [
                "On Hold", "Queued", "Specification Approval Required", "Stopping", "Execution Failed",
                "Run Details Unavailable", "Finished · See Recorded Outcome", "Published · See Review Status",
            ] {
                #expect(TaskDisplay.detailStatus(status, stage: stage) == status)
            }
            #expect(
                TaskDisplay.detailStatus(TaskDisplay.inProgress, stage: stage)
                    == "In \(AttentionDisplay.label(stage))")
        }
        #expect(TaskDisplay.detailStatus(TaskDisplay.inProgress, stage: nil) == "In Progress")
        #expect(chip(TaskStageFixtures.page(.verification)) == "On Hold")
        #expect(chip(held(TaskStageFixtures.page(.specification), on: .identity_parallelism)) == "Queued")
        #expect(chip(held(TaskStageFixtures.page(.specification), on: .usage_pool_exhausted)) == "Queued")
        #expect(chip(held(TaskStageFixtures.page(.implementation), on: .machine_capacity)) == "Queued")
        #expect(chip(held(TaskStageFixtures.page(.implementation), on: .quota_window_exhausted)) == "On Hold")
        #expect(chip(TaskProgressFixtures.make("Approval required")) == "Specification Approval Required")
    }

    @Test func theCalloutLeadsWithTheStageAndCarriesNoRound() throws {
        let expected: [(TaskProgressFixtures.Case, String?)] = [
            (held(TaskStageFixtures.page(.specification)), "Specification"),
            (held(TaskStageFixtures.page(.implementation)), "Implementation"),
            (held(TaskStageFixtures.page(.review)), "Review"),
            (held(verifying), "Verification"),
            (held(unknown), nil),
        ]
        for (page, stage) in expected {
            let callout = try #require(holdCallout(page))
            #expect(callout.stage == stage)
            #expect(callout.hold == "Hold: Required input unavailable")
            #expect(!callout.hold.contains("Round"))
            #expect(callout.stage?.contains("Round") != true)
        }
        let verification = try #require(holdCallout(TaskStageFixtures.page(.verification)))
        #expect(verification == .init(stage: "Verification", hold: "Hold: Verification findings block publication"))
        let page = TaskStageFixtures.page(.verification)
        #expect(page.position?.heading?.round != nil)
        #expect(holdCallout(TaskStageFixtures.page(.review)) == nil)
    }
}
