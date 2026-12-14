import Foundation
import FreesideAPI

extension AttentionFixtures {
    static func startChecksRunning() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = blockingSystemHealth()
        snapshot.item.id = "system-health-start-checks-7"
        snapshot.item.reason =
            "The daemon is running its start-up checks. New work waits until they finish. This clears on its own."
        snapshot.item.requested_decision = [.acknowledge]
        snapshot.item.health_diagnostic = .init(
            value1: .init(code: "start_checks_running", impairs: .unattended_admission))
        snapshot.item.priority = .normal
        snapshot.item.created_at = createdInstant.addingTimeInterval(-60)
        return snapshot
    }
}
