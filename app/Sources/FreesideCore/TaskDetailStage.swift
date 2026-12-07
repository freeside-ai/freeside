import Foundation
import FreesideAPI

extension TaskDisplay {
    static func detailStage(
        _ task: Components.Schemas.Task, runs: [Components.Schemas.RunSnapshot],
        history: Components.Schemas.TaskTimeline?,
        reviewRounds: [String: [Components.Schemas.RunReviewRound]] = [:]
    ) -> Components.Schemas.StageName? {
        guard let current = task.current_position?.value1 else { return nil }
        if let stage = currentStage(task, runs: runs, history: history, reviewRounds: reviewRounds) {
            return stage.stage
        }
        if let run = runs.first(where: { $0.run.id == current.run_id })?.run,
            RunDisplay.workflowPhase(run)?.stage == .verification
        {
            return .verification
        }
        return current.stage.flatMap { Components.Schemas.StageName(rawValue: RunDisplay.canonicalStageName($0)) }
    }

    static func currentStage(
        _ task: Components.Schemas.Task, runs: [Components.Schemas.RunSnapshot],
        history: Components.Schemas.TaskTimeline?,
        reviewRounds: [String: [Components.Schemas.RunReviewRound]] = [:]
    ) -> CurrentStage? {
        guard let current = task.current_position?.value1, let history,
            let start = TaskTimelinePresentation.newestStageStart(
                TaskTimelinePresentation.rows(history, reviewRounds: reviewRounds))
        else { return nil }
        let run = runs.first { $0.run.id == current.run_id }?.run
        let heading = run.flatMap { RunDisplay.stageHeading($0) }
        if let run, RunDisplay.workflowPhase(run)?.stage == .verification, start.stage != .verification {
            let startIsNewer =
                publicationInstant(history, runID: run.id).flatMap { published in
                    start.recordedAt.map { published < $0 }
                } ?? false
            if !startIsNewer { return CurrentStage(stage: .verification, round: heading?.round) }
        }
        if start.stage == .review {
            return CurrentStage(
                stage: .review, round: TaskTimelinePresentation.newestReviewRound(history).map { "Round \($0)" })
        }
        let round = heading?.label == AttentionDisplay.label(start.stage) ? heading?.round : nil
        return CurrentStage(stage: start.stage, round: round)
    }

    private static func publicationInstant(
        _ history: Components.Schemas.TaskTimeline, runID: String
    ) -> Date? {
        guard let run = history.sections.flatMap(\.runs).first(where: { $0.run_id == runID }) else { return nil }
        let milestone = run.milestones.first {
            $0.kind == .publication_ready || $0.kind == .publication_blocked || $0.kind == .work_unit_completed
        }?.recorded_at
        let hold = run.hold?.value1
        let held = hold.flatMap { RunDisplay.publicationHoldReasons.contains($0.reason) ? $0.first_observed_at : nil }
        return [milestone, held].compactMap { $0 }.max()
    }
}
