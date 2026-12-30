import FreesideAPI
import FreesideModel
import SwiftUI

struct AutomationsView: View {
    let model: AutomationsModel
    let project: String?
    var notice: AutomationNotice?

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            if let readAt = model.readAt {
                Text("Observed \(readAt.formatted())").foregroundStyle(Color.inkDim)
                if !model.fresh {
                    Text("Status is out of date. Refresh before taking action.").foregroundStyle(Color.accentText)
                }
            }
            let rows = model.roles.filter {
                (project == nil || $0.project_id == project) && (notice == nil || AutomationScope($0) == notice?.scope)
            }
            if rows.isEmpty {
                Text(
                    model.served
                        ? "Automation status unavailable for this selection." : "This daemon doesn’t offer Automations."
                )
            }
            ForEach(Array(rows.enumerated()), id: \.offset) { _, row in
                AutomationRoleView(row: row, model: model, notice: notice)
                    .id(AutomationScope(row))
            }
        }
        .font(FreesideFont.readerBody)
        .frame(maxWidth: .infinity, alignment: .leading)
        .task(id: project) { await model.refresh() }
    }
}

struct AutomationRoleView: View {
    let row: AutomationsModel.Role
    var model: AutomationsModel?
    var notice: AutomationNotice?
    @State private var revocation: AutomationsModel.Command?

