import Foundation

public enum UsageFixtures {
    public static let readingPoolID = "claude-a"
    public static let unsupportedPoolID = "codex-b"
    public static let unrecordedPoolID = "spare"
    public static let readingCollectorID = "enrollment-claude-a-mac"
    public static let readingSecondEnrollmentID = "enrollment-claude-a-mini"
    public static let unsupportedCollectorID = "enrollment-codex-b-mac"

    public static let lineupRevision = "sha256:" + String(repeating: "a", count: 64)

    public static func defaultUsagePools() -> [Components.Schemas.UsagePoolSnapshot] {
        [
            .init(
                as_of_revision: 11, entity_version: 3,
                pool: .init(
                    id: readingPoolID, provider: "anthropic", max_parallel_executions: 2, max_calls_per_site: 3,
                    auth_identity_ids: ["identity-claude-a", "identity-claude-b"],
                    plan: "max", collector: readingCollectorID,
                    last_attempt: .init(value1: .init(status: .succeeded, at: date(2_400), detail: "")),
                    enrollments: [
                        .init(
                            enrollment_id: readingCollectorID, auth_identity_id: "identity-claude-a",
                            harness_client: .claude_code,
                            availability: .init(value1: .init(answer: .supported, observed_at: date(2_400)))),
                        .init(
                            enrollment_id: readingSecondEnrollmentID,
                            auth_identity_id: "identity-claude-a", harness_client: .claude_code),
                    ],
                    model_windows: [.init(route_model_id: "claude-opus", window: "seven_day_opus")],
                    windows: [
                        .init(
                            window: "five_hour", enrollment_id: readingCollectorID, generation: 1,
                            status: .allowed, used_percent: 42, resets_at: date(9_000),
                            length_seconds: 18_000, observed_at: date(2_400), stale_at: date(4_200)),
                        .init(
                            window: "seven_day_opus", enrollment_id: readingCollectorID, generation: 1,
                            status: .exhausted, used_percent: 100, resets_at: date(86_400),
                            length_seconds: 604_800, observed_at: date(2_400), stale_at: date(4_200)),
                    ],
                    recorded_exhausted_marks: [
                        .init(
                            window: "seven_day_opus", source: .provider_refusal,
                            invocation_id: "invocation-refused", resets_at: date(172_800), set_at: date(1_800)),
                        .init(
                            window: "seven_day_opus", source: .usage_reading,
                            reading_observed_at: date(2_400), resets_at: date(86_400), set_at: date(2_400)),
                    ])),
            .init(
                as_of_revision: 9, entity_version: 1,
                pool: .init(
                    id: unsupportedPoolID, provider: "openai", max_parallel_executions: 1, max_calls_per_site: 3,
                    auth_identity_ids: ["identity-codex-b"],
                    collector: unsupportedCollectorID,
                    last_attempt: .init(
                        value1: .init(
                            status: .unsupported, at: date(1_800),
                            detail: "the provider reports no usage for this plan")),
                    enrollments: [
                        .init(
                            enrollment_id: unsupportedCollectorID, auth_identity_id: "identity-codex-b",
                            harness_client: .codex_cli,
                            availability: .init(value1: .init(answer: .unsupported, observed_at: date(1_800))))
                    ],
                    model_windows: [], windows: [], recorded_exhausted_marks: [])),
            .init(
                as_of_revision: 1, entity_version: 0,
                pool: .init(
                    id: unrecordedPoolID, provider: "anthropic", max_parallel_executions: LaunchLimit.unlimited,
                    max_calls_per_site: 3,
                    auth_identity_ids: [],
                    enrollments: [], model_windows: [], windows: [], recorded_exhausted_marks: [])),
        ]
    }

    public static func codexPool(id: String = "codex", observed: Date? = nil) -> Components.Schemas.UsagePoolSnapshot {
        let enrollment = "enrollment-\(id)"
        var snapshot = oneEnrollmentPool(
            id, enrollment, usedPercent: 35, observed: observed ?? date(0),
            staleAt: (observed ?? date(0)).addingTimeInterval(1_800))
        snapshot.pool.provider = "openai"
        snapshot.pool.enrollments[0].harness_client = .codex_cli
        if observed == nil {
            snapshot.pool.windows = []
            snapshot.pool.last_attempt = nil
            snapshot.pool.enrollments[0].availability = nil
        }
        return snapshot
    }

    public static let currentPoolID = "claude-team"
    public static let stalePoolID = "claude-b"
    public static let staleEnrollmentID = "enrollment-claude-b-mac"

    public static func alternatesUsagePools(now: Date) -> [Components.Schemas.UsagePoolSnapshot] {
        var pools = defaultUsagePools()
        pools[0].pool.enrollments.removeAll { $0.enrollment_id == readingSecondEnrollmentID }
        pools.append(
            oneEnrollmentPool(
                currentPoolID, readingSecondEnrollmentID, usedPercent: 35, observed: now.addingTimeInterval(-300),
                staleAt: now.addingTimeInterval(12 * 3_600)))
        pools.append(
            oneEnrollmentPool(
                stalePoolID, staleEnrollmentID, usedPercent: 80, observed: now.addingTimeInterval(-26 * 3_600),
                staleAt: now.addingTimeInterval(-25 * 3_600)))
        return pools
    }

