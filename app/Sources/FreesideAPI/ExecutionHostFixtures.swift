import Foundation

/// A daemon that places work on several execution hosts (plan §5.7). Kept
/// out of the default fixtures: the default daemon has its own host alone,
/// and its screens name no host.
public enum ExecutionHostFixtures {
    public static let studioID = "h1a5c0de94b7e2f03"
    public static let miniID = "h3f8812b06d4a9c57"
    public static let atticID = "h5d20c9e7713f4ab8"
    public static let benchID = "h7be41f5a0c862d39"
    public static let spareID = "h9c6730d8e51ba4f2"
    public static let oldID = "hb4f91e62a7c05d8e"

    /// The daemon's host and six others, between them in every condition a
    /// daemon records: `benchID` takes every launch but Simulator and
    /// desktop-control work, and `oldID` was declared lost.
    public static func hosts() -> [Components.Schemas.ExecutionHost] {
        [
            host(
                MockServer.daemonHost.id, MockServer.daemonHost.name, account: nil,
                [(.cordoned_count_full, 2_040), (.memory_pressure, 1_980)]),
            host(studioID, "studio", account: "freeside-runner", []),
            host(
                miniID, "mini", account: "freeside-runner",
                [(.no_desktop_session, 1_200), (.proof_not_current, 1_260)]),
            host(atticID, "attic", account: "builder", [(.unreachable, 1_500)]),
            host(benchID, "bench", account: "runner", [(.no_desktop_control, 600), (.no_simulator, 600)]),
            host(spareID, "spare", account: "runner", [(.other_build, 900)]),
            host(oldID, "old-mini", account: "runner", [(.unreachable, 300), (.lost, 1_800)]),
        ]
    }

    /// The retry run with its attempts placed: the first on the daemon's
    /// host, the second on `studioID`.
    public static func placedTimeline() -> Components.Schemas.RunTimeline {
        var timeline = retryTimeline()
        let hosts = ["inv-\(timeline.run_id)-1": MockServer.daemonHost.id, "inv-\(timeline.run_id)-2": studioID]
        timeline.admissions = timeline.admissions.map { admission in
            var admission = admission
            admission.execution_host_id = hosts[admission.invocation_id]
            return admission
        }
        return timeline
    }

    /// The placed run while its next launch waits: the daemon's host full
    /// and under memory pressure, `miniID` and `atticID` closed to
    /// everything, and `studioID` open with two older launches ahead.
    public static func heldTimeline() -> Components.Schemas.RunTimeline {
        var timeline = placedTimeline()
        timeline.hold = .init(value1: hold(runID: timeline.run_id))
        return timeline
    }

    /// The hold `heldTimeline()` carries, for any run.
    public static func hold(
        runID: String,
        fact: Components.Schemas.CordonedLaunchHold = .init(
            hosts: [
                waiting(MockServer.daemonHost.id, [.cordoned_count_full, .memory_pressure], running: 2, limit: 2),
                waiting(studioID, []),
                waiting(miniID, [.no_desktop_session, .proof_not_current]),
                waiting(atticID, [.unreachable]),
            ], ahead: 2)
    ) -> Components.Schemas.RunHold {
        .init(
            run_id: runID, reason: .cordoned_launch_cap, cordoned_launch: .init(value1: fact),
            first_observed_at: instant(1_800), last_observed_at: instant(2_100))
    }

    /// One host a held launch was considered for; `running` and `limit` are
    /// its count, given exactly when its cordoned count is full.
    public static func waiting(
        _ id: String, _ conditions: [Components.Schemas.ExecutionHostCondition],
        running: Int? = nil, limit: Int = 0
    ) -> Components.Schemas.CordonedLaunchHost {
        .init(
            host_id: id, conditions: conditions,
            cordoned_count: running.map { .init(value1: .init(running: $0, limit: limit)) })
    }

    /// What losing `atticID` would end: two attempts under one sign-in and
    /// one under none.
    public static let loss = Components.Schemas.HostLossBinding(
        host_id: atticID,
        launches: [
            .init(invocation_id: "inv-run-freeside-702-1", auth_identity_id: "anthropic-a"),
            .init(invocation_id: "inv-run-freeside-711-2", auth_identity_id: "anthropic-a"),
            .init(invocation_id: "inv-run-freeside-718-1", auth_identity_id: nil),
        ])

