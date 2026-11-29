import Foundation
import FreesideAPI

/// The task presentation vocabulary the task row, the task timeline, and
/// the run timeline's eyebrow share.
package enum TaskDisplay {
    /// A stage and its round, as the task names where it stands
    /// (`TaskDisplay.currentStage` in FreesideCore, which reads the rail).
    package struct CurrentStage: Equatable {
        package let stage: Components.Schemas.StageName
        package let round: String?

        package init(stage: Components.Schemas.StageName, round: String?) {
            self.stage = stage
            self.round = round
        }
    }

    /// The row's stage line: the phase heading the run row carried as its
    /// title (#1174), the rail under it, and the current hold.
    package struct Position: Equatable {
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
        package var hold: String? { holdReason.map(RunDisplay.label) }
        /// The current run's recorded hold from the loaded task timeline,
        /// kept only when it names that run and `holdReason`: a stale
        /// observation for a reason the run has left would name the wrong
        /// cause. Nil while the timeline isn't loaded.
        var holdFacts: Components.Schemas.RunHold? = nil
        var qualification: String? = nil
        package var status: String? = nil
        var guidance: String = Position.defaultGuidance
        var historical = false
        /// The current open Needs You item `guidance` points at, when it
        /// points at one. The lookups that produce that guidance set it, so
        /// the accent chip, the Needs You sentence, and the place the
        /// sentence leads can never disagree.
        package var attentionItemID: String? = nil
        /// True iff `guidance` targets a current open Needs You item bound
        /// to this task.
        package var attention: Bool { attentionItemID != nil }
        /// True iff `status` names history rather than a state (a superseded
        /// run, an abandoned task). Narrower than `historical`, which also
        /// covers a stopped or finished task whose status the daemon spoke.
        var statusIsHistorical = false

        /// The sentence every row carries for VoiceOver. The visible row
        /// omits it: the row itself is the affordance.
        static let defaultGuidance = "Open task details."

        /// The status chip's cut, from what the operator can do and never
        /// from the status word.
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

    /// Approval belongs to the displayed run's campaign, not the task's newest
    /// event or the stage order. A retry shares the initial attempt's approval.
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

    /// The sorted, unique project ids the synced tasks name. Used as the
    /// composer's fallback against an older daemon whose bootstrap omits
    /// `projects`.
    package static func knownProjects(in tasks: [Components.Schemas.TaskSnapshot]) -> [String] {
        Array(Set(tasks.map(\.task.project_id))).sorted()
    }

    /// The project ids the New Task composer offers: exactly the daemon's
    /// configured projects when the bootstrap carried the list (an empty list
    /// offers nothing), falling back to the synced tasks' project ids against
    /// an older daemon that omits it.
    package static func composerProjects(
        configured: [Components.Schemas.ConfiguredProject]?,
        tasks: [Components.Schemas.TaskSnapshot]
    ) -> [String] {
        if let configured {
            return configured.map(\.project_id)
        }
        return knownProjects(in: tasks)
    }

    /// Each project's repository (`owner/repo`), taking a configured project's
    /// display name when its source is `name` and falling back to the synced
    /// tasks' project display names for any project not named there. The
    /// composer uses it to tell a folder inside the project's repository
    /// (#2591); a project with neither is absent.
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

    /// Newest activity first, the id as the tie-breaker. A task always
    /// carries its last activity, so unlike the run list no row is undated.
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

    /// The ids of look-alike tasks (#1922): a task whose displayed name text
    /// equals another visible task's, or whose issue (repository and issue
    /// number) is another's, whatever their names. Rows and the task
    /// page draw `lookAlikeMarker`, and a compact Finished row its short id,
    /// only for these, so they appear only where two tasks would otherwise
    /// read alike. An identifier-fallback name is
    /// the task id, which is unique, so those rows never collide by name.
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

    /// The daemon's key for an issue-backed task: the repository's id,
    /// which survives a rename, and the issue number.
    private struct SourceIssue: Hashable {
        let repositoryID: Int64
        let number: Int
    }

    /// What tells a look-alike task from its twin (#1922): when it was
    /// created, in the task surfaces' short time format, then its short id
    /// (`created Nov 9, 2:14 PM · task-AB12CD34…`). The time is something
    /// the operator can relate to what they did; the id matches the one the
    /// Identifiers footer and the Stop sheet print.
    package static func lookAlikeMarker(
        _ task: Components.Schemas.Task, now: Date, locale: Locale = .current, timeZone: TimeZone = .current
    ) -> String {
        "\(lookAlikeCreated(task, now: now, locale: locale, timeZone: timeZone)) · \(ShortIdentifier.short(task.id))"
    }

    /// The marker's first half, when the task was created
    /// (`created Nov 9, 2:14 PM`). A compact Finished row speaks it beside
    /// the name, since its context line already carries the short id.
    package static func lookAlikeCreated(
        _ task: Components.Schemas.Task, now: Date, locale: Locale = .current, timeZone: TimeZone = .current
    ) -> String {
        "created \(FreesideFormat.shortTime(task.created_at, now: now, locale: locale, timeZone: timeZone))"
    }

    /// A task with no lifecycle yet (no run) is work that exists and has
    /// not finished, so it counts as active.
    package static func isActive(_ task: Components.Schemas.Task) -> Bool {
        switch task.lifecycle {
        case .finished, .stopped, .abandoned: false
        case .active, ._empty, .unknown, nil: true
        }
    }

    /// How a task ended, as its Finished row's marker draws it (#3456).
    package enum Outcome: Equatable {
        case finished, stopped, abandoned
    }

    /// The outcome of a task that has ended, nil for one still active.
    package static func outcome(_ task: Components.Schemas.Task) -> Outcome? {
        switch task.lifecycle {
        case .finished: .finished
        case .stopped: .stopped
        case .abandoned: .abandoned
        case .active, ._empty, .unknown, nil: nil
        }
    }

    package static func lifecycleLabel(_ task: Components.Schemas.Task) -> (text: String, systemImage: String) {
        switch task.lifecycle {
        case .finished: ("Finished", "checkmark.circle")
        case .stopped: ("Stopped", "stop.circle")
        case .abandoned: ("Abandoned", "minus.circle")
        case .active, ._empty, nil: ("Active", "circle.dotted")
        case .unknown: ("Unknown", "questionmark.circle")
        }
    }

    /// The stage line derives from the named current run when the list holds it,
    /// so the row and that run's timeline agree on phase and round
    /// (`RunDisplay.workflowPhase`). When the run is not listed, the
    /// daemon's own position supplies the stage, round, and hold; the rail
    /// then marks that stage current and other stages pending. Recorded
    /// campaign approval independently completes Specification in either
    /// path. A task with no position has no stage line. `stage`, when the
    /// task's timeline names one, is the stage and round the line names
    /// instead, so the row and the task detail header agree (#2350).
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
        position.historical = !isActive(task) || run?.superseded_by != nil || run?.lifecycle == .finished
        // A current cancellation fence suppresses action guidance even when
        // older snapshots still contain an open approval or published handoff.
        if !suppressesGuidanceForCancellation(task), !position.historical,
            run?.outcome != .failed, run?.outcome != .lost
        {
            if isCapacityWait(position.holdReason), run == nil || run?.outcome == .pending {
                // A pool wait names its pool once the timeline supplies it;
                // a stored `identity_parallelism` hold never names one. A
                // memory wait is either a launch that doesn't fit or one
                // behind older launches, so its sentence fits both, and so is
                // a cordoned launch wait.
                let pool = position.holdReason == .usage_pool_exhausted ? position.holdFacts?.usage_pool : nil
                let queued = "This work is queued; no action is needed for this wait."
                position.guidance =
                    switch position.holdReason {
                    case .machine_capacity: "This machine's memory budget can't take this launch yet. \(queued)"
                    // A hold recorded before it named hosts can't say whether
                    // the limit is full or was never set, and an unset one
                    // waits for the operator.
                    case .cordoned_launch_cap:
                        position.holdFacts?.cordoned_launch.map { RunDisplay.cordonedLaunchGuidance($0.value1) }
                            ?? "This machine's cordoned launch limit can't take this launch yet. This work is queued; "
                            + "if no cordoned launch limit is set, set one to start it."
                    default:
                        (pool.map { "Pool \($0) is at its limit of parallel runs." }
                            ?? "The configured agent account is busy.") + " \(queued)"
                    }
            }
            if position.holdReason == .admission_policy_refused,
                let unserved = position.holdFacts?.detail?.value1.unserved?.value1
            {
                position.guidance = "\(RunDisplay.unservedFact(unserved)). Change the task's agent."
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

    /// A wait for a free execution slot, for machine memory, or for a
    /// cordoned launch place: queued work, not a held run. A stored
    /// `identity_parallelism` hold reads the same as the pool hold that
    /// replaced it.
    private static func isCapacityWait(_ reason: Components.Schemas.RunHoldReason?) -> Bool {
        reason == .usage_pool_exhausted || reason == .identity_parallelism || reason == .machine_capacity
            || reason == .cordoned_launch_cap
    }

    /// The agents a current task's hold offers to move it to
    /// (`move_parked_task`): a quota-window hold's offers, and none beside any
    /// other reason, on a historical position, or before the timeline loads.
    package static func moveOffers(_ position: Position?) -> [Components.Schemas.AlternateAgentOffer] {
        guard let position, !position.historical, let hold = position.holdFacts,
            hold.reason == .quota_window_exhausted
        else { return [] }
        return hold.quota_window?.value1.alternate_agents ?? []
    }

    /// The hold the task's own timeline recorded for `runID`, when it records
    /// the reason the position holds on. The task and project match is the
    /// one `specificationApproval` applies to the same timeline.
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
        // The daemon's active projection means a historical confirmation must
        // not hide attention bound to the current run. This grants no execution.
        return cancellation.state != .confirmed || task.lifecycle != .active
    }

    /// Task lifecycle remains the daemon's projection. A run's terminal
    /// outcome and a cancellation request are separate facts, not success.
    package static func rowStatus(_ task: Components.Schemas.Task, run: Components.Schemas.Run? = nil) -> String {
        statusAndTone(task, run: run).text
    }

    /// The status chip's cut for a row with or without a position.
    package static func statusCut(_ task: Components.Schemas.Task, position: Position?) -> StateChipCut {
        position?.cut ?? (statusAndTone(task, run: nil).isHistorical ? .faint : .ink)
    }

    /// The status and whether it names history rather than a state. One
    /// chain decides both, so the chip's faint cut cannot drift from the
    /// branch that chose the words: an abandoned task and a superseded run
    /// are historical; every other status is the daemon working or having
    /// spoken, a stopped or finished task included.
    private static func statusAndTone(
        _ task: Components.Schemas.Task, run: Components.Schemas.Run?
    ) -> (text: String, isHistorical: Bool) {
        if task.lifecycle == .abandoned { return (lifecycleLabel(task).text, true) }
        if task.lifecycle == .stopped { return (lifecycleLabel(task).text, false) }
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
        let hold = run.map { $0.hold_reason?.value1 } ?? task.current_position?.value1.hold_reason?.value1
        if isCapacityWait(hold) { return queued }
        if hold != nil { return onHold }
        if run?.outcome == .blocked { return "Publication Blocked" }
        if run?.outcome == .unobserved { return "Execution Status Unavailable" }
        if run?.outcome == .published { return "Published · See Review Status" }
        guard task.current_position != nil else { return "No Execution Position Recorded" }
        return run == nil ? "Run Details Unavailable" : inProgress
    }

    /// The status of a working task with nothing more to report. The task
    /// row shows these words; the task detail page names the stage in their
    /// place (`detailStatus`).
    static let inProgress = "In Progress"
    private static let queued = "Queued"
    private static let onHold = "On Hold"

    /// The status chip on the task detail page: the row's status, except
    /// that a working task names its stage ("In Review") where the row says
    /// only that it is in progress. Every other status keeps its words, and
    /// so does a working task whose stage is not known.
    package static func detailStatus(_ status: String, stage: Components.Schemas.StageName?) -> String {
        guard status == inProgress, let stage else { return status }
        return "In \(AttentionDisplay.label(stage))"
    }

    /// The row's progress strings. The row draws `status` as its keyword
    /// line and `guidance` only when it says something the row itself does
    /// not; `phases` and the hold among `facts` are VoiceOver's and the task
    /// timeline's (R31), and the round rides the context line
    /// (`currentPhaseAndRound`). VoiceOver reads all of them, in this order.
    package struct RowLines: Equatable {
        package let status: String
        let phases: String?
        /// Round, hold, and a recorded stop confirmation, in that order.
        let facts: [String]
        package let guidance: String

        package var all: [String] { [status] + [phases].compactMap { $0 } + facts + [guidance] }

        package enum VisibleGuidance: Equatable {
            /// Opens a Needs You item: drawn in the link style, without
            /// the sentence's full stop.
            case link(String)
            /// Says something the row does not (a capacity wait), neutrally.
            case sentence(String)
        }

        /// What the row draws for `guidance`. The default sentence draws
        /// nothing: the row itself is that affordance.
        package func visibleGuidance(attention: Bool) -> VisibleGuidance? {
            if attention {
                return .link(guidance.hasSuffix(".") ? String(guidance.dropLast()) : guidance)
            }
            return guidance == Position.defaultGuidance ? nil : .sentence(guidance)
        }
    }

    /// These exact strings are the row's combined accessibility content, in
    /// this order. Unknown approval is never rendered as pending.
    static func progressLines(_ task: Components.Schemas.Task, position: Position?) -> [String] {
        rowLines(task, position: position).all
    }

    package static func rowLines(_ task: Components.Schemas.Task, position: Position?) -> RowLines {
        var phaseLine: String?
        var facts: [String] = []
        if let position {
            let phases = position.rail.entries.map { entry in
                // Each phase reads as a short sentence (6.1): the title
                // leads and the state follows in lowercase.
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

    /// A stop the daemon confirmed on a task that then finished: the one
    /// fact the row draws on a closing line of its own.
    package static func stopConfirmation(_ task: Components.Schemas.Task) -> String? {
        task.cancellation?.value1.state == .confirmed && task.lifecycle == .finished
            ? "Stop Confirmation Recorded" : nil
    }

    /// The task's current hold. VoiceOver's row and the task timeline's
    /// callout both state `hold`, so the two cannot drift apart.
    package struct HoldCallout: Equatable {
        /// The stage the task waits in, on the task detail page
        /// (`detailStage`). Nil for the row, which states its phases on a
        /// line of their own, and where no stage is known.
        package let stage: String?
        /// "Hold: …", or "Last recorded hold: …" under a cancellation fence.
        package let hold: String
    }

    /// Nil when the row shows no hold: no position, no recorded hold, or a
    /// historical position, whose hold is a past fact and not where the
    /// task stands.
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

    /// A current daemon handoff overrides the live phase, without changing
    /// lifecycle or stage history. Cached snapshots use this same projection
    /// under the existing freshness banner; this never certifies their age.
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

    /// The current open final-review item bound to this task's position.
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

    /// The task name a run's timeline shows: the task snapshot's current
    /// name when the coordinator lists the task, else the name the run
    /// itself carries, else the task id as an identifier fallback, so a run
    /// reached before its task loaded still names its work.
    package static func name(
        for run: Components.Schemas.Run, tasks: [Components.Schemas.TaskSnapshot]
    ) -> Components.Schemas.DisplayName {
        tasks.first { $0.task.id == run.task_id }?.task.display_names.task
            ?? run.display_names?.value1.task
            ?? .init(text: run.task_id, source: .identifier)
    }

    /// The armed watches and deadlines attached to any of the task's runs,
    /// which the task timeline lists under Schedules. A schedule belongs to
    /// a run, so the task shows the union over its runs.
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

    /// The issue the task works on (`Task.issue`): its intake issue, or the
    /// issue its submitted text named.
    package static func issueReference(_ task: Components.Schemas.Task) -> String? {
        task.issue.map { "#\($0.value1.issue_number)" }
    }

    /// A Finished row's context line: project, then the issue when the
    /// task has one, then a look-alike's short id (`showsIdentifier`), so
    /// the title line keeps the whole name (#3671). Nil for a task with
    /// neither an issue nor a look-alike, which draws no context line.
    package static func finishedContext(_ task: Components.Schemas.Task, showsIdentifier: Bool) -> String? {
        guard task.issue != nil || showsIdentifier else { return nil }
        let identifier = showsIdentifier ? [ShortIdentifier.short(task.id)] : []
        return ([pageIdentity(task)] + identifier).joined(separator: " · ")
    }

    /// The row's meta line: project, the issue when the task has one,
    /// and when the task was last active, in the run row's time grammar
    /// (coarse under a day, dated from a day on).
    ///
    /// `labelsActivity` true is the sentence VoiceOver keeps for the row's
    /// context line. False ends the line with the bare time the row trails
    /// (`rowTime`).
    package static func metaLine(_ task: Components.Schemas.Task, now: Date, labelsActivity: Bool = true) -> String {
        var parts = [projectName(task)]
        if let issue = issueReference(task) {
            parts.append(issue)
        }
        parts.append(
            labelsActivity ? RunDisplay.lastActiveSegment(task.last_activity_at, now: now) : rowTime(task, now: now))
        return parts.joined(separator: " · ")
    }

    /// When the task was last active, as the row's context line trails it:
    /// coarse under a day, the one short time format from a day on.
    package static func rowTime(_ task: Components.Schemas.Task, now: Date) -> String {
        if now.timeIntervalSince(task.last_activity_at) < 86_400 {
            return AttentionDisplay.relativeRowTime(task.last_activity_at, now: now)
        }
        return FreesideFormat.shortTime(task.last_activity_at, now: now)
    }

    /// The current phase and round as the row's context line carries them
    /// (R31): "Verification · Round 1". A historical position (a finished,
    /// stopped, or abandoned task; a finished or superseded run) has no
    /// current phase, so its line carries the round alone; so does one
    /// whose heading is its status word ("Ready for Final Review"), which
    /// the keyword line above already states.
    package static func currentPhaseAndRound(_ position: Position?) -> String? {
        guard let position, let heading = position.heading else { return nil }
        return position.historical || heading.label == position.status ? heading.round : heading.text
    }

    /// The task's identity: project, then the issue when the task has one.
    /// The task page's eyebrow reads it alone; its stage draws as a
    /// chip on the status line instead (#3376).
    package static func pageIdentity(_ task: Components.Schemas.Task) -> String {
        ([projectName(task)] + [issueReference(task)].compactMap { $0 }).joined(separator: " · ")
    }

    /// The row's context line: project, the issue when the task has one,
    /// then the current phase and round. The four-phase sentence and
    /// the hold stay with VoiceOver and the task timeline (`rowLines`,
    /// `holdCallout`).
    package static func rowContext(_ task: Components.Schemas.Task, position: Position?) -> String {
        ([pageIdentity(task)] + [currentPhaseAndRound(position)].compactMap { $0 }).joined(separator: " · ")
    }

    /// The exact last-activity instant behind the row's coarse segment,
    /// for the macOS hover help.
    /// A section's reading of a task row: what the keyword says, in which
    /// cut, over what context.
    package struct SectionRow: Equatable {
        package let keyword: String
        package let context: String
        package let cut: StateChipCut
    }

    /// The keyword of a Working row that holds no running work.
    package static let parked = "Parked"

    /// A Working row, keyed by stage: running work reads as the stage's
    /// gerund, and held work as `Parked` with the hold reason in its context,
    /// since the daemon sends no resume time. Any other live status keeps its
    /// own word, so a failure or a stop never reads as progress.
    package static func workingRow(
        _ task: Components.Schemas.Task, position: Position?, stage: CurrentStage?
    ) -> SectionRow {
        let status = position?.status ?? rowStatus(task)
        let cut = statusCut(task, position: position)
        switch status {
        case queued, onHold:
            let context = [projectName(task), issueReference(task), position?.hold].compactMap { $0 }
            return SectionRow(keyword: parked, context: context.joined(separator: " · "), cut: cut)
        case inProgress:
            let name = task.current_position?.value1.stage.map(RunDisplay.canonicalStageName)
            let keyword =
                (stage?.stage ?? name.flatMap(Components.Schemas.StageName.init(rawValue:)))
                .map(gerund) ?? status
            return SectionRow(keyword: keyword, context: rowContext(task, position: position), cut: cut)
        default:
            return SectionRow(keyword: status, context: rowContext(task, position: position), cut: cut)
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

    /// A Finished row: the recorded status, in the faint cut every finished
    /// row shares.
    package static func finishedRow(_ task: Components.Schemas.Task, position: Position?) -> SectionRow {
        SectionRow(
            keyword: position?.status ?? rowStatus(task), context: rowContext(task, position: position),
            cut: .faint)
    }

    package static func exactActivityTimestamp(_ task: Components.Schemas.Task) -> String {
        task.last_activity_at.formatted(.iso8601)
    }

    /// The timeline header's source line. A null source is legacy or demo
    /// work without a recoverable intake reference (the Task contract).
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

    /// A task line's choice as one label, in whichever encoding the daemon
    /// recorded it: a legacy line's agent name, or a selection's
    /// `enrollment · model · effort`. Nil when the line carries neither, as a
    /// cleared version does.
    package static func lineLabel(
        agent: String?, selection: Components.Schemas.TaskLineSelection?
    ) -> String? {
        agent ?? selection.map(AgentChoiceDisplay.selectionLabel)
    }
}

extension SyncCoordinator {
    /// The project ids the New Task composer offers (`TaskDisplay.composerProjects`).
    package var composerProjects: [String] {
        TaskDisplay.composerProjects(configured: configuredProjects, tasks: tasks)
    }

    /// Each project's repository (`owner/repo`) for the New Task composer
    /// (`TaskDisplay.projectRepositories`).
    package var composerProjectRepositories: [String: String] {
        TaskDisplay.projectRepositories(configured: configuredProjects, in: tasks)
    }
}
