import Foundation
import FreesideAPI

package struct RowTime: Hashable, Sendable {
    package enum Section: String, Sendable {
        case needsYou = "Needs You"
        case working = "Working"
        case finished = "Finished"
    }

    package let section: Section
    package let since: Date

    package init(_ section: Section, since: Date) {
        self.section = section
        self.since = since
    }

    package func text(at now: Date) -> String {
        guard let elapsed = elapsed(at: now) else { return "<1m" }
        return "\(elapsed.count)\(elapsed.unit.symbol)"
    }

    package func spoken(at now: Date) -> String {
        let duration =
            elapsed(at: now).map { "\($0.count) \($0.unit.rawValue)\($0.count == 1 ? "" : "s")" }
            ?? "less than a minute"
        return "In \(section.rawValue) for \(duration)"
    }

    package var exact: String { since.formatted(.iso8601) }

    private enum Unit: String {
        case minute, hour, day

        var symbol: String {
            switch self {
            case .minute: "m"
            case .hour: "h"
            case .day: "d"
            }
        }
    }

    private func elapsed(at now: Date) -> (count: Int, unit: Unit)? {
        let seconds = Int(max(0, now.timeIntervalSince(since)))
        return switch seconds {
        case ..<60: nil
        case ..<3_600: (seconds / 60, .minute)
        case ..<86_400: (seconds / 3_600, .hour)
        default: (seconds / 86_400, .day)
        }
    }
}

struct RowTimeEvidence {
    private let itemsByTaskID: [String: [Components.Schemas.AttentionItem]]
    private let runsByID: [String: Components.Schemas.Run]
    private let timelines: [String: Components.Schemas.TaskTimeline]

    init(
        items: [Components.Schemas.AttentionItem], runs: [Components.Schemas.RunSnapshot],
        timelines: [String: Components.Schemas.TaskTimeline]
    ) {
        itemsByTaskID = Dictionary(
            grouping: items.filter { $0.status != .open && UnifiedList.taskID(of: $0) != nil },
            by: { UnifiedList.taskID(of: $0) ?? "" })
        runsByID = Dictionary(runs.map { ($0.run.id, $0.run) }, uniquingKeysWith: { first, _ in first })
        self.timelines = timelines
    }

    static func needsYou(_ open: [Components.Schemas.AttentionItemSnapshot]) -> RowTime? {
        let asked = open.compactMap(\.item.created_at)
        return asked.count == open.count ? asked.min().map { RowTime(.needsYou, since: $0) } : nil
    }

    static func closed(_ item: Components.Schemas.AttentionItem) -> RowTime? {
        (item.conclusion?.value1.concluded_at ?? item.decided_at).map { RowTime(.finished, since: $0) }
    }

    func quiet(_ task: Components.Schemas.Task) -> RowTime? {
        TaskDisplay.isActive(task)
            ? RowTime(.working, since: workingSince(task))
            : finishedSince(task).map { RowTime(.finished, since: $0) }
    }

    func requiredAgentChange(_ task: Components.Schemas.Task) -> Components.Schemas.RunHold? {
        TaskDisplay.requiredAgentChange(task, run: newestRun(task), history: timelines[task.id])?.hold
    }

    func needsHistory(_ task: Components.Schemas.Task) -> Bool {
        let run = newestRun(task)
        guard TaskDisplay.isActive(task) else {
            return recordedEnd(task) == nil && run.map(Self.milestoneCanDate) == true
        }
        let since = workingSince(task)
        return TaskDisplay.holdReason(task, run: run) == .admission_policy_refused
            || task.task_lines.contains {
                Self.mayFollowOperatorChange($0) && $0.set_at > since
            }
    }

    private func newestRun(_ task: Components.Schemas.Task) -> Components.Schemas.Run? {
        (task.current_position?.value1.run_id ?? task.run_ids.last).flatMap { runsByID[$0] }
    }

    private func history(_ task: Components.Schemas.Task) -> Components.Schemas.TaskTimeline? {
        timelines[task.id].flatMap { $0.task_id == task.id && $0.project_id == task.project_id ? $0 : nil }
    }

    private func workingSince(_ task: Components.Schemas.Task) -> Date {
        let decisions = (itemsByTaskID[task.id] ?? []).compactMap(Self.handBack)
        let starts = task.lifecycle_facts.filter { $0.kind == .started }.map(\.recorded_at)
        return ([task.created_at] + starts + decisions + agentChanges(task)).max() ?? task.created_at
    }

    private static func handBack(_ item: Components.Schemas.AttentionItem) -> Date? {
        guard let conclusion = item.conclusion?.value1 else {
            return item.status == .resolved || item.status == .superseded ? item.decided_at : nil
        }
        guard conclusion.cause == .decision, let decision = conclusion.decision?.value1,
            returnsWork(decision.action)
        else { return nil }
        return conclusion.concluded_at
    }

