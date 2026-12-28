import Crypto
import Foundation

enum MockContractValidation {
    static func cancellationTargetDigest(_ target: Components.Schemas.TaskCancellationTarget, epoch: String) -> String {
        var fields = [
            "task-cancellation-target-v1", epoch, target.task_id, target.project_id,
            String(target.episode_ordinal), String(target.runs.count),
        ]
        for run in target.runs { fields.append(contentsOf: [run.run_id, run.campaign_id ?? ""]) }
        return sha256Digest(of: fields.map { "\($0.utf8.count):\($0)" }.joined())
    }

    static func cancellationBreach(_ c: Components.Schemas.TaskCancellation) -> String? {
        guard !c.request_id.isEmpty, !c.sync_epoch.isEmpty, c.fence_revision >= 1,
            !c.target.task_id.isEmpty, !c.target.project_id.isEmpty, c.target.episode_ordinal >= 0,
            c.target.runs.allSatisfy({ !$0.run_id.isEmpty && $0.campaign_id != "" }),
            Set(c.target.runs.map(\.run_id)).count == c.target.runs.count,
            c.target_digest == cancellationTargetDigest(c.target, epoch: c.sync_epoch),
            c.requested_at != daemonZeroInstant
        else { return "invalid cancellation fence" }
        if c.state == .requested { return c.acknowledgement == nil ? nil : "requested with acknowledgement" }
        guard let ack = c.acknowledgement?.value1, !ack.id.isEmpty,
            ack.request_id == c.request_id, ack.target_digest == c.target_digest,
            ack.state == c.state, ack.recorded_at >= c.requested_at,
            ack.evidence_digest.range(of: "^sha256:[0-9a-f]{64}$", options: .regularExpression) != nil
        else { return "invalid cancellation acknowledgement" }
        return nil
    }

    static func taskSnapshotBreach(
        _ snapshot: Components.Schemas.TaskSnapshot, serverRevision: Int64, servedDigests: Set<String>
    ) -> String? {
        if snapshot.entity_version < 1 { return "non-positive entity_version" }
        if snapshot.as_of_revision < 1 || snapshot.as_of_revision > serverRevision {
            return "as_of_revision outside the server revision"
        }
        let task = snapshot.task
        if let cancellation = task.cancellation?.value1 {
            if cancellation.target.task_id != task.id || cancellation.target.project_id != task.project_id
                || cancellation.fence_revision > serverRevision || cancellationBreach(cancellation) != nil
            {
                return "invalid task cancellation"
            }
        }
        if task.id.isEmpty || task.project_id.isEmpty { return "empty task identity" }
        if let breach = displayNamesBreach(task.display_names) { return breach }
        if task.display_names.task.source == .name { return "invalid task name source" }
        if task.created_at == daemonZeroInstant { return "zero task creation instant" }
        if task.created_at > task.last_activity_at { return "task activity precedes creation" }
        if task.run_ids.contains(where: \.isEmpty) || Set(task.run_ids).count != task.run_ids.count {
            return "invalid task run history"
        }
        if task.campaign_ids.contains(where: \.isEmpty) || Set(task.campaign_ids).count != task.campaign_ids.count {
            return "invalid task campaign history"
        }
        if let position = task.current_position?.value1 {
            if position.run_id != task.run_ids.last || task.lifecycle == nil { return "invalid task position" }
            if let stage = position.stage, stage.isEmpty { return "empty task stage" }
            if let round = position.round, round < 1 { return "non-positive task round" }
        } else if !task.run_ids.isEmpty
            || (task.lifecycle != nil && task.lifecycle != .stopped && task.lifecycle != .deleting)
        {
            return "missing task position"
        }
        if task.lifecycle == .deleting {
            guard let cancellation = task.cancellation?.value1, cancellation.state != .confirmed, task.wip else {
                return "deleting task lacks a pending cancellation"
            }
        }
        if task.lifecycle == .stopped {
            guard let cancellation = task.cancellation?.value1,
                cancellation.state == .confirmed,
                cancellation.target.episode_ordinal
                    == (task.lifecycle_facts.lastIndex(where: { $0.kind == .started }).map({ $0 + 1 }) ?? 0),
                !task.wip
            else { return "stopped task lacks bound confirmation" }
        }
        if task.lifecycle == .abandoned {
            guard let start = task.lifecycle_facts.lastIndex(where: { $0.kind == .started }),
                task.lifecycle_facts.dropFirst(start + 1).contains(where: { $0.kind == .abandoned }), !task.wip
            else { return "abandoned task lacks a released episode" }
        }
        if let source = task.source?.value1 {
            switch source {
            case .work_item_artifact(let artifact):
                if artifact.issue_subject != nil { return "mixed task source arms" }
                if artifact.work_item_artifact_id.isEmpty { return "empty task source artifact" }
                let digest = artifact.work_item_artifact_digest.value1
                if digest.isEmpty { return "empty task source digest" }
                if !servedDigests.contains(digest) { return "task source digest not served" }
            case .issue_subject(let source):
                if source.work_item_artifact_id != nil || source.work_item_artifact_digest != nil {
                    return "mixed task source arms"
                }
                let issue = source.issue_subject
                if issue.repo.isEmpty || issue.repository_id < 1 || issue.issue_number < 1 {
                    return "invalid task issue source"
                }
                if task.issue?.value1 != issue { return "task issue differs from its intake issue" }
            }
        }
        if let issue = task.issue?.value1 {
            if task.source == nil { return "task issue without a source" }
            if issue.repo.isEmpty || issue.repository_id < 1 || issue.issue_number < 1 {
                return "invalid task issue"
            }
        }
        return nil
    }

    static func taskTimelineObservationsBreach(_ timeline: Components.Schemas.RunTimeline) -> String? {
        for milestone in timeline.milestones {
            if milestone.run_id != timeline.run_id { return "milestone names another run" }
            if milestone.invocation_id?.isEmpty != false { return "missing milestone invocation" }
            if milestone.recorded_at == daemonZeroInstant { return "zero milestone instant" }
            if (milestone.terminal != nil) != (milestone.kind == .terminal_recorded)
                || (milestone.outcome != nil) != (milestone.kind == .execution_outcome_recorded)
                || (milestone.reason != nil) != (milestone.kind == .publication_blocked)
            {
                return "milestone details disagree with kind"
            }
            if let terminal = milestone.terminal?.value1, terminal == .pending || terminal == .running {
                return "milestone terminal is not concluded or gone"
            }
        }
        if let hold = timeline.hold?.value1 {
            if hold.run_id != timeline.run_id { return "hold names another run" }
            if hold.invocation_id?.isEmpty == true { return "empty hold invocation" }
            if hold.first_observed_at == daemonZeroInstant || hold.last_observed_at == daemonZeroInstant {
                return "zero hold instant"
            }
            if hold.last_observed_at < hold.first_observed_at { return "hold span reads backwards" }
            if let breach = cordonedLaunchBreach(hold) ?? prerequisitesBreach(hold) { return breach }
        }
        let completed = timeline.milestones.filter { $0.kind == .work_unit_completed }
        if let completion = timeline.completion?.value1 {
            if completion.pr_number < 1 || completion.merge_commit_sha.isEmpty
                || completion.recorded_at == daemonZeroInstant
            {
                return "invalid task completion fact"
            }
            if let reference = completion.pr_reference?.value1 {
                if !validPRReferenceRepo(reference.repo) { return "invalid completion pr_reference repo" }
                if reference.number != completion.pr_number {
                    return "completion pr_reference names another pull request"
                }
            }
            if completed.isEmpty || completed.contains(where: { $0.recorded_at != completion.recorded_at }) {
                return "completion fact disagrees with milestones"
            }
        } else if !completed.isEmpty {
            return "completion milestone has no fact"
        }
        return nil
    }

    static func cordonedLaunchBreach(_ hold: Components.Schemas.RunHold?) -> String? {
        guard let hold, let fact = hold.cordoned_launch?.value1 else { return nil }
        if hold.reason != .cordoned_launch_cap { return "cordoned launch fact beside another hold reason" }
        if fact.hosts.isEmpty { return "cordoned launch fact names no host" }
        if fact.ahead < 0 { return "negative cordoned launches ahead" }
        let hosts = fact.hosts.map(\.host_id)
        if hosts.contains(where: \.isEmpty) { return "empty cordoned launch host" }
        if zip(hosts, hosts.dropFirst()).contains(where: { $0 >= $1 }) {
            return "cordoned launch host repeated or out of order"
        }
        for host in fact.hosts {
            let positions = host.conditions.map { knownHostConditions.firstIndex(of: $0) ?? -1 }
            if positions.contains(-1) { return "unknown cordoned launch host condition" }
            if zip(positions, positions.dropFirst()).contains(where: { $0 >= $1 }) {
                return "cordoned launch host condition repeated or out of order"
            }
            let count = host.cordoned_count?.value1
            if host.conditions.contains(.cordoned_count_full) != (count != nil) {
                return "cordoned launch count does not match its condition"
            }
            if let count {
                if count.running < 0 || count.limit < 0 { return "negative cordoned launch count" }
                if count.running < count.limit { return "cordoned launch count is not full" }
            }
        }
        if fact.ahead == 0 && fact.hosts.contains(where: \.conditions.isEmpty) {
            return "cordoned launch fact has an open host and no launch ahead"
        }
        return nil
    }

    static func prerequisitesBreach(_ hold: Components.Schemas.RunHold?) -> String? {
        guard let hold, let fact = hold.prerequisites?.value1 else { return nil }
        if hold.reason != .prerequisites_unmerged { return "prerequisites beside another hold reason" }
        let numbers = fact.issues.map(\.issue_number)
        guard let first = numbers.first else { return "prerequisites name no issue" }
        if first < 1 { return "prerequisite issue number below one" }
        if zip(numbers, numbers.dropFirst()).contains(where: { $0 >= $1 }) {
            return "prerequisite issue repeated or out of order"
        }
        return nil
    }

    static let knownHostConditions = Components.Schemas.ExecutionHostCondition.allCases.filter { $0 != .unknown }

    static func currentVerificationStepBreach(_ timeline: Components.Schemas.RunTimeline) -> String? {
        guard let step = timeline.current_verification_step?.value1 else { return nil }
        if step.ordinal < 0 || step.ordinal >= step.step_count { return "current verification step outside its recipe" }
        if step.argv.isEmpty { return "current verification step without a command" }
        return nil
    }