    /// The daemon's notice that `atticID` can't be reached, worded as its
    /// host-trouble notice words one, offering to declare it lost.
    public static func unreachableNotice() -> Components.Schemas.AttentionItemSnapshot {
        var snapshot = AttentionFixtures.fixture(type: .system_health)
        snapshot.item.id = "execution-host-trouble-unreachable-\(atticID)-12"
        snapshot.item.reason =
            "Execution host attic (\(atticID)) takes no new launches: the daemon can't reach its launcher. "
            + "It holds 3 launches that keep their identity and their place there "
            + "until it returns or you declare it lost: "
            + loss.launches.map(\.invocation_id).joined(separator: ", ") + ". "
            + "Check that the host is awake and on the network, "
            + "and that its launcher is running the daemon's build. "
            + "Other hosts still take launches. This notice resolves itself when the host leaves this state."
        snapshot.item.requested_decision = [.acknowledge, .declare_host_lost]
        snapshot.item.host_loss_binding = .init(value1: loss)
        snapshot.item.health_diagnostic = .init(
            value1: .init(code: "execution_host_unreachable", impairs: .none))
        snapshot.item.posture = .init(value1: .advisory)
        snapshot.item.codex_reenrollment_recovery_binding = nil
        return snapshot
    }

    /// The notice once the operator declared the host lost, which keeps its
    /// binding as the record of the sign-ins to rotate.
    public static func declaredLostNotice() -> Components.Schemas.AttentionItemSnapshot {
        AttentionFixtures.closedByDecision(
            unreachableNotice(), id: unreachableNotice().item.id, status: .resolved, after: 1_800,
            commandID: "cmd-declare-host-lost", action: .declare_host_lost,
            deviceID: DeviceFixtures.otherDeviceID, deviceName: "Ben's iPhone")
    }

    private static func retryTimeline() -> Components.Schemas.RunTimeline {
        guard let timeline = RunFixtures.defaultTimelines().first(where: { $0.run_id == RunFixtures.activeRunID })
        else { preconditionFailure("The default timelines must hold the retry run's") }
        return timeline
    }

    private static func host(
        _ id: String, _ name: String, account: String?,
        _ conditions: [(Components.Schemas.ExecutionHostCondition, TimeInterval)]
    ) -> Components.Schemas.ExecutionHost {
        .init(
            id: id, name: name, run_account: .init(name: account, daemon_owner: account == nil),
            conditions: conditions.map { .init(condition: $0, since: instant($1)) })
    }

    /// `seconds` after the run fixtures' first instant.
    private static func instant(_ seconds: TimeInterval) -> Date {
        RunFixtures.screenshotInstant.addingTimeInterval(seconds - 2_700)
    }
}

extension MockServer {
    /// The default mock on `ExecutionHostFixtures.hosts()`: the retry run
    /// placed on two of them and held for a cordoned launch, and the notice
    /// that one can't be reached.
    public static func severalHosts() async -> MockServer {
        let held = ExecutionHostFixtures.heldTimeline()
        let reason = Components.Schemas.RunHoldReason.cordoned_launch_cap
        let server = MockServer(
            items: AttentionFixtures.defaultInbox() + [ExecutionHostFixtures.unreachableNotice()],
            runs: RunFixtures.defaultRuns().map { snapshot in
                var snapshot = snapshot
                if snapshot.run.id == held.run_id { snapshot.run.hold_reason = .init(value1: reason) }
                return snapshot
            },
            tasks: TaskFixtures.defaultTasks().map { snapshot in
                var snapshot = snapshot
                if snapshot.task.current_position?.value1.run_id == held.run_id {
                    snapshot.task.current_position?.value1.hold_reason = .init(value1: reason)
                }
                return snapshot
            },
            timelines: RunFixtures.defaultTimelines().map { $0.run_id == held.run_id ? held : $0 })
        await server.setExecutionHosts(ExecutionHostFixtures.hosts())
        return server
    }
}
