import Foundation

public enum AutomationFixtures {
    public static func disabled(
        project: String, role: Components.Schemas.AutomationRole
    ) -> Components.Schemas.AutomationRoleStatus {
        .init(
            project_id: project, role: role, control_revision: 0, enabled: false, paused: false,
            revoked: false, authority: .unavailable, available_controls: [], grants: [],
            guidance: .init(
                source_revoked: false, pending_status: .unavailable, freshness: .unavailable,
                source_hold: .unavailable, rollback: .unavailable),
            progress_freshness: .unavailable, activity: .unavailable, skips: .unavailable,
            attention: [], history: [])
    }

    public static func cleanup(at date: Date) -> Components.Schemas.AutomationRoleStatus {
        let previous = Components.Schemas.AutomationPin(
            snapshot_id: "cleanup-1", generation: 2, revision: 1, build: "sample", revoked: false,
            skill: .init(source_id: "guide", commit: "aa11", version: "1", version_digest: "v1", digest: "first"))
        var current = previous
        current.snapshot_id = "cleanup-2"
        current.revision = 2
        current.skill = .init(source_id: "guide", commit: "bb22", version: "2", version_digest: "v2", digest: "second")
        let effect = Components.Schemas.AutomationEffectStatus(
            obligation: "tracker-18", action: .edit_tracker, head: "abc123", tracker_number: 18, state: .confirmed,
            attempts: [
                .init(
                    grant_id: "trackers", attempt_id: "attempt-1", head: "abc123", started: date,
                    observed: date, outcome: .confirmed, evidence: "Tracker #18 updated")
            ])
        let pending = Components.Schemas.AutomationEffectStatus(
            obligation: "local-checkout", action: .remove_checkout, head: "abc123", host_id: "Offline Mac",
            state: .pending, attempts: [])
        return .init(
            project_id: "freeside", repository_id: 12, role: .merge_hyphen_cleanup, holder: "sample-holder",
            generation: 2, control_revision: 3, enabled: true, paused: false, revoked: false,
            authority: .unavailable, available_controls: [],
            grants: [
                .init(
                    grant_id: "trackers", action: .edit_tracker, revoked: false,
                    valid_from: date.addingTimeInterval(-3600), valid_until: date.addingTimeInterval(3600),
                    uses: 2, use_limit: 10, cost: 1, cost_limit: 5, in_flight: 1, concurrency_limit: 2, attempt_limit: 3
                )
            ],
            guidance: .init(
                source_repository_id: 42, source_id: "guide", source_revoked: false, effective: current,
                pending_status: .incompatible, freshness: .current, source_hold: .held, rollback: .unavailable),
            progress: .init(revision: 4, cutoff: 1, through: 7, gaps: [.init(first: 5, last: 6)], last_event_at: date),
            progress_freshness: .partial, activity: .pending, skips: .unavailable,
            attention: [
                .init(
                    pr: 731, action: .remove_checkout, host_id: "Offline Mac",
                    evidence: "The task finished, but the host has not confirmed cleanup.",
                    dismissed: false, next_step: .review_evidence)
            ],
            history: [
                .init(
                    occurrence_id: "merge-731", pr: 731, event: .merge, event_at: date, head: "abc123",
                    merge_commit: "def456", evidence: "Task finished", pin: previous, verification: [],
                    advice: [.init(facts: "Checked tracker", usage: 2)], effects: [effect, pending]),
                .init(
                    occurrence_id: "manual-730", pr: 730, event: .merge, event_at: date.addingTimeInterval(-600),
                    head: "ef0123", merge_commit: "123def", evidence: "Manual merge without a task",
                    pin: previous, verification: [], advice: [], effects: []),
            ])
    }
}
