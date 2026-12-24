import Foundation
import FreesideAPI

package enum RunDisplay {
    enum SecondaryLine: Equatable {
        case hold(String)
        case milestone(String)
        case supersession(String)
        case completion(String)
    }

    static func sortedRuns(
        _ runs: [Components.Schemas.RunSnapshot]
    ) -> [Components.Schemas.RunSnapshot] {
        runs.sorted { lhs, rhs in
            let lhsActivity = lhs.run.last_activity_at ?? lhs.run.created_at
            let rhsActivity = rhs.run.last_activity_at ?? rhs.run.created_at
            switch (lhsActivity, rhsActivity) {
            case (let lhs?, let rhs?) where lhs != rhs:
                return lhs > rhs
            case (_?, nil):
                return true
            case (nil, _?):
                return false
            default:
                return lhs.run.id < rhs.run.id
            }
        }
    }

    static func round(_ stage: Components.Schemas.Stage) -> String? {
        guard !stage.attempts.isEmpty, canonicalStageName(stage.name) != "specification" else { return nil }
        return "Round \(stage.attempts.count)"
    }

    package struct WorkflowPhase {
        package let stage: Components.Schemas.StageName
        let round: String?
        let completed: Set<Components.Schemas.StageName>
    }

    package static let publicationHoldReasons: Set<Components.Schemas.RunHoldReason> = [
        .verification_findings, .trust_blocked, .base_advanced, .recipe_revoked,
        .scope_conflict, .publication_environment, .external_conflict, .verification_memory_limit,
    ]

    package static func workflowPhase(_ run: Components.Schemas.Run) -> WorkflowPhase? {
        guard let stage = run.stages.last, canonicalStageName(stage.name) == "implementation" else { return nil }
        let milestone = run.latest_milestone?.value1
        let completed = run.outcome == .completed || milestone == .work_unit_completed
        let published = run.outcome == .published || milestone == .publication_ready
        let publicationHold = run.hold_reason.map { publicationHoldReasons.contains($0.value1) } ?? false
        let verifying = milestone.map(verificationMilestones.contains) ?? false
        if completed || published || publicationHold || verifying || milestone == .publication_blocked
            || run.outcome == .blocked
        {
            let passes = run.stages.filter { canonicalStageName($0.name) == "implementation" }.count
            return WorkflowPhase(
                stage: .verification, round: "Round \(passes)",
                completed: completed || published
                    ? [.implementation, .review, .verification] : [.implementation, .review])
        }
        return WorkflowPhase(stage: .implementation, round: round(stage), completed: [])
    }

    static let verificationMilestones: Set<Components.Schemas.RunMilestoneKind> = [
        .verification_started, .verification_passed, .verification_failed,
    ]

    package static func isVerifying(_ timeline: Components.Schemas.RunTimeline) -> Bool {
        timeline.milestones.filter { verificationMilestones.contains($0.kind) }
            .max { $0.recorded_at < $1.recorded_at }?.kind == .verification_started
    }

    package static func commandLine(_ argv: [String]) -> String {
        argv.map { token in
            guard token.isEmpty || token.contains(where: { $0.isWhitespace || $0 == "\"" || $0 == "\\" }) else {
                return token
            }
            let escaped = token.replacingOccurrences(of: "\\", with: "\\\\")
                .replacingOccurrences(of: "\"", with: "\\\"")
            return "\"" + escaped + "\""
        }.joined(separator: " ")
    }

    package static func openReviewRound(
        _ rounds: [Components.Schemas.RunReviewRound], milestones: [Components.Schemas.RunMilestone]
    ) -> Int? {
        let verified = milestones.filter { $0.kind == .verification_passed || $0.kind == .verification_failed }
            .map(\.recorded_at).max()
        return rounds.filter { round in
            guard round.state == .pending || round.state == .running else { return false }
            guard let verified else { return true }
            return round.requested_at.map { $0 > verified } ?? false
        }.map(\.round).max()
    }

    package static func stageHeading(
        _ run: Components.Schemas.Run, task: Components.Schemas.Task? = nil,
        attentionItems: [Components.Schemas.AttentionItemSnapshot] = [], openReviewRound: Int? = nil
    ) -> (label: String, round: String?)? {
        if let task,
            let dispute = TaskDisplay.reviewDisputeHeading(task, run: run, attentionItems: attentionItems)
        {
            return (dispute, nil)
        }
        if let task,
            let handoff = TaskDisplay.finalReviewHeading(task, run: run, attentionItems: attentionItems)
        {
            return (handoff, nil)
        }
        if let openReviewRound {
            return (AttentionDisplay.label(.review), "Round \(openReviewRound)")
        }
        if let phase = workflowPhase(run) {
            return (AttentionDisplay.label(phase.stage), phase.round)
        }
        guard let stage = run.stages.last else { return nil }
        return (stageLabel(stage.name), round(stage))
    }

    static func title(_ run: Components.Schemas.Run) -> String {
        guard let heading = stageHeading(run) else { return projectName(run) }
        return [heading.label, heading.round].compactMap { $0 }.joined(separator: " · ")
    }

    static func metaLine(_ run: Components.Schemas.Run, now: Date) -> String {
        var parts = [projectName(run)]
        if let workUnit = run.display_names?.value1.task.text, !workUnit.isEmpty {
            parts.append(workUnit)
        }
        if let activity = run.last_activity_at {
            parts.append(lastActiveSegment(activity, now: now))
        }
        return parts.joined(separator: " · ")
    }

    static func lastActiveSegment(_ activity: Date, now: Date) -> String {
        guard now.timeIntervalSince(activity) < 86_400 else {
            return "last active \(activity.formatted(date: .abbreviated, time: .shortened))"
        }
        return "last active \(AttentionDisplay.relativeRowTime(activity, now: now)) ago"
    }

    static func exactActivityTimestamp(_ run: Components.Schemas.Run) -> String? {
        run.last_activity_at?.formatted(.iso8601)
    }

    package static func canonicalStageName(_ name: String) -> String {
        name == "implement" ? Components.Schemas.StageName.implementation.rawValue : name
    }

    package static func stageLabel(_ name: String) -> String {
        Components.Schemas.StageName(rawValue: canonicalStageName(name))
            .map(AttentionDisplay.label) ?? name.capitalized
    }

    package static func timelineTitle(_ run: Components.Schemas.Run) -> String {
        guard run.campaign_id != nil, let attempt = run.attempt_number else {
            return "Run \(ShortIdentifier.short(run.id))"
        }
        if isSpecificationOnly(run) { return AttentionDisplay.label(.specification) }
        if run.stages.isEmpty { return "Attempt \(attempt)" }
        return "\(AttentionDisplay.label(.implementation)) · Attempt \(attempt)"
    }

    private static func isSpecificationOnly(_ run: Components.Schemas.Run) -> Bool {
        run.stages.count == 1 && canonicalStageName(run.stages[0].name) == "specification"
    }

    private static func projectName(_ run: Components.Schemas.Run) -> String {
        let project = run.display_names?.value1.project.text ?? ""
        return project.isEmpty ? run.project_id : project
    }

    static let pipelineStages = Components.Schemas.StageName.allCases.filter { $0 != .unknown }

    static func stageRail(
        _ run: Components.Schemas.Run, stage named: Components.Schemas.StageName? = nil
    ) -> DecisionStageRailPresentation {
        var names = pipelineStages.map {
            (name: $0.rawValue, label: AttentionDisplay.label($0))
        }
        let recorded = run.stages.map { canonicalStageName($0.name) }
        for name in recorded where !names.contains(where: { $0.name == name }) {
            names.append((name: name, label: stageLabel(name)))
        }
        let phase = workflowPhase(run)
        let override = named.flatMap { $0 == phase?.stage || $0 == .unknown ? nil : $0 }
        let current = override?.rawValue ?? phase?.stage.rawValue ?? recorded.last
        let completed =
            override.map { stage in
                pipelineStages.prefix { $0 != stage }.map(\.rawValue)
            } ?? phase?.completed.map(\.rawValue) ?? []
        let entries = names.map { name, label in
            let state: DecisionStageRailPresentation.State =
                if completed.contains(name) {
                    .completed
                } else if name == current {
                    override != nil && currentStageState(run) == .completed ? .current : currentStageState(run)
                } else if recorded.contains(name) {
                    .completed
                } else {
                    .pending
                }
            return DecisionStageRailPresentation.Entry(id: name, title: label, state: state)
        }
        return .init(
            entries: entries,
            summary: entries.map { "\($0.title) \($0.state.accessibilityLabel)" }
                .joined(separator: ", "))
    }

    private static func currentStageState(
        _ run: Components.Schemas.Run
    ) -> DecisionStageRailPresentation.State {
        switch run.outcome {
        case .failed, .lost: .failed
        case .completed, .published, .handed_off: .completed
        case .pending:
            isSpecificationHandoff(run) ? .completed : (run.lifecycle == .active ? .current : .pending)
        case .blocked: run.lifecycle == .active ? .current : .pending
        case .unobserved, .stopped, .abandoned: .pending
        case .unknown: .pending
        }
    }

    private static func isSpecificationHandoff(_ run: Components.Schemas.Run) -> Bool {
        run.campaign_id != nil && run.attempt_number != nil
            && run.lifecycle == .finished && run.superseded_by != nil
            && isSpecificationOnly(run)
    }

    static func identityLine(
        _ run: Components.Schemas.Run, runs: [Components.Schemas.RunSnapshot]
    ) -> String? {
        guard run.campaign_id != nil, let attempt = run.attempt_number else { return nil }
        let identity = "Attempt \(attempt)"
        if let successor = successorLabel(run, runs: runs) {
            if isSpecificationHandoff(run) {
                return "\(AttentionDisplay.label(.specification)) · handed off to implementation (\(successor))"
            }
            return "\(identity) · superseded by \(successor)"
        }
        return identity
    }

    private static func successorLabel(
        _ run: Components.Schemas.Run, runs: [Components.Schemas.RunSnapshot]
    ) -> String? {
        guard let successorID = run.superseded_by else { return nil }
        if let attempt = runs.first(where: { $0.run.id == successorID })?.run.attempt_number {
            return "attempt \(attempt)"
        }
        return successorID
    }

    package static func spendLine(_ run: Components.Schemas.Run) -> String? {
        run.billable_cost_so_far.map { AttentionDisplay.costSoFar($0.value1) }
    }

    package static let unavailable = "Unavailable"

    package static func admissionLine(
        _ facts: Components.Schemas.InvocationAdmissionFacts, hosts: ExecutionHostNames = .init()
    ) -> String? {
        let parts = [
            facts.harness.map { label($0.value1) },
            facts.model,
            facts.requested_effort.map { "effort \(label($0.value1).lowercased())" },
            ExecutionHostDisplay.attemptHostPhrase(facts.execution_host_id, in: hosts),
        ].compactMap { $0 }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    package static func admissionRows(
        _ facts: Components.Schemas.InvocationAdmissionFacts, hosts: ExecutionHostNames = .init()
    ) -> [AttentionDisplay.BindingRow] {
        profileRows(facts, hosts: hosts)
            + [row("Operating Mode", facts.operating_mode.map { label($0.value1) })]
            + (facts.independence ?? []).map { row("Independence", independence($0)) }
    }

    package static func admissionDetailRows(
        _ facts: Components.Schemas.InvocationAdmissionFacts, hosts: ExecutionHostNames = .init()
    ) -> [AttentionDisplay.BindingRow] {
        let effortStated =
            facts.requested_effort.map { requested in
                facts.native_effort.map { $0 == requested.value1.rawValue } ?? true
            } ?? false
        let stated: Set<String> = Set(
            [
                facts.harness == nil ? nil : "Harness",
                facts.model == nil ? nil : "Model",
                effortStated ? "Effort" : nil,
            ].compactMap { $0 })
        return admissionRows(facts, hosts: hosts).filter { !stated.contains($0.label) }
    }

    package static func admissionDetailsSummary(_ rows: [AttentionDisplay.BindingRow]) -> String {
        let named = rows.prefix(4).map { $0.label.lowercased() }
        let more = rows.count - named.count
        return (named + (more > 0 ? ["\(more) more"] : [])).joined(separator: " · ")
    }

    package static func profileRows(
        _ facts: Components.Schemas.InvocationAdmissionFacts, hosts: ExecutionHostNames = .init()
    ) -> [AttentionDisplay.BindingRow] {
        [
            row("Harness", facts.harness.map { label($0.value1) }),
            row("Model", facts.model),
            row("Effort", effort(facts)),
            row("Enrollment", facts.enrollment_id),
            row("Selection", facts.selection_digest.map { ShortIdentifier.short($0.value1) }),
            row("Cost Owner", facts.cost_owner),
            row("Credential Mode", facts.credential_mode.map { label($0.value1) }),
            row("Egress Profile", facts.egress_profile.map { label($0.value1) }),
            row(
                "Isolation Class",
                facts.isolation_class.map { isolationLabel($0, hostID: facts.execution_host_id, hosts: hosts) }),
        ]
            + [ExecutionHostDisplay.attemptHost(facts.execution_host_id, in: hosts).map { row("Host", $0) }]
            .compactMap(\.self)
    }

    private static func row(_ label: String, _ value: String?) -> AttentionDisplay.BindingRow {
        .init(label: label, value: value ?? unavailable)
    }

    private static func independence(_ entry: Components.Schemas.IndependenceEntry) -> String {
        let writer = label(entry.writing_role).lowercased()
        return switch entry.lineage {
        case .matched: "Matched \(writer)"
        case .differed: "Differed from \(writer)"
        case .unknown: "Unknown against \(writer)"
        }
    }

    private static func effort(_ facts: Components.Schemas.InvocationAdmissionFacts) -> String? {
        guard let requested = facts.requested_effort?.value1 else { return facts.native_effort }
        let name = label(requested)
        guard let native = facts.native_effort, native != requested.rawValue else { return name }
        return "\(name) (passed as \(native))"
    }

    package static func admission(
        for invocationID: String, in timeline: Components.Schemas.RunTimeline
    ) -> Components.Schemas.InvocationAdmissionFacts? {
        timeline.admissions.last { $0.invocation_id == invocationID }
    }

    package static func latestExecutionAdmission(
        _ timeline: Components.Schemas.RunTimeline, role: Components.Schemas.RoleName
    ) -> Components.Schemas.InvocationAdmissionFacts? {
        timeline.admissions.last { $0.kind == .execution && $0.role?.value1 == role }
    }

    package static func isolationLabel(
        _ backend: String, hostID: String?, hosts: ExecutionHostNames
    ) -> String {
        switch backend {
        case "fresh_vm_read_only_volume_handoff": "Warded: fresh VM, read-only volume handoff"
        case "cordoned_host_process":
            if let hostID, hostID != ExecutionHostDisplay.daemonHostID {
                hosts[hostID]?.run_account.name.map { "Cordoned: host process on the \($0) account" }
                    ?? "Cordoned: host process"
            } else {
                "Cordoned: host process on the owner's account"
            }
        default: backend
        }
    }

    package static func label(_ value: Components.Schemas.HarnessClientKind) -> String {
        switch value {
        case .claude_code: "Claude Code"
        case .codex_cli: "Codex CLI"
        case .antigravity_cli: "Antigravity CLI"
        case .unknown: "Unknown"
        }
    }

    package static func label(_ value: Components.Schemas.EffortLevel) -> String {
        switch value {
        case .harness_default: "Harness default"
        case .low: "Low"
        case .medium: "Medium"
        case .high: "High"
        case .max: "Max"
        case .unknown: "Unknown"
        }
    }

    package static func label(_ value: Components.Schemas.CredentialMode) -> String {
        switch value {
        case .subscription_contained: "Subscription, contained"
        case .api_key_isolated: "API key, isolated"
        case .local_trusted: "Local, trusted"
        case .unknown: "Unknown"
        }
    }

    package static func label(_ value: Components.Schemas.EgressProfile) -> String {
        switch value {
        case .provider_only: "Provider only"
        case .provider_registry: "Provider and package registries"
        case .provider_web_read: "Provider and web read"
        case .clean_verification: "Clean verification"
        case .host_open: "Host network, open"
        case .unknown: "Unknown"
        }
    }

    package static func label(_ value: Components.Schemas.OperatingMode) -> String {
        switch value {
        case .attended_dev: "Attended"
        case .unattended: "Unattended"
        case .unknown: "Unknown"
        }
    }

    package static func label(_ value: Components.Schemas.RoleName) -> String {
        value.rawValue.replacingOccurrences(of: "_", with: " ").capitalized
    }

    static func secondaryLine(
        _ run: Components.Schemas.Run, runs: [Components.Schemas.RunSnapshot] = []
    ) -> SecondaryLine {
        if let successor = successorLabel(run, runs: runs) {
            if isSpecificationHandoff(run) {
                return .supersession("Handed off to implementation (\(successor))")
            }
            return .supersession("Superseded by \(successor)")
        }
        if let completion = run.completion?.value1 {
            return .completion("Merged PR #\(completion.pr_number)")
        }
        if let hold = run.hold_reason?.value1 {
            return .hold(run.lifecycle == .finished ? "Recorded hold: \(label(hold))" : label(hold))
        }
        if let milestone = run.latest_milestone?.value1 {
            return .milestone(label(milestone))
        }
        return .milestone("No milestone recorded")
    }

    private enum SpecificationStanding {
        case source
        case approved
        case unconfirmed
    }

    private static func specificationStanding(
        _ run: Components.Schemas.Run, approval: TaskDisplay.SpecificationApproval
    ) -> SpecificationStanding {
        if run.stages.contains(where: { canonicalStageName($0.name) == "specification" }) {
            return .source
        }
        switch approval {
        case .approved: return .approved
        case .unapproved: return .source
        case .unavailable: return .unconfirmed
        }
    }

    static func specificationLabel(_ run: Components.Schemas.Run, approval: TaskDisplay.SpecificationApproval) -> String
    {
        switch specificationStanding(run, approval: approval) {
        case .source: return "Source specification"
        case .approved: return "Approved specification"
        case .unconfirmed: return "Specification digest"
        }
    }

    package static func specificationRowLabel(
        _ run: Components.Schemas.Run, approval: TaskDisplay.SpecificationApproval
    ) -> String {
        switch specificationStanding(run, approval: approval) {
        case .source: return "Source Specification"
        case .approved: return "Approved Specification"
        case .unconfirmed: return "Specification Digest"
        }
    }

    package static func specificationHeaderLabel(
        _ run: Components.Schemas.Run, approval: TaskDisplay.SpecificationApproval
    ) -> String {
        let label = specificationLabel(run, approval: approval)
        return label == "Specification digest" ? "Specification approval not confirmed" : label
    }

    package static func label(_ value: Components.Schemas.RunOutcome) -> String {
        switch value {
        case .unobserved: "Not Observed"
        case .pending: "In Progress"
        case .published: "Ready"
        case .completed: "Merged"
        case .blocked: "Blocked"
        case .failed: "Failed"
        case .lost: "Lost"
        case .handed_off: "Handed Off"
        case .stopped: "Stopped"
        case .abandoned: "Abandoned"
        case .unknown: "Unknown"
        }
    }

    package static func label(_ value: Components.Schemas.RunMilestoneKind) -> String {
        switch value {
        case .terminal_recorded: "Invocation Ended"
        default: value.rawValue.replacingOccurrences(of: "_", with: " ").capitalized
        }
    }

    package static func label(_ value: Components.Schemas.ReviewProgressState) -> String {
        value.rawValue.capitalized
    }

    package static func reviewIdentity(_ round: Components.Schemas.RunReviewRound) -> String {
        "\(round.provider ?? "Reviewer unknown") · \(round.model_configuration ?? "Model unknown")"
    }

    package static func label(_ value: Components.Schemas.RunHoldReason) -> String {
        switch value {
        case .scope_conflict: "Required work outside approved scope"
        case .operation_stopped: "Unattended operation stopped"
        case .blocking_system_health: "System issue preventing work"
        case .input_unavailable: "Required input unavailable"
        case .backend_not_conformant: "Runner checks not current"
        case .admission_policy_refused: "Current policy prevents execution"
        case .backup_protection_unready: "Backup protection not ready"
        case .repository_untrusted: "Repository trust not configured"
        case .provider_authority_unavailable: "GitHub App access unavailable"
        case .attended_mode_active: "Unattended work paused in attended mode"
        case .publication_environment: "Publication environment unavailable"
        case .external_conflict: "Conflicting branch or pull request"
        case .recipe_revoked: "Verification recipe no longer approved"
        case .verification_findings: "Verification findings block publication"
        case .trust_blocked: "Trust checks block publication"
        case .base_advanced: "Base branch changed"
        case .identity_parallelism, .usage_pool_exhausted: "Waiting for agent capacity"
        case .image_upkeep_pending: "Waiting for project image upkeep"
        case .verification_memory_limit: "Verification ran out of memory"
        case .quota_window_exhausted: "Waiting for quota window to reset"
        case .machine_capacity: "Waiting for machine capacity"
        case .update_drain: "Waiting for an update"
        case .cordoned_launch_cap: "Waiting for cordoned launch capacity"
        case .prerequisites_unmerged: "Waiting for other issues to merge"
        case .unknown: "Held for a reason this app doesn't recognize"
        }
    }

    package static func label(_ hold: Components.Schemas.RunHold) -> String {
        guard let issues = prerequisites(hold), !issues.isEmpty else { return label(hold.reason) }
        return "Waiting for \(issueList(issues)) to merge"
    }

    private static func prerequisites(
        _ hold: Components.Schemas.RunHold
    ) -> [Components.Schemas.UnmergedPrerequisite]? {
        hold.reason == .prerequisites_unmerged ? hold.prerequisites?.value1.issues : nil
    }

    private static func issueList(_ issues: [Components.Schemas.UnmergedPrerequisite]) -> String {
        issues.map { "#\($0.issue_number)" }
            .formatted(.list(type: .and).locale(Locale(identifier: "en_US")))
    }

    private static func closedUnmerged(_ hold: Components.Schemas.RunHold) -> String? {
        let closed = prerequisites(hold)?.filter(\.closed_unmerged) ?? []
        return closed.isEmpty ? nil : issueList(closed)
    }

    package static func prerequisitesGuidance(_ hold: Components.Schemas.RunHold?) -> String {
        guard let closed = hold.flatMap(closedUnmerged) else {
            let issues = hold.flatMap(prerequisites).map(issueList) ?? "the issues it waits for"
            return "This task starts by itself once \(issues) merge; no action is needed for this wait."
        }
        return "\(closed) closed without a merge, so this task won't start by itself. "
            + "To run it anyway, stop it and submit it again without \(closed)."
    }

    package static func holdFact(
        _ hold: Components.Schemas.RunHold, runID: String, hosts: ExecutionHostNames = .init()
    ) -> String? {
        guard hold.run_id == runID else { return nil }
        switch hold.reason {
        case .admission_policy_refused:
            return hold.detail?.value1.unserved.map { unservedFact($0.value1) }
        case .usage_pool_exhausted:
            return hold.usage_pool.map { "Pool \($0) at its limit of parallel runs" }
        case .machine_capacity:
            guard let memory = hold.machine_capacity?.value1 else { return nil }
            let reserved =
                "\(gibibytes(memory.reserved_mib)) of \(gibibytes(memory.budget_mib)) reserved"
                + " · \(gibibytes(memory.reservation_mib)) for this launch"
            switch memory.ahead {
            case ..<1: return reserved
            case 1: return reserved + " · 1 launch ahead"
            default: return reserved + " · \(memory.ahead) launches ahead"
            }
        case .cordoned_launch_cap:
            guard let launch = cordonedLaunch(hold, runID: runID) else { return nil }
            let parts = [
                onlyDaemonsHost(launch, in: hosts).map(hostState),
                launch.ahead > 0
                    ? "\(launch.ahead) older \(launch.ahead == 1 ? "launch" : "launches") ahead" : nil,
            ].compactMap(\.self)
            return parts.isEmpty ? nil : parts.joined(separator: " · ")
        case .prerequisites_unmerged:
            return closedUnmerged(hold).map { "\($0) closed without a merge" }
        default:
            return nil
        }
    }

    package struct HoldHost: Equatable, Identifiable {
        package let id: String
        package let name: String
        package let state: String
    }

    package static func holdHosts(
        _ hold: Components.Schemas.RunHold, runID: String, hosts: ExecutionHostNames
    ) -> [HoldHost] {
        guard let launch = cordonedLaunch(hold, runID: runID), onlyDaemonsHost(launch, in: hosts) == nil else {
            return []
        }
        return launch.hosts.map {
            .init(
                id: $0.host_id, name: ExecutionHostDisplay.name($0.host_id, in: hosts), state: hostState($0))
        }
    }

    private static func cordonedLaunch(
        _ hold: Components.Schemas.RunHold, runID: String
    ) -> Components.Schemas.CordonedLaunchHold? {
        guard hold.run_id == runID, hold.reason == .cordoned_launch_cap else { return nil }
        return hold.cordoned_launch?.value1
    }

    private static func onlyDaemonsHost(
        _ launch: Components.Schemas.CordonedLaunchHold, in hosts: ExecutionHostNames
    ) -> Components.Schemas.CordonedLaunchHost? {
        guard !hosts.includesOtherHosts, launch.hosts.count == 1, let host = launch.hosts.first,
            host.host_id == ExecutionHostDisplay.daemonHostID
        else { return nil }
        return host
    }

    private static func hostState(_ host: Components.Schemas.CordonedLaunchHost) -> String {
        guard !host.conditions.isEmpty else { return "Open to this launch" }
        return host.conditions.map { condition in
            guard condition == .cordoned_count_full, let count = host.cordoned_count?.value1 else {
                return ExecutionHostDisplay.label(condition)
            }
            return count.limit == 0
                ? "No cordoned launch limit set"
                : "\(ExecutionHostDisplay.label(condition)) (\(count.running) of \(count.limit) running)"
        }
        .joined(separator: " · ")
    }

    package static func cordonedLaunchGuidance(_ launch: Components.Schemas.CordonedLaunchHold) -> String {
        func lacksLimit(_ host: Components.Schemas.CordonedLaunchHost) -> Bool {
            host.cordoned_count?.value1.limit == 0
        }
        let clearsItself = launch.hosts.contains { host in
            !lacksLimit(host) && host.conditions.allSatisfy { $0 == .cordoned_count_full || $0 == .memory_pressure }
        }
        let wait =
            if launch.hosts.contains(where: \.conditions.isEmpty) {
                "Older cordoned launches are ahead of this one."
            } else if clearsItself {
                launch.hosts.count == 1
                    ? "This launch's execution host has no room for it yet."
                    : "No execution host has room for this launch yet."
            } else {
                launch.hosts.count == 1
                    ? "This launch's execution host is closed to it."
                    : "Every execution host is closed to this launch."
            }
        if launch.hosts.contains(where: lacksLimit) {
            return "\(wait) This work is queued; a host has no cordoned launch limit set, "
                + "so set one to let it take launches."
        }
        return clearsItself
            ? "\(wait) This work is queued; no action is needed for this wait."
            : "\(wait) This work waits for \(launch.hosts.count == 1 ? "it" : "a host") to open."
    }

    package static func unservedFact(_ unserved: Components.Schemas.AdmissionUnserved) -> String {
        let enrollment = unserved.enrollment_id ?? "the enrollment"
        switch unserved.part {
        case .enrollment: return "The enrollment isn't one the daemon holds"
        case .model: return "The model isn't one \(enrollment) serves"
        case .effort: return "The effort isn't one \(enrollment) serves for this model"
        case .unknown: return "The daemon can't serve this choice"
        }
    }

    private static func gibibytes(_ mib: Int) -> String {
        String(format: "%.1f GiB", Double(mib) / 1024)
    }

    package static func label(_ value: Components.Schemas.ScheduleKind) -> String {
        switch value {
        case .pr_checks_deadline: "Checks"
        case .review_wait_threshold: "Review"
        case .installation_poll: "Install watch"
        case .doctor: "Doctor"
        case .janitor: "Janitor"
        case .image_upkeep: "Image upkeep"
        case .agent_base_bump: "Agent base bump"
        case .unknown: "Unknown"
        }
    }
}