    private static func returnsWork(_ action: Components.Schemas.Action) -> Bool {
        switch action {
        case .approve, .approve_with_changes, .request_changes, .start, .start_with_changes, .finish_now,
            .apply_then_finish, .continue_under_policy, .retry, .retry_with_capabilities,
            .retry_with_alternate_agent, .answer_and_retry, .answer_without_retry, .return_to_agent,
            .rerun_trust_evaluation, .recover_review, .adopt_review_configuration, .resolve_reenrollment,
            .declare_host_lost, .accept_recommended_route, .choose_alternative_route, .adjudicate_findings:
            true
        case .dismiss, .decline, .stop, .stop_unattended, .resume_unattended, .snooze, .acknowledge,
            .run_doctor, .open_pr, .mark_seen, .inspect_trust_failure, .discuss, .convert_to_policy, .unknown:
            false
        }
    }

    private static func mayFollowOperatorChange(_ line: Components.Schemas.TaskLine) -> Bool {
        switch line.source {
        case .cli_line_change, .client_line_change: true
        case .submit_task, .cli_submit, .proposal_start, .router, .triage, .unknown: line.version > 1
        case .alternate_agent_move: false
        }
    }

    private struct LineChange {
        let role: Components.Schemas.TaskLineRole
        let source: Components.Schemas.TaskLineSource
        let setAt: Date
    }

    private func agentChanges(_ task: Components.Schemas.Task) -> [Date] {
        let history = history(task)
        let recorded = (history?.events ?? []).compactMap { event in
            event.line.map {
                LineChange(role: $0.value1.role, source: $0.value1.source, setAt: event.recorded_at)
            }
        }
        let current = task.task_lines.map { LineChange(role: $0.role, source: $0.source, setAt: $0.set_at) }
        let runs = history?.sections.flatMap(\.runs) ?? []
        return (current + recorded).filter { change in
            switch change.source {
            case .alternate_agent_move: true
            case .cli_line_change, .client_line_change:
                runs.contains { Self.releasedRefusal(of: $0, by: change) }
            case .submit_task, .cli_submit, .proposal_start, .router, .triage, .unknown: false
            }
        }.map(\.setAt)
    }

    private static func releasedRefusal(
        of run: Components.Schemas.TaskTimelineRun, by change: LineChange
    ) -> Bool {
        let role: Components.Schemas.TaskRunRole? =
            switch change.role {
            case .specifier: .specification
            case .implementer, .remediator, .reviewer: .implementation
            case .unknown: nil
            }
        guard let role, run.role?.value1 == role else { return false }
        return run.hold_history?.contains { span in
            span.reason == .admission_policy_refused && span.first_observed_at <= change.setAt
                && span.cleared_at.map { change.setAt <= $0 } == true
        } == true
    }

    private func finishedSince(_ task: Components.Schemas.Task) -> Date? {
        recordedEnd(task) ?? (TaskDisplay.outcome(task) == .finished ? runConclusion(task) : nil)
    }

    private func recordedEnd(_ task: Components.Schemas.Task) -> Date? {
        let start = task.lifecycle_facts.lastIndex { $0.kind == .started }
        let confirmedStop = task.cancellation.map(\.value1).flatMap {
            $0.state == .confirmed && $0.target.episode_ordinal == start.map { $0 + 1 } ?? 0 ? $0 : nil
        }
        let stopped = confirmedStop?.acknowledgement?.value1.recorded_at
        return switch TaskDisplay.outcome(task) {
        case .finished:
            TaskDisplay.currentEpisodeCompletion(task)?.recorded_at
                ?? (confirmedStop?.closed_pr_merged == nil ? nil : stopped)
        case .stopped: stopped
        case .abandoned:
            start.flatMap { start in
                task.lifecycle_facts.suffix(from: start).first { $0.kind == .abandoned }?.recorded_at
            }
        case nil: nil
        }
    }

    private static func milestoneCanDate(_ run: Components.Schemas.Run) -> Bool {
        switch run.outcome {
        case .completed, .blocked, .published, .failed, .lost: true
        case .unobserved, .pending, .handed_off, .stopped, .abandoned, .unknown: false
        }
    }

    private func runConclusion(_ task: Components.Schemas.Task) -> Date? {
        guard let run = newestRun(task),
            let milestones = history(task)?.sections.lazy.flatMap(\.runs).first(where: { $0.run_id == run.id })?
                .milestones
        else { return nil }
        let firstRecorded = { (kind: Components.Schemas.RunMilestoneKind) in
            milestones.filter { $0.kind == kind }.map(\.recorded_at).min()
        }
        let lastTerminal = { (statuses: Set<Components.Schemas.ObservedInvocationStatus>) in
            milestones.filter { $0.kind == .terminal_recorded }.max { $0.recorded_at < $1.recorded_at }
                .flatMap { milestone in
                    milestone.terminal.map { statuses.contains($0.value1) } == true ? milestone.recorded_at : nil
                }
        }
        return switch run.outcome {
        case .completed: firstRecorded(.work_unit_completed)
        case .blocked: firstRecorded(.publication_blocked)
        case .published: firstRecorded(.publication_ready)
        case .failed: lastTerminal([.failed, .canceled])
        case .lost: lastTerminal([.gone])
        case .unobserved, .pending, .handed_off, .stopped, .abandoned, .unknown: nil
        }
    }
}