    static func runTimeBreach(_ timeline: Components.Schemas.RunTimeline) -> String? {
        guard let history = timeline.hold_history else { return "missing hold history" }
        for (index, span) in history.enumerated() {
            if span.run_id != timeline.run_id { return "hold history names another run" }
            if span.last_observed_at < span.first_observed_at
                || span.cleared_at.map({ $0 < span.last_observed_at }) == true
            {
                return "hold span reads backwards"
            }
            if span.cleared_at == nil && index != history.count - 1 { return "open hold span is not the last" }
        }
        let open = history.last.flatMap { $0.cleared_at == nil ? $0 : nil }
        if let hold = timeline.hold?.value1 {
            guard let open, open.run_id == hold.run_id, open.invocation_id == hold.invocation_id,
                open.reason == hold.reason, open.first_observed_at == hold.first_observed_at,
                open.last_observed_at == hold.last_observed_at
            else { return "current hold disagrees with the last hold span" }
        } else if open != nil {
            return "current hold disagrees with the last hold span"
        }
        guard let clocks = timeline.clocks?.value1 else {
            return timeline.milestones.isEmpty ? nil : "missing clocks"
        }
        if clocks.elapsed_seconds < 0 || clocks.active_seconds < 0 { return "negative clock" }
        if clocks.active_seconds > clocks.elapsed_seconds { return "active time exceeds elapsed time" }
        return nil
    }

    static func workHoursBreach(_ hours: Components.Schemas.WorkHours, from: String, days: Int) -> String? {
        if hours.days.map(\.date) != MockWorkHours.dates(from: from, days: days) {
            return "work hours dates don't run consecutively from from"
        }
        func breach(
            elapsed: Int64, classes: [Int64], held: Int64, heldByReason: [Components.Schemas.WorkHoursHeld]
        ) -> String? {
            if classes.reduce(0, +) > elapsed { return "work hours classes exceed elapsed time" }
            if heldByReason.map(\.seconds).reduce(0, +) > held { return "held reasons exceed held time" }
            return nil
        }
        for day in hours.days {
            let classes = [
                day.agent_working_seconds, day.waiting_on_you_seconds, day.held_seconds, day.other_seconds,
            ]
            if let found = breach(
                elapsed: day.elapsed_seconds, classes: classes, held: day.held_seconds,
                heldByReason: day.held_by_reason)
            {
                return found
            }
        }
        let totals = hours.totals
        return breach(
            elapsed: totals.elapsed_seconds,
            classes: [
                totals.agent_working_seconds, totals.waiting_on_you_seconds, totals.held_seconds,
                totals.other_seconds,
            ],
            held: totals.held_seconds, heldByReason: totals.held_by_reason)
    }

    static func runOutcomesBreach(_ outcomes: Components.Schemas.RunOutcomes?) -> String? {
        guard let outcomes else { return "missing outcome list" }
        for post in outcomes.posts {
            guard post.effect_kind == .follow_up_filing || post.effect_kind == .issue_comment else {
                return "outcome post is not a filing or comment"
            }
            let comment = post.effect_kind == .issue_comment
            let completed = post.state == .completed
            let refused = post.state == .refused || post.state == .capped
            if post.state == .unreadable {
                if post.finding_id != nil || post.repository != nil || post.issue_number != nil
                    || post.comment_id != nil || post.refusal_reason != nil || post.notice != nil
                {
                    return "unreadable outcome post carries details"
                }
                continue
            }
            if post.finding_id?.isEmpty != false || post.repository == nil { return "outcome post lacks its source" }
            if (post.issue_number != nil) != (comment || completed) || (post.issue_number ?? 1) < 1 {
                return "outcome post issue disagrees with its state"
            }
            if (post.comment_id != nil) != (comment && completed) || (post.comment_id ?? 1) < 1 {
                return "outcome post comment disagrees with its state"
            }
            if (post.refusal_reason != nil) != refused { return "outcome post refusal disagrees with its state" }
            if let notice = post.notice?.value1 {
                if !refused && post.state != .ambiguous { return "outcome post notice on an unstopped post" }
                if notice.code.isEmpty || notice.reason.isEmpty { return "empty outcome post notice" }
            } else if post.state == .capped {
                return "capped outcome post has no notice"
            }
        }
        for finding in outcomes.findings {
            if finding.finding_id.isEmpty || finding.round < 1 { return "invalid outcome finding" }
            if finding.disposition != .declined && finding.disposition != .deferred {
                return "outcome finding was not set aside"
            }
            if finding.message.utf8.count > 4096 || finding.reason.utf8.count > 4096 {
                return "outcome finding text over its bound"
            }
        }
        return nil
    }

    static func runSnapshotBreach(
        _ snapshot: Components.Schemas.RunSnapshot, serverRevision: Int64
    ) -> String? {
        if snapshot.entity_version < 1 { return "non-positive entity_version" }
        if snapshot.as_of_revision < 1 || snapshot.as_of_revision > serverRevision {
            return "as_of_revision outside the server revision"
        }
        let run = snapshot.run
        if run.id.isEmpty || run.project_id.isEmpty || run.task_id.isEmpty { return "empty run identity" }
        if run.spec_digest.isEmpty || run.policy_digest.isEmpty { return "empty run digest" }
        if let names = run.display_names?.value1,
            let breach = displayNamesBreach(names)
        {
            return breach
        }
        switch (run.campaign_id, run.attempt_number, run.attempt_reason, run.parent_run_id) {
        case (nil, nil, nil, nil):
            break
        case (let campaign?, 1?, nil, nil) where !campaign.isEmpty:
            break
        case (let campaign?, let number?, let reason?, let parent?)
        where !campaign.isEmpty && number >= 2 && !parent.isEmpty
            && reason == reason.trimmingCharacters(in: .whitespacesAndNewlines)
            && !reason.isEmpty:
            break
        default:
            return "inconsistent production attempt lineage"
        }
        if (run.hold_usage_pool != nil) != (run.hold_reason?.value1 == .usage_pool_exhausted) {
            return "hold_usage_pool does not match hold_reason"
        }
        if run.hold_usage_pool?.isEmpty == true { return "empty hold_usage_pool" }
        var stageIDs = Set<String>()
        var invocationIDs = Set<String>()
        for stage in run.stages {
            if stage.id.isEmpty || stage.run_id != run.id || stage.name.isEmpty {
                return "invalid stage binding"
            }
            if !stageIDs.insert(stage.id).inserted { return "duplicate stage id" }
            for (index, attempt) in stage.attempts.enumerated() {
                if attempt.id.isEmpty || attempt.stage_id != stage.id
                    || attempt.number != index + 1 || attempt.invocation_id.isEmpty
                {
                    return "invalid stage attempt"
                }
                if !invocationIDs.insert(attempt.invocation_id).inserted {
                    return "duplicate invocation id"
                }
            }
        }
        return nil
    }

    static func readinessDetailBreach(
        _ detail: Components.Schemas.ReadinessDetail,
        item: Components.Schemas.AttentionItem
    ) -> String? {
        if item._type != .ready_for_final_review {
            return "readiness_detail on a non-ready_for_final_review item"
        }
        guard let readiness = item.readiness?.value1 else {
            return "readiness_detail without readiness"
        }
        if detail.evaluation_set_digest != readiness.evaluation_set_digest {
            return "readiness_detail evaluation_set_digest disagrees with readiness"
        }
        if detail.candidate_head != item.pr_head_sha {
            return "readiness_detail candidate_head disagrees with pr_head_sha"
        }
        if detail.base.base_ref.isEmpty || detail.base.base_sha.isEmpty {
            return "empty readiness_detail base"
        }
        if let breach = readinessDetailHandoffBreach(detail) { return breach }
        if detail.requirements.isEmpty { return "empty readiness_detail requirements" }
        var previousKey = ""
        var impliedClass = Components.Schemas.ReadinessSummary._classPayload.ready_clean
        for requirement in detail.requirements {
            if requirement.requirement_key.isEmpty || requirement.requirement_key <= previousKey {
                return "readiness_detail requirements out of key order"
            }
            previousKey = requirement.requirement_key
            if (requirement.proof_recipe_digest != nil) != (requirement.state == .passed) {
                return "readiness_detail proof disagrees with its state"
            }
            if requirement.proof_recipe_digest?.value1.isEmpty == true {
                return "empty readiness_detail proof_recipe_digest"
            }
            let nonPassing = requirement.state == .failed || requirement.state == .not_run
            if let waiver = requirement.waiver?.value1 {
                if !nonPassing || requirement.kind != .required
                    || requirement.check_class != .repo_change_policy
                {
                    return "readiness_detail waiver on an ineligible requirement"
                }
                if waiver.id.isEmpty || waiver.dimension.isEmpty {
                    return "empty readiness_detail waiver identity"
                }
                if waiver.granted_at.timeIntervalSince1970 < -62_000_000_000 {
                    return "zero readiness_detail waiver granted_at"
                }
                impliedClass = .ready_degraded
            } else if nonPassing {
                if requirement.kind == .required { return "readiness_detail implies blocked" }
                impliedClass = .ready_degraded
            }
        }
        if impliedClass != readiness._class {
            return "readiness_detail class disagrees with readiness"
        }
        return nil
    }

    static func readinessDetailHandoffBreach(
        _ detail: Components.Schemas.ReadinessDetail
    ) -> String? {
        guard let tip = detail.handoff_tip else {
            return detail.handoff_merge == nil ? nil : "readiness_detail handoff_merge without handoff_tip"
        }
        if tip.isEmpty { return "empty readiness_detail handoff_tip" }
        let moved = tip != detail.base.base_sha
        guard let merge = detail.handoff_merge else {
            return moved ? "readiness_detail handoff_tip moved without handoff_merge" : nil
        }
        if !moved { return "readiness_detail handoff_merge at an unchanged tip" }
        if merge.base_sha.isEmpty || merge.head_sha.isEmpty || merge.merge_sha.isEmpty {
            return "empty readiness_detail handoff_merge"
        }
        if merge.base_sha == merge.head_sha || merge.merge_sha == merge.base_sha
            || merge.merge_sha == merge.head_sha
        {
            return "readiness_detail handoff_merge repeats a commit"
        }
        if merge.base_sha != tip || merge.head_sha != detail.candidate_head {
            return "readiness_detail handoff_merge disagrees with handoff_tip or candidate_head"
        }
        return nil
    }