    private static func oneEnrollmentPool(
        _ id: String, _ enrollmentID: String, usedPercent: Int, observed: Date, staleAt: Date
    ) -> Components.Schemas.UsagePoolSnapshot {
        .init(
            as_of_revision: 11, entity_version: 1,
            pool: .init(
                id: id, provider: "anthropic", max_parallel_executions: 1, max_calls_per_site: 3,
                auth_identity_ids: ["identity-\(id)"], plan: "team", collector: enrollmentID,
                last_attempt: .init(value1: .init(status: .succeeded, at: observed, detail: "")),
                enrollments: [
                    .init(
                        enrollment_id: enrollmentID, auth_identity_id: "identity-\(id)", harness_client: .claude_code,
                        availability: .init(value1: .init(answer: .supported, observed_at: observed)))
                ],
                model_windows: [],
                windows: [
                    .init(
                        window: "five_hour", enrollment_id: enrollmentID, generation: 1, status: .allowed,
                        used_percent: usedPercent, resets_at: observed.addingTimeInterval(4 * 3_600),
                        length_seconds: 18_000, observed_at: observed, stale_at: staleAt)
                ],
                recorded_exhausted_marks: []))
    }

    public static func alternatesAgentCatalog() -> Components.Schemas.AgentCatalog {
        var catalog = defaultAgentCatalog()
        catalog.enrollments.append(
            .init(enrollment_id: staleEnrollmentID, harness_client: .claude_code, discovery: nil))
        catalog.enrollments.sort { $0.enrollment_id < $1.enrollment_id }
        return catalog
    }

    public static func alternateAgentOffers() -> [Components.Schemas.AlternateAgentOffer] {
        [
            .init(
                enrollment: readingSecondEnrollmentID, pool: currentPoolID, harness: .claude_code,
                model: "claude-opus", qualification: .different_pool),
            .init(
                enrollment: staleEnrollmentID, pool: stalePoolID, harness: .claude_code, model: "claude-opus",
                qualification: .different_pool),
            .init(
                enrollment: unsupportedCollectorID, pool: unsupportedPoolID, harness: .codex_cli, model: "gpt-codex",
                qualification: .different_pool),
        ]
    }

    public static func defaultRoutingPolicy() -> Components.Schemas.RoutingPolicy {
        .init(
            revision: 2,
            roles: [.init(role: .implementer, enrollments: [readingCollectorID, unsupportedCollectorID], agents: nil)],
            source: .client_routing_set, set_by: "device:\(DeviceFixtures.otherDeviceID)", set_at: date(1_200),
            lineup_revision: lineupRevision, drain_first_account: nil)
    }

    public static func defaultAgentCatalog() -> Components.Schemas.AgentCatalog {
        let claudePrimary = agentSelection("claude-primary")
        let claudeSecondary = agentSelection("claude-secondary")
        let codexPrimary = agentSelection("codex-primary")
        return .init(
            lineup_revision: .init(value1: lineupRevision),
            enrollments: [
                .init(
                    enrollment_id: readingCollectorID, harness_client: .claude_code,
                    discovery: .init(
                        value1: .init(
                            harness_build: "claude-code 2.1.0", observed_at: date(600),
                            models: [
                                .init(
                                    id: "claude-opus", resolved_model: "claude-opus-5-5", display_name: "Opus",
                                    effort_levels: ["low", "medium", "high", "xhigh", "max"]),
                                .init(
                                    id: "claude-sonnet", resolved_model: "claude-sonnet-5-5",
                                    display_name: "Sonnet", effort_levels: ["low", "medium", "high"]),
                            ]))),
                .init(enrollment_id: readingSecondEnrollmentID, harness_client: .claude_code, discovery: nil),
                .init(
                    enrollment_id: unsupportedCollectorID, harness_client: .codex_cli,
                    discovery: .init(
                        value1: .init(
                            harness_build: "codex-cli 0.50.0", observed_at: date(600),
                            models: [
                                .init(
                                    id: "gpt-codex", resolved_model: nil, display_name: "GPT Codex",
                                    effort_levels: ["low", "medium", "high"]),
                                .init(
                                    id: "gpt-mini", resolved_model: nil, display_name: "GPT Mini",
                                    effort_levels: []),
                            ]))),
            ],
            lineup: [
                .init(role: .specifier, selection: claudePrimary),
                .init(role: .implementer, selection: claudePrimary),
                .init(role: .remediator, selection: claudeSecondary),
                .init(role: .reviewer, selection: codexPrimary),
            ])
    }

    public static func treelessAgentCatalog() -> Components.Schemas.AgentCatalog {
        .init(lineup_revision: nil, enrollments: defaultAgentCatalog().enrollments, lineup: [])
    }

    public static func selection(
        _ enrollment: String, _ model: String, _ effort: String
    ) -> Components.Schemas.TaskLineSelection {
        .init(enrollment_id: enrollment, model_id: model, effort: effort)
    }

    public static func agentSelection(_ name: String) -> Components.Schemas.TaskLineSelection {
        switch name {
        case "claude-primary": selection(readingCollectorID, "claude-opus", "high")
        case "claude-secondary": selection(readingSecondEnrollmentID, "claude-opus", "max")
        case "codex-primary": selection(unsupportedCollectorID, "gpt-codex", "harness_default")
        default: preconditionFailure("no fixture selection \(name)")
        }
    }

    private static func date(_ offset: TimeInterval) -> Date {
        Date(timeIntervalSince1970: 1_786_502_400 + offset)
    }
}
