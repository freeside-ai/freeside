import Foundation
import FreesideAPI

package enum TaskDisplay {
    package struct CurrentStage: Equatable {
        package let stage: Components.Schemas.StageName
        package let round: String?

        package init(stage: Components.Schemas.StageName, round: String?) {
            self.stage = stage
            self.round = round
        }
    }

    package struct Position: Equatable {
        package var poolLimitTarget: String?
        struct Heading: Equatable {
            let label: String
            let round: String?

            var text: String {
                [label, round].compactMap { $0 }.joined(separator: " · ")
            }
        }

        let heading: Heading?
        let rail: DecisionStageRailPresentation
        let holdReason: Components.Schemas.RunHoldReason?
        package var hold: String? { holdFacts.map(RunDisplay.label) ?? holdReason.map(RunDisplay.label) }
        var holdFacts: Components.Schemas.RunHold? = nil
        var qualification: String? = nil
        package var status: String? = nil
        var guidance: String = Position.defaultGuidance
        var historical = false
        package var attentionItemID: String? = nil
        package var attention: Bool { attentionItemID != nil }
        var statusIsHistorical = false

        static let defaultGuidance = "Open task details."

        var cut: StateChipCut {
            attention ? .attention : statusIsHistorical ? .faint : .ink
        }
    }

    package enum SpecificationApproval {
        case approved, unapproved, unavailable

        package var qualification: String? {
            self == .unavailable ? "Specification approval history unavailable" : nil
        }
    }

    package static func specificationApproval(
        _ task: Components.Schemas.Task, runID: String, run: Components.Schemas.Run?,
        history: Components.Schemas.TaskTimeline?
    ) -> SpecificationApproval {
        guard task.run_ids.contains(runID), let history,
            history.task_id == task.id, history.project_id == task.project_id
        else { return .unavailable }
        let sections = history.sections.filter { $0.runs.contains { $0.run_id == runID } }
        guard sections.count == 1, let section = sections.first,
            let campaign = section.campaign_id, task.campaign_ids.contains(campaign),
            let member = section.runs.first(where: { $0.run_id == runID }), let role = member.role?.value1
        else { return .unavailable }
        if let run {
            guard run.id == runID, run.task_id == task.id, run.project_id == task.project_id,
                run.campaign_id == campaign
            else { return .unavailable }
        }
        let approvals = section.events.filter { $0.kind == .specification_approved }
        if approvals.isEmpty { return role == .specification ? .unapproved : .unavailable }
        guard approvals.count == 1, let event = approvals.first,
            event.campaign_id == campaign, let digest = event.approved_spec_digest?.value1, !digest.isEmpty,
            let specificationID = event.specification_run_id, task.run_ids.contains(specificationID),
            let initialID = event.run_id, task.run_ids.contains(initialID),
            section.runs.contains(where: { $0.run_id == specificationID && $0.role?.value1 == .specification }),
            section.runs.contains(where: {
                $0.run_id == initialID && $0.role?.value1 == .implementation && $0.attempt_number == 1
            })
        else { return .unavailable }
        switch role {
        case .specification:
            return runID == specificationID ? .approved : .unavailable
        case .implementation:
            guard let attempt = member.attempt_number, attempt >= 1,
                (attempt == 1) == (runID == initialID),
                run == nil || run?.spec_digest == digest
            else { return .unavailable }
            return .approved
        case .unknown:
            return .unavailable
        }
    }

    private static func approvalRail(
        _ rail: DecisionStageRailPresentation, approval: SpecificationApproval
    ) -> DecisionStageRailPresentation {
        let entries = rail.entries.map { entry in
            guard entry.id == "specification" else { return entry }
            let state: DecisionStageRailPresentation.State =
                approval == .approved ? .completed : (entry.state == .completed ? .pending : entry.state)
            return .init(id: entry.id, title: entry.title, state: state)
        }
        return .init(
            entries: entries,
            summary: entries.map { entry in
                if entry.id == "specification", approval == .unavailable {
                    return entry.state == .pending
                        ? "Specification approval history unavailable"
                        : "Specification \(entry.state.accessibilityLabel), approval history unavailable"
                }
                return "\(entry.title) \(entry.state.accessibilityLabel)"
            }.joined(separator: ", "))
    }

    package static func knownProjects(in tasks: [Components.Schemas.TaskSnapshot]) -> [String] {
        Array(Set(tasks.map(\.task.project_id))).sorted()
    }

    package static func composerProjects(
        configured: [Components.Schemas.ConfiguredProject]?,
        tasks: [Components.Schemas.TaskSnapshot]
    ) -> [String] {
        if let configured {
            return configured.map(\.project_id)
        }
        return knownProjects(in: tasks)
    }

    package static func projectRepositories(
        configured: [Components.Schemas.ConfiguredProject]? = nil,
        in tasks: [Components.Schemas.TaskSnapshot]
    ) -> [String: String] {
        var repositories = tasks.reduce(into: [String: String]()) { repositories, snapshot in
            let project = snapshot.task.display_names.project
            if project.source == .name, repositories[snapshot.task.project_id] == nil {
                repositories[snapshot.task.project_id] = project.text
            }
        }
        if let configured {
            for project in configured where project.display_name.source == .name {
                repositories[project.project_id] = project.display_name.text
            }
        }
        return repositories
    }

    package static func sortedTasks(
        _ tasks: [Components.Schemas.TaskSnapshot]
    ) -> [Components.Schemas.TaskSnapshot] {
        tasks.sorted { lhs, rhs in
            if lhs.task.last_activity_at != rhs.task.last_activity_at {
                return lhs.task.last_activity_at > rhs.task.last_activity_at
            }
            return lhs.task.id < rhs.task.id
        }
    }

    package static func ambiguousTaskIDs(_ tasks: [Components.Schemas.TaskSnapshot]) -> Set<String> {
        var idsByName: [String: [String]] = [:]
        var idsByIssue: [SourceIssue: [String]] = [:]
        for snapshot in tasks {
            let task = snapshot.task
            idsByName[task.display_names.task.text, default: []].append(task.id)
            if let issue = task.issue?.value1 {
                idsByIssue[.init(repositoryID: issue.repository_id, number: issue.issue_number), default: []]
                    .append(task.id)
            }
        }
        let groups = Array(idsByName.values) + Array(idsByIssue.values)
        return Set(groups.filter { $0.count > 1 }.flatMap { $0 })
    }

    private struct SourceIssue: Hashable {
        let repositoryID: Int64
        let number: Int
    }

    package static func lookAlikeMarker(
        _ task: Components.Schemas.Task, now: Date, locale: Locale = .current, timeZone: TimeZone = .current
    ) -> String {
        "\(lookAlikeCreated(task, now: now, locale: locale, timeZone: timeZone)) · \(ShortIdentifier.short(task.id))"
    }

    package static func lookAlikeCreated(
        _ task: Components.Schemas.Task, now: Date, locale: Locale = .current, timeZone: TimeZone = .current
    ) -> String {
        "created \(FreesideFormat.shortTime(task.created_at, now: now, locale: locale, timeZone: timeZone))"
    }

    package static func isActive(_ task: Components.Schemas.Task) -> Bool {
        switch task.lifecycle {
        case .finished, .stopped, .abandoned: false
        case .active, .completing, .deleting, ._empty, .unknown, nil: true
        }
    }

    package enum Outcome: Equatable {
        case finished, stopped, abandoned
    }

    package static func outcome(_ task: Components.Schemas.Task) -> Outcome? {
        switch task.lifecycle {
        case .finished: .finished
        case .stopped: .stopped
        case .abandoned: .abandoned
        case .active, .completing, .deleting, ._empty, .unknown, nil: nil
        }
    }

    package static func offersCompletion(_ task: Components.Schemas.Task) -> Bool {
        guard task.lifecycle_facts.contains(where: { $0.kind == .started }) else { return false }
        switch task.lifecycle {
        case .active, .stopped, .abandoned: return true
        case .finished, .completing, .deleting, ._empty, .unknown, nil: return false
        }
    }

    package static func offersDeletion(_ task: Components.Schemas.Task) -> Bool {
        switch task.lifecycle {
        case .active, .finished, .stopped, .abandoned, ._empty, nil: true
        case .completing, .deleting, .unknown: false
        }
    }

    package static func isFromLabelIntake(_ task: Components.Schemas.Task) -> Bool {
        guard case .issue_subject? = task.source?.value1 else { return false }
        return true
    }

    package static func isOperatorCompleted(_ task: Components.Schemas.Task) -> Bool {
        task.lifecycle == .finished && task.lifecycle_facts.last?.kind == .operator_completed
    }

    package static func lifecycleLabel(_ task: Components.Schemas.Task) -> (text: String, systemImage: String) {
        switch task.lifecycle {
        case .finished: ("Finished", "checkmark.circle")
        case .stopped: ("Stopped", "stop.circle")
        case .abandoned: ("Abandoned", "minus.circle")
        case .completing: ("Completing…", "circle.dotted")
        case .deleting: ("Deleting…", "trash")
        case .active, ._empty, nil: ("Active", "circle.dotted")
        case .unknown: ("Unknown", "questionmark.circle")
        }
    }

    package static func position(
        _ task: Components.Schemas.Task, runs: [Components.Schemas.RunSnapshot],
        attentionItems: [Components.Schemas.AttentionItemSnapshot] = [],
        history: Components.Schemas.TaskTimeline? = nil, stage: CurrentStage? = nil
    ) -> Position? {
        guard let current = task.current_position?.value1,
            var position = phasePosition(
                task, runs: runs, attentionItems: attentionItems, history: history, stage: stage)
        else { return nil }
        let run = runs.first { $0.run.id == current.run_id }?.run
        position.holdFacts = recordedHold(task, runID: current.run_id, reason: position.holdReason, history: history)
        let status = statusAndTone(task, run: run)
        position.status = status.text
        position.statusIsHistorical = status.isHistorical
        position.historical = isHistorical(task, run: run)
        if takesGuidance(task, run: run) {
            if isCapacityWait(position.holdReason), run == nil || run?.outcome == .pending {
                let pool = position.holdReason == .usage_pool_exhausted ? position.holdFacts?.usage_pool : nil
                position.poolLimitTarget = pool.flatMap { $0.isEmpty ? nil : $0 }
                let queued = "This work is queued; no action is needed for this wait."
                position.guidance =
                    switch position.holdReason {
                    case .machine_capacity: "This machine's memory budget can't take this launch yet. \(queued)"
                    case .cordoned_launch_cap:
                        position.holdFacts?.cordoned_launch.map { RunDisplay.cordonedLaunchGuidance($0.value1) }
                            ?? "This machine's cordoned launch limit can't take this launch yet. This work is queued; "
                            + "if no cordoned launch limit is set, set one to start it."
                    default:
                        (pool.map { "Pool \($0) is at its limit of parallel runs." }
                            ?? "The configured agent account is busy.") + " \(queued)"
                    }
            }
            if position.holdReason == .prerequisites_unmerged {
                position.guidance = RunDisplay.prerequisitesGuidance(position.holdFacts)
            }
            if let change = requiredAgentChange(task, run: run, history: history) {
                position.guidance = "\(RunDisplay.unservedFact(change.unserved)). Change the task's agent."
            }
            if let dispute = reviewDisputeItem(task, run: run, attentionItems: attentionItems) {
                position.status = AttentionDisplay.title(dispute.item)
                position.guidance = "Resolve the review dispute."
                position.attentionItemID = dispute.item.id
            } else if let handoff = finalReviewItem(task, run: run, attentionItems: attentionItems) {
                position.status = AttentionDisplay.title(handoff.item)
                position.guidance = "Review the pull request."
                position.attentionItemID = handoff.item.id
            } else if run?.lifecycle != .finished,
                run == nil || (run?.task_id == task.id && run?.project_id == task.project_id),
                specificationApproval(task, runID: current.run_id, run: run, history: history)
                    != .approved,
                task.run_ids.contains(current.run_id),
                let approval = attentionItems.first(where: { snapshot in
                    let item = snapshot.item
                    guard item._type == .spec_approval, item.status == .open,
                        item.project_id == task.project_id, case .run(let subject) = item.subject
                    else { return false }
                    return subject.subject_id == current.run_id && subject.run_id == current.run_id
                        && subject.task_id == task.id
                })
            {
                position.status = "Specification Approval Required"
                position.guidance = "Review the specification."
                position.attentionItemID = approval.item.id
            }
        }
        return position
    }

    private static func isHistorical(_ task: Components.Schemas.Task, run: Components.Schemas.Run?) -> Bool {
        !isActive(task) || run?.superseded_by != nil || run?.lifecycle == .finished
    }

    private static func takesGuidance(_ task: Components.Schemas.Task, run: Components.Schemas.Run?) -> Bool {
        !suppressesGuidanceForCancellation(task) && !isHistorical(task, run: run)
            && run?.outcome != .failed && run?.outcome != .lost
    }

    static func holdReason(
        _ task: Components.Schemas.Task, run: Components.Schemas.Run?
    ) -> Components.Schemas.RunHoldReason? {
        run.map { $0.hold_reason?.value1 } ?? task.current_position?.value1.hold_reason?.value1
    }

    static func requiredAgentChange(
        _ task: Components.Schemas.Task, run: Components.Schemas.Run?, history: Components.Schemas.TaskTimeline?
    ) -> (hold: Components.Schemas.RunHold, unserved: Components.Schemas.AdmissionUnserved)? {
        let reason = holdReason(task, run: run)
        guard reason == .admission_policy_refused, takesGuidance(task, run: run),
            let runID = task.current_position?.value1.run_id,
            let hold = recordedHold(task, runID: runID, reason: reason, history: history),
            let unserved = hold.detail?.value1.unserved?.value1
        else { return nil }
        return (hold, unserved)
    }

    private static func isCapacityWait(_ reason: Components.Schemas.RunHoldReason?) -> Bool {
        reason == .usage_pool_exhausted || reason == .identity_parallelism || reason == .machine_capacity
            || reason == .cordoned_launch_cap
    }

    package static func poolLimitTarget(
        _ task: Components.Schemas.Task, run: Components.Schemas.RunSnapshot, hold: Components.Schemas.RunHold
    ) -> String? {
        guard task.current_position?.value1.run_id == run.run.id, hold.run_id == run.run.id,
            hold.reason == .usage_pool_exhausted, let pool = hold.usage_pool, !pool.isEmpty,
            let position = position(task, runs: [run]), !position.historical,
            position.holdReason == .usage_pool_exhausted, run.run.outcome == .pending,
            !suppressesGuidanceForCancellation(task)
        else { return nil }
        return pool
    }

    package static func moveOffers(_ position: Position?) -> [Components.Schemas.AlternateAgentOffer] {
        guard let position, !position.historical, let hold = position.holdFacts,
            hold.reason == .quota_window_exhausted
        else { return [] }
        return hold.quota_window?.value1.alternate_agents ?? []
    }

    private static func recordedHold(
        _ task: Components.Schemas.Task, runID: String, reason: Components.Schemas.RunHoldReason?,
        history: Components.Schemas.TaskTimeline?
    ) -> Components.Schemas.RunHold? {
        guard let reason, let history, history.task_id == task.id, history.project_id == task.project_id,
            let hold = history.sections.flatMap(\.runs).first(where: { $0.run_id == runID })?.hold?.value1,
            hold.run_id == runID, hold.reason == reason
        else { return nil }
        return hold
    }

    private static func suppressesGuidanceForCancellation(_ task: Components.Schemas.Task) -> Bool {
        guard let cancellation = task.cancellation?.value1 else { return false }
        return cancellation.state != .confirmed || task.lifecycle != .active
    }

    package static func rowStatus(_ task: Components.Schemas.Task, run: Components.Schemas.Run? = nil) -> String {
        statusAndTone(task, run: run).text
    }

    package static func statusCut(_ task: Components.Schemas.Task, position: Position?) -> StateChipCut {
        position?.cut ?? (statusAndTone(task, run: nil).isHistorical ? .faint : .ink)
    }

    static func currentEpisodeCompletion(
        _ task: Components.Schemas.Task
    ) -> Components.Schemas.TaskLifecycleFact? {
        guard let start = task.lifecycle_facts.lastIndex(where: { $0.kind == .started }) else { return nil }
        let runIDs = task.run_ids.firstIndex(of: task.lifecycle_facts[start].run_id)
            .map { task.run_ids.suffix(from: $0) }
        return task.lifecycle_facts.suffix(from: start).first {
            switch $0.kind {
            case .completed: runIDs?.contains($0.run_id) == true
            case .operator_completed: true
            case .started, .abandoned, .unknown: false
            }
        }
    }

    private static func statusAndTone(
        _ task: Components.Schemas.Task, run: Components.Schemas.Run?
    ) -> (text: String, isHistorical: Bool) {
        if task.lifecycle == .abandoned { return (lifecycleLabel(task).text, true) }
        if task.lifecycle == .stopped { return (lifecycleLabel(task).text, false) }
        if task.lifecycle == .completing || task.lifecycle == .deleting {
            if task.cancellation?.value1.state == .failed_to_stop {
                return ("Stop Unconfirmed · No New Work", false)
            }
            return (lifecycleLabel(task).text, false)
        }
        if isOperatorCompleted(task) { return ("Finished · Marked Complete", false) }
        if task.lifecycle == .finished, task.cancellation?.value1.state == .confirmed,
            let merged = task.cancellation?.value1.closed_pr_merged,
            run?.outcome != .completed, currentEpisodeCompletion(task) == nil
        {
            return (merged ? "Merged · Completion Unverified" : "Closed Without Merging", true)
        }
        if let cancellation = task.cancellation?.value1 {
            switch cancellation.state {
            case .requested: return ("Stopping", false)
            case .failed_to_stop: return ("Stop Unconfirmed · No New Work", false)
            case .confirmed: break
            case .unknown: return ("Stopping", false)
            }
        }
        if run?.superseded_by != nil { return ("Superseded Run · Historical", true) }
        return (liveStatus(task, run: run), false)
    }

    private static func liveStatus(_ task: Components.Schemas.Task, run: Components.Schemas.Run?) -> String {
        if run?.outcome == .failed { return "Execution Failed" }
        if run?.outcome == .lost { return "Execution Lost" }
        if task.lifecycle == .finished { return "Finished · See Recorded Outcome" }
        if run?.lifecycle == .finished { return "Run Finished · See Recorded Outcome" }
        let hold = holdReason(task, run: run)
        if isCapacityWait(hold) { return queued }
        if hold == .prerequisites_unmerged { return waiting }
        if hold != nil { return onHold }
        if run?.outcome == .blocked { return "Publication Blocked" }
        if run?.outcome == .unobserved { return "Execution Status Unavailable" }
        if run?.outcome == .published { return "Published · See Review Status" }
        guard task.current_position != nil else { return "No Execution Position Recorded" }
        return run == nil ? "Run Details Unavailable" : inProgress
    }

    static let inProgress = "In Progress"
    private static let queued = "Queued"
    private static let onHold = "On Hold"
    private static let waiting = "Waiting"

    package static func detailStatus(_ status: String, stage: Components.Schemas.StageName?) -> String {
        guard status == inProgress, let stage else { return status }
        return "In \(AttentionDisplay.label(stage))"
    }

    package struct RowLines: Equatable {
        package let status: String
        let phases: String?
        let facts: [String]
        package let guidance: String

        package var all: [String] { [status] + [phases].compactMap { $0 } + facts + [guidance] }

        package enum VisibleGuidance: Equatable {
            case link(String)
            case sentence(String)
        }

        package func visibleGuidance(attention: Bool) -> VisibleGuidance? {
            if attention {
                return .link(guidance.hasSuffix(".") ? String(guidance.dropLast()) : guidance)
            }
            return guidance == Position.defaultGuidance ? nil : .sentence(guidance)
        }
    }

    static func progressLines(_ task: Components.Schemas.Task, position: Position?) -> [String] {
        rowLines(task, position: position).all
    }

    package static func rowLines(_ task: Components.Schemas.Task, position: Position?) -> RowLines {
        var phaseLine: String?
        var facts: [String] = []
        if let position {
            let phases = position.rail.entries.map { entry in
                let state =
                    position.historical && entry.state == .current
                    ? "last recorded phase" : entry.state.accessibilityLabel
                if entry.id == "specification", position.qualification != nil {
                    return entry.state == .pending
                        ? "Specification approval history unavailable"
                        : "Specification \(state), approval history unavailable"
                }
                return "\(entry.title) \(state)"
            }
            phaseLine = phases.joined(separator: " · ")
            if let round = position.heading?.round { facts.append(round) }
            if let hold = holdCallout(task, position: position) { facts.append(hold.hold) }
        }
        if let confirmation = stopConfirmation(task) { facts.append(confirmation) }
        return RowLines(
            status: position?.status ?? rowStatus(task), phases: phaseLine, facts: facts,
            guidance: position?.guidance ?? Position.defaultGuidance)
    }

    package static func stopConfirmation(_ task: Components.Schemas.Task) -> String? {
        task.cancellation?.value1.state == .confirmed && task.cancellation?.value1.closed_pr_merged == nil
            && task.lifecycle == .finished
            ? "Stop Confirmation Recorded" : nil
    }

    package struct HoldCallout: Equatable {
        package let stage: String?
        package let hold: String
    }

    package static func holdCallout(
        _ task: Components.Schemas.Task, position: Position?, stage: Components.Schemas.StageName? = nil
    ) -> HoldCallout? {
        guard let position, let hold = position.hold, !position.historical else { return nil }
        let prefix = suppressesGuidanceForCancellation(task) ? "Last recorded hold" : "Hold"
        return HoldCallout(stage: stage.map(AttentionDisplay.label), hold: "\(prefix): \(hold)")
    }

    private static func phasePosition(
        _ task: Components.Schemas.Task, runs: [Components.Schemas.RunSnapshot],
        attentionItems: [Components.Schemas.AttentionItemSnapshot],
        history: Components.Schemas.TaskTimeline?, stage current: CurrentStage?
    ) -> Position? {
        guard let position = task.current_position?.value1 else { return nil }
        let run = runs.first(where: { $0.run.id == position.run_id })?.run
        let approval = specificationApproval(task, runID: position.run_id, run: run, history: history)
        let handoff =
            (!suppressesGuidanceForCancellation(task)
            ? reviewDisputeHeading(task, run: run, attentionItems: attentionItems)
                ?? finalReviewHeading(task, run: run, attentionItems: attentionItems) : nil)
            .map { Position.Heading(label: $0, round: nil) }
            ?? current.map { Position.Heading(label: AttentionDisplay.label($0.stage), round: $0.round) }
        if let run {
            return Position(
                heading: handoff ?? RunDisplay.stageHeading(run).map { .init(label: $0.label, round: $0.round) },
                rail: approvalRail(RunDisplay.stageRail(run, stage: current?.stage), approval: approval),
                holdReason: run.hold_reason?.value1,
                qualification: approval.qualification)
        }
        let stage = position.stage.map(RunDisplay.canonicalStageName)
        var names = RunDisplay.pipelineStages.map {
            (name: $0.rawValue, label: AttentionDisplay.label($0))
        }
        if let stage, !names.contains(where: { $0.name == stage }) {
            names.append((name: stage, label: RunDisplay.stageLabel(stage)))
        }
        let entries = names.map { name, label in
            DecisionStageRailPresentation.Entry(
                id: name, title: label, state: name == stage ? .current : .pending)
        }
        return Position(
            heading: handoff
                ?? stage.map {
                    .init(label: RunDisplay.stageLabel($0), round: position.round.map { "Round \($0)" })
                },
            rail: approvalRail(
                .init(
                    entries: entries,
                    summary: entries.map { "\($0.title) \($0.state.accessibilityLabel)" }
                        .joined(separator: ", ")), approval: approval),
            holdReason: position.hold_reason?.value1,
            qualification: approval.qualification)
    }

    static func finalReviewHeading(
        _ task: Components.Schemas.Task, run: Components.Schemas.Run?,
        attentionItems: [Components.Schemas.AttentionItemSnapshot]
    ) -> String? {
        finalReviewItem(task, run: run, attentionItems: attentionItems).map {
            AttentionDisplay.title($0.item)
        }
    }

    static func reviewDisputeHeading(
        _ task: Components.Schemas.Task, run: Components.Schemas.Run?,
        attentionItems: [Components.Schemas.AttentionItemSnapshot]
    ) -> String? {
        reviewDisputeItem(task, run: run, attentionItems: attentionItems).map {
            AttentionDisplay.title($0.item)
        }
    }

    private static func reviewDisputeItem(
        _ task: Components.Schemas.Task, run: Components.Schemas.Run?,
        attentionItems: [Components.Schemas.AttentionItemSnapshot]
    ) -> Components.Schemas.AttentionItemSnapshot? {
        guard task.lifecycle == .active, !suppressesGuidanceForCancellation(task),
            let current = task.current_position?.value1, task.run_ids.contains(current.run_id)
        else { return nil }
        if let run {
            guard run.id == current.run_id, run.task_id == task.id, run.project_id == task.project_id,
                run.lifecycle == .active, run.superseded_by == nil,
                run.outcome != .failed, run.outcome != .lost
            else { return nil }
        }
        return attentionItems.first { snapshot in
            let item = snapshot.item
            guard item._type == .review_dispute, item.status == .open,
                item.project_id == task.project_id, case .run(let subject) = item.subject
            else { return false }
            return subject.subject_id == current.run_id && subject.run_id == current.run_id
                && subject.task_id == task.id
        }
    }

    private static func finalReviewItem(
        _ task: Components.Schemas.Task, run: Components.Schemas.Run?,
        attentionItems: [Components.Schemas.AttentionItemSnapshot]
    ) -> Components.Schemas.AttentionItemSnapshot? {
        guard task.lifecycle == .active,
            let position = task.current_position?.value1,
            task.run_ids.contains(position.run_id), position.hold_reason == nil
        else { return nil }
        if let run {
            guard run.id == position.run_id, run.task_id == task.id, run.project_id == task.project_id,
                run.lifecycle == .active, run.outcome == .published,
                run.hold_reason == nil, run.superseded_by == nil
            else { return nil }
        }
        let item = attentionItems.first { snapshot in
            let item = snapshot.item
            guard item._type == .ready_for_final_review, item.status == .open,
                item.project_id == task.project_id,
                case .run(let subject) = item.subject,
                subject.subject_id == position.run_id, subject.run_id == position.run_id,
                subject.task_id == task.id,
                let pr = item.pr_reference?.value1, !pr.repo.isEmpty, pr.number > 0,
                !item.pr_head_sha.isEmpty,
                let readiness = item.readiness?.value1,
                let detail = item.readiness_detail?.value1,
                detail.candidate_head == item.pr_head_sha,
                detail.evaluation_set_digest == readiness.evaluation_set_digest,
                item.readiness_invalidation == nil
            else { return false }
            return true
        }
        return item
    }

    package static func name(
        for run: Components.Schemas.Run, tasks: [Components.Schemas.TaskSnapshot]
    ) -> Components.Schemas.DisplayName {
        tasks.first { $0.task.id == run.task_id }?.task.display_names.task
            ?? run.display_names?.value1.task
            ?? .init(text: run.task_id, source: .identifier)
    }

    package static func armedSchedules(
        for task: Components.Schemas.Task, in schedules: [Components.Schemas.ScheduleSnapshot]
    ) -> [Components.Schemas.ScheduleSnapshot] {
        schedules.filter { snapshot in
            snapshot.schedule.status == .armed
                && snapshot.schedule.run_id.map(task.run_ids.contains) == true
        }
    }

    package static func projectName(_ task: Components.Schemas.Task) -> String {
        let project = task.display_names.project.text
        return project.isEmpty ? task.project_id : project
    }

    package static func issueReference(_ task: Components.Schemas.Task) -> String? {
        task.issue.map { "#\($0.value1.issue_number)" }
    }

    package enum ForgeReference: Equatable {
        case issue(Int)
        case pullRequest(Int)

        package var number: Int {
            switch self {
            case .issue(let number), .pullRequest(let number): number
            }
        }

        package var spoken: String {
            switch self {
            case .issue(let number): "Issue \(number)"
            case .pullRequest(let number): "Pull request \(number)"
            }
        }
    }

    package struct ContextLine: Equatable {
        package let project: String
        package let references: [ForgeReference]
        package let markers: [String]
        package let spoken: String

        package init(project: String, references: [ForgeReference] = [], markers: [String] = [], spoken: String) {
            self.project = project
            self.references = references
            self.markers = markers
            self.spoken = spoken
        }

        package func followed(by marker: String) -> ContextLine {
            ContextLine(
                project: project, references: references, markers: markers + [marker],
                spoken: "\(spoken) · \(marker)")
        }
    }

    private static func contextLine(
        _ task: Components.Schemas.Task, pullRequest: Int?, spokenPhase: String? = nil
    ) -> ContextLine {
        let references =
            [task.issue.map { .issue($0.value1.issue_number) }, pullRequest.map(ForgeReference.pullRequest)]
            .compactMap { $0 }
        let project = projectName(task)
        return ContextLine(
            project: project, references: references,
            spoken: ([project] + references.map(\.spoken) + [spokenPhase].compactMap { $0 })
                .joined(separator: " · "))
    }

    package static func finishedContext(
        _ task: Components.Schemas.Task, pullRequest: Int? = nil, showsIdentifier: Bool
    ) -> ContextLine? {
        guard task.issue != nil || showsIdentifier else { return nil }
        let context = contextLine(task, pullRequest: pullRequest)
        return showsIdentifier ? context.followed(by: ShortIdentifier.short(task.id)) : context
    }

    package static func metaLine(_ task: Components.Schemas.Task, now: Date, labelsActivity: Bool = true) -> String {
        var parts = [projectName(task)]
        if let issue = issueReference(task) {
            parts.append(issue)
        }
        parts.append(
            labelsActivity ? RunDisplay.lastActiveSegment(task.last_activity_at, now: now) : rowTime(task, now: now))
        return parts.joined(separator: " · ")
    }

    package static func rowTime(_ task: Components.Schemas.Task, now: Date) -> String {
        AttentionDisplay.relativeRowTime(task.last_activity_at, now: now)
    }

    package static func currentPhaseAndRound(_ position: Position?) -> String? {
        guard let position, let heading = position.heading else { return nil }
        return position.historical || heading.label == position.status ? heading.round : heading.text
    }

    package static func pageIdentity(
        _ task: Components.Schemas.Task, unlinkedPullRequest: Int?
    ) -> ContextLine {
        let project = projectName(task)
        let references = [unlinkedPullRequest.map(ForgeReference.pullRequest)].compactMap { $0 }
        return ContextLine(
            project: project, references: references,
            spoken: ([project] + references.map(\.spoken)).joined(separator: " · "))
    }

    package static func rowContext(
        _ task: Components.Schemas.Task, position: Position?, pullRequest: Int? = nil
    ) -> ContextLine {
        contextLine(task, pullRequest: pullRequest, spokenPhase: currentPhaseAndRound(position))
    }

    package struct SectionRow: Equatable {
        package let keyword: String
        package let context: ContextLine
        package let cut: StateChipCut
    }

    package static let parked = "Parked"

    package static func workingRow(
        _ task: Components.Schemas.Task, position: Position?, stage: CurrentStage?, pullRequest: Int? = nil
    ) -> SectionRow {
        let status = position?.status ?? rowStatus(task)
        let context = rowContext(task, position: position, pullRequest: pullRequest)
        let cut = statusCut(task, position: position)
        switch status {
        case queued, onHold, waiting:
            let identity = contextLine(task, pullRequest: pullRequest)
            return SectionRow(
                keyword: parked, context: (position?.hold).map(identity.followed) ?? identity, cut: cut)
        case inProgress:
            let name = task.current_position?.value1.stage.map(RunDisplay.canonicalStageName)
            let keyword =
                (stage?.stage ?? name.flatMap(Components.Schemas.StageName.init(rawValue:)))
                .map(gerund) ?? status
            return SectionRow(keyword: keyword, context: context, cut: cut)
        default:
            return SectionRow(keyword: status, context: context, cut: cut)
        }
    }

    package static func sectionRow(
        _ task: Components.Schemas.Task, in section: RowTime.Section?, position: Position?, stage: CurrentStage?,
        pullRequest: Int? = nil
    ) -> SectionRow {
        switch section {
        case .needsYou:
            SectionRow(
                keyword: position?.status ?? rowStatus(task),
                context: rowContext(task, position: position, pullRequest: pullRequest),
                cut: statusCut(task, position: position))
        case .working: workingRow(task, position: position, stage: stage, pullRequest: pullRequest)
        case .finished, nil: finishedRow(task, position: position, pullRequest: pullRequest)
        }
    }

    private static func gerund(_ stage: Components.Schemas.StageName) -> String {
        switch stage {
        case .specification: "Specifying"
        case .implementation: "Implementing"
        case .review: "Reviewing"
        case .verification: "Verifying"
        case .unknown: "Working"
        }
    }

    package static func finishedRow(
        _ task: Components.Schemas.Task, position: Position?, pullRequest: Int? = nil
    ) -> SectionRow {
        SectionRow(
            keyword: position?.status ?? rowStatus(task),
            context: rowContext(task, position: position, pullRequest: pullRequest), cut: .faint)
    }

    package static func sourceLine(_ task: Components.Schemas.Task) -> String {
        switch task.source?.value1 {
        case .issue_subject(let source)?:
            "Source: \(source.issue_subject.repo)#\(source.issue_subject.issue_number)"
        case .work_item_artifact(let artifact)?:
            "Source: artifact \(artifact.work_item_artifact_id)"
        case nil:
            "Source: none recorded"
        }
    }

    package static func lineLabel(
        agent: String?, selection: Components.Schemas.TaskLineSelection?
    ) -> String? {
        agent ?? selection.map(AgentChoiceDisplay.selectionLabel)
    }
}

extension SyncCoordinator {
    package var composerProjects: [String] {
        TaskDisplay.composerProjects(configured: configuredProjects, tasks: tasks)
    }

    package var composerProjectRepositories: [String: String] {
        TaskDisplay.projectRepositories(configured: configuredProjects, in: tasks)
    }
}