    static func failureDiagnosisBreach(_ failure: Components.Schemas.ExecutionFailureFacts) -> String? {
        if let check = failure.handoff_check {
            if !(failure.cause == .handoff_check || failure.outcome == .lost) {
                return "execution_failure handoff_check outside a handoff_check failure or a loss"
            }
            if check.evidence.isEmpty || check.evidence.utf8.count > 512 {
                return "execution_failure handoff_check evidence out of bounds"
            }
        } else if failure.cause == .handoff_check {
            return "execution_failure handoff_check cause without its check"
        }
        if let rejection = failure.export_rejection?.value1 {
            if failure.cause != .export_rejected {
                return "execution_failure export_rejection outside an export_rejected failure"
            }
            if rejection.findings.isEmpty || rejection.findings.count > 5
                || rejection.total < rejection.findings.count
            {
                return "execution_failure export_rejection findings out of bounds"
            }
        }
        if let outlook = failure.retry_outlook?.value1, outlook != derivedRetryOutlook(failure) {
            return "execution_failure retry_outlook disagrees with the failure"
        }
        return nil
    }

    private static func derivedRetryOutlook(
        _ failure: Components.Schemas.ExecutionFailureFacts
    ) -> Components.Schemas.RetryOutlook {
        if failure.handoff_check?.content_evidence == true { return .would_repeat }
        guard failure.outcome == .failed, let cause = failure.cause else { return .may_succeed }
        switch cause {
        case .export_rejected, .invalid_evidence, .invalid_configuration, .contract_contradiction, .memory_limit:
            return .would_repeat
        case .base_left_branch:
            return failure.stage == .implementation ? .may_succeed : .would_repeat
        case .quota, .credential_expired, .credential_revoked, .service_capacity, .provider_unavailable,
            .handoff_check, .unknown:
            return .may_succeed
        }
    }

