#if os(macOS)
    import Foundation
    import FreesideAPI

    @testable import FreesideCore

    @MainActor enum AccountUsageScreenshots {
        nonisolated private static let base = Date(timeIntervalSince1970: 1_786_502_400)

        enum State: CaseIterable {
            case usage
            case stale
            case claudeVerdict
            case low
            case unconfirmed
            case failed
            case reassigned

            var surface: String {
                switch self {
                case .usage: "usage"
                case .stale: "usage-stale"
                case .claudeVerdict: "usage-claude-verdict"
                case .low: "usage-low"
                case .unconfirmed: "usage-unconfirmed"
                case .failed: "usage-failed"
                case .reassigned: "usage-reassigned"
                }
            }

            var now: Date {
                base.addingTimeInterval(self == .stale ? 5_000 : 3_000)
            }
        }

        static func model(_ state: State) async -> AccountUsageModel {
            let server =
                switch state {
                case .claudeVerdict: MockServer(usagePools: [claudeVerdictPool()])
                case .low: MockServer(usagePools: [lowPool()])
                case .usage:
                    MockServer(
                        runs: RunFixtures.defaultRuns() + [
                            ParkedRunFixtures.run("run-parked-1", on: UsageFixtures.readingPoolID),
                            ParkedRunFixtures.run("run-parked-2", on: UsageFixtures.readingPoolID),
                        ],
                        usagePools: UsageFixtures.defaultUsagePools() + [
                            UsageFixtures.codexPool(observed: base.addingTimeInterval(2_700))
                        ])
                case .stale:
                    MockServer(usagePools: [mixedPool()])
                case .failed:
                    MockServer(usagePools: [UsageFixtures.defaultUsagePools()[0], UsageFixtures.codexPool()])
                case .unconfirmed, .reassigned: MockServer()
                }
            let coordinator = SyncCoordinator(
                client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
            await coordinator.refresh()
            let model = AccountUsageModel(coordinator: coordinator)
            switch state {
            case .usage, .low:
                break
            case .stale, .claudeVerdict:
                let id = "claude-setup"
                await model.refresh(pool: id)
                await server.advanceUsagePool(id: id) { pool in
                    pool.last_attempt = .init(
                        value1: .init(
                            status: state == .stale ? .failed : .succeeded, at: state.now.addingTimeInterval(-60),
                            detail: ""))
                }
                await coordinator.refresh()
            case .unconfirmed:
                await server.setBeforeRespond { operation in
                    if operation == "submitCommand" { throw MockServer.ForcedStatus(503) }
                }
                await model.refresh(pool: UsageFixtures.readingPoolID)
            case .failed:
                await model.refresh(pool: "codex")
                await server.advanceUsagePool(id: UsageFixtures.readingPoolID) { pool in
                    pool.recorded_exhausted_marks.append(
                        .init(
                            window: "five_hour", source: .provider_refusal, invocation_id: "refused",
                            resets_at: base.addingTimeInterval(9_000), set_at: base.addingTimeInterval(2_800)))
                }
                await server.advanceUsagePool(id: "codex") { pool in
                    pool.last_attempt = .init(
                        value1: .init(status: .failed, at: base.addingTimeInterval(2_900), detail: ""))
                }
                await coordinator.refresh()
                await server.setBeforeRespond { operation in
                    if operation == "submitCommand" { throw MockServer.ForcedStatus(400) }
                }
                await model.reassign(pool: UsageFixtures.readingPoolID, to: UsageFixtures.readingSecondEnrollmentID)
            case .reassigned:
                await model.reassign(pool: UsageFixtures.readingPoolID, to: UsageFixtures.readingSecondEnrollmentID)
            }
            return model
        }

        private static func mixedPool() -> Components.Schemas.UsagePoolSnapshot {
            var snapshot = claudeVerdictPool()
            snapshot.pool.windows[0].used_percent = 38
            snapshot.pool.windows[0].observed_at = base.addingTimeInterval(4_600)
            snapshot.pool.windows[0].stale_at = base.addingTimeInterval(6_400)
            snapshot.pool.windows[1].used_percent = 99
            snapshot.pool.windows[1].resets_at = base.addingTimeInterval(4_200)
            return snapshot
        }

        private static func claudeVerdictPool() -> Components.Schemas.UsagePoolSnapshot {
            let enrollment = "enrollment-claude-setup-token"
            return .init(
                as_of_revision: 4, entity_version: 2,
                pool: .init(
                    id: "claude-setup", provider: "anthropic", max_parallel_executions: 1, max_calls_per_site: 3,
                    auth_identity_ids: [], plan: "max",
                    collector: enrollment,
                    last_attempt: .init(
                        value1: .init(status: .succeeded, at: base.addingTimeInterval(2_400), detail: "")),
                    enrollments: [
                        .init(
                            enrollment_id: enrollment, auth_identity_id: "identity-claude-setup",
                            harness_client: .claude_code,
                            availability: .init(
                                value1: .init(answer: .supported, observed_at: base.addingTimeInterval(2_400))))
                    ],
                    model_windows: [],
                    windows: [
                        .init(
                            window: "five_hour", enrollment_id: enrollment, generation: 1, status: .allowed,
                            resets_at: base.addingTimeInterval(12_600), observed_at: base.addingTimeInterval(1_200),
                            stale_at: base.addingTimeInterval(4_800)),
                        .init(
                            window: "seven_day", enrollment_id: enrollment, generation: 1, status: .allowed,
                            used_percent: 63, resets_at: base.addingTimeInterval(270_000),
                            length_seconds: 604_800, observed_at: base.addingTimeInterval(2_400),
                            stale_at: base.addingTimeInterval(4_200)),
                    ],
                    recorded_exhausted_marks: []))
        }

        private static func lowPool() -> Components.Schemas.UsagePoolSnapshot {
            let enrollment = "enrollment-claude-low"
            func window(
                _ id: String, usedPercent: Int, resetsIn: TimeInterval, length: Int64
            )
                -> Components.Schemas.UsageWindowReading
            {
                .init(
                    window: id, enrollment_id: enrollment, generation: 1, status: .allowed,
                    used_percent: usedPercent, resets_at: base.addingTimeInterval(resetsIn), length_seconds: length,
                    observed_at: base.addingTimeInterval(2_400), stale_at: base.addingTimeInterval(4_200))
            }
            return .init(
                as_of_revision: 5, entity_version: 2,
                pool: .init(
                    id: "claude-low", provider: "anthropic", max_parallel_executions: 1, max_calls_per_site: 3,
                    auth_identity_ids: [], plan: "max",
                    collector: enrollment,
                    last_attempt: .init(
                        value1: .init(status: .succeeded, at: base.addingTimeInterval(2_400), detail: "")),
                    enrollments: [
                        .init(
                            enrollment_id: enrollment, auth_identity_id: "identity-claude-low",
                            harness_client: .claude_code,
                            availability: .init(
                                value1: .init(answer: .supported, observed_at: base.addingTimeInterval(2_400))))
                    ],
                    model_windows: [.init(route_model_id: "claude-sonnet", window: "seven_day_sonnet")],
                    windows: [
                        window("five_hour", usedPercent: 85, resetsIn: 5_460, length: 18_000),
                        window("seven_day", usedPercent: 88, resetsIn: 216_000, length: 604_800),
                        window("seven_day_sonnet", usedPercent: 84, resetsIn: 216_000, length: 604_800),
                    ],
                    recorded_exhausted_marks: []))
        }
    }
#endif