    private var scope: AutomationScope { AutomationScope(row) }
    private var state: String {
        if row.revoked { return "Revoked" }
        if row.authority == .superseded { return "Superseded" }
        if !row.enabled { return "Disabled" }
        return row.paused ? "Paused" : "Enabled"
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(scope.project).foregroundStyle(Color.inkDim)
            Text(scope.title).font(FreesideFont.readerTitle).accessibilityAddTraits(.isHeader)
            Text("\(state) · Authority \(row.authority.rawValue)").font(FreesideFont.readerChoice)
            if row.control_revision == 0 {
                Text("To set up this role, follow “Delegating an Automation” in daemon/README.md on the trusted host.")
            }
            let holds = row.attention.sorted {
                AutomationNotice(row, $0) == notice && AutomationNotice(row, $1) != notice
            }
            ForEach(Array(holds.enumerated()), id: \.offset) { _, hold in
                VStack(alignment: .leading, spacing: 5) {
                    let location = hold.host_id ?? "Shared work"
                    Text(hold.pr > 0 ? "PR #\(hold.pr) · \(location)" : location).font(FreesideFont.readerChoice)
                    Text("Blocked action: \(words(hold.action.rawValue))")
                    Text(hold.evidence)
                    Text(
                        hold.next_step == .review_evidence
                            ? "Review the evidence before acting." : "Next step unavailable.")
                    if hold.dismissed { Text("Notice dismissed. The hold remains.") }
                }
                .padding(12).frame(maxWidth: .infinity, alignment: .leading)
                .background(Color.ground3, in: RoundedRectangle(cornerRadius: 8))
            }
            if let model { controls(model) }
            Divider()
            if row.history.isEmpty {
                Text("No history reported. Completion is unknown.").foregroundStyle(Color.inkDim)
            }
            ForEach(row.history, id: \.occurrence_id) { occurrence in
                AutomationOccurrenceView(item: occurrence)
            }
            Divider()
            Text(
                "Activity: \(row.activity.rawValue) · Progress: \(row.progress_freshness.rawValue) · Skips: \(row.skips.rawValue)"
            )
            if let progress = row.progress {
                Text("Revision \(progress.revision) · Cutoff \(progress.cutoff) · Through \(progress.through)")
                Text("Last event: \(progress.last_event_at?.formatted() ?? "unavailable")")
                ForEach(progress.gaps, id: \.self) { gap in Text("Gap: \(gap.first) to \(gap.last)") }
            }
            DisclosureGroup("Recorded holder and grants") {
                grants
            }
            DisclosureGroup("Guidance · \(row.guidance.freshness.rawValue)") {
                guidance
            }
        }
        .font(FreesideFont.readerBody)
        .foregroundStyle(Color.ink)
        .fixedSize(horizontal: false, vertical: true)
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color.ground2, in: RoundedRectangle(cornerRadius: 12))
    }

    @ViewBuilder private func controls(_ model: AutomationsModel) -> some View {
        if model.sending.contains(scope) {
            Text("Waiting for the daemon…")
        } else {
            ForEach(model.pending(row), id: \.command_id) { command in
                if case .control_automation(let p) = command.payload {
                    Text("Unresolved \(p.action.rawValue) request at revision \(p.control_revision).")
                    if model.canRetry(command, for: row) {
                        Button(
                            row.control_revision > p.control_revision ? "Check Original Receipt" : "Retry Same Request"
                        ) {
                            Task { await model.submit(command, for: row) }
                        }
                    } else {
                        Text("Retry unavailable. Review the latest evidence.")
                    }
                }
            }
            if let message = model.messages[scope] { Text(message) }
            let choices = model.choices(row)
            if !choices.isEmpty {
                VStack(alignment: .leading, spacing: 8) {
                    ForEach(choices, id: \.payload) { choice in
                        if case .control_automation(let p) = choice.payload {
                            Button(p.action.rawValue.capitalized, role: p.action == .revoke ? .destructive : nil) {
                                if p.action == .revoke {
                                    revocation = choice
                                } else {
                                    Task { await model.submit(choice, for: row) }
                                }
                            }
                        }
                    }
                    Text(
                        "Pause stops new work. Calls in flight may finish. Reconcile checks only targets selected by the daemon."
                    )
                    .font(FreesideFont.readerContext)
                }
                .buttonStyle(.bordered)
                .confirmationDialog(
                    "Revoke \(scope.title) for \(scope.project)?",
                    isPresented: Binding(get: { revocation != nil }, set: { if !$0 { revocation = nil } }),
                    titleVisibility: .visible, presenting: revocation
                ) { command in
                    Button("Revoke", role: .destructive) { Task { await model.submit(command, for: row) } }
                } message: { _ in
                    Text("Resume cannot restore a revoked grant.")
                }
            }
        }
    }

    private var grants: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Holder: \(row.holder ?? "unavailable")")
            Text("Repository: \(row.repository_id.map(String.init) ?? "unavailable")")
            Text(
                "Generation: \(row.generation.map(String.init) ?? "unavailable") · Control revision \(row.control_revision)"
            )
            if row.grants.isEmpty { Text("No grants reported.") }
            ForEach(row.grants, id: \.grant_id) { grant in
                Divider()
                Text("\(words(grant.action.rawValue)) · \(grant.host_id ?? "Shared work")")
                    .font(FreesideFont.readerChoice)
                Text("Grant \(grant.grant_id)\(grant.revoked ? " · Revoked" : "")")
                Text("\(grant.valid_from.formatted()) to \(grant.valid_until.formatted())")
                Text("Uses \(grant.uses)/\(grant.use_limit) · Cost \(grant.cost)/\(grant.cost_limit)")
                Text("In flight \(grant.in_flight)/\(grant.concurrency_limit) · Attempt limit \(grant.attempt_limit)")
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var guidance: some View {
        let info = row.guidance
        return VStack(alignment: .leading, spacing: 8) {
            Text("Enrolled source: \(info.source_id ?? "unavailable")\(info.source_revoked ? " · Revoked" : "")")
            Text("Repository: \(info.source_repository_id.map(String.init) ?? "unavailable")")
            Text("Effective").font(FreesideFont.readerChoice)
            if let pin = info.effective { pinDetails(pin) } else { Text("Unavailable") }
            Text("Update: \(info.pending_status.rawValue)").font(FreesideFont.readerChoice)
            skillDetails(info.pending)
            Text("Source hold: \(info.source_hold.rawValue) · Rollback: \(words(info.rollback.rawValue))")
            if info.pending_status == .incompatible { Text("The pending guidance is incompatible with this build.") }
            if info.source_hold == .held { Text("The source is on hold. Further details unavailable.") }
            Text(
                "Use Pause when offered. For trusted rollback, follow “Enroll and Recover Automation Guidance” in daemon/README.md."
            )
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

private struct AutomationOccurrenceView: View {
    let item: Components.Schemas.AutomationHistory

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("PR #\(item.pr) · \(words(item.event.rawValue))").font(FreesideFont.readerRowTitle)
            Text(item.event_at.formatted()).foregroundStyle(Color.inkDim)
            Text(item.evidence)
            if item.effects.isEmpty { Text("No effects reported. Completion is unknown.") }
            ForEach(Array(item.effects.enumerated()), id: \.offset) { _, effect in
                DisclosureGroup {
                    effectDetails(effect)
                } label: {
                    VStack(alignment: .leading, spacing: 3) {
                        Text("\(effect.host_id ?? "Shared work") · \(effect.state.rawValue)")
                            .font(FreesideFont.readerChoice)
                        Text(words(effect.action.rawValue))
                        if let retry = effect.retry_at { Text("Retry after \(retry.formatted())") }
                    }
                }
            }
            DisclosureGroup("Evidence and guidance at this event") {
                VStack(alignment: .leading, spacing: 6) {
                    Text("Occurrence: \(item.occurrence_id)")
                    Text("Head: \(item.head)")
                    if let merge = item.merge_commit { Text("Merge: \(merge)") }
                    pinDetails(item.pin)
                    if item.verification.isEmpty { Text("Verification unavailable") }
                    ForEach(item.verification, id: \.sequence) { check in
                        Text("Head: \(check.head) · Target: \(check.tip)")
                        Text("Verification: \(check.verification) · Review: \(check.review)")
                        if let reason = check.hand_back { Text("Hand-back: \(reason)") }
                        if check.rework { Text("Needs rework") }
                    }
                    if item.advice.isEmpty { Text("Subscription usage unavailable") }
                    ForEach(Array(item.advice.enumerated()), id: \.offset) { _, advice in
                        Text("Subscription usage: \(advice.usage) · \(advice.facts)")
                        if let wait = advice.wait_until { Text("Waiting until \(wait.formatted())") }
                    }
                }.frame(maxWidth: .infinity, alignment: .leading)
            }
        }
    }

    private func effectDetails(_ effect: Components.Schemas.AutomationEffectStatus) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text("Obligation: \(effect.obligation)")
            Text("Head: \(effect.head) · Target: \(effect.tip ?? "unavailable")")
            if let head = effect.new_head { Text("New head: \(head)") }
            if let number = effect.tracker_number { Text("Tracker #\(number)") }
            if let number = effect.child_pr { Text("Child PR #\(number)") }
            if let run = effect.ci_run_id { Text("CI run \(run)") }
            if let job = effect.ci_job_id { Text("CI job \(job)") }
            if effect.attempts.isEmpty { Text("No attempts reported.") }
            ForEach(effect.attempts, id: \.attempt_id) { attempt in
                Text("\(attempt.started.formatted()) · \(attempt.outcome.rawValue)")
                Text("Attempt \(attempt.attempt_id) · Grant \(attempt.grant_id)")
                Text("Head: \(attempt.head) · Target: \(attempt.tip ?? "unavailable")")
                if let head = attempt.new_head { Text("New head: \(head)") }
                Text("Observed: \(attempt.observed?.formatted() ?? "unavailable")")
                Text(attempt.evidence ?? "Evidence unavailable")
            }
        }.frame(maxWidth: .infinity, alignment: .leading)
    }
}

private func words(_ value: String) -> String {
    value.replacingOccurrences(of: "_", with: " ")
}

@ViewBuilder private func pinDetails(_ pin: Components.Schemas.AutomationPin) -> some View {
    Text("Snapshot \(pin.revision) · Generation \(pin.generation) · Build \(pin.build)")
    Text("\(pin.snapshot_id)\(pin.revoked ? " · Revoked" : "")")
    skillDetails(pin.skill)
}

@ViewBuilder private func skillDetails(_ skill: Components.Schemas.AutomationSkill?) -> some View {
    if let skill {
        Text("Source: \(skill.source_id) · Commit: \(skill.commit)")
        Text("Version: \(skill.version ?? skill.version_digest) · Digest: \(skill.digest)")
    } else {
        Text("Version and source details unavailable")
    }
}