    static func itemValidityBreach(
        _ item: Components.Schemas.AttentionItem
    ) -> String? {
        if item.id.isEmpty { return "empty id" }
        if item.project_id.isEmpty { return "empty project_id" }
        switch item.subject {
        case .run(let scoped):
            if scoped.subject_id.isEmpty { return "empty subject_id" }
            if let runID = scoped.run_id, runID.isEmpty { return "empty run_id" }
            if scoped.task_id?.isEmpty != false { return "invalid run task_id" }
        case .proposal_batch(let scoped):
            if scoped.subject_id.isEmpty { return "empty subject_id" }
            if let runID = scoped.run_id, runID.isEmpty { return "empty run_id" }
            if scoped.run_id != nil {
                if scoped.task_id?.isEmpty != false { return "invalid run-scoped proposal task_id" }
            } else if scoped.task_id != nil {
                return "unscoped task_id"
            }
        case .project(let unscoped), .system(let unscoped):
            if unscoped.subject_id.isEmpty { return "empty subject_id" }
            if unscoped.task_id != nil { return "unscoped task_id" }
        case .task(let task):
            if task.task_id.isEmpty || task.subject_id != task.task_id || task.run_id != nil {
                return "invalid task subject"
            }
        }
        if let conversation = item.conversation_id, conversation.isEmpty {
            return "empty conversation_id"
        }
        if item._type == .blocked, item.status == .open {
            return "retired attention type cannot be open"
        }
        if let created = item.created_at, created.timeIntervalSince1970 < -62_000_000_000 {
            return "zero created_at"
        }
        if let expires = item.expires_when, expires.timeIntervalSince1970 < -62_000_000_000 {
            return "zero expires_when"
        }
        if let decided = item.decided_at, decided.timeIntervalSince1970 < -62_000_000_000 {
            return "zero decided_at"
        }
        if let breach = conclusionBreach(item) { return breach }
        if let reference = item.pr_reference?.value1 {
            if item._type != .ready_for_final_review && item._type != .publish_blocked {
                return "pr_reference on an item that is neither ready_for_final_review nor publish_blocked"
            }
            if !validPRReferenceRepo(reference.repo) { return "invalid pr_reference repo" }
            if reference.number < 1 { return "non-positive pr_reference number" }
        } else if item._type == .ready_for_final_review {
            return "ready_for_final_review item lacks pr_reference"
        }
        if let readiness = item.readiness?.value1 {
            if item._type != .ready_for_final_review {
                return "readiness on a non-ready_for_final_review item"
            }
            if readiness.evaluation_set_digest.isEmpty {
                return "empty readiness evaluation_set_digest"
            }
        }
        if let detail = item.readiness_detail?.value1 {
            if let breach = readinessDetailBreach(detail, item: item) { return breach }
        }
        if let history = item.yield_history?.value1 {
            if item._type != .ready_for_final_review
                && item._type != .review_diminishing_returns
            {
                return "yield_history on an unsupported item type"
            }
            if history.rounds.isEmpty { return "empty review yield history" }
            var previousRound = 0
            for (index, round) in history.rounds.enumerated() {
                if round.round < 1 || round.round <= previousRound {
                    return "invalid review yield round order"
                }
                let counts = [
                    round.findings_ingested, round.new_findings, round.recurring_findings,
                    round.fixed, round.declined, round.deferred,
                ]
                if counts.contains(where: { $0 < 0 }) {
                    return "negative review yield count"
                }
                if round.new_findings + round.recurring_findings != round.findings_ingested
                    || round.fixed + round.declined + round.deferred > round.findings_ingested
                    || (round.round == 1 && round.recurring_findings != 0)
                {
                    return "inconsistent review yield totals"
                }
                if (round.outcome == .clean) != (round.findings_ingested == 0) {
                    return "review yield outcome disagrees with findings"
                }
                if let metrics = round.diff_metrics {
                    for stats in [metrics.cumulative, metrics.round] {
                        if stats.files_changed < 0 || stats.additions < 0 || stats.deletions < 0
                            || stats.base_sha.isEmpty || stats.head_sha.isEmpty
                        {
                            return "invalid review yield diff_metrics"
                        }
                    }
                    if metrics.cumulative.head_sha != metrics.round.head_sha {
                        return "review yield diff_metrics heads disagree"
                    }
                    if metrics.cumulative.base_sha == metrics.round.base_sha
                        && metrics.cumulative != metrics.round
                    {
                        return "review yield diff_metrics pairs disagree over one comparison"
                    }
                }
                if round.drift_verdict != nil, index == history.rounds.count - 1 {
                    return "review yield drift_verdict on the last round"
                }
                previousRound = round.round
            }
            if history.terminal_outcome != history.rounds.last?.outcome {
                return "review yield terminal outcome disagrees with final round"
            }
        }
        if item.item_version < 1 { return "non-positive item_version" }
        if let posture = item.posture?.value1 {
            if item._type != .system_health {
                return "posture on a non-system_health item"
            }
            if item.blocking_supersession != nil, posture != .blocking {
                return "blocking_supersession on an advisory system_health item"
            }
        } else if item._type == .system_health {
            return "system_health item lacks posture"
        }
        if let condition = item.blocking_supersession {
            if item._type != .system_health {
                return "blocking_supersession on a non-system_health item"
            }
            if condition.value1.repository_id < 1 {
                return "non-positive blocking_supersession repository_id"
            }
        }
        if let recovery = item.review_recovery_binding?.value1 {
            if item._type != .review_contradiction {
                return "review_recovery_binding on a non-review_contradiction item"
            }
            if recovery.run_id.isEmpty || recovery.invocation_id.isEmpty
                || recovery.base_sha.isEmpty || recovery.head_sha.isEmpty
                || recovery.failure_digest.isEmpty
            {
                return "empty review_recovery_binding field"
            }
            if recovery.round < 1 { return "non-positive review recovery round" }
            guard case .run(let subject) = item.subject,
                subject.subject_id == recovery.run_id,
                subject.run_id == recovery.run_id,
                item.pr_head_sha == recovery.head_sha
            else {
                return "review recovery binding disagrees with item subject or head"
            }
        } else if item._type == .review_contradiction {
            return "review_contradiction item lacks review_recovery_binding"
        }
        if let recovery = item.codex_reenrollment_recovery_binding?.value1 {
            if item._type != .system_health {
                return "codex_reenrollment_recovery_binding on a non-system_health item"
            }
            if recovery.auth_identity_id.isEmpty || recovery.auth_store_digest.isEmpty {
                return "empty codex_reenrollment_recovery_binding field"
            }
            if recovery.lease_fence < 1 {
                return "non-positive codex re-enrollment lease fence"
            }
            if !item.requested_decision.contains(.resolve_reenrollment) {
                return "codex re-enrollment binding lacks resolve_reenrollment"
            }
        } else if item.requested_decision.contains(.resolve_reenrollment) {
            return "resolve_reenrollment lacks codex re-enrollment binding"
        }
        if let loss = item.host_loss_binding?.value1 {
            if item._type != .system_health {
                return "host_loss_binding on a non-system_health item"
            }
            let launches = loss.launches.map(\.invocation_id)
            if loss.host_id.isEmpty || launches.isEmpty || launches.contains(where: \.isEmpty)
                || zip(launches, launches.dropFirst()).contains(where: { $0 >= $1 })
            {
                return "invalid host_loss_binding"
            }
            if !item.requested_decision.contains(.declare_host_lost) {
                return "host loss binding lacks declare_host_lost"
            }
        } else if item.requested_decision.contains(.declare_host_lost) {
            return "declare_host_lost lacks host loss binding"
        }
        if let recovery = item.review_configuration_recovery?.value1 {
            if item._type != .review_configuration {
                return "review_configuration_recovery on a non-review_configuration item"
            }
            if recovery.run_id.isEmpty || recovery.invocation_id.isEmpty
                || recovery.base_sha.isEmpty || recovery.head_sha.isEmpty
                || recovery.failure_digest.isEmpty || recovery.repo.isEmpty
                || recovery.superseded_profile_digest.isEmpty
            {
                return "empty review_configuration_recovery field"
            }
            if recovery.round < 1 { return "non-positive review configuration recovery round" }
            if recovery.repository_id < 1 {
                return "non-positive review configuration recovery repository_id"
            }
            guard case .run(let subject) = item.subject,
                subject.subject_id == recovery.run_id,
                subject.run_id == recovery.run_id,
                item.pr_head_sha == recovery.head_sha
            else {
                return "review configuration recovery disagrees with item subject or head"
            }
        } else if item._type == .review_configuration {
            return "review_configuration item lacks review_configuration_recovery"
        }
        if let binding = item.finding_adjudication?.value1 {
            if item._type != .finding_adjudication {
                return "finding_adjudication binding on a different item type"
            }
            if binding.run_id.isEmpty || binding.round < 1 || binding.adjudication_digest.isEmpty {
                return "invalid finding_adjudication binding coordinates"
            }
            guard case .run(let subject) = item.subject,
                subject.subject_id == binding.run_id,
                subject.run_id == binding.run_id
            else {
                return "finding_adjudication binding disagrees with item subject"
            }
            if binding.proposals.isEmpty { return "finding_adjudication has no proposals" }
            var findingIDs = Set<String>()
            var hasOfferedAlternative = false
            for proposal in binding.proposals {
                if proposal.finding_id.isEmpty
                    || proposal.rationale.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                {
                    return "finding_adjudication proposal has an empty required field"
                }
                if let location = proposal.finding_location?.value1 {
                    if location.path.isEmpty {
                        return "finding_adjudication proposal has an empty finding location path"
                    }
                    let wholeFile = location.start_line == 0 && location.end_line == 0
                    if !wholeFile
                        && (location.start_line < 1 || location.end_line < 1
                            || location.start_line > location.end_line)
                    {
                        return "finding_adjudication proposal has an invalid finding location range"
                    }
                }
                if !findingIDs.insert(proposal.finding_id).inserted {
                    return "finding_adjudication has duplicate finding ids"
                }
                if !validAdjudicationRoute(
                    goal: proposal.goal_relationship,
                    compatibility: proposal.compatibility?.value1,
                    route: proposal.route
                ) {
                    return "finding_adjudication proposal has incompatible axes and route"
                }
                switch proposal.producer {
                case .human:
                    if proposal.confidence != nil || !proposal.offered_alternatives.isEmpty
                        || !([.remediate, .decline, ._defer] as Set<Components.Schemas.AdjudicationRoute>).contains(
                            proposal.route)
                    {
                        return "invalid human finding adjudication"
                    }
                case .model:
                    if proposal.confidence == nil {
                        return "finding_adjudication model proposal lacks confidence"
                    }
                    if proposal.compatibility?.value1 == .allowed {
                        return "finding_adjudication model proposal mints allowed"
                    }
                case .engine:
                    if proposal.confidence != nil {
                        return "finding_adjudication engine proposal carries confidence"
                    }
                    if proposal.goal_relationship != .required
                        || proposal.compatibility?.value1 != .allowed
                        || proposal.route != .remediate
                    {
                        return "finding_adjudication engine proposal is not the deterministic fast path"
                    }
                case .engine_model:
                    if proposal.confidence == nil {
                        return "finding_adjudication mixed-origin proposal lacks confidence"
                    }
                    if proposal.goal_relationship != .required
                        || proposal.compatibility?.value1 != .allowed
                        || proposal.route != .remediate
                    {
                        return "finding_adjudication mixed-origin proposal is not allowed remediation"
                    }
                case .unknown:
                    return "finding_adjudication proposal has an unknown producer"
                }
                var alternativeRoutes = Set<Components.Schemas.AdjudicationRoute>()
                for alternative in proposal.offered_alternatives {
                    hasOfferedAlternative = true
                    if alternative.route == proposal.route {
                        return "finding_adjudication alternative repeats the recommended route"
                    }
                    if isBlank(alternative.consequence) {
                        return "finding_adjudication alternative has an empty consequence"
                    }
                    if !validAdjudicationRoute(
                        goal: proposal.goal_relationship,
                        compatibility: proposal.compatibility?.value1,
                        route: alternative.route
                    ) {
                        return "finding_adjudication alternative is incompatible with proposal axes"
                    }
                    if !alternativeRoutes.insert(alternative.route).inserted {
                        return "finding_adjudication has duplicate alternative routes"
                    }
                }
            }
            if item.requested_decision.contains(.choose_alternative_route)
                && !hasOfferedAlternative
            {
                return "finding_adjudication has no offered alternatives"
            }
        } else if item._type == .finding_adjudication {
            return "finding_adjudication item lacks its binding"
        }
        if let names = item.display_names?.value1,
            let breach = displayNamesBreach(names)
        {
            return breach
        }
        if let cost = item.billable_cost_so_far?.value1 {
            if item._type != .review_diminishing_returns {
                return "billable_cost_so_far on a different item type"
            }
            if cost.currency.range(of: #"^[A-Z]{3}$"#, options: .regularExpression) == nil
                || cost.amount.range(
                    of: #"^(0|[1-9][0-9]*)(\.[0-9]+)?$"#,
                    options: .regularExpression) == nil
                || cost.invocations < 1
            {
                return "invalid billable_cost_so_far"
            }
        }
        if let facts = item.review_diminishing?.value1 {
            if item._type != .review_diminishing_returns {
                return "review_diminishing facts on a different item type"
            }
            let drift = facts.drift_audit?.value1
            if (facts.cause == .drift_audit) != (drift != nil) {
                return "drift_audit facts must accompany exactly the drift_audit cause"
            }
            if let drift {
                if isBlank(drift.explanation) {
                    return "blank drift_audit explanation"
                }
                if (drift.verdict == .over_hardened) == drift.reversals.isEmpty {
                    return "drift_audit reversals must accompany exactly the over_hardened verdict"
                }
                let ids = drift.reversals.map(\.finding_id)
                if zip(ids, ids.dropFirst()).contains(where: { $0 >= $1 })
                    || drift.reversals.contains(where: {
                        $0.finding_id.isEmpty || isBlank($0.undo) || isBlank($0.rationale)
                    })
                {
                    return "invalid drift_audit reversals"
                }
                if drift.simplification_on_continue && drift.verdict != .over_hardened {
                    return "simplification_on_continue without the over_hardened verdict"
                }
            }
        }
        if let guide = item.review_guide?.value1,
            let breach = reviewGuideBreach(guide, on: item)
        {
            return breach
        }
        if let notice = item.review_guide_notice?.value1,
            let breach = reviewGuideNoticeBreach(notice, on: item)
        {
            return breach
        }
        if let failure = item.execution_failure?.value1 {
            if item._type != .execution_failure {
                return "execution_failure facts on a different item type"
            }
            if failure.invocation_id.isEmpty {
                return "empty execution_failure invocation_id"
            }
            if (failure.outcome == .failed) != (failure.cause != nil) {
                return "execution_failure cause disagrees with outcome"
            }
            if let breach = failureDiagnosisBreach(failure) {
                return breach
            }
            guard case .run(let subject) = item.subject, subject.run_id != nil else {
                return "execution_failure facts on a non-run subject"
            }
            let offers = failure.offered_manifests ?? []
            if offers.map(\.name) != offers.map(\.name).sorted()
                || Set(offers.map(\.name)).count != offers.count
                || Set(offers.map(\.digest)).count != offers.count
                || offers.contains(where: {
                    $0.name.isEmpty
                        || $0.digest
                            != capabilityManifestDigest(
                                name: $0.name, egressProfile: $0.egress_profile.rawValue)
                })
            {
                return "invalid execution_failure capability manifests"
            }
            if item.requested_decision.contains(.retry_with_capabilities) != !offers.isEmpty {
                return "retry_with_capabilities does not match offered manifests"
            }
        }
        let alternates = item.alternate_agents
        if item.requested_decision.contains(.retry_with_alternate_agent) != (alternates != nil) {
            return "retry_with_alternate_agent does not match alternate_agents"
        }
        if let alternates {
            guard [.execution_failure, .review_dispute, .review_configuration].contains(item._type) else {
                return "alternate_agents on a different item type"
            }
            guard case .run(let subject) = item.subject, subject.run_id != nil else {
                return "alternate_agents on a non-run subject"
            }
            let enrollments = alternates.map(\.enrollment)
            if enrollments.isEmpty || enrollments != enrollments.sorted() || Set(enrollments).count != enrollments.count
                || alternates.contains(where: {
                    !validLaunchOptionValue($0.enrollment) || $0.pool.isEmpty || $0.model.isEmpty
                })
            {
                return "invalid alternate_agents"
            }
        }
        if let elapsed = item.elapsed_deadlines {
            guard item._type == .ready_for_final_review else {
                return "elapsed_deadlines on a different item type"
            }
            let kinds = elapsed.map(\.kind)
            if kinds.isEmpty || Set(kinds).count != kinds.count
                || elapsed.contains(where: {
                    ![.pr_checks_deadline, .review_wait_threshold].contains($0.kind)
                        || $0.deadline_seconds <= 0
                        || $0.elapsed_at < $0.armed_at.addingTimeInterval(TimeInterval($0.deadline_seconds))
                })
            {
                return "invalid elapsed_deadlines"
            }
        }
        if let check = item.required_check?.value1 {
            guard item._type == .ready_for_final_review else {
                return "required_check on a different item type"
            }
            let failed = check.state == .failed
            let jobs = check.failed_jobs
            if check.state == .unknown || check.failure_class?.value1 == .unknown
                || failed != (check.failure_class != nil) || failed != (jobs != nil)
                || check.head_sha != item.pr_head_sha || !(0...2).contains(check.reruns)
                || jobs.map({ $0.isEmpty || $0.count > 10 }) == true
                || jobs?.contains(where: { $0.isEmpty || $0.utf8.count > 200 }) == true
            {
                return "invalid required_check"
            }
        }
        if let block = item.publish_block?.value1 {
            if item._type != .publish_blocked {
                return "publish_block facts on a different item type"
            }
            if (block.hold_reason == nil) == (block.trust_rule == nil) {
                return "publish_block does not have exactly one variant"
            }
        }
        if let stats = item.diff_stats?.value1 {
            if item._type != .ready_for_final_review {
                return "diff_stats on a different item type"
            }
            if stats.files_changed < 0 || stats.additions < 0 || stats.deletions < 0
                || stats.base_sha.isEmpty || stats.head_sha.isEmpty
            {
                return "invalid diff_stats"
            }
            if stats.head_sha != item.pr_head_sha {
                return "diff_stats head disagrees with item head"
            }
        }
        if let wait = item.blocked_on?.value1 {
            if item._type != .blocked {
                return "blocked_on facts on a different item type"
            }
            if wait.since == daemonZeroInstant {
                return "blocked_on has an unset since"
            }
            switch wait.kind {
            case .spec_approval:
                if wait.item_id?.isEmpty != false || wait.pr_reference != nil {
                    return "blocked_on reference disagrees with its kind"
                }
            case .pr_checks, .external_review:
                guard wait.item_id == nil, let reference = wait.pr_reference?.value1 else {
                    return "blocked_on reference disagrees with its kind"
                }
                let parts = reference.repo.split(separator: "/", omittingEmptySubsequences: false)
                if parts.count != 2
                    || parts.contains(where: { $0.isEmpty || $0 == "." || $0 == ".." })
                    || reference.number < 1
                {
                    return "invalid blocked_on pull request reference"
                }
            case .unknown:
                return "blocked_on has an unknown kind"
            }
            if let created = item.created_at, wait.since > created {
                return "blocked_on starts after item creation"
            }
        }
        if let diagnostic = item.health_diagnostic?.value1 {
            if item._type != .system_health {
                return "health_diagnostic on a different item type"
            }
            if diagnostic.code.range(
                of: #"^[a-z0-9][a-z0-9_.-]*$"#, options: .regularExpression) == nil
            {
                return "invalid health_diagnostic code"
            }
        }
        if let dispute = item.review_dispute?.value1 {
            if item._type != .review_dispute {
                return "review_dispute binding on a different item type"
            }
            if dispute.run_id.isEmpty || dispute.round < 1 || dispute.finding_ids.isEmpty
                || dispute.completion_evidence.isEmpty
                || dispute.finding_ids.contains(where: \.isEmpty)
                || Set(dispute.finding_ids).count != dispute.finding_ids.count
            {
                return "invalid review_dispute binding"
            }
            if let findings = dispute.findings {
                if Set(findings.map(\.finding_id)).count != findings.count {
                    return "duplicate disputed finding"
                }
                for finding in findings {
                    if !dispute.finding_ids.contains(finding.finding_id) || finding.message.isEmpty
                        || finding.offered_routes.isEmpty
                        || Set(finding.offered_routes).count != finding.offered_routes.count
                        || !finding.offered_routes.allSatisfy({ [.remediate, .decline, ._defer].contains($0) })
                    {
                        return "invalid disputed finding"
                    }
                    if let location = finding.location?.value1,
                        location.path.isEmpty
                            || (location.start_line != 0 || location.end_line != 0)
                                && (location.start_line < 1 || location.end_line < location.start_line)
                    {
                        return "invalid disputed finding location"
                    }
                    if let external = finding.external,
                        external.reviewer_login.isEmpty || external.thread_id.isEmpty
                    {
                        return "invalid disputed finding attribution"
                    }
                    if let adjudication = finding.adjudication,
                        adjudication.rationale.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                    {
                        return "invalid disputed finding adjudication"
                    }
                    if let settled = finding.settled_route?.value1, ![.remediate, .decline, ._defer].contains(settled) {
                        return "invalid disputed finding settled route"
                    }
                }
                if !findings.isEmpty && findings.allSatisfy({ $0.settled_route != nil }) {
                    return "review_dispute binding has no finding to answer"
                }
            }
            guard case .run(let subject) = item.subject,
                subject.subject_id == dispute.run_id,
                subject.run_id == dispute.run_id
            else {
                return "review_dispute binding disagrees with item subject"
            }
        }
        if item._type == .review_dispute && item.requested_decision.contains(.adjudicate_findings) {
            guard let binding = item.review_dispute?.value1, let findings = binding.findings,
                !findings.isEmpty, item.id == "production-review-\(binding.run_id)-\(binding.round)"
            else { return "adjudicate_findings requires a routed dispute with findings" }
        }
        if let revision = item.spec_revision?.value1 {
            if item._type != .spec_approval {
                return "spec_revision facts on a different item type"
            }
            if revision.iteration < 2 || revision.prior_item_id.isEmpty
                || revision.prior_item_id == item.id
                || revision.prior_spec_artifact_id.isEmpty || revision.prior_spec_digest.isEmpty
                || revision.prior_comments.isEmpty || revision.prior_comments.count > 64
                || revision.claimed_addressals.count > 64 || revision.addressals_digest.isEmpty
                || revision.diff.lines_added < 0 || revision.diff.lines_removed < 0
                || isBlank(revision.diff.unified)
                || revision.diff.unified.lengthOfBytes(using: .utf8) > 65_536
            {
                return "invalid spec_revision facts"
            }
            var commentIDs = Set<String>()
            var artifactIDs = Set<String>()
            var previousIteration = 0
            for comment in revision.prior_comments {
                if isBlank(comment.comment_id) || comment.artifact_id.isEmpty
                    || comment.artifact_id != "spec-feedback-\(comment.comment_id)"
                    || comment.digest.isEmpty || comment.raised_on_item_id.isEmpty
                    || comment.iteration < 1 || comment.iteration >= revision.iteration
                    || comment.iteration <= previousIteration
                    || isBlank(comment.body)
                    || comment.body.lengthOfBytes(using: .utf8) > 8192
                    || sha256Digest(of: comment.body) != comment.digest
                    || !commentIDs.insert(comment.comment_id).inserted
                    || !artifactIDs.insert(comment.artifact_id).inserted
                {
                    return "invalid spec_revision comment"
                }
                previousIteration = comment.iteration
            }
            if revision.prior_comments.last?.raised_on_item_id != revision.prior_item_id {
                return "spec_revision prior item mismatch"
            }
            var addressed = Set<String>()
            for addressal in revision.claimed_addressals {
                if isBlank(addressal.comment_id) || isBlank(addressal.response)
                    || addressal.response.lengthOfBytes(using: .utf8) > 8192
                    || !commentIDs.contains(addressal.comment_id)
                    || !addressed.insert(addressal.comment_id).inserted
                {
                    return "invalid spec_revision addressal"
                }
            }
            if addressalsDigest(revision.claimed_addressals) != revision.addressals_digest {
                return "spec_revision addressals digest mismatch"
            }
            let claims = item.agent_claims.filter { $0.label == "Addressals" }
            if claims.count != 1 || claims[0].digest != revision.addressals_digest {
                return "spec_revision Addressals claim mismatch"
            }
        }
        if item.decision_surface.epoch < 1 {
            return "non-positive decision_surface epoch"
        }
        if item.decision_surface.digest.isEmpty {
            return "empty decision_surface digest"
        }
        if let recommendation = item.recommendation?.value1 {
            if !item.requested_decision.contains(recommendation.action) {
                return "recommendation action is not offered"
            }
            if recommendation.reason.isEmpty {
                return "empty recommendation reason"
            }
            let variants = [
                recommendation.provenance.daemon_policy != nil,
                recommendation.provenance.agent_judgment != nil,
                recommendation.provenance.project_policy != nil,
            ].filter { $0 }.count
            if variants != 1 {
                return "recommendation provenance does not have exactly one variant"
            }
            switch recommendation.source {
            case .daemon_policy:
                guard let provenance = recommendation.provenance.daemon_policy?.value1 else {
                    return "recommendation source and provenance disagree"
                }
                if provenance.rule_digest.isEmpty || provenance.input_digest.isEmpty {
                    return "empty daemon-policy recommendation digest"
                }
            case .agent_judgment:
                guard let provenance = recommendation.provenance.agent_judgment?.value1 else {
                    return "recommendation source and provenance disagree"
                }
                if provenance.invocation_id.isEmpty || provenance.artifact_digest.isEmpty {
                    return "empty agent-judgment recommendation field"
                }
                if !item.artifact_digests.contains(provenance.artifact_digest) {
                    return "recommendation artifact is not bound to the item"
                }
            case .project_policy:
                guard let provenance = recommendation.provenance.project_policy?.value1 else {
                    return "recommendation source and provenance disagree"
                }
                if provenance.policy_key.isEmpty || provenance.resolved_policy_digest.isEmpty
                    || provenance.application_digest.isEmpty
                {
                    return "empty project-policy recommendation field"
                }
            case .unknown:
                return "recommendation has an unknown source"
            }
        }
        if let breach = timingBreach(item.timing) { return breach }
        var evidenceIDs = Set<String>()
        for artifact in item.evidence_snapshot {
            if artifact.id.isEmpty { return "empty evidence artifact id" }
            if artifact.digest.isEmpty { return "empty evidence digest" }
            switch artifact.provenance {
            case .head_bound(let bound):
                if bound.producer_invocation_id.isEmpty {
                    return "empty producer_invocation_id"
                }
                if bound.source_head_sha.isEmpty { return "empty source_head_sha" }
                if bound.verification_recipe_digest.isEmpty { return "empty recipe digest" }
                if !item.pr_head_sha.isEmpty, bound.source_head_sha != item.pr_head_sha {
                    return "head-bound evidence names a different head than the item"
                }
            case .head_independent(let free):
                if free.producer_invocation_id.isEmpty {
                    return "empty producer_invocation_id"
                }
                if free.verification_recipe_digest.isEmpty { return "empty recipe digest" }
            }
            if artifact.metadata.source != .run {
                return "evidence artifact \(artifact.id) metadata source is not run"
            }
            if artifact.metadata.size_bytes < 0 {
                return "negative evidence metadata size_bytes"
            }
            if !evidenceIDs.insert(artifact.id).inserted {
                return "duplicate evidence artifact id"
            }
        }
        var claimDigests: [String: String] = [:]
        for claim in item.agent_claims {
            if claim.label.isEmpty { return "empty claim label" }
            if claim.artifact_id.isEmpty { return "empty claim artifact_id" }
            if claim.digest.isEmpty { return "empty claim digest" }
            if claim.metadata.source != .claim {
                return "claim \(claim.label) metadata source is not claim"
            }
            if claim.metadata.size_bytes < 0 {
                return "negative claim metadata size_bytes"
            }
            switch claim.provenance {
            case .head_bound(let bound):
                if bound.producer_invocation_id.isEmpty {
                    return "empty producer_invocation_id"
                }
                if bound.source_head_sha.isEmpty { return "empty source_head_sha" }
                if bound.verification_recipe_digest?.value != nil {
                    return "claim recipe digest must be null"
                }
            case .head_independent(let free):
                if free.producer_invocation_id.isEmpty {
                    return "empty producer_invocation_id"
                }
                if free.verification_recipe_digest?.value != nil {
                    return "claim recipe digest must be null"
                }
            }
            if let text = claim.text {
                let sensitivity: Components.Schemas.SensitivityClass
                switch claim.provenance {
                case .head_bound(let bound): sensitivity = bound.sensitivity_class
                case .head_independent(let free): sensitivity = free.sensitivity_class
                }
                if sensitivity == .high_sensitivity {
                    return "high-sensitivity claim carries inline text"
                }
                if text.content.isEmpty { return "empty claim text content" }
                if text.content.utf8.count > 65536 {
                    return "claim text exceeds the inline size cap"
                }
                if sha256Digest(of: text.content) != claim.digest {
                    return "claim digest does not match its text content"
                }
                if text.media_type.rawValue != claim.metadata.media_type.rawValue {
                    return "claim text media_type disagrees with metadata media_type"
                }
                if claim.metadata.size_bytes != Int64(text.content.utf8.count) {
                    return "claim size_bytes disagrees with its text content length"
                }
            }
            if evidenceIDs.contains(claim.artifact_id) {
                return "claim reuses an evidence artifact id"
            }
            if let existing = claimDigests[claim.artifact_id], existing != claim.digest {
                return "one claim artifact id maps to two digests"
            }
            claimDigests[claim.artifact_id] = claim.digest
        }
        let bindingDigests = item.finding_adjudication.map { [$0.value1.adjudication_digest] } ?? []
        let union = Array(
            Set(item.evidence_snapshot.map(\.digest) + item.agent_claims.map(\.digest) + bindingDigests)
        ).sorted()
        if item.artifact_digests != union {
            return "artifact_digests is not the canonical union of rendered digests"
        }
        return nil
    }

    private static func conclusionBreach(_ item: Components.Schemas.AttentionItem) -> String? {
        guard let conclusion = item.conclusion?.value1 else { return nil }
        if item.status == .open { return "conclusion on an open item" }
        let admitted: [Components.Schemas.ItemStatus] =
            switch conclusion.cause {
            case .decision: [.resolved, .dismissed, .superseded]
            case .expired: [.expired]
            case .superseded: [.superseded]
            case .resolved_by_daemon: [.resolved]
            case .unknown: []
            }
        if !admitted.contains(item.status) { return "conclusion cause does not admit the item's status" }
        if conclusion.successor_item_id == item.id || conclusion.successor_item_id?.isEmpty == true {
            return "invalid conclusion successor_item_id"
        }
        if let decision = conclusion.decision?.value1 {
            guard conclusion.cause == .decision, conclusion.reason.isEmpty else {
                return "decision on a non-decision conclusion, or a decision with a reason"
            }
            if decision.command_id.isEmpty || decision.device_id.isEmpty || decision.device_display_name.isEmpty {
                return "empty conclusion decision identity"
            }
            if let routes = decision.finding_routes {
                if decision.action != .adjudicate_findings && decision.action != .choose_alternative_route {
                    return "finding_routes on an action that carries none"
                }
                let ids = routes.map(\.finding_id)
                if ids.isEmpty || ids.contains(where: \.isEmpty) || ids != ids.sorted() || Set(ids).count != ids.count {
                    return "conclusion finding_routes not strictly sorted by finding"
                }
            }
            if item.decided_at.map(wireDate) != wireDate(conclusion.concluded_at) {
                return "decision conclusion and decided_at disagree"
            }
            return nil
        }
        if conclusion.cause == .decision { return "decision conclusion without a decision" }
        if isBlank(conclusion.reason) { return "daemon conclusion without a reason" }
        if item.decided_at != nil { return "daemon conclusion with decided_at" }
        return nil
    }

    private static func reviewGuideBreach(
        _ guide: Components.Schemas.ReviewGuide,
        on item: Components.Schemas.AttentionItem
    ) -> String? {
        if item._type != .ready_for_final_review {
            return "review_guide on a different item type"
        }
        if guide.head_sha.isEmpty || guide.head_sha != item.pr_head_sha {
            return "review_guide head_sha differs from pr_head_sha"
        }
        let named = item.agent_claims.filter { $0.digest == guide.claim_digest }
        let labeled = item.agent_claims.filter { $0.label == "freeside.review-guide" }
        guard named.count == 1, labeled.count == 1, let claim = named.first,
            claim.label == "freeside.review-guide"
        else {
            return "review_guide claim_digest must name the one freeside.review-guide claim"
        }
        if claim.metadata.media_type != .application_sol_json || claim.text != nil {
            return "review_guide claim must be application/json without inline text"
        }
        guard case .head_bound(let bound) = claim.provenance,
            bound.source_head_sha == guide.head_sha
        else {
            return "review_guide claim must be head-bound to the guide's head"
        }
        if bound.sensitivity_class == .high_sensitivity {
            return "review_guide claim is high-sensitivity"
        }
        func emptyOrOver(_ value: String, _ limit: Int) -> Bool {
            value.isEmpty || value.unicodeScalars.count > limit
        }
        if guide.stops.isEmpty || guide.stops.count > 12 {
            return "review_guide must carry 1 to 12 stops"
        }
        if guide.questions.count > 8 || guide.questions.contains(where: { emptyOrOver($0, 500) }) {
            return "invalid review_guide questions"
        }
        if let notes = guide.notes, emptyOrOver(notes, 2000) {
            return "invalid review_guide notes"
        }
        for stop in guide.stops {
            if emptyOrOver(stop.title, 120) || emptyOrOver(stop.summary, 2000) {
                return "invalid review_guide stop title or summary"
            }
            if stop.excerpts.count > 4 {
                return "review_guide stop carries more than 4 excerpts"
            }
            for excerpt in stop.excerpts {
                if emptyOrOver(excerpt.path, 1024) || excerpt.path.hasPrefix("/")
                    || excerpt.path.contains("\\")
                    || excerpt.path.unicodeScalars.contains(where: { $0.value < 0x20 || $0.value == 0x7f })
                    || excerpt.path.split(separator: "/", omittingEmptySubsequences: false)
                        .contains(where: { $0.isEmpty || $0 == "." || $0 == ".." })
                {
                    return "review_guide excerpt path is not a canonical repository path"
                }
                if excerpt.start_line < 1 || excerpt.start_line > excerpt.end_line
                    || excerpt.end_line - excerpt.start_line + 1 > 80
                {
                    return "invalid review_guide excerpt line range"
                }
                if emptyOrOver(excerpt.caption, 300) {
                    return "invalid review_guide excerpt caption"
                }
                if (excerpt.text == nil) == (excerpt.unresolved_reason == nil) {
                    return "review_guide excerpt must carry exactly one of text and unresolved_reason"
                }
                if let text = excerpt.text, text.utf8.count > 8192 {
                    return "review_guide excerpt text exceeds 8 KiB"
                }
            }
        }
        return nil
    }

    private static func reviewGuideNoticeBreach(
        _ notice: Components.Schemas.ReviewGuideNotice,
        on item: Components.Schemas.AttentionItem
    ) -> String? {
        if item._type != .ready_for_final_review {
            return "review_guide_notice on a different item type"
        }
        let omitted = notice.omission != nil
        if omitted == !notice.trims.isEmpty {
            return "review_guide_notice must carry exactly one of omission and trims"
        }
        if notice.omission?.value1 == .unknown {
            return "review_guide_notice with an unknown omission"
        }
        if omitted == (item.review_guide != nil) {
            return omitted
                ? "review_guide_notice omission beside a review_guide"
                : "review_guide_notice trims beside no review_guide"
        }
        guard let guide = item.review_guide?.value1 else { return nil }
        for trim in notice.trims {
            let wants: (stop: Bool, excerpt: Bool, question: Bool)
            switch trim.cap {
            case .stops, .questions, .notes: wants = (false, false, false)
            case .stop_excerpts, .title, .summary: wants = (true, false, false)
            case .excerpt_lines, .caption: wants = (true, true, false)
            case .question: wants = (false, false, true)
            case .unknown: return "review_guide_notice trim with an unknown cap"
            }
            if (trim.stop != nil) != wants.stop || (trim.excerpt != nil) != wants.excerpt
                || (trim.question != nil) != wants.question
            {
                return "review_guide_notice trim indexes do not match its cap"
            }
            if trim.limit < 1 || trim.found <= trim.limit {
                return "review_guide_notice trim must find more than a positive limit"
            }
            if let question = trim.question, !guide.questions.indices.contains(question) {
                return "review_guide_notice trim names a question the guide lacks"
            }
            if let stop = trim.stop {
                guard guide.stops.indices.contains(stop) else {
                    return "review_guide_notice trim names a stop the guide lacks"
                }
                if let excerpt = trim.excerpt, !guide.stops[stop].excerpts.indices.contains(excerpt) {
                    return "review_guide_notice trim names an excerpt the stop lacks"
                }
            }
        }
        return nil
    }

    private static func isBlank(_ value: String) -> Bool {
        value.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    private static func validPRReferenceRepo(_ repo: String) -> Bool {
        let parts = repo.split(separator: "/", omittingEmptySubsequences: false)
        return parts.count == 2 && !parts.contains(where: { $0.isEmpty || $0 == "." || $0 == ".." })
    }

    static func itemPolicyBreach(
        _ item: Components.Schemas.AttentionItem
    ) -> String? {
        guard let allowed = AttentionFixtures.phase1ActionSets[item._type] else {
            return "unknown attention type \(item._type.rawValue)"
        }
        if item.requested_decision.isEmpty {
            if item._type == .blocked { return nil }
            return "no offered actions"
        }
        if let stray = item.requested_decision.first(where: { !allowed.contains($0) }) {
            return "action \(stray.rawValue) is not allowed for \(item._type.rawValue)"
        }
        if item.requested_decision.contains(.open_pr), item.pr_reference?.value1 == nil {
            return "action open_pr is not allowed for \(item._type.rawValue) without a pr_reference"
        }
        return nil
    }

    static func carriesUnknownMember(_ value: Any) -> Bool {
        if let member = value as? any UnknownTolerantEnum {
            return member.rawValue == "unknown"
        }
        return Mirror(reflecting: value).children.contains { carriesUnknownMember($0.value) }
    }

    static func validate(_ command: Components.Schemas.ClientCommand) throws {
        try validateStructure(command)
        try validateActionInput(command)
    }

    struct RoutingPolicyShapeError: Error { let reason: String }

    static func validLineSelection(_ selection: Components.Schemas.TaskLineSelection) -> Bool {
        [selection.enrollment_id, selection.model_id, selection.effort].allSatisfy(validLaunchOptionValue)
    }

    static func validAlternateAgentChoice(_ choice: Components.Schemas.AlternateAgentChoice) -> Bool {
        validLaunchOptionValue(choice.enrollment_id)
            && [choice.model_id, choice.effort].allSatisfy { $0.map(validLaunchOptionValue) ?? true }
    }

    static func validLaunchOptionValue(_ value: String) -> Bool {
        !value.isEmpty && value.utf8.count <= 256 && !value.hasPrefix("-")
            && !value.unicodeScalars.contains { $0.properties.isWhitespace || !Self.isGraphic($0) }
    }

    private static func isGraphic(_ scalar: Unicode.Scalar) -> Bool {
        switch scalar.properties.generalCategory {
        case .uppercaseLetter, .lowercaseLetter, .titlecaseLetter, .modifierLetter, .otherLetter,
            .nonspacingMark, .spacingMark, .enclosingMark,
            .decimalNumber, .letterNumber, .otherNumber,
            .connectorPunctuation, .dashPunctuation, .openPunctuation, .closePunctuation,
            .initialPunctuation, .finalPunctuation, .otherPunctuation,
            .mathSymbol, .currencySymbol, .modifierSymbol, .otherSymbol, .spaceSeparator:
            return true
        default:
            return false
        }
    }

    static func validAgentName(_ name: String) -> Bool {
        name.utf8.count <= 246
            && name.wholeMatch(of: /[a-z0-9]([a-z0-9_-]*[a-z0-9])?/) != nil
    }

    static func canonicalRoutingPolicyRoles(
        _ roles: [Components.Schemas.RoutingPolicyRoleInput]
    ) throws -> [Components.Schemas.RoutingPolicyRole] {
        guard !roles.isEmpty else { throw RoutingPolicyShapeError(reason: "routing policy names no role") }
        guard Set(roles.map(\.role)).count == roles.count else {
            throw RoutingPolicyShapeError(reason: "routing policy names a role twice")
        }
        for role in roles {
            guard !role.enrollments.isEmpty else {
                throw RoutingPolicyShapeError(reason: "routing policy role \(role.role.rawValue) orders no enrollment")
            }
            guard role.enrollments.allSatisfy(validLaunchOptionValue) else {
                throw RoutingPolicyShapeError(
                    reason: "routing policy role \(role.role.rawValue) names an invalid enrollment")
            }
            guard Set(role.enrollments).count == role.enrollments.count else {
                throw RoutingPolicyShapeError(
                    reason: "routing policy role \(role.role.rawValue) repeats an enrollment")
            }
        }
        return Components.Schemas.TaskLineRole.allCases.compactMap { name in
            roles.first { $0.role == name }.map { .init(role: $0.role, enrollments: $0.enrollments, agents: nil) }
        }
    }

    static func workflowPolicyChangeFault(_ payload: Components.Schemas.SetWorkflowPolicyPayload) -> String? {
        guard payload.scope != .unknown else { return "unknown workflow policy scope" }
        guard (payload.scope == .project) == (payload.project_id != nil), payload.project_id != "" else {
            return "workflow policy scope and project_id disagree"
        }
        guard payload.key != .unknown else { return "unknown workflow policy key" }
        guard let value = payload.value else { return nil }
        return payload.key.accepts(value) ? nil : "invalid workflow policy value"
    }

    static func validateStructure(_ command: Components.Schemas.ClientCommand) throws {
        func malformed(_ reason: String) -> MockServer.MalformedCommandError {
            MockServer.MalformedCommandError(commandID: command.command_id, reason: reason)
        }
        guard !command.command_id.isEmpty else { throw malformed("empty command_id") }
        guard !command.device_id.isEmpty else { throw malformed("empty device_id") }
        switch command.payload {
        case .decision(let payload):
            guard !payload.item_id.isEmpty else { throw malformed("empty item_id") }
            guard payload.item_version >= 1 else {
                throw malformed("non-positive item_version")
            }
            guard let expected = command.expected_entity_version, expected >= 1 else {
                throw malformed("non-positive expected_entity_version")
            }
            guard !payload.artifact_digests.contains("") else {
                throw malformed("empty artifact digest")
            }
            if let attachments = payload.attachments {
                guard !attachments.contains("") else {
                    throw malformed("empty attachment digest")
                }
                guard Set(attachments).count == attachments.count else {
                    throw malformed("duplicate attachment digest")
                }
            }
        case .stop_task(let payload):
            guard !payload.task_id.isEmpty, !payload.project_id.isEmpty, !payload.expected_sync_epoch.isEmpty,
                let expected = command.expected_entity_version, expected >= 1, command.expected_bindings == nil
            else { throw malformed("invalid stop_task binding") }
        case .complete_task(let payload):
            guard !payload.task_id.isEmpty, !payload.project_id.isEmpty, !payload.expected_sync_epoch.isEmpty,
                let expected = command.expected_entity_version, expected >= 1, command.expected_bindings == nil
            else { throw malformed("invalid complete_task binding") }
        case .delete_task(let payload):
            guard !payload.task_id.isEmpty, !payload.project_id.isEmpty, !payload.expected_sync_epoch.isEmpty,
                let expected = command.expected_entity_version, expected >= 1, command.expected_bindings == nil
            else { throw malformed("invalid delete_task binding") }
        case .submit_task(let payload):
            guard !payload.project_id.isEmpty else { throw malformed("empty project_id") }
            guard !payload.source.isEmpty else { throw malformed("empty source") }
            guard command.expected_entity_version == nil, command.expected_bindings == nil else {
                throw malformed("submit_task must not carry expected_entity_version or expected_bindings")
            }
            if let name = payload.name {
                let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
                guard !trimmed.isEmpty else { throw malformed("blank name") }
                guard !trimmed.unicodeScalars.contains(where: { $0 == "\r" || $0 == "\n" }) else {
                    throw malformed("multiline name")
                }
                guard trimmed.unicodeScalars.count <= 60 else { throw malformed("name exceeds 60 characters") }
            }
        case .refresh_usage, .set_pool_limit, .reassign_collector, .change_task_line, .set_routing_policy,
            .move_parked_task,
            .set_workflow_policy, .send_writer_message, .control_automation:
            guard command.expected_entity_version == nil, command.expected_bindings == nil else {
                throw malformed("operator command must not carry expected_entity_version or expected_bindings")
            }
            switch command.payload {
            case .refresh_usage(let payload):
                guard !payload.pool.isEmpty else { throw malformed("empty pool") }
            case .set_pool_limit(let payload):
                guard !payload.pool.isEmpty,
                    payload.max_parallel_executions != nil || payload.max_calls_per_site != nil,
                    payload.max_parallel_executions.map(LaunchLimit.valid) ?? true,
                    (payload.max_calls_per_site ?? 1) > 0
                else { throw malformed("Supply a pool and at least one valid limit.") }
            case .reassign_collector(let payload):
                guard !payload.pool.isEmpty, !payload.enrollment_id.isEmpty else {
                    throw malformed("empty pool or enrollment")
                }
            case .change_task_line(let payload):
                guard !payload.task_id.isEmpty, payload.selection.map({ validLineSelection($0.value1) }) ?? true else {
                    throw malformed("empty task or malformed selection")
                }
            case .set_routing_policy(let payload):
                guard (payload.expected_revision ?? 1) >= 1 else { throw malformed("non-positive expected_revision") }
                guard payload.drain_first_account.map({ !$0.isEmpty }) ?? true else {
                    throw malformed("empty drain_first_account")
                }
            case .move_parked_task(let payload):
                guard !payload.task_id.isEmpty, validAlternateAgentChoice(payload.choice) else {
                    throw malformed("empty task or invalid choice")
                }
            case .control_automation(let payload):
                guard !payload.sync_epoch.isEmpty, !payload.project_id.isEmpty, payload.repository_id > 0,
                    payload.generation > 0, payload.control_revision > 0
                else { throw malformed("invalid automation binding") }
            case .set_workflow_policy(let payload):
                guard (payload.expected_revision ?? 1) >= 1 else { throw malformed("non-positive expected_revision") }
                if let reason = workflowPolicyChangeFault(payload) { throw malformed(reason) }
            case .send_writer_message(let payload):
                guard !payload.run_id.isEmpty, !payload.invocation_id.isEmpty else {
                    throw malformed("empty run or invocation")
                }
            case .decision, .stop_task, .complete_task, .delete_task, .submit_task:
                break
            }
        }
    }

    static func validateActionInput(_ command: Components.Schemas.ClientCommand) throws {
        func malformed(_ reason: String) -> MockServer.MalformedCommandError {
            MockServer.MalformedCommandError(commandID: command.command_id, reason: reason)
        }
        guard case .decision(let payload) = command.payload else { return }
        if payload.action != .adjudicate_findings && payload.finding_routes != nil {
            throw malformed("finding_routes on unrelated action")
        }
        if payload.action != .retry_with_alternate_agent && payload.alternate_agent_choice != nil {
            throw malformed("alternate_agent_choice on unrelated action")
        }
        if payload.question_answers != nil && payload.action != .answer_and_retry
            && payload.action != .answer_without_retry
        {
            throw malformed("question_answers on unrelated action")
        }
        switch payload.action {
        case .adjudicate_findings:
            guard let choices = payload.finding_routes, !choices.isEmpty,
                choices.allSatisfy({ !$0.finding_id.isEmpty }), Set(choices.map(\.finding_id)).count == choices.count,
                command.command_id.lengthOfBytes(using: .utf8) <= 256,
                payload.alternative_choices == nil, (payload.message ?? "").isEmpty,
                (payload.attachments ?? []).isEmpty, payload.task_proposal_revision == nil,
                payload.effect_proposal_revision == nil, payload.snooze_until == nil,
                payload.capability_manifest_digest == nil
            else { throw malformed("invalid finding_routes") }
            let reasonsSendable = choices.allSatisfy { choice in
                (choice.reason ?? "").isEmpty
                    || Components.Schemas.FindingRouteChoice.sendableReason(choice.reason ?? "") != nil
            }
            guard reasonsSendable else {
                throw MockServer.InvalidFindingAdjudicationDecisionError(
                    reason: "finding route reason is missing, not allowed, or invalid")
            }
        case .retry_with_capabilities:
            guard let digest = payload.capability_manifest_digest?.value1,
                !digest.isEmpty,
                (payload.message ?? "").isEmpty,
                (payload.attachments ?? []).isEmpty,
                payload.task_proposal_revision == nil,
                payload.effect_proposal_revision == nil,
                payload.snooze_until == nil,
                payload.alternative_choices == nil
            else { throw malformed("invalid capability manifest selection") }
        case .retry_with_alternate_agent:
            guard let choice = payload.alternate_agent_choice?.value1, validAlternateAgentChoice(choice),
                (payload.message ?? "").isEmpty,
                (payload.attachments ?? []).isEmpty,
                payload.capability_manifest_digest == nil,
                payload.task_proposal_revision == nil,
                payload.effect_proposal_revision == nil,
                payload.snooze_until == nil,
                payload.alternative_choices == nil
            else { throw malformed("invalid alternate agent selection") }
        case .discuss:
            guard let message = payload.message,
                !message.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
                payload.capability_manifest_digest == nil,
                payload.task_proposal_revision == nil,
                payload.effect_proposal_revision == nil,
                payload.snooze_until == nil,
                payload.alternative_choices == nil
            else { throw malformed("invalid discuss message") }
        case .request_changes:
            guard let message = payload.message,
                !message.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
                message.lengthOfBytes(using: .utf8) <= 8192,
                command.command_id.lengthOfBytes(using: .utf8) <= 256,
                (payload.attachments ?? []).isEmpty,
                payload.capability_manifest_digest == nil,
                payload.task_proposal_revision == nil,
                payload.effect_proposal_revision == nil,
                payload.snooze_until == nil,
                payload.alternative_choices == nil
            else { throw malformed("invalid request_changes message") }
        case .answer_and_retry, .answer_without_retry, .return_to_agent:
            let rendered = payload.question_answers.map {
                Components.Schemas.QuestionAnswer.renderedMessage($0, note: payload.message ?? "")
            }
            guard let message = rendered ?? payload.message,
                !message.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
                message.lengthOfBytes(using: .utf8) <= 8192,
                command.command_id.lengthOfBytes(using: .utf8) <= 256,
                (payload.attachments ?? []).isEmpty,
                payload.capability_manifest_digest == nil,
                payload.task_proposal_revision == nil,
                payload.effect_proposal_revision == nil,
                payload.snooze_until == nil,
                payload.alternative_choices == nil
            else { throw malformed("invalid answer or return feedback") }
        case .start_with_changes:
            guard let revision = payload.task_proposal_revision?.value1,
                payload.effect_proposal_revision == nil,
                payload.snooze_until == nil,
                (payload.message ?? "").isEmpty,
                (payload.attachments ?? []).isEmpty,
                payload.alternative_choices == nil,
                payload.capability_manifest_digest == nil,
                revision.expected_cost_units >= 1,
                revision.expected_cost_units <= 1_000_000,
                revision.scope.component_count >= 1,
                revision.scope.component_count <= 32,
                revision.scope.declared_path_count >= 1,
                revision.scope.declared_path_count <= 4096
            else { throw malformed("invalid task_proposal_revision") }
        case .approve_with_changes:
            guard payload.effect_proposal_revision != nil,
                payload.task_proposal_revision == nil,
                payload.snooze_until == nil,
                (payload.message ?? "").isEmpty,
                (payload.attachments ?? []).isEmpty,
                payload.alternative_choices == nil,
                payload.capability_manifest_digest == nil
            else { throw malformed("invalid effect_proposal_revision") }
        case .snooze:
            guard payload.snooze_until != nil,
                payload.task_proposal_revision == nil,
                payload.effect_proposal_revision == nil,
                (payload.message ?? "").isEmpty,
                (payload.attachments ?? []).isEmpty,
                payload.alternative_choices == nil,
                payload.capability_manifest_digest == nil
            else { throw malformed("invalid snooze_until") }
        case .choose_alternative_route:
            guard let choices = payload.alternative_choices, !choices.isEmpty,
                choices.allSatisfy({ !$0.finding_id.isEmpty }),
                Set(choices.map(\.finding_id)).count == choices.count,
                (payload.message ?? "").isEmpty,
                (payload.attachments ?? []).isEmpty,
                payload.task_proposal_revision == nil,
                payload.effect_proposal_revision == nil,
                payload.snooze_until == nil,
                payload.capability_manifest_digest == nil
            else { throw malformed("invalid alternative_choices") }
        case .accept_recommended_route:
            guard payload.alternative_choices == nil,
                (payload.message ?? "").isEmpty,
                (payload.attachments ?? []).isEmpty,
                payload.task_proposal_revision == nil,
                payload.effect_proposal_revision == nil,
                payload.snooze_until == nil,
                payload.capability_manifest_digest == nil
            else { throw malformed("finding adjudication input on accept") }
        default:
            guard payload.task_proposal_revision == nil,
                payload.effect_proposal_revision == nil,
                payload.snooze_until == nil,
                payload.alternative_choices == nil,
                payload.capability_manifest_digest == nil,
                (payload.message ?? "").isEmpty,
                (payload.attachments ?? []).isEmpty
            else { throw malformed("proposal input on unrelated action") }
        }
    }

    static func snapshotBreach(
        _ snapshot: Components.Schemas.AttentionItemSnapshot,
        approvedRecipes: Set<String>
    ) -> String? {
        if snapshot.entity_version < 1 { return "non-positive entity_version" }
        if snapshot.as_of_revision < 1 { return "non-positive as_of_revision" }
        if let breach = itemValidityBreach(snapshot.item) { return breach }
        for artifact in snapshot.item.evidence_snapshot {
            let recipe: String
            switch artifact.provenance {
            case .head_bound(let bound): recipe = bound.verification_recipe_digest
            case .head_independent(let free): recipe = free.verification_recipe_digest
            }
            if !approvedRecipes.contains(recipe) {
                return "evidence artifact \(artifact.id) recipe is not approved"
            }
            if !artifact.publish_eligible {
                return "evidence artifact \(artifact.id) carries a stale publish_eligible bit"
            }
        }
        return nil
    }

    static func timingBreach(_ timing: Components.Schemas.TimingSummary) -> String? {
        if timing.delivery_count < 0 { return "negative delivery_count" }
        for (name, endpoint) in [
            ("first_submitted_at", timing.first_submitted_at),
            ("first_accepted_at", timing.first_accepted_at),
            ("first_opened_at", timing.first_opened_at),
        ] {
            if let at = endpoint, at == daemonZeroInstant {
                return "zero \(name)"
            }
        }
        let hasReceipt = timing.first_accepted_at != nil || timing.first_opened_at != nil
        if timing.delivery_count == 0,
            timing.first_submitted_at != nil || hasReceipt
        {
            return "timing without deliveries carries endpoints"
        }
        if timing.delivery_count > 0, timing.first_submitted_at == nil {
            return "deliveries without first_submitted_at"
        }
        if hasReceipt, timing.first_submitted_at == nil {
            return "receipt without submission"
        }
        if let submitted = timing.first_submitted_at {
            if let accepted = timing.first_accepted_at, accepted < submitted {
                return "first_accepted_at before first_submitted_at"
            }
            if let opened = timing.first_opened_at, opened < submitted {
                return "first_opened_at before first_submitted_at"
            }
        }
        let bothEndpoints = timing.first_submitted_at != nil && timing.first_opened_at != nil
        if timing.submit_to_first_open == nil, bothEndpoints {
            return "submit_to_first_open missing"
        }
        if let span = timing.submit_to_first_open {
            guard bothEndpoints,
                let submitted = timing.first_submitted_at,
                let opened = timing.first_opened_at
            else { return "submit_to_first_open without both endpoints" }
            let nanos = durationNanoseconds(
                from: wireDate(submitted), to: wireDate(opened))
            if nanos != span { return "submit_to_first_open disagrees with its endpoints" }
        }
        return nil
    }

    static func deliveryBreach(
        _ snapshot: Components.Schemas.AttentionDeliverySnapshot,
        serverRevision: Int64,
        hasParentItem: Bool
    ) -> String? {
        let key = MockServer.DeliveryKey(snapshot.delivery)
        if snapshot.entity_version < 1 { return "non-positive entity_version" }
        if snapshot.as_of_revision < 1 || snapshot.as_of_revision > serverRevision {
            return "as_of_revision outside the server revision"
        }
        if key.itemID.isEmpty || key.deviceID.isEmpty || key.channel.isEmpty {
            return "empty identity field"
        }
        if key.attempt < 1 { return "non-positive attempt" }
        let submittedAt: Date
        switch snapshot.delivery {
        case .submitted(let row): submittedAt = row.submitted_at
        case .channel_accepted(let row): submittedAt = row.submitted_at
        case .opened(let row): submittedAt = row.submitted_at
        }
        if submittedAt == daemonZeroInstant { return "submitted_at is unset" }
        if !hasParentItem { return "no parent item" }
        switch snapshot.delivery {
        case .submitted:
            break
        case .channel_accepted(let row):
            if row.channel_accepted_at < row.submitted_at {
                return "channel_accepted_at precedes submitted_at"
            }
        case .opened(let row):
            if row.opened_at < row.submitted_at {
                return "opened_at precedes submitted_at"
            }
            if let accepted = row.channel_accepted_at,
                accepted < row.submitted_at || row.opened_at < accepted
            {
                return "receipt ordering violated"
            }
        }
        return nil
    }

    // swift-format-ignore: NeverForceUnwrap
    private static let daemonZeroInstant: Date = {
        var components = DateComponents()
        components.year = 1
        components.month = 1
        components.day = 1
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "UTC")!
        return calendar.date(from: components)!
    }()

    private static func validAdjudicationRoute(
        goal: Components.Schemas.GoalRelationship,
        compatibility: Components.Schemas.WorkUnitCompatibility?,
        route: Components.Schemas.AdjudicationRoute
    ) -> Bool {
        switch goal {
        case .required:
            guard let compatibility else { return false }
            switch compatibility {
            case .allowed: return route == .remediate
            case .work_unit_revision_required: return route == .park_revision
            case .separate_work_required: return route == .park_separate_work
            case .human_decision_required: return route == .attention_human_decision
            case .unknown: return route == .park_unknown
            }
        case .adjacent:
            return compatibility == nil && route == ._defer
        case .contradictory:
            return compatibility == nil && (route == .decline || route == .dispute)
        case .unclear:
            return compatibility == nil && route == .attention_unclear
        case .unknown:
            return false
        }
    }

    private static func displayNamesBreach(_ names: Components.Schemas.DisplayNames) -> String? {
        if names.project.text.isEmpty || names.task.text.isEmpty {
            return "empty display name"
        }
        return nil
    }

    static func sha256Digest(of content: String) -> String {
        sha256Digest(of: Data(content.utf8))
    }

    static func sha256Digest(of bytes: Data) -> String {
        "sha256:" + SHA256.hash(data: bytes).map { String(format: "%02x", $0) }.joined()
    }

    static func capabilityManifestDigest(name: String, egressProfile: String) -> String {
        sha256Digest(
            of: "{\"encoding_version\":1,\"name\":\(goJSONString(name)),"
                + "\"egress_profile\":\(goJSONString(egressProfile))}")
    }

    static func addressalsDigest(
        _ addressals: [Components.Schemas.SpecAddressalClaim]
    ) -> String {
        let body = addressals.map {
            "{\"comment_id\":\(goJSONString($0.comment_id)),\"response\":\(goJSONString($0.response))}"
        }.joined(separator: ",")
        return sha256Digest(of: "[\(body)]")
    }

    static func goJSONString(_ value: String) -> String {
        var out = "\""
        for scalar in value.unicodeScalars {
            switch scalar {
            case "\"": out += "\\\""
            case "\\": out += "\\\\"
            case "\n": out += "\\n"
            case "\r": out += "\\r"
            case "\t": out += "\\t"
            case "\u{08}": out += "\\b"
            case "\u{0C}": out += "\\f"
            case "<", ">", "&", "\u{2028}", "\u{2029}", "\u{00}"..."\u{1F}":
                out += String(format: "\\u%04x", scalar.value)
            default: out.unicodeScalars.append(scalar)
            }
        }
        return out + "\""
    }

    static func wireDate(_ date: Date) -> Date {
        Date(timeIntervalSince1970: date.timeIntervalSince1970.rounded(.down))
    }

    static func durationNanoseconds(from start: Date, to end: Date) -> Int64 {
        let nanoseconds = (end.timeIntervalSince(start) * 1_000_000_000).rounded()
        if nanoseconds >= Double(Int64.max) { return Int64.max }
        if nanoseconds <= Double(Int64.min) { return Int64.min }
        return Int64(nanoseconds)
    }
}
