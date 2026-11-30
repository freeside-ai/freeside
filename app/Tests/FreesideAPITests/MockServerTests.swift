import Foundation
import OpenAPIRuntime
import Testing

@testable import FreesideAPI

@Suite struct MockServerTests {
    @Test func backupHealthChangesHeartbeatAndBootstrapWithoutMovingRevision() async throws {
        var item = AttentionFixtures.fixture(type: .system_health)
        item.item.posture = .init(value1: .blocking)
        item.item.blocking_supersession = .init(
            value1: .init(kind: .backup_encryption_waiver, repository_id: 424_242))
        let server = MockServer(items: [item])
        let client = APIClientFactory.mock(server: server)
        let initial = try await client.getSyncRevision().ok.body.json
        #expect(initial.unattended_operation == .init(admission: .open, stops: []))

        for healthy in [true, false, true] {
            await server.setBackupHealthy(healthy)
            let heartbeat = try await client.getSyncRevision().ok.body.json
            let bootstrap = try await client.getSyncBootstrap().ok.body.json
            #expect(heartbeat.sync_epoch == initial.sync_epoch)
            #expect(heartbeat.revision == initial.revision)
            #expect(bootstrap.revision == initial.revision)
            #expect(heartbeat.unattended_operation == bootstrap.unattended_operation)
            #expect(heartbeat.unattended_operation.admission == (healthy ? .open : .stopped))
            #expect(heartbeat.unattended_operation.stops.map(\.item_id) == (healthy ? [] : [item.item.id]))
            #expect(heartbeat.unattended_operation.stops.map(\.kind) == (healthy ? [] : [.blocking_system_health]))
        }
    }

    /// An update drain is a stop of its own: it lists after an operator
    /// stop, names no item or command, and lifting it leaves the operator
    /// stop in force.
    @Test func updateDrainListsAsAStopBesideTheOperatorStop() async throws {
        let server = MockServer(
            items: AttentionFixtures.defaultInbox().filter {
                $0.item.id != AttentionFixtures.blockingSystemHealth().item.id
            })
        let client = APIClientFactory.mock(server: server)
        let initial = try await client.getSyncRevision().ok.body.json

        await server.requestUpdateDrain(forced: true)
        let drained = try await client.getSyncBootstrap().ok.body.json
        #expect(drained.revision > initial.revision)
        #expect(drained.unattended_operation.admission == .stopped)
        let drain = try #require(drained.unattended_operation.stops.first)
        #expect(drained.unattended_operation.stops.count == 1)
        #expect(drain.kind == .update_drain)
        #expect(drain.item_id == nil)
        #expect(drain.command_id == nil)
        #expect(drain.since != nil)

        let health =
            try await client
            .getAttentionItem(path: .init(item_id: "item-system_health")).ok.body.json
        _ =
            try await client
            .submitCommand(
                body: .json(
                    Self.command(id: "cmd-stop", against: health, action: .stop_unattended))
            ).ok.body.json
        let both = try await client.getSyncRevision().ok.body.json
        #expect(both.unattended_operation.stops.map(\.kind) == [.operator_stop, .update_drain])

        await server.liftUpdateDrain()
        let lifted = try await client.getSyncRevision().ok.body.json
        #expect(lifted.revision > both.revision)
        #expect(lifted.unattended_operation.admission == .stopped)
        #expect(lifted.unattended_operation.stops.map(\.kind) == [.operator_stop])
    }

    /// The mock runs no work, so restart readiness follows the drain alone.
    @Test func restartReadinessFollowsTheUpdateDrain() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let undrained = try await client.getRestartReadiness().ok.body.json
        #expect(!undrained.ready)
        #expect(undrained.drain == nil)
        #expect(undrained.blockers.isEmpty)

        await server.requestUpdateDrain(forced: true)
        let drained = try await client.getRestartReadiness().ok.body.json
        #expect(drained.ready)
        #expect(drained.drain?.value1.forced == true)
        #expect(drained.blockers.isEmpty)

        await server.liftUpdateDrain()
        #expect(try await !client.getRestartReadiness().ok.body.json.ready)
    }

    /// The mock lists the daemon's own host by default, as a fresh daemon
    /// does, and a host change moves the revision.
    @Test func executionHostsListTheDaemonHostAndMoveTheRevision() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        #expect(try await client.listExecutionHosts().ok.body.json == [MockServer.daemonHost])

        let before = try await client.getSyncRevision().ok.body.json.revision
        let studio = Components.Schemas.ExecutionHost(
            id: "host-1", name: "studio", run_account: .init(name: "runner", daemon_owner: false),
            conditions: [.init(condition: .unreachable, since: RunFixtures.screenshotInstant)])
        await server.setExecutionHosts([studio, MockServer.daemonHost])
        #expect(try await client.listExecutionHosts().ok.body.json == [MockServer.daemonHost, studio])
        #expect(try await client.getSyncRevision().ok.body.json.revision > before)
    }

    /// The several-host mock passes its own contract checks, and between them
    /// its hosts are in every condition a daemon records.
    @Test func severalHostsServesAValidHoldAdmissionsAndLossNotice() async throws {
        let client = APIClientFactory.mock(server: await MockServer.severalHosts())
        let hosts = try await client.listExecutionHosts().ok.body.json
        #expect(
            Set(hosts.flatMap { $0.conditions.map(\.condition) })
                == Set(MockContractValidation.knownHostConditions))
        #expect(hosts.contains { $0.conditions.isEmpty })

        let run = RunFixtures.activeRunID
        let timeline = try await client.getRunTimeline(path: .init(run_id: run)).ok.body.json
        #expect(timeline.hold?.value1.cordoned_launch?.value1.ahead == 2)
        #expect(
            timeline.admissions.filter { $0.kind == .execution }.map(\.execution_host_id)
                == ["daemon", ExecutionHostFixtures.studioID])
        #expect(
            try await client.getRun(path: .init(run_id: run)).ok.body.json.run.hold_reason?.value1
                == .cordoned_launch_cap)
        for notice in [ExecutionHostFixtures.unreachableNotice(), ExecutionHostFixtures.declaredLostNotice()] {
            #expect(MockContractValidation.itemValidityBreach(notice.item) == nil)
        }
    }

    /// Declaring a host lost (signet applyDeclareHostLost) adds the condition
    /// to the bound host under the next revision and concludes the notice,
    /// which keeps its binding. Either state that puts a host out of reach is
    /// enough, whichever one the notice was raised for.
    @Test(arguments: [.unreachable, .other_build] as [Components.Schemas.ExecutionHostCondition])
    func declaringAHostLostMarksTheHostAndConcludesTheNotice(
        _ condition: Components.Schemas.ExecutionHostCondition
    ) async throws {
        let server = await MockServer.severalHosts()
        let client = APIClientFactory.mock(server: server)
        await server.setExecutionHosts(
            ExecutionHostFixtures.hosts().map { host in
                guard host.id == ExecutionHostFixtures.atticID else { return host }
                var host = host
                host.conditions = [.init(condition: condition, since: RunFixtures.screenshotInstant)]
                return host
            })
        let notice = ExecutionHostFixtures.unreachableNotice()
        let before = try await client.getSyncRevision().ok.body.json.revision

        _ = try await client.submitCommand(
            body: .json(Self.command(id: "cmd-lost", against: notice, action: .declare_host_lost))
        ).ok

        let hosts = try await client.listExecutionHosts().ok.body.json
        let lost = try #require(hosts.first { $0.id == ExecutionHostFixtures.atticID })
        #expect(lost.conditions.map(\.condition) == [condition, .lost])
        #expect(try await client.getSyncRevision().ok.body.json.revision == before + 1)
        let item = try await client.getAttentionItem(path: .init(item_id: notice.item.id)).ok.body.json.item
        #expect(item.status == .resolved)
        #expect(item.host_loss_binding == notice.item.host_loss_binding)
    }

    /// Each refusal answers 400 and leaves the item, the hosts, and the
    /// revision as they were.
    @Test(
        arguments: [
            ("a host that isn't listed", nil),
            ("a host that answers", []),
            ("a host in another condition", [.no_desktop_session]),
            ("a host already lost", [.unreachable, .lost]),
            ("a host on another build already lost", [.other_build, .lost]),
        ] as [(String, [Components.Schemas.ExecutionHostCondition]?)])
    func declaringAHostLostRefuses(
        _ name: String, _ conditions: [Components.Schemas.ExecutionHostCondition]?
    ) async throws {
        let server = await MockServer.severalHosts()
        let client = APIClientFactory.mock(server: server)
        await server.setExecutionHosts(
            ExecutionHostFixtures.hosts().compactMap { host in
                guard host.id == ExecutionHostFixtures.atticID else { return host }
                guard let conditions else { return nil }
                var host = host
                host.conditions = conditions.map { .init(condition: $0, since: RunFixtures.screenshotInstant) }
                return host
            })
        let hosts = try await client.listExecutionHosts().ok.body.json
        let notice = ExecutionHostFixtures.unreachableNotice()
        let before = try await client.getAttentionItem(path: .init(item_id: notice.item.id)).ok.body.json
        let revision = try await client.getSyncRevision().ok.body.json.revision

        let refused = try await client.submitCommand(
            body: .json(Self.command(id: "cmd-lost", against: notice, action: .declare_host_lost)))
        #expect(refused.refusalStatus == 400, "\(name)")
        #expect(try await client.listExecutionHosts().ok.body.json == hosts)
        #expect(try await client.getSyncRevision().ok.body.json.revision == revision)
        #expect(try await client.getAttentionItem(path: .init(item_id: notice.item.id)).ok.body.json == before)
    }

    @Test func bootstrapCarriesEveryUsagePoolAndTheRoutingPolicy() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let bootstrap = try await client.getSyncBootstrap().ok.body.json

        #expect(
            bootstrap.usage_pools.map(\.pool.id) == [
                UsageFixtures.readingPoolID, UsageFixtures.unsupportedPoolID, UsageFixtures.unrecordedPoolID,
            ])
        let pools = Dictionary(uniqueKeysWithValues: bootstrap.usage_pools.map { ($0.pool.id, $0) })
        let reading = try #require(pools[UsageFixtures.readingPoolID])
        #expect(reading.pool.collector == UsageFixtures.readingCollectorID)
        #expect(reading.pool.recorded_exhausted_marks.map(\.source) == [.provider_refusal, .usage_reading])
        #expect(reading.pool.enrollments.map { $0.availability == nil } == [false, true])
        let unsupported = try #require(pools[UsageFixtures.unsupportedPoolID])
        #expect(unsupported.pool.last_attempt?.value1.status == .unsupported)
        #expect(unsupported.pool.windows.isEmpty)
        // A pool with no record carries the serving revision and version 0.
        let unrecorded = try #require(pools[UsageFixtures.unrecordedPoolID])
        #expect(unrecorded.entity_version == 0)
        #expect(unrecorded.as_of_revision == bootstrap.revision)
        #expect(unrecorded.pool.collector == nil)

        let policy = try #require(bootstrap.routing_policy?.value1)
        #expect(policy.as_of_revision == bootstrap.revision)
        #expect(policy.entity_version == Int64(policy.policy.revision))
        #expect(policy.policy.source == .client_routing_set)

        // The catalog's lineup selects the pools' enrollments, and the
        // heartbeat carries its revision.
        let catalog = bootstrap.agent_catalog
        #expect(catalog == UsageFixtures.defaultAgentCatalog())
        let enrollments = Set(bootstrap.usage_pools.flatMap { $0.pool.enrollments.map(\.enrollment_id) })
        #expect(catalog.lineup.allSatisfy { enrollments.contains($0.selection.enrollment_id) })
        #expect(catalog.enrollments.allSatisfy { enrollments.contains($0.enrollment_id) })
        #expect(catalog.lineup_revision?.value1 == policy.policy.lineup_revision)
        let heartbeat = try await client.getSyncRevision().ok.body.json
        #expect(heartbeat.lineup_revision?.value1 == catalog.lineup_revision?.value1)
    }

    @Test func advancingAUsagePoolRaisesTheRevisionAndTheRecordVersion() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before = try await client.getSyncBootstrap().ok.body.json

        await server.advanceUsagePool(id: UsageFixtures.unrecordedPoolID)
        let after = try await client.getSyncBootstrap().ok.body.json
        let heartbeat = try await client.getSyncRevision().ok.body.json
        #expect(after.revision == before.revision + 1)
        #expect(heartbeat.revision == after.revision)
        let pool = try #require(after.usage_pools.first { $0.pool.id == UsageFixtures.unrecordedPoolID })
        #expect(pool.entity_version == 1)
        #expect(pool.as_of_revision == after.revision)
        // The other pools keep their records' revisions.
        #expect(
            after.usage_pools.filter { $0.pool.id != UsageFixtures.unrecordedPoolID }
                == before.usage_pools.filter { $0.pool.id != UsageFixtures.unrecordedPoolID })
    }

    @Test func bootstrapWithoutARoutingPolicyOrTreeCarriesNull() async throws {
        let server = MockServer(
            usagePools: [], routingPolicy: nil, agentCatalog: UsageFixtures.treelessAgentCatalog())
        let client = APIClientFactory.mock(server: server)
        let bootstrap = try await client.getSyncBootstrap().ok.body.json
        #expect(bootstrap.usage_pools.isEmpty)
        #expect(bootstrap.routing_policy == nil)
        // A daemon with no tree still serves its enrollments.
        #expect(bootstrap.agent_catalog.lineup_revision == nil)
        #expect(bootstrap.agent_catalog.lineup.isEmpty)
        #expect(!bootstrap.agent_catalog.enrollments.isEmpty)
        #expect(try await client.getSyncRevision().ok.body.json.lineup_revision == nil)
    }

    @Test func aChangedCatalogMovesTheLineupRevisionButNotTheRevision() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before = try await client.getSyncRevision().ok.body.json

        var changed = UsageFixtures.defaultAgentCatalog()
        changed.lineup_revision = .init(value1: "sha256:" + String(repeating: "e", count: 64))
        await server.setAgentCatalog(changed)
        let after = try await client.getSyncRevision().ok.body.json
        #expect(after.revision == before.revision)
        #expect(after.lineup_revision?.value1 == changed.lineup_revision?.value1)
        #expect(try await client.getSyncBootstrap().ok.body.json.agent_catalog == changed)
    }

    @Test func healthIsAnonymousAndTracksRestartsAndOutages() async throws {
        let server = MockServer(authMode: .enforcing)
        let client = APIClientFactory.mock(server: server)

        let first = try await client.getHealth().ok.body.json
        #expect(first.status == .ok)
        #expect(first.version == "mock")
        // By default the mock serves this client's own digest, level, and
        // floor, so a client built from the same spec can sync; the mutator
        // serves others, or omits them as a daemon built before #3109 does.
        #expect(first.contract_digest == APIContract.digest)
        #expect(first.compatibility_level == APIContract.compatibilityLevel)
        #expect(first.compatibility_floor == APIContract.compatibilityFloor)

        await server.setHealthCompatibility(level: 9, floor: 4)
        let skewed = try await client.getHealth().ok.body.json
        #expect(skewed.compatibility_level == 9)
        #expect(skewed.compatibility_floor == 4)
        await server.setHealthCompatibility(level: nil, floor: nil)
        let older = try await client.getHealth().ok.body.json
        #expect(older.compatibility_level == nil)
        #expect(older.compatibility_floor == nil)
        await server.setHealthCompatibility(
            level: APIContract.compatibilityLevel, floor: APIContract.compatibilityFloor)

        let restartedAt = Date(timeIntervalSince1970: 1_725_184_860)
        await server.restart(version: "mock-2", startedAt: restartedAt)
        let restarted = try await client.getHealth().ok.body.json
        #expect(restarted.version == "mock-2")
        #expect(restarted.started_at == restartedAt)
        #expect(restarted.started_at > first.started_at)

        await server.setHealthAvailable(false)
        do {
            _ = try await client.getHealth()
            Issue.record("an unavailable mock daemon answered health")
        } catch {
            // The transport failure is the dead-daemon signal callers poll.
        }
    }

    @Test func pairingPreviewNeverMovesTheCodeState() async throws {
        // The preview handler's one state rule: a code's lifecycle (valid,
        // expired, consumed) is untouched by any number of previews, so a
        // previewed valid code still pairs exactly once, and a consumed
        // code stays consumed for every later preview.
        let server = MockServer(authMode: .enforcing, pairingCodes: ["483911": .valid])
        let client = APIClientFactory.mock(server: server)

        for _ in 0..<3 {
            _ = try await client.previewPairing(body: .json(.init(pairing_code: "483911")))
                .ok.body.json
        }
        let grant = try await client.pairDevice(
            body: .json(.init(pairing_code: "483911", display_name: "Ben's iPhone"))
        ).created.body.json
        #expect(grant.facts == MockServer.pairingFacts)

        _ = try await client.previewPairing(body: .json(.init(pairing_code: "483911"))).forbidden
        _ = try await client.pairDevice(
            body: .json(.init(pairing_code: "483911", display_name: "second"))
        ).forbidden
    }

    @Test func listReturnsTheSeededInbox() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let snapshots = try await client.listAttentionItems().ok.body.json
        // Ordered by item id, as the daemon's list query is.
        let expected = AttentionFixtures.defaultInboxItemIDs().sorted()
        #expect(snapshots.map(\.item.id) == expected)
    }

    @Test func commitPlanNoticeRoundTripsThroughTheMock() async throws {
        // The #222 plan-notice vocabulary (plan §5.6): every reason class
        // survives the seed → serve → decode path, and absence stays nil.
        var seeds: [Components.Schemas.AttentionItemSnapshot] = []
        let reasons = Components.Schemas.CommitPlanNoticeReason.allCases
        for (index, reason) in reasons.enumerated() {
            var seed = AttentionFixtures.fixture(type: .ready_for_final_review)
            seed.item.id = "item-notice-\(index)"
            seed.item.commit_plan_notice = .init(value1: reason)
            seeds.append(seed)
        }
        var absent = AttentionFixtures.fixture(type: .spec_approval)
        absent.item.commit_plan_notice = nil
        seeds.append(absent)

        let server = MockServer(items: seeds)
        let client = APIClientFactory.mock(server: server)
        let snapshots = try await client.listAttentionItems().ok.body.json
        for (index, reason) in reasons.enumerated() {
            let item = snapshots.first { $0.item.id == "item-notice-\(index)" }?.item
            #expect(item?.commit_plan_notice?.value1 == reason)
        }
        let served = snapshots.first { $0.item.id == "item-spec_approval" }?.item
        #expect(served != nil)
        #expect(served?.commit_plan_notice == nil)
    }

    @Test func getReturnsCanonicalStateAndUnknownIsNotFound() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let snapshot =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        #expect(snapshot.item._type == .spec_approval)
        let missing = try await client.getAttentionItem(path: .init(item_id: "item-unknown"))
        _ = try missing.notFound
    }

    @Test func proposalRevisionCreatesExactReplacementAndFactsDiff() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before = try await client.getAttentionItem(
            path: .init(item_id: "item-task_proposal")
        ).ok.body.json
        var command = Self.command(
            id: "cmd-revise-proposal", against: before, action: .start_with_changes)
        command.payload.asDecision.task_proposal_revision = .init(
            value1: .init(
                intent: .implement_subject, expected_cost_units: 25,
                scope: .init(
                    component_count: 2, declared_path_count: 3,
                    touches_control_plane: true)))
        command.payload.asDecision.attachments = []

        _ = try await client.submitCommand(body: .json(command)).ok.body.json

        let original = try await client.getAttentionItem(
            path: .init(item_id: before.item.id)
        ).ok.body.json
        #expect(original.item.status == .superseded)
        let replacementID = before.item.id + "/revision/" + command.command_id
        let replacement = try await client.getAttentionItem(
            path: .init(item_id: replacementID)
        ).ok.body.json
        let facts = try await client.getTaskProposalFacts(
            path: .init(item_id: replacementID)
        ).ok.body.json
        #expect(replacement.item.status == .resolved)
        #expect(replacement.item.created_at != before.item.created_at)
        #expect(replacement.item.artifact_digests == [facts.proposal_digest])
        #expect(facts.supersedes?.value1.proposal_digest == before.item.artifact_digests[0])
        #expect(facts.supersedes?.value1.expected_cost_units == 12)
        #expect(facts.expected_cost_units == 25)
        #expect(facts.scope.component_count == 2)
    }

    @Test func unchangedProposalRevisionIsDefinitiveAndDoesNotAdvanceRevision() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before = try await client.getAttentionItem(
            path: .init(item_id: "item-task_proposal")
        ).ok.body.json
        let facts = try await client.getTaskProposalFacts(
            path: .init(item_id: before.item.id)
        ).ok.body.json
        let revisionBefore = try await client.getSyncRevision().ok.body.json.revision
        var command = Self.command(
            id: "cmd-no-op-proposal", against: before, action: .start_with_changes)
        command.payload.asDecision.task_proposal_revision = .init(
            value1: .init(
                intent: facts.intent, expected_cost_units: facts.expected_cost_units,
                scope: facts.scope))

        let response = try await client.submitCommand(body: .json(command))
        guard let status = response.refusalStatus else {
            Issue.record("unchanged proposal revision was not definitively rejected: \(response)")
            return
        }
        #expect(status == 400)
        #expect(try await client.getSyncRevision().ok.body.json.revision == revisionBefore)
        let after = try await client.getAttentionItem(
            path: .init(item_id: before.item.id)
        ).ok.body.json
        #expect(after == before)
    }

    @Test func effectProposalFactsServeVerifiedAndRecommended() async throws {
        let server = MockServer(
            items: AttentionFixtures.defaultInbox() + [AttentionFixtures.recommendedEffectProposal()])
        let client = APIClientFactory.mock(server: server)

        let defaultItem = try await client.getAttentionItem(
            path: .init(item_id: "item-effect_proposal")
        ).ok.body.json
        let verified = try await client.getEffectProposalFacts(
            path: .init(item_id: "item-effect_proposal")
        ).ok.body.json
        #expect(verified.effect_kind == .source_issue_closure)
        #expect(verified.item_version == defaultItem.item.item_version)
        #expect(verified.entity_version == defaultItem.entity_version)
        #expect(verified.proposal_digest == defaultItem.item.evidence_snapshot[0].digest)
        #expect(verified.supersedes == nil)
        let verifiedClosure = try #require(verified.source_issue_closure?.value1)
        #expect(verifiedClosure.provenance == .verified)
        #expect(verifiedClosure.origin == .propose_site)
        #expect(verifiedClosure.merge.candidate_head_sha == defaultItem.item.pr_head_sha)

        let recommended = try await client.getEffectProposalFacts(
            path: .init(item_id: "item-effect_proposal-recommended")
        ).ok.body.json
        #expect(recommended.source_issue_closure?.value1.provenance == .recommended)
    }

    @Test func effectProposalFactsHiddenForSnoozedAndWrongType() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        // A task_proposal item is not found on the effect-proposal route.
        _ = try await client.getEffectProposalFacts(
            path: .init(item_id: "item-task_proposal")
        ).notFound
        // A snoozed effect item hides its facts.
        let before = try await client.getAttentionItem(
            path: .init(item_id: "item-effect_proposal")
        ).ok.body.json
        let until = Date(timeIntervalSince1970: 1_786_506_245)
        var command = Self.command(id: "cmd-snooze-effect", against: before, action: .snooze)
        command.payload.asDecision.snooze_until = until
        command.payload.asDecision.attachments = []
        _ = try await client.submitCommand(body: .json(command)).ok.body.json
        _ = try await client.getEffectProposalFacts(path: .init(item_id: before.item.id)).notFound
    }

    @Test func effectProposalRevisionCreatesExactReplacementAndFactsDiff() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before = try await client.getAttentionItem(
            path: .init(item_id: "item-effect_proposal")
        ).ok.body.json
        let priorFacts = try await client.getEffectProposalFacts(
            path: .init(item_id: "item-effect_proposal")
        ).ok.body.json
        var command = Self.command(
            id: "cmd-revise-effect", against: before, action: .approve_with_changes)
        command.payload.asDecision.effect_proposal_revision = .init(
            value1: .init(source_issue_closure: .init(resolves: false)))
        command.payload.asDecision.attachments = []

        _ = try await client.submitCommand(body: .json(command)).ok.body.json

        let original = try await client.getAttentionItem(
            path: .init(item_id: before.item.id)
        ).ok.body.json
        #expect(original.item.status == .superseded)
        let replacementID = before.item.id + "/revision/" + command.command_id
        let replacement = try await client.getAttentionItem(
            path: .init(item_id: replacementID)
        ).ok.body.json
        let facts = try await client.getEffectProposalFacts(
            path: .init(item_id: replacementID)
        ).ok.body.json
        #expect(replacement.item.status == .resolved)
        #expect(replacement.item.artifact_digests == [facts.proposal_digest])
        #expect(facts.proposal_digest != priorFacts.proposal_digest)
        #expect(facts.source_issue_closure?.value1.resolves == false)
        #expect(facts.supersedes?.value1.proposal_digest == priorFacts.proposal_digest)
        #expect(facts.supersedes?.value1.source_issue_closure?.resolves == true)
    }

    @Test func unchangedEffectProposalRevisionIsRejectedAndDoesNotAdvanceRevision() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before = try await client.getAttentionItem(
            path: .init(item_id: "item-effect_proposal")
        ).ok.body.json
        let revisionBefore = try await client.getSyncRevision().ok.body.json.revision
        var command = Self.command(
            id: "cmd-noop-effect", against: before, action: .approve_with_changes)
        command.payload.asDecision.effect_proposal_revision = .init(
            value1: .init(source_issue_closure: .init(resolves: true)))

        let response = try await client.submitCommand(body: .json(command))
        guard let status = response.refusalStatus else {
            Issue.record("unchanged effect revision was not definitively rejected: \(response)")
            return
        }
        #expect(status == 400)
        #expect(try await client.getSyncRevision().ok.body.json.revision == revisionBefore)
        let after = try await client.getAttentionItem(
            path: .init(item_id: before.item.id)
        ).ok.body.json
        #expect(after == before)
    }

    @Test func effectProposalConcludesOnApproveAndDecline() async throws {
        // approve resolves the closure item; decline dismisses it. Together with
        // approve_with_changes (superseded) and snooze (hidden), the mock applies
        // all four decisions the effect card offers.
        for action in [Components.Schemas.Action.approve, .decline] {
            let server = MockServer()
            let client = APIClientFactory.mock(server: server)
            let before = try await client.getAttentionItem(
                path: .init(item_id: "item-effect_proposal")
            ).ok.body.json
            var command = Self.command(id: "cmd-\(action.rawValue)-effect", against: before, action: action)
            command.payload.asDecision.attachments = []
            _ = try await client.submitCommand(body: .json(command)).ok.body.json
            let decided = try await client.getAttentionItem(
                path: .init(item_id: before.item.id)
            ).ok.body.json
            #expect(decided.item.status == (action == .approve ? .resolved : .dismissed))
        }
    }

    @Test func followUpFilingItemServesFilingFactsWithNoClosureArm() async throws {
        let filing = AttentionFixtures.followUpFilingEffectProposal()
        let server = MockServer(items: AttentionFixtures.defaultInbox() + [filing])
        let client = APIClientFactory.mock(server: server)

        let item = try await client.getAttentionItem(
            path: .init(item_id: filing.item.id)
        ).ok.body.json
        let facts = try await client.getEffectProposalFacts(
            path: .init(item_id: filing.item.id)
        ).ok.body.json
        #expect(facts.effect_kind == .follow_up_filing)
        #expect(facts.item_version == item.item.item_version)
        #expect(facts.entity_version == item.entity_version)
        #expect(item.item.artifact_digests == [facts.proposal_digest])
        #expect(facts.source_issue_closure == nil)
        #expect(facts.supersedes == nil)
        let filed = try #require(facts.follow_up_filing?.value1)
        #expect(filed.title.verdict == .passed)
        #expect(filed.body.verdict == .passed)
    }

    @Test func imagePolicyAdoptionItemServesAdoptionFactsAndConcludesOnApproveAndDecline() async throws {
        for action in [Components.Schemas.Action.approve, .decline] {
            let adoption = AttentionFixtures.imagePolicyAdoptionEffectProposal()
            let server = MockServer(items: [adoption])
            let client = APIClientFactory.mock(server: server)
            let before = try await client.getAttentionItem(
                path: .init(item_id: adoption.item.id)
            ).ok.body.json
            let facts = try await client.getEffectProposalFacts(
                path: .init(item_id: adoption.item.id)
            ).ok.body.json
            #expect(facts.effect_kind == .image_policy_adoption)
            #expect(facts.item_version == before.item.item_version)
            #expect(before.item.artifact_digests == [facts.proposal_digest])
            #expect(facts.source_issue_closure == nil)
            #expect(facts.follow_up_filing == nil)
            #expect(facts.image_policy_adoption != nil)

            var command = Self.command(id: "cmd-\(action.rawValue)-adoption", against: before, action: action)
            command.payload.asDecision.attachments = []
            _ = try await client.submitCommand(body: .json(command)).ok.body.json
            let decided = try await client.getAttentionItem(
                path: .init(item_id: before.item.id)
            ).ok.body.json
            #expect(decided.item.status == (action == .approve ? .resolved : .dismissed))
        }
    }

    @Test func issueCommentItemServesCommentFactsAndConcludesOnApproveAndDecline() async throws {
        for action in [Components.Schemas.Action.approve, .decline] {
            let comment = AttentionFixtures.issueCommentEffectProposal()
            let server = MockServer(items: AttentionFixtures.defaultInbox() + [comment])
            let client = APIClientFactory.mock(server: server)
            let before = try await client.getAttentionItem(
                path: .init(item_id: comment.item.id)
            ).ok.body.json
            let facts = try await client.getEffectProposalFacts(
                path: .init(item_id: comment.item.id)
            ).ok.body.json
            #expect(facts.effect_kind == .issue_comment)
            #expect(facts.item_version == before.item.item_version)
            #expect(facts.entity_version == before.entity_version)
            #expect(before.item.artifact_digests == [facts.proposal_digest])
            #expect(facts.source_issue_closure == nil)
            #expect(facts.follow_up_filing == nil)
            #expect(facts.image_policy_adoption == nil)
            #expect(facts.supersedes == nil)
            #expect(facts.issue_comment?.value1.body.verdict == .passed)

            var command = Self.command(id: "cmd-\(action.rawValue)-comment", against: before, action: action)
            command.payload.asDecision.attachments = []
            _ = try await client.submitCommand(body: .json(command)).ok.body.json
            let decided = try await client.getAttentionItem(
                path: .init(item_id: before.item.id)
            ).ok.body.json
            #expect(decided.item.status == (action == .approve ? .resolved : .dismissed))
        }
    }

    @Test func followUpFilingConcludesOnApproveAndDeclineAndHidesOnSnooze() async throws {
        // The filing item offers approve, decline, and snooze, and the mock
        // applies each: approve resolves, decline dismisses, snooze hides.
        for action in [Components.Schemas.Action.approve, .decline, .snooze] {
            let filing = AttentionFixtures.followUpFilingEffectProposal()
            let server = MockServer(items: [filing])
            let client = APIClientFactory.mock(server: server)
            let before = try await client.getAttentionItem(
                path: .init(item_id: filing.item.id)
            ).ok.body.json
            var command = Self.command(id: "cmd-\(action.rawValue)-filing", against: before, action: action)
            command.payload.asDecision.attachments = []
            if action == .snooze {
                command.payload.asDecision.snooze_until = Date(timeIntervalSince1970: 1_786_506_245)
            }
            _ = try await client.submitCommand(body: .json(command)).ok.body.json
            if action == .snooze {
                _ = try await client.getAttentionItem(path: .init(item_id: before.item.id)).notFound
                _ = try await client.getEffectProposalFacts(path: .init(item_id: before.item.id)).notFound
            } else {
                let decided = try await client.getAttentionItem(
                    path: .init(item_id: before.item.id)
                ).ok.body.json
                #expect(decided.item.status == (action == .approve ? .resolved : .dismissed))
            }
        }
    }

    @Test func followUpFilingRejectsApproveWithChangesWithoutSideEffect() async throws {
        // A filing admits no revision, so its item never offers
        // approve_with_changes; a well-formed revision command against it is
        // rejected as an action the item did not offer.
        let filing = AttentionFixtures.followUpFilingEffectProposal()
        let server = MockServer(items: [filing])
        let client = APIClientFactory.mock(server: server)
        let before = try await client.getAttentionItem(
            path: .init(item_id: filing.item.id)
        ).ok.body.json
        var command = Self.command(
            id: "cmd-revise-filing", against: before, action: .approve_with_changes)
        command.payload.asDecision.attachments = []
        command.payload.asDecision.effect_proposal_revision = .init(
            value1: .init(source_issue_closure: .init(resolves: false)))
        let revisionBefore = try await client.getSyncRevision().ok.body.json.revision

        let output = try await client.submitCommand(body: .json(command))
        guard let statusCode = output.refusalStatus else {
            Issue.record("expected an authoritative rejection, got \(output)")
            return
        }
        #expect(statusCode == 400)
        #expect(try await client.getSyncRevision().ok.body.json.revision == revisionBefore)
        let after = try await client.getAttentionItem(
            path: .init(item_id: before.item.id)
        ).ok.body.json
        #expect(after == before)
    }

    @Test func proposalSnoozeHidesThenReleasesWithVersionedTransitions() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before = try await client.getAttentionItem(
            path: .init(item_id: "item-task_proposal")
        ).ok.body.json
        let until = Date(timeIntervalSince1970: 1_786_506_245)
        var command = Self.command(id: "cmd-snooze-proposal", against: before, action: .snooze)
        command.payload.asDecision.snooze_until = until
        command.payload.asDecision.attachments = []

        _ = try await client.submitCommand(body: .json(command)).ok.body.json
        _ = try await client.getAttentionItem(path: .init(item_id: before.item.id)).notFound
        guard let hidden = await server.snapshot(itemID: before.item.id) else {
            Issue.record("snoozed proposal disappeared from durable mock state")
            return
        }
        let beforeRejected = try await client.getSyncRevision().ok.body.json.revision
        let rejected = try await client.submitCommand(
            body: .json(Self.command(id: "cmd-while-snoozed", against: hidden, action: .start)))
        guard let status = rejected.refusalStatus else {
            Issue.record("active snooze accepted a new command: \(rejected)")
            return
        }
        #expect(status == 400)
        #expect(try await client.getSyncRevision().ok.body.json.revision == beforeRejected)

        await server.advanceTime(to: until)
        let released = try await client.getAttentionItem(
            path: .init(item_id: before.item.id)
        ).ok.body.json
        #expect(released.item.status == .open)
        #expect(released.item.item_version == before.item.item_version + 2)
        #expect(released.entity_version == before.entity_version + 2)
        _ = try await client.submitCommand(
            body: .json(Self.command(id: "cmd-after-snooze", against: released, action: .start))
        )
        .ok.body.json
    }

    @Test func attachmentsServeSeededBytesAndUnknownDigestIsNotFound() async throws {
        // The digest-addressed read path (plan §4): stored bytes come
        // back verbatim through the generated binary pipeline, and a
        // digest the store does not hold is an authoritative 404 (the
        // client's placeholder case), never a transport failure.
        let client = APIClientFactory.mock(server: MockServer())

        let image =
            try await client
            .getAttachment(path: .init(digest: "sha256:img-spec_approval")).ok.body.binary
        let imageBytes = try await Data(collecting: image, upTo: 1 << 20)
        #expect(imageBytes == AttentionFixtures.fixtureImagePNG)
        // The fixture is a real PNG: magic bytes, so clients can decode.
        #expect(imageBytes.starts(with: [0x89, 0x50, 0x4E, 0x47]))

        let log =
            try await client
            .getAttachment(path: .init(digest: "sha256:log-spec_approval")).ok.body.binary
        let logBytes = try await Data(collecting: log, upTo: 1 << 20)
        #expect(String(data: logBytes, encoding: .utf8)?.contains("verify log") == true)

        let missing = try await client.getAttachment(path: .init(digest: "sha256:img-unseeded"))
        _ = try missing.notFound
    }

    @Test func evidenceAvailabilityIsRecomputedFromTheByteStore() async throws {
        // The mock recomputes availability at read time, mirroring
        // signet.projectEvidenceAvailability (plan §5.15): the persisted value
        // is never trusted on the wire.
        let client = APIClientFactory.mock(server: MockServer())

        // A seeded evidence digest is available; a claim carrying inline text
        // renders in-band and is available regardless of the byte store.
        let approval =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        #expect(approval.item.evidence_snapshot[0].metadata.availability == .available)
        let textClaim = try #require(approval.item.agent_claims.first { $0.text != nil })
        #expect(textClaim.metadata.availability == .available)

        // With a screenshot claim's digest unseeded no bytes are held, so the
        // referenced (no-text) claim projects bytes_absent.
        var attachments = AttentionFixtures.defaultAttachments()
        attachments["sha256:img-ready_for_final_review"] = nil
        let sparse = APIClientFactory.mock(server: MockServer(attachments: attachments))
        let unseeded =
            try await sparse
            .getAttentionItem(path: .init(item_id: "item-ready_for_final_review")).ok.body.json
        let referencedClaim = try #require(unseeded.item.agent_claims.first { $0.text == nil })
        #expect(referencedClaim.digest == "sha256:img-ready_for_final_review")
        #expect(referencedClaim.metadata.availability == .bytes_absent)
    }

    @Test func freshCommandAppliesAndRecordsTheDecision() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json

        let result =
            try await client
            .submitCommand(body: .json(Self.command(id: "cmd-1", against: before)))
            .ok.body.json
        #expect(result.record.asDecision.action == .approve)
        #expect(result.record.asDecision.item_id == "item-spec_approval")

        let after =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        #expect(after.item.status == .resolved)
        #expect(after.item.item_version == before.item.item_version + 1)
        #expect(after.entity_version == before.entity_version + 1)
        // The concluding decision stamps the decision instant (#171).
        #expect(before.item.decided_at == nil)
        #expect(after.item.decided_at != nil)
        // ...and records how the item closed, on the same instant (#2097).
        let conclusion = try #require(after.item.conclusion?.value1)
        #expect(conclusion.cause == .decision)
        #expect(conclusion.concluded_at == after.item.decided_at)
        #expect(conclusion.reason.isEmpty)
        #expect(conclusion.decision?.value1.command_id == "cmd-1")
        #expect(conclusion.decision?.value1.action == .approve)
        #expect(conclusion.decision?.value1.device_id == "device-mock")
        #expect(conclusion.decision?.value1.device_display_name == "Studio Mac")
    }

    @Test func staleCommandIsRejectedWithTheReplacementAndNoSideEffect() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        await server.advance(itemID: "item-spec_approval")

        let output =
            try await client
            .submitCommand(body: .json(Self.command(id: "cmd-stale", against: before)))
        let rejection = try output.conflict.body.json.asDecision
        #expect(rejection.replacement_item.entity_version == before.entity_version + 1)
        #expect(rejection.replacement_item.item.item_version == before.item.item_version + 1)

        // No side effect: the live item is still open at the advanced version.
        let current =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        #expect(current.item.status == .open)
        #expect(current == rejection.replacement_item)
    }

    @Test func retryByCommandIDReturnsTheRecordedResultWithoutReapplying() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-agent_question")).ok.body.json
        let command = Self.command(id: "cmd-retry", against: before, action: .stop)

        let first = try await client.submitCommand(body: .json(command)).ok.body.json
        // The retry races a now-stale prepared state (the apply bumped the
        // versions); idempotent replay must still win over staleness.
        let second = try await client.submitCommand(body: .json(command)).ok.body.json
        #expect(first == second)

        let after =
            try await client
            .getAttentionItem(path: .init(item_id: "item-agent_question")).ok.body.json
        #expect(after.item.item_version == before.item.item_version + 1)
        #expect(after.item.decided_at != nil)
    }

    @Test func findingAdjudicationReplayPrecedesActionInputValidation() async throws {
        let seed = AttentionFixtures.fixture(type: .finding_adjudication)
        let server = MockServer(items: [seed])
        let client = APIClientFactory.mock(server: server)
        let command = Self.command(
            id: "cmd-finding-retry", against: seed, action: .accept_recommended_route)

        let first = try await client.submitCommand(body: .json(command)).ok.body.json
        var retry = command
        retry.payload.asDecision.alternative_choices = []
        let second = try await client.submitCommand(body: .json(retry)).ok.body.json

        #expect(second == first)
        #expect(await server.snapshot(itemID: seed.item.id)?.item.item_version == 2)
    }

    @Test func findingAdjudicationReplayIdentityMatchesDurableCommandBody() async throws {
        let actions: [Components.Schemas.Action] = [
            .accept_recommended_route, .choose_alternative_route,
        ]
        let attachmentModes = ["absent", "empty", "present"]
        let offered = Components.Schemas.AlternativeChoice(
            finding_id: "review-finding-17", route: .dispute)

        for action in actions {
            let choiceModes =
                action == .accept_recommended_route
                ? ["absent", "empty", "present"]
                : ["absent", "empty", "present", "different"]
            for choiceMode in choiceModes {
                for attachmentMode in attachmentModes {
                    var seed = AttentionFixtures.fixture(type: .finding_adjudication)
                    seed.item.id += "-\(action.rawValue)-\(choiceMode)-\(attachmentMode)"
                    let server = MockServer(items: [seed])
                    let client = APIClientFactory.mock(server: server)
                    var original = Self.command(
                        id: "cmd-replay-matrix", against: seed, action: action)
                    if action == .choose_alternative_route {
                        original.payload.asDecision.alternative_choices = [offered]
                    }
                    let first = try await client.submitCommand(body: .json(original)).ok.body.json

                    var retry = original
                    switch choiceMode {
                    case "absent":
                        retry.payload.asDecision.alternative_choices = nil
                    case "empty":
                        retry.payload.asDecision.alternative_choices = []
                    case "present":
                        retry.payload.asDecision.alternative_choices = [offered]
                    case "different":
                        retry.payload.asDecision.alternative_choices = [
                            .init(finding_id: offered.finding_id, route: ._defer)
                        ]
                    default:
                        Issue.record("unknown choice mode \(choiceMode)")
                    }
                    if action == .choose_alternative_route,
                        choiceMode == "absent" || choiceMode == "empty"
                    {
                        retry.payload.asDecision.message = first.record.asDecision.message
                    }
                    switch attachmentMode {
                    case "absent": retry.payload.asDecision.attachments = nil
                    case "empty": retry.payload.asDecision.attachments = []
                    case "present": retry.payload.asDecision.attachments = ["sha256:changed"]
                    default: Issue.record("unknown attachment mode \(attachmentMode)")
                    }

                    let output = try await client.submitCommand(body: .json(retry))
                    let shouldReplay =
                        choiceMode != "different" && attachmentMode != "present"
                    if shouldReplay {
                        let replay = try output.ok.body.json
                        #expect(
                            replay == first,
                            "\(action.rawValue), choices \(choiceMode), attachments \(attachmentMode)")
                    } else {
                        guard let statusCode = output.refusalStatus else {
                            Issue.record(
                                "expected immutable conflict for \(action.rawValue), choices \(choiceMode), attachments \(attachmentMode)"
                            )
                            continue
                        }
                        #expect(statusCode == 400)
                    }
                }
            }
        }
    }

    @Test func findingAdjudicationAcceptsPresentEmptyMessage() async throws {
        for action in [
            Components.Schemas.Action.accept_recommended_route,
            .choose_alternative_route,
        ] {
            var seed = AttentionFixtures.fixture(type: .finding_adjudication)
            seed.item.id += "-empty-message-\(action.rawValue)"
            let server = MockServer(items: [seed])
            let client = APIClientFactory.mock(server: server)
            var command = Self.command(id: "cmd-empty-message", against: seed, action: action)
            command.payload.asDecision.message = ""
            if action == .choose_alternative_route {
                command.payload.asDecision.alternative_choices = [
                    .init(finding_id: "review-finding-17", route: .dispute)
                ]
            }

            _ = try await client.submitCommand(body: .json(command)).ok.body.json
        }
    }

    @Test func parameterizedReplaysUseCanonicalDurableMessages() async throws {
        do {
            let seed = AttentionFixtures.fixture(type: .task_proposal)
            let server = MockServer(items: [seed])
            let client = APIClientFactory.mock(server: server)
            var command = Self.command(
                id: "cmd-replay-revision", against: seed, action: .start_with_changes)
            command.payload.asDecision.task_proposal_revision = .init(
                value1: .init(
                    intent: .implement_subject, expected_cost_units: 25,
                    scope: .init(
                        component_count: 2, declared_path_count: 3,
                        touches_control_plane: true)))
            let first = try await client.submitCommand(body: .json(command)).ok.body.json
            #expect(
                first.record.asDecision.message
                    == #"{"intent":"implement_subject","expected_cost_units":25,"scope":{"component_count":2,"declared_path_count":3,"touches_control_plane":true}}"#
            )

            var retry = command
            retry.payload.asDecision.task_proposal_revision = nil
            retry.payload.asDecision.message = first.record.asDecision.message
            let replay = try await client.submitCommand(body: .json(retry)).ok.body.json
            #expect(replay == first)
        }

        do {
            let seed = AttentionFixtures.fixture(type: .task_proposal)
            let server = MockServer(items: [seed])
            let client = APIClientFactory.mock(server: server)
            var command = Self.command(
                id: "cmd-replay-snooze", against: seed, action: .snooze)
            command.payload.asDecision.snooze_until = Date(timeIntervalSince1970: 1_786_506_245)
            let first = try await client.submitCommand(body: .json(command)).ok.body.json

            var retry = command
            retry.payload.asDecision.snooze_until = nil
            retry.payload.asDecision.message = first.record.asDecision.message
            let replay = try await client.submitCommand(body: .json(retry)).ok.body.json
            #expect(replay == first)
        }
    }

    @Test func reusedCommandIDWithADifferentBodyIsRejectedNotReplayed() async throws {
        // The daemon converges only on a byte-identical command under a
        // reused command_id (ErrImmutableConflict); the mock must not
        // hide that misuse behind a successful replay.
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let first =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        _ =
            try await client
            .submitCommand(body: .json(Self.command(id: "cmd-reused", against: first)))
            .ok.body.json

        let other =
            try await client
            .getAttentionItem(path: .init(item_id: "item-agent_question")).ok.body.json
        let output = try await client.submitCommand(
            body: .json(Self.command(id: "cmd-reused", against: other, action: .stop)))
        guard let statusCode = output.refusalStatus else {
            Issue.record("expected an authoritative rejection, got \(output)")
            return
        }
        #expect(statusCode == 400)
    }

    @Test func malformedCommandIsRejectedBeforeReplayOrStaleHandling() async throws {
        // Well-formedness precedes every lookup (domain.NewCommand runs
        // before the replay read): a recorded id resubmitted with a
        // non-positive expected version is malformed, never a replay.
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        _ =
            try await client
            .submitCommand(body: .json(Self.command(id: "cmd-valid", against: before)))
            .ok.body.json

        var invalid = Self.command(id: "cmd-valid", against: before)
        invalid.expected_entity_version = 0
        let replayed = try await client.submitCommand(body: .json(invalid))
        guard let statusCode = replayed.refusalStatus else {
            Issue.record("expected a malformed rejection, got \(replayed)")
            return
        }
        #expect(statusCode == 400)

        // Malformed also outranks staleness: the empty digest entry both
        // malforms the command and mismatches the bindings, and the
        // rejection is 400, not a 409 replacement — with no effect.
        var emptyDigest = Self.command(id: "cmd-empty-digest", against: before)
        emptyDigest.payload.asDecision.artifact_digests.append("")
        let rejected = try await client.submitCommand(body: .json(emptyDigest))
        guard let emptyStatus = rejected.refusalStatus else {
            Issue.record("expected a malformed rejection, got \(rejected)")
            return
        }
        #expect(emptyStatus == 400)
        let after =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        #expect(after.item.item_version == before.item.item_version + 1)
    }

    @Test func overlongRequestChangesCommandIDIsRejectedWithoutSideEffects() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        let revisionBefore = try await client.getSyncRevision().ok.body.json.revision
        var command = Self.command(
            id: String(repeating: "c", count: 257), against: before, action: .request_changes)
        command.payload.asDecision.message = "Show the refusal path."

        let output = try await client.submitCommand(body: .json(command))
        guard let statusCode = output.refusalStatus else {
            Issue.record("expected a malformed rejection, got \(output)")
            return
        }
        #expect(statusCode == 400)

        let after =
            try await client
            .getAttentionItem(path: .init(item_id: before.item.id)).ok.body.json
        let revisionAfter = try await client.getSyncRevision().ok.body.json.revision
        #expect(after == before)
        #expect(revisionAfter == revisionBefore)
    }

    @Test func pendingActionAgainstAMissingItemIsNotFound() async throws {
        // The item lookup and its policy re-gate precede the pending
        // gate (signet.Submit): a pending action aimed at a missing item
        // reports not-found, never unsupported-action.
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        var command = Self.command(
            id: "cmd-pending-missing", against: before, action: .convert_to_policy)
        command.payload.asDecision.item_id = "item-none"

        let output = try await client.submitCommand(body: .json(command))
        guard case .notFound = output else {
            Issue.record("expected an authoritative 404, got \(output)")
            return
        }
    }

    @Test func retryWithRefreshedExpectationsStillReplays() async throws {
        // The daemon replays against the normalized persisted body:
        // expected_entity_version and digest order are acceptance-time
        // inputs, not part of the record, so a retry prepared with
        // refreshed expectations still converges on the recorded result.
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        let first =
            try await client
            .submitCommand(body: .json(Self.command(id: "cmd-refresh", against: before)))
            .ok.body.json

        var retry = Self.command(id: "cmd-refresh", against: before)
        retry.expected_entity_version = before.entity_version + 1
        retry.payload.asDecision.artifact_digests = retry.payload.asDecision.artifact_digests.reversed()
        let second = try await client.submitCommand(body: .json(retry)).ok.body.json
        #expect(first == second)
        // The record carries the canonical digest set (domain.NewCommand),
        // regardless of the order the payload submitted.
        #expect(second.record.asDecision.artifact_digests == before.item.artifact_digests)

        let after =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        #expect(after.item.item_version == before.item.item_version + 1)
    }

    @Test func reusedIDWithAPendingActionIsAnImmutableConflictNotUnsupported() async throws {
        // Replay is determined first, as the daemon orders it: a reused
        // id with a changed body is an immutable conflict even when the
        // new body names a pending action.
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        _ =
            try await client
            .submitCommand(body: .json(Self.command(id: "cmd-order", against: before)))
            .ok.body.json

        let output = try await client.submitCommand(
            body: .json(
                Self.command(id: "cmd-order", against: before, action: .convert_to_policy)))
        guard case .badRequest(let refusal) = output else {
            Issue.record("expected an authoritative rejection, got \(output)")
            return
        }
        let message = try refusal.body.json.message
        #expect(message.contains("reused"))
    }

    @Test func invalidSeedFailsReadsLoudly() async throws {
        // The daemon's read paths re-validate reconstructed rows and
        // fail the whole read on the first bad one: a client sees a
        // failed refresh or detail load, never a partial inbox or a
        // not-found for a row that exists but is invalid.
        var forged = AttentionFixtures.fixture(type: .spec_approval)
        forged.item.artifact_digests.removeLast()
        let valid = AttentionFixtures.fixture(type: .agent_question)
        let server = MockServer(items: [forged, valid])
        let client = APIClientFactory.mock(server: server)

        let list = try await client.listAttentionItems()
        guard case .undocumented(let listStatus, _) = list else {
            Issue.record("expected a failed list read, got \(list)")
            return
        }
        #expect(listStatus == 500)

        let detail = try await client.getAttentionItem(path: .init(item_id: forged.item.id))
        guard case .undocumented(let getStatus, _) = detail else {
            Issue.record("expected a failed detail read, got \(detail)")
            return
        }
        #expect(getStatus == 500)
    }

    @Test func everyValidateInvariantFailsReadsLoudly() async throws {
        // A sample across domain.AttentionItem.Validate's representable
        // invariants: each malformed seed fails the list read, exactly
        // as the daemon's reconstruction would.
        var emptyClaimID = AttentionFixtures.fixture(type: .system_health)
        emptyClaimID.item.agent_claims[0].artifact_id = ""

        var headMismatch = AttentionFixtures.fixture(type: .spec_approval)
        headMismatch.item.pr_head_sha = "deadbeef"

        var duplicateEvidence = AttentionFixtures.fixture(type: .review_dispute)
        duplicateEvidence.item.evidence_snapshot.append(
            duplicateEvidence.item.evidence_snapshot[0])

        var claimReusesEvidenceID = AttentionFixtures.fixture(type: .agent_question)
        claimReusesEvidenceID.item.agent_claims[0].artifact_id =
            claimReusesEvidenceID.item.evidence_snapshot[0].id

        var negativeTiming = AttentionFixtures.fixture(type: .task_proposal)
        negativeTiming.item.timing.delivery_count = -1

        // The scanner also rejects non-positive snapshot metadata.
        var zeroMeta = AttentionFixtures.fixture(type: .publish_blocked)
        zeroMeta.entity_version = 0

        // TimingSummary.Validate: count and endpoints must agree, and the
        // span exists exactly when both endpoints do.
        var receiptsWithoutDeliveries = AttentionFixtures.fixture(type: .spec_approval)
        receiptsWithoutDeliveries.item.timing.first_submitted_at =
            Date(timeIntervalSince1970: 1_700_000_000)

        var acceptedBeforeSubmitted = AttentionFixtures.fixture(type: .review_dispute)
        acceptedBeforeSubmitted.item.timing.delivery_count = 1
        acceptedBeforeSubmitted.item.timing.first_submitted_at =
            Date(timeIntervalSince1970: 1_700_000_100)
        acceptedBeforeSubmitted.item.timing.first_accepted_at =
            Date(timeIntervalSince1970: 1_700_000_000)

        var endpointsWithoutSpan = AttentionFixtures.fixture(type: .ready_for_final_review)
        endpointsWithoutSpan.item.timing.delivery_count = 1
        endpointsWithoutSpan.item.timing.first_submitted_at =
            Date(timeIntervalSince1970: 1_700_000_000)
        endpointsWithoutSpan.item.timing.first_opened_at =
            Date(timeIntervalSince1970: 1_700_000_300)

        // The evidence gate re-runs against the approved-recipe set.
        var unapprovedRecipe = AttentionFixtures.fixture(type: .execution_failure)
        unapprovedRecipe.item.evidence_snapshot[0].provenance = .head_bound(
            .init(
                producer_class: .verifier,
                producer_invocation_id: "inv-unapproved",
                head_binding: .head_bound,
                source_head_sha: "cafebabe",
                verification_recipe_digest: "sha256:recipe-unapproved",
                sensitivity_class: .normal
            ))

        // publish_eligible is policy-computed; a stale false is rejected.
        var staleEligibleBit = AttentionFixtures.fixture(type: .review_diminishing_returns)
        staleEligibleBit.item.evidence_snapshot[0].publish_eligible = false

        // Claim provenance (#173): the schema pins the agent producer and a
        // null recipe digest, so the representable breach left is an empty
        // required field, checked like domain.Provenance.Validate.
        var claimEmptyInvocation = AttentionFixtures.fixture(type: .blocked)
        claimEmptyInvocation.item.agent_claims[0].provenance = .head_bound(
            .init(
                producer_class: .agent,
                producer_invocation_id: "",
                head_binding: .head_bound,
                source_head_sha: "cafebabe",
                verification_recipe_digest: nil,
                sensitivity_class: .normal
            ))

        // A text claim's digest binds its inline content (#217): serving a
        // seed whose displayed text no longer hashes to the bound digest is
        // the stale-approval class, so the read fails closed.
        var textDigestMismatch = AttentionFixtures.fixture(type: .ready_for_final_review)
        textDigestMismatch.item.agent_claims[1].text?.content = "tampered summary"

        // Agent output is never recipe-produced: a non-null recipe digest on
        // a claim is ErrProvenanceInconsistent on the daemon, and the
        // generated container type makes it representable here.
        var claimRecipeBound = AttentionFixtures.fixture(type: .agent_question)
        claimRecipeBound.item.agent_claims[0].provenance = .head_bound(
            .init(
                producer_class: .agent,
                producer_invocation_id: "inv-forged",
                head_binding: .head_bound,
                source_head_sha: "cafebabe",
                verification_recipe_digest: "sha256:recipe-forged",
                sensitivity_class: .normal
            ))

        // blocking_supersession is a system_health-only typed condition with
        // a positive repository id (#319/#321); the mock mirrors both
        // representable halves of domain.AttentionItem.Validate's rule.
        var supersessionWrongType = AttentionFixtures.fixture(type: .spec_approval)
        supersessionWrongType.item.blocking_supersession = .init(
            value1: .init(kind: .backup_encryption_waiver, repository_id: 424_242))

        var supersessionBadPayload = AttentionFixtures.fixture(type: .system_health)
        supersessionBadPayload.item.posture = .init(value1: .blocking)
        supersessionBadPayload.item.blocking_supersession = .init(
            value1: .init(kind: .backup_encryption_waiver, repository_id: 0))

        for (label, seed) in [
            ("empty claim artifact_id", emptyClaimID),
            ("empty claim provenance invocation", claimEmptyInvocation),
            ("supersession on a non-system_health item", supersessionWrongType),
            ("non-positive supersession repository id", supersessionBadPayload),
            ("recipe-bound claim provenance", claimRecipeBound),
            ("text claim digest mismatch", textDigestMismatch),
            ("head-bound evidence off the item head", headMismatch),
            ("duplicate evidence id", duplicateEvidence),
            ("claim reusing an evidence id", claimReusesEvidenceID),
            ("negative delivery_count", negativeTiming),
            ("non-positive entity_version", zeroMeta),
            ("receipts without deliveries", receiptsWithoutDeliveries),
            ("accepted before submitted", acceptedBeforeSubmitted),
            ("endpoints without a span", endpointsWithoutSpan),
            ("unapproved evidence recipe", unapprovedRecipe),
            ("stale publish_eligible bit", staleEligibleBit),
        ] {
            let server = MockServer(items: [seed])
            let client = APIClientFactory.mock(server: server)
            let list = try await client.listAttentionItems()
            guard case .undocumented(let status, _) = list else {
                Issue.record("\(label): expected a failed list read, got \(list)")
                continue
            }
            #expect(status == 500, "\(label)")
        }
    }

    @Test func seededItemWithForgedBindingsAcceptsNothing() async throws {
        // The row re-validation runs before any binding comparison: a
        // seed whose artifact_digests is not the canonical union of the
        // rendered digests fails closed even for a command that matches
        // the forged field (the stale-approval class, plan §3.1).
        var forged = AttentionFixtures.fixture(type: .spec_approval)
        forged.item.artifact_digests.removeLast()
        let server = MockServer(items: [forged])
        let client = APIClientFactory.mock(server: server)

        let output = try await client.submitCommand(
            body: .json(Self.command(id: "cmd-forged", against: forged)))
        guard case .undocumented(let statusCode, _) = output else {
            Issue.record("expected an authoritative rejection, got \(output)")
            return
        }
        #expect(statusCode == 422)

        // No effect on the row; the read path (rightly) refuses to serve
        // it at all, so assert through the raw table.
        let after = await server.snapshot(itemID: forged.item.id)
        #expect(after == forged)

        // Snapshot metadata is part of the same submit-time re-gate: a
        // zero as_of_revision fails acceptance even with a valid item.
        var zeroMeta = AttentionFixtures.fixture(type: .agent_question)
        zeroMeta.as_of_revision = 0
        let metaServer = MockServer(items: [zeroMeta])
        let metaClient = APIClientFactory.mock(server: metaServer)
        let rejected = try await metaClient.submitCommand(
            body: .json(Self.command(id: "cmd-meta", against: zeroMeta, action: .stop)))
        guard case .undocumented(let metaStatus, _) = rejected else {
            Issue.record("expected an authoritative rejection, got \(rejected)")
            return
        }
        #expect(metaStatus == 422)
    }

    @Test func seededItemViolatingTypePolicyAcceptsNothing() async throws {
        // Signet re-runs the full per-type policy against the durable
        // row before any acceptance: a seeded spec_approval row that
        // also offers start fails the re-gate for every command, even
        // an otherwise-legal approve.
        var invalid = AttentionFixtures.fixture(type: .spec_approval)
        invalid.item.requested_decision.append(.start)
        let server = MockServer(items: [invalid])
        let client = APIClientFactory.mock(server: server)

        let output = try await client.submitCommand(
            body: .json(Self.command(id: "cmd-policy", against: invalid, action: .approve)))
        guard case .undocumented(let statusCode, _) = output else {
            Issue.record("expected an authoritative rejection, got \(output)")
            return
        }
        #expect(statusCode == 422)

        let after =
            try await client
            .getAttentionItem(path: .init(item_id: invalid.item.id)).ok.body.json
        #expect(after == invalid)
    }

    @Test func actionTheItemDidNotOfferIsRejectedWithoutSideEffect() async throws {
        // A valid Action outside the item's requested_decision set is
        // rejected (daemon ErrActionNotOffered), even when every binding
        // matches the live item.
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        #expect(!before.item.requested_decision.contains(.start))

        let output = try await client.submitCommand(
            body: .json(Self.command(id: "cmd-unoffered", against: before, action: .start)))
        guard let statusCode = output.refusalStatus else {
            Issue.record("expected an authoritative rejection, got \(output)")
            return
        }
        #expect(statusCode == 400)

        let after =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        #expect(after == before)
    }

    @Test func commandAgainstAClosedItemReturnsTheClosedReplacement() async throws {
        // Openness is checked before binding equality, and closure shares
        // the API's 409 replacement-snapshot shape with staleness (the
        // recorded #65 decision): a concluded item reports its canonical
        // closed state at any version, never a rebind invitation.
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        _ =
            try await client
            .submitCommand(body: .json(Self.command(id: "cmd-close", against: before)))
            .ok.body.json
        let closed =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        #expect(closed.item.status == .resolved)

        // Prepared against the closed item's own current (matching)
        // bindings: still a closure rejection carrying the closed item.
        let output = try await client.submitCommand(
            body: .json(Self.command(id: "cmd-after-close", against: closed)))
        let rejection = try output.conflict.body.json.asDecision
        #expect(rejection.replacement_item == closed)

        let after =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        #expect(after == closed)
    }

    @Test func unknownItemIsAnAuthoritativeNotFound() async throws {
        // A command against a nonexistent item is a pre-commit rejection
        // surfaced as an authoritative HTTP response, never a thrown
        // transport error a client could mistake for a lost response.
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        var command = Self.command(id: "cmd-unknown-item", against: before)
        command.payload.asDecision.item_id = "item-unknown"

        let output = try await client.submitCommand(body: .json(command))
        guard case .notFound = output else {
            Issue.record("expected an authoritative 404, got \(output)")
            return
        }
    }

    @Test func seededRevisionNeverRunsBackwards() async throws {
        // Seeding is the public scenario-control path: the server
        // revision starts at the maximum seeded as_of_revision, so the
        // heartbeat and the next CommandResult always advance.
        var seeded = AttentionFixtures.fixture(type: .spec_approval)
        seeded.as_of_revision = 7
        let server = MockServer(items: [seeded])
        let client = APIClientFactory.mock(server: server)

        let heartbeat = try await client.getSyncRevision().ok.body.json
        #expect(heartbeat.revision >= 7)

        let result =
            try await client
            .submitCommand(body: .json(Self.command(id: "cmd-rev", against: seeded)))
            .ok.body.json
        #expect(result.revision > 7)
    }

    @Test func recordOnlyActionLeavesTheItemUntouched() async throws {
        // Mirrors signet actionOutcome: for mark_seen the command record
        // is the whole server-side effect; the item row is untouched, so
        // no version bumps and the item stays open at the same state.
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-ready_for_final_review")).ok.body.json

        let command = Self.command(id: "cmd-seen", against: before, action: .mark_seen)
        _ = try await client.submitCommand(body: .json(command)).ok.body.json

        let after =
            try await client
            .getAttentionItem(path: .init(item_id: "item-ready_for_final_review")).ok.body.json
        #expect(after == before)
    }

    @Test func concludingRetryResolvesTheFailureItem() async throws {
        // Mirrors signet actionOutcome: plain retry concludes the failure
        // item as resolved; the superseding replacement is the Wave 2
        // engine's reaction, not the acceptance's.
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-execution_failure")).ok.body.json
        let command = Self.command(id: "cmd-retry-resolve", against: before, action: .retry)
        _ = try await client.submitCommand(body: .json(command)).ok.body.json
        let after =
            try await client
            .getAttentionItem(path: .init(item_id: "item-execution_failure")).ok.body.json
        #expect(after.item.status == .resolved)
    }

    @Test func reviewRecoveryResolvesItsExactCarrier() async throws {
        // The command records the operator's decision against the binding
        // rendered on this exact contradiction item. The daemon additionally
        // appends the recovery transition; the mock exposes the carrier effect.
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-review_contradiction")).ok.body.json
        #expect(before.item.review_recovery_binding != nil)

        let command = Self.command(
            id: "cmd-recover-review", against: before, action: .recover_review)
        _ = try await client.submitCommand(body: .json(command)).ok.body.json

        let after =
            try await client
            .getAttentionItem(path: .init(item_id: "item-review_contradiction")).ok.body.json
        #expect(after.item.status == .resolved)
        #expect(after.item.review_recovery_binding == before.item.review_recovery_binding)
    }

    @Test func reviewConfigurationAdoptionResolvesItsExactCarrier() async throws {
        // The command records the operator's decision against the binding
        // rendered on this exact parked-configuration item. The daemon
        // additionally appends the profile-supersession-bound transition; the
        // mock exposes the carrier effect.
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-review_configuration")).ok.body.json
        #expect(before.item.review_configuration_recovery != nil)

        let command = Self.command(
            id: "cmd-adopt-review-configuration", against: before,
            action: .adopt_review_configuration)
        _ = try await client.submitCommand(body: .json(command)).ok.body.json

        let after =
            try await client
            .getAttentionItem(path: .init(item_id: "item-review_configuration")).ok.body.json
        #expect(after.item.status == .resolved)
        #expect(
            after.item.review_configuration_recovery == before.item.review_configuration_recovery)
    }

    @Test func pendingActionIsRejectedBeforeAnyEffect() async throws {
        // Mirrors signet actionOutcome: a pending action's transaction
        // belongs to a later unit, so acceptance rejects it rather than
        // record a command whose effect would be silently dropped.
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-review_diminishing_returns")).ok.body.json
        #expect(ActionOutcome.of(.convert_to_policy) == .pending)

        let output = try await client.submitCommand(
            body: .json(
                Self.command(id: "cmd-pending", against: before, action: .convert_to_policy)))
        guard let statusCode = output.refusalStatus else {
            Issue.record("expected an authoritative rejection, got \(output)")
            return
        }
        #expect(statusCode == 400)

        // No effect: the same prepared state still applies cleanly.
        let after =
            try await client
            .getAttentionItem(path: .init(item_id: "item-review_diminishing_returns")).ok.body.json
        #expect(after == before)
        _ =
            try await client
            .submitCommand(body: .json(Self.command(id: "cmd-still-valid", against: before)))
            .ok.body.json
    }

    @Test func answerAndReturnActionsRequireMessagesAndConclude() async throws {
        for (itemID, action, status) in [
            (
                "item-agent_question", Components.Schemas.Action.answer_and_retry,
                Components.Schemas.ItemStatus.superseded
            ),
            ("item-ready_for_final_review", .return_to_agent, .superseded),
        ] {
            let server = MockServer()
            let client = APIClientFactory.mock(server: server)
            let before = try await client.getAttentionItem(path: .init(item_id: itemID)).ok.body.json
            var missing = Self.command(id: "cmd-missing-\(action)", against: before, action: action)
            let rejected = try await client.submitCommand(body: .json(missing))
            guard let statusCode = rejected.refusalStatus else {
                Issue.record("expected missing-message rejection, got \(rejected)")
                continue
            }
            #expect(statusCode == 400)

            missing.payload.asDecision.message = "Operator feedback"
            if action == .answer_and_retry {
                // The fixture question is implementation-stage, so the answer
                // names its route (the daemon's validateAnswerRoute).
                missing.payload.asDecision.answer_route = .init(value1: .retry_implementation)
            }
            let first = try await client.submitCommand(body: .json(missing)).ok.body.json
            let replay = try await client.submitCommand(body: .json(missing)).ok.body.json
            #expect(replay == first)
            #expect(first.record.asDecision.message == "Operator feedback")
            let after = try await client.getAttentionItem(path: .init(item_id: itemID)).ok.body.json
            #expect(after.item.status == status)
        }
    }

    @Test func dismissDismissesTheItem() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-ready_for_final_review")).ok.body.json

        let command = Self.command(id: "cmd-dismiss", against: before, action: .dismiss)
        _ = try await client.submitCommand(body: .json(command)).ok.body.json

        let after =
            try await client
            .getAttentionItem(path: .init(item_id: "item-ready_for_final_review")).ok.body.json
        #expect(after.item.status == .dismissed)
        // Dismiss is a concluding decision like resolve: it stamps (#171).
        #expect(after.item.decided_at != nil)
    }

    @Test func stopRaisesTheResumeNoticeAndResumeResolvesIt() async throws {
        // Mirrors signet's stop/resume transactions (#319): accepting
        // stop_unattended concludes the decided health item and raises the
        // system-scoped notice offering resume_unattended; accepting the
        // resume concludes that notice. The operating state itself rides the
        // bootstrap's unattended_operation (#980). Without the default
        // inbox's blocking finding, whose stop would stand through the
        // resume.
        let server = MockServer(
            items: AttentionFixtures.defaultInbox().filter {
                $0.item.id != AttentionFixtures.blockingSystemHealth().item.id
            })
        let client = APIClientFactory.mock(server: server)
        #expect(
            try await client.getSyncBootstrap().ok.body.json.unattended_operation
                == .init(admission: .open, stops: []))
        let health =
            try await client
            .getAttentionItem(path: .init(item_id: "item-system_health")).ok.body.json
        _ =
            try await client
            .submitCommand(
                body: .json(Self.command(id: "cmd-stop", against: health, action: .stop_unattended))
            ).ok.body.json

        let decided =
            try await client
            .getAttentionItem(path: .init(item_id: "item-system_health")).ok.body.json
        #expect(decided.item.status == .resolved)

        let noticeID = "system-health-unattended-stopped-cmd-stop"
        let notice =
            try await client
            .getAttentionItem(path: .init(item_id: noticeID)).ok.body.json
        #expect(notice.item.status == .open)
        #expect(notice.item._type == .system_health)
        #expect(notice.item.requested_decision == [.resume_unattended, .acknowledge])
        #expect(notice.item.posture?.value1 == .blocking)
        #expect(notice.item.blocking_supersession == nil)
        #expect(notice.item.created_at != nil)
        #expect(notice.item.health_diagnostic?.value1.code == "unattended_operation_stopped")
        // One stop, not two: the notice is the operator stop's item, never a
        // second blocking finding.
        let stopped = try await client.getSyncBootstrap().ok.body.json.unattended_operation
        #expect(stopped.admission == .stopped)
        #expect(
            stopped.stops == [
                .init(
                    kind: .operator_stop, item_id: noticeID, command_id: "cmd-stop",
                    since: notice.item.created_at)
            ])

        // Acknowledge is seen, never resolved: the stop stands.
        _ =
            try await client
            .submitCommand(
                body: .json(Self.command(id: "cmd-ack", against: notice, action: .acknowledge))
            ).ok.body.json
        let acknowledged =
            try await client
            .getAttentionItem(path: .init(item_id: noticeID)).ok.body.json
        #expect(
            try await client.getSyncBootstrap().ok.body.json.unattended_operation.stops.map(\.kind)
                == [.operator_stop])

        _ =
            try await client
            .submitCommand(
                body: .json(
                    Self.command(
                        id: "cmd-resume", against: acknowledged, action: .resume_unattended))
            ).ok.body.json
        let resolved =
            try await client
            .getAttentionItem(path: .init(item_id: noticeID)).ok.body.json
        #expect(resolved.item.status == .resolved)
        #expect(resolved.item.decided_at != nil)
        #expect(
            try await client.getSyncBootstrap().ok.body.json.unattended_operation
                == .init(admission: .open, stops: []))
    }

    @Test func aBlockingHealthItemProjectsAsABlockingStop() async throws {
        // The daemon's own durable stop is a blocking system_health item with
        // no operator transition behind it; it closes admission as a
        // blocking-item stop until the daemon resolves the item.
        var durableStop = AttentionFixtures.fixture(type: .system_health)
        durableStop.item.id = "system-health-daemon-durable-stop-7"
        durableStop.item.posture = .init(value1: .blocking)
        durableStop.item.requested_decision = [.acknowledge, .run_doctor]
        durableStop.item.codex_reenrollment_recovery_binding = nil
        durableStop.item.health_diagnostic = .init(
            value1: .init(code: "daemon_durable_stop", impairs: .unattended_admission))
        let advisory = AttentionFixtures.fixture(type: .system_health)
        let server = MockServer(items: [advisory, durableStop])
        let client = APIClientFactory.mock(server: server)

        let operation = try await client.getSyncBootstrap().ok.body.json.unattended_operation
        #expect(operation.admission == .stopped)
        #expect(
            operation.stops == [
                .init(
                    kind: .blocking_system_health, item_id: durableStop.item.id,
                    command_id: nil, since: durableStop.item.created_at)
            ])
    }

    @Test func reviewDisputeRequiresCompleteOfferedRoutesAndReplays() async throws {
        let seed = AttentionFixtures.routedReviewDispute()
        let server = MockServer(items: [seed])
        let client = APIClientFactory.mock(server: server)
        let choices: [Components.Schemas.FindingRouteChoice] = [
            .init(finding_id: "finding-2", route: ._defer),
            .init(finding_id: "finding-1", route: .remediate),
        ]
        for (index, invalid) in [
            [], [choices[0]], [choices[0], choices[0]],
            [choices[1], .init(finding_id: "finding-2", route: .remediate)],
            [choices[0], .init(finding_id: "unknown", route: .decline)],
        ].enumerated() {
            var command = Self.command(id: "invalid-\(index)", against: seed, action: .adjudicate_findings)
            command.payload.asDecision.finding_routes = invalid
            let response = try await client.submitCommand(body: .json(command))
            guard let status = response.refusalStatus else {
                Issue.record("invalid finding routes were accepted")
                continue
            }
            #expect(status == 400)
            #expect(await server.snapshot(itemID: seed.item.id)?.item.status == .open)
        }
        var overlong = Self.command(id: String(repeating: "c", count: 257), against: seed, action: .adjudicate_findings)
        overlong.payload.asDecision.finding_routes = choices
        let rejected = try await client.submitCommand(body: .json(overlong))
        guard let status = rejected.refusalStatus else {
            Issue.record("overlong adjudication command id was accepted")
            return
        }
        #expect(status == 400)
        #expect(await server.snapshot(itemID: seed.item.id)?.item.status == .open)

        var command = Self.command(id: "human-decision", against: seed, action: .adjudicate_findings)
        command.payload.asDecision.finding_routes = choices
        let result = try await client.submitCommand(body: .json(command)).ok.body.json
        let replay = try await client.submitCommand(body: .json(command)).ok.body.json
        #expect(result == replay)
        #expect(
            result.record.asDecision.message
                == #"[{"finding_id":"finding-1","route":"remediate"},{"finding_id":"finding-2","route":"defer"}]"#)
        #expect(await server.snapshot(itemID: seed.item.id)?.item.status == .resolved)
    }

    /// The daemon's reason rule (ErrFindingRouteReasonInvalid, 400): a
    /// decline or defer on an external finding needs a non-blank reason of
    /// at most 2048 bytes, every other choice refuses one, and the record
    /// stores the reason trimmed.
    @Test func reviewDisputeReasonRuleMatchesTheDaemon() async throws {
        let seed = AttentionFixtures.routedReviewDispute()
        let server = MockServer(items: [seed])
        let client = APIClientFactory.mock(server: server)
        let internalDefer = Components.Schemas.FindingRouteChoice(finding_id: "finding-2", route: ._defer)
        let invalid: [[Components.Schemas.FindingRouteChoice]] = [
            [.init(finding_id: "finding-1", route: .decline), internalDefer],
            [.init(finding_id: "finding-1", route: ._defer, reason: " \n "), internalDefer],
            [
                .init(finding_id: "finding-1", route: .decline, reason: String(repeating: "é", count: 1024) + "a"),
                internalDefer,
            ],
            [.init(finding_id: "finding-1", route: .remediate, reason: "Not needed."), internalDefer],
            [
                .init(finding_id: "finding-1", route: .decline, reason: "Out of scope."),
                .init(finding_id: "finding-2", route: ._defer, reason: "Internal."),
            ],
        ]
        for (index, choices) in invalid.enumerated() {
            var command = Self.command(id: "reason-invalid-\(index)", against: seed, action: .adjudicate_findings)
            command.payload.asDecision.finding_routes = choices
            let response = try await client.submitCommand(body: .json(command))
            guard let status = response.refusalStatus else {
                Issue.record("invalid reason \(index) was accepted")
                continue
            }
            #expect(status == 400)
            #expect(await server.snapshot(itemID: seed.item.id)?.item.status == .open)
        }

        let bound = String(repeating: "é", count: 1024)
        var command = Self.command(id: "reason-decision", against: seed, action: .adjudicate_findings)
        command.payload.asDecision.finding_routes = [
            .init(finding_id: "finding-1", route: .decline, reason: " \(bound)\n"), internalDefer,
        ]
        let result = try await client.submitCommand(body: .json(command)).ok.body.json
        #expect(CommandResultTrust.accepts(result, for: command))
        #expect(
            result.record.asDecision.message
                == #"[{"finding_id":"finding-1","route":"decline","reason":"\#(bound)"},{"finding_id":"finding-2","route":"defer"}]"#
        )
        #expect(await server.snapshot(itemID: seed.item.id)?.item.status == .resolved)
        let conclusion = try #require(await server.snapshot(itemID: seed.item.id)?.item.conclusion?.value1)
        #expect(
            conclusion.decision?.value1.finding_routes
                == [.init(finding_id: "finding-1", route: .decline), .init(finding_id: "finding-2", route: ._defer)])
    }

    @Test func subsetDisputeRequiresExactlyListedChoices() async throws {
        let seed = AttentionFixtures.subsetReviewDispute()
        let server = MockServer(items: [seed])
        let client = APIClientFactory.mock(server: server)
        let invalidChoices: [[Components.Schemas.FindingRouteChoice]] = [
            [], [.init(finding_id: "finding-2", route: .decline)],
        ]
        for (index, choices) in invalidChoices.enumerated() {
            var command = Self.command(id: "subset-invalid-\(index)", against: seed, action: .adjudicate_findings)
            command.payload.asDecision.finding_routes = choices
            let response = try await client.submitCommand(body: .json(command))
            guard response.refusalStatus != nil else {
                Issue.record("invalid subset choice accepted")
                continue
            }
            #expect(await server.snapshot(itemID: seed.item.id)?.item.status == .open)
        }
        var command = Self.command(id: "subset-answer", against: seed, action: .adjudicate_findings)
        command.payload.asDecision.finding_routes = [
            .init(finding_id: "finding-1", route: .decline, reason: "Out of scope.")
        ]
        let result = try await client.submitCommand(body: .json(command)).ok.body.json
        #expect(
            result.record.asDecision.message
                == #"[{"finding_id":"finding-1","route":"decline","reason":"Out of scope."}]"#)
        #expect(await server.snapshot(itemID: seed.item.id)?.item.status == .resolved)
    }

    /// A settled row may be left out, which keeps its route, or answered
    /// with an offered route; a row without one must be answered (#3436).
    @Test func settledDisputeRowMayBeLeftOut() async throws {
        let seed = AttentionFixtures.settledReviewDispute()
        let server = MockServer(items: [seed])
        let client = APIClientFactory.mock(server: server)
        var missing = Self.command(id: "settled-missing", against: seed, action: .adjudicate_findings)
        missing.payload.asDecision.finding_routes = [.init(finding_id: "finding-1", route: .remediate)]
        #expect(try await client.submitCommand(body: .json(missing)).refusalStatus != nil)
        #expect(await server.snapshot(itemID: seed.item.id)?.item.status == .open)

        var command = Self.command(id: "settled-kept", against: seed, action: .adjudicate_findings)
        command.payload.asDecision.finding_routes = [
            .init(finding_id: "finding-1", route: .remediate), .init(finding_id: "finding-2", route: ._defer),
        ]
        _ = try await client.submitCommand(body: .json(command)).ok.body.json
        #expect(await server.snapshot(itemID: seed.item.id)?.item.status == .resolved)
    }

    @Test func findingAdjudicationAcceptAndAlternativeChoiceResolve() async throws {
        for (id, action, choices) in [
            (
                "cmd-accept-finding",
                Components.Schemas.Action.accept_recommended_route,
                Optional<[Components.Schemas.AlternativeChoice]>.none
            ),
            (
                "cmd-choose-finding",
                .choose_alternative_route,
                [.init(finding_id: "review-finding-17", route: .dispute)]
            ),
        ] {
            var seed = AttentionFixtures.fixture(type: .finding_adjudication)
            seed.item.id += "-\(id)"
            let server = MockServer(items: [seed])
            let client = APIClientFactory.mock(server: server)
            var command = Self.command(id: id, against: seed, action: action)
            command.payload.asDecision.alternative_choices = choices
            command.payload.asDecision.attachments = []

            let result = try await client.submitCommand(body: .json(command)).ok.body.json
            let resolved = try await client.getAttentionItem(
                path: .init(item_id: seed.item.id)
            ).ok.body.json

            #expect(result.record.asDecision.action == action)
            if action == .choose_alternative_route {
                #expect(
                    result.record.asDecision.message
                        == #"[{"finding_id":"review-finding-17","route":"dispute"}]"#)
            } else {
                #expect(result.record.asDecision.message.isEmpty)
            }
            #expect(resolved.item.status == .resolved)
        }
    }

    @Test func findingAdjudicationRejectsUnofferedChoice() async throws {
        let seed = AttentionFixtures.fixture(type: .finding_adjudication)
        let server = MockServer(items: [seed])
        let client = APIClientFactory.mock(server: server)
        var command = Self.command(
            id: "cmd-unoffered-finding", against: seed, action: .choose_alternative_route)
        command.payload.asDecision.alternative_choices = [
            .init(finding_id: "review-finding-17", route: .decline)
        ]

        let response = try await client.submitCommand(body: .json(command))
        guard let status = response.refusalStatus else {
            Issue.record("unoffered adjudication choice was accepted: \(response)")
            return
        }
        #expect(status == 400)
        #expect(await server.snapshot(itemID: seed.item.id)?.item.status == .open)
    }

    @Test func staleFindingAcceptReturnsTheReplacement() async throws {
        let seed = AttentionFixtures.fixture(type: .finding_adjudication)
        let server = MockServer(items: [seed])
        let client = APIClientFactory.mock(server: server)
        let command = Self.command(
            id: "cmd-stale-finding", against: seed, action: .accept_recommended_route)
        await server.advance(itemID: seed.item.id)

        let rejection = try await client.submitCommand(body: .json(command)).conflict.body.json.asDecision

        #expect(rejection.replacement_item.entity_version == seed.entity_version + 1)
        #expect(rejection.replacement_item.item.status == .open)
    }

    static func command(
        id: String,
        against snapshot: Components.Schemas.AttentionItemSnapshot,
        action: Components.Schemas.Action? = nil
    ) -> Components.Schemas.ClientCommand {
        .init(
            command_id: id,
            device_id: "device-mock",
            expected_entity_version: snapshot.entity_version,
            expected_bindings: .init(additionalProperties: [:]),
            payload: .decision(
                .init(
                    kind: .decision,
                    item_id: snapshot.item.id,
                    action: action ?? snapshot.item.requested_decision[0],
                    item_version: snapshot.item.item_version,
                    pr_head_sha: snapshot.item.pr_head_sha,
                    artifact_digests: snapshot.item.artifact_digests
                ))
        )
    }
}

extension MockServerTests {
    @Test func implementationAnswerRequiresARouteAndRevisesTheSpecification() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before = try await client.getAttentionItem(path: .init(item_id: "item-agent_question")).ok.body.json
        #expect(before.item.agent_question?.value1.stage == .implementation)

        var command = Self.command(id: "cmd-route-missing", against: before, action: .answer_and_retry)
        command.payload.asDecision.message = "Store first."
        let missing = try await client.submitCommand(body: .json(command))
        guard let missingStatus = missing.refusalStatus else {
            Issue.record("expected missing-route rejection, got \(missing)")
            return
        }
        #expect(missingStatus == 400)

        // A route on any other command is refused while the item is still
        // open, before the accepted answer supersedes it.
        var stop = Self.command(id: "cmd-route-stop", against: before, action: .stop)
        stop.payload.asDecision.answer_route = .init(value1: .retry_implementation)
        let stopped = try await client.submitCommand(body: .json(stop))
        guard let stopStatus = stopped.refusalStatus else {
            Issue.record("expected a routed stop to be rejected, got \(stopped)")
            return
        }
        #expect(stopStatus == 400)

        // revise_specification is now accepted (#1083): it files the answer as
        // feedback, supersedes the question, and a revised spec_approval names
        // the question with the answer as its prior comment.
        command.command_id = "cmd-route-revise"
        command.payload.asDecision.answer_route = .init(value1: .revise_specification)
        let accepted = try await client.submitCommand(body: .json(command)).ok.body.json
        #expect(accepted.record.asDecision.answer_route?.value1 == .revise_specification)
        let concluded = try await client.getAttentionItem(path: .init(item_id: "item-agent_question")).ok.body.json
        #expect(concluded.item.status == .superseded)

        await server.completePendingAgentWork()
        let items = try await client.listAttentionItems().ok.body.json
        let revised = try #require(
            items.first {
                $0.item._type == .spec_approval
                    && $0.item.spec_revision?.value1.prior_item_id == "item-agent_question"
            })
        let revision = try #require(revised.item.spec_revision?.value1)
        #expect(revised.item.status == .open)
        #expect(revision.prior_comments.last?.body == "Store first.")
        #expect(revision.prior_comments.last?.raised_on_item_id == "item-agent_question")
    }

    private func submitTaskCommand(
        _ commandID: String, project: String, source: String, name: String? = nil
    ) -> Components.Schemas.ClientCommand {
        .init(
            command_id: commandID, device_id: "device-1",
            payload: .submit_task(
                .init(kind: .submit_task, project_id: project, source: source, name: name)))
    }

    @Test func submitTaskTrustRejectsDaemonOriginRecord() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let command = submitTaskCommand("cmd-origin", project: "project-1", source: "Add retries.")
        let result = try await client.submitCommand(body: .json(command)).ok.body.json
        guard case .submit_task(var record) = result.record else {
            Issue.record("expected a submit_task record")
            return
        }
        #expect(record.origin == .device)
        #expect(CommandResultTrust.accepts(result, for: command))
        // Project-image upkeep's daemon-origin submission names no device, so
        // it can never be the answer to this device's command.
        record.origin = .daemon
        record.device_id = nil
        let forged = Components.Schemas.CommandResult(record: .submit_task(record), revision: result.revision)
        #expect(!CommandResultTrust.accepts(forged, for: command))
    }

    @Test func submitTaskCreatesReplaysAndConverges() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let first = try await client.submitCommand(
            body: .json(submitTaskCommand("cmd-1", project: "project-1", source: "Add retries."))
        ).ok.body.json
        guard case .submit_task(let record) = first.record else {
            Issue.record("expected a submit_task record")
            return
        }
        #expect(!record.task_id.isEmpty)
        #expect(!record.specification_run_id.isEmpty)
        #expect(record.source_digest.value1.hasPrefix("sha256:"))

        // Read-your-write: the submitted task's timeline resolves and names its
        // specification run, so the task's run membership agrees with the run
        // store instead of throwing on the newly submitted task.
        let timeline = try await client.getTaskTimeline(
            path: .init(task_id: record.task_id)
        ).ok.body.json
        #expect(timeline.sections.flatMap(\.runs).contains { $0.run_id == record.specification_run_id })

        // A retried command_id replays the recorded result.
        let replay = try await client.submitCommand(
            body: .json(submitTaskCommand("cmd-1", project: "project-1", source: "Add retries."))
        ).ok.body.json
        #expect(replay.record.asSubmitTask.task_id == record.task_id)

        // A distinct command_id with the same source creates separate work.
        let converged = try await client.submitCommand(
            body: .json(submitTaskCommand("cmd-2", project: "project-1", source: "Add retries."))
        ).ok.body.json
        #expect(converged.record.asSubmitTask.task_id != record.task_id)

        // The same source in another project is a distinct task.
        let other = try await client.submitCommand(
            body: .json(submitTaskCommand("cmd-3", project: "project-2", source: "Add retries."))
        ).ok.body.json
        #expect(other.record.asSubmitTask.task_id != record.task_id)
    }

    /// As the daemon does, a submission stores its source in the blob store
    /// and names it as the task's work-item artifact, so the synced task's
    /// digest reads back the submitted text (#2612).
    @Test func submitTaskSyncsAWorkItemArtifactSourceTheAttachmentsReadServes() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let source = "# Health endpoint\n\nAdd a health endpoint.\n"
        let result = try await client.submitCommand(
            body: .json(submitTaskCommand("cmd-1", project: "project-1", source: source))
        ).ok.body.json
        let record = result.record.asSubmitTask

        let bootstrap = try await client.getSyncBootstrap().ok.body.json
        let synced = try #require(bootstrap.tasks.first { $0.task.id == record.task_id })
        guard case .work_item_artifact(let artifact)? = synced.task.source?.value1 else {
            Issue.record("a submitted task must sync on the work_item_artifact arm")
            return
        }
        #expect(artifact.work_item_artifact_digest.value1 == record.source_digest.value1)
        let body = try await client.getAttachment(
            path: .init(digest: artifact.work_item_artifact_digest.value1)
        ).ok.body.binary
        #expect(try await Data(collecting: body, upTo: 1 << 20) == Data(source.utf8))
    }

    @Test func submitTaskRecordsTrimmedOperatorName() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        // A padded operator name is recorded trimmed, mirroring the daemon's
        // stored canonical form.
        let result = try await client.submitCommand(
            body: .json(
                submitTaskCommand(
                    "cmd-1", project: "project-1", source: "Add a health endpoint.",
                    name: "  Health endpoint  "))
        ).ok.body.json
        let name = result.record.asSubmitTask.name.value1
        #expect(name.text == "Health endpoint")
        #expect(name.source == ._operator)
    }

    @Test func submitTaskConflictsOnAChangedSourceUnderTheSameCommandID() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        _ = try await client.submitCommand(
            body: .json(submitTaskCommand("cmd-1", project: "project-1", source: "First source."))
        ).ok.body.json
        let response = try await client.submitCommand(
            body: .json(submitTaskCommand("cmd-1", project: "project-1", source: "Different source.")))
        guard let status = response.refusalStatus else {
            Issue.record("expected an undocumented conflict status")
            return
        }
        #expect(status == 400)
    }

    @Test func submitTaskConflictsOnACrossDeviceReplay() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        _ = try await client.submitCommand(
            body: .json(submitTaskCommand("cmd-1", project: "project-1", source: "Add retries."))
        ).ok.body.json
        // A second device reusing the command_id with the same project and
        // source is an immutable conflict, matching the daemon replay guard.
        let response = try await client.submitCommand(
            body: .json(
                .init(
                    command_id: "cmd-1", device_id: "device-2",
                    payload: .submit_task(
                        .init(kind: .submit_task, project_id: "project-1", source: "Add retries.")))))
        guard let status = response.refusalStatus else {
            Issue.record("expected an undocumented conflict status")
            return
        }
        #expect(status == 400)
    }

    private func submitTaskCommand(
        _ commandID: String, lines: [Components.Schemas.TaskLineInput]?
    ) -> Components.Schemas.ClientCommand {
        .init(
            command_id: commandID, device_id: "device-1",
            payload: .submit_task(
                .init(kind: .submit_task, project_id: "project-1", source: "Add retries.", task_lines: lines)))
    }

    /// The status of a refusal, or nil for an acceptance or a stale 409. The
    /// mock answers a refused command 400, as the daemon does.
    private func refusalStatus(_ client: Client, _ command: Components.Schemas.ClientCommand) async throws -> Int? {
        try await client.submitCommand(body: .json(command)).refusalStatus
    }

    @Test func submitTaskRecordsItsLinesOnTheTask() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let lines: [Components.Schemas.TaskLineInput] = [
            .init(role: .reviewer, selection: UsageFixtures.agentSelection("codex-primary")),
            .init(role: .implementer, selection: UsageFixtures.agentSelection("claude-secondary")),
        ]
        let result = try await client.submitCommand(body: .json(submitTaskCommand("cmd-lines", lines: lines)))
            .ok.body.json
        let record = result.record.asSubmitTask
        // The record and the task carry the lines in TaskLineRole order, as
        // the daemon canonicalizes them.
        #expect(record.task_lines?.map(\.role) == [.implementer, .reviewer])
        let bootstrap = try await client.getSyncBootstrap().ok.body.json
        let task = try #require(bootstrap.tasks.first { $0.task.id == record.task_id }?.task)
        #expect(task.task_lines.allSatisfy { $0.agent == nil })
        #expect(
            task.task_lines.map(\.selection?.value1)
                == [UsageFixtures.agentSelection("claude-secondary"), UsageFixtures.agentSelection("codex-primary")])
        for line in task.task_lines {
            #expect(line.source == .submit_task && line.set_by == "cmd-lines" && line.version == 1)
            #expect(line.predecessor_id == nil && line.provenance == nil)
        }

        // A later change supersedes the submitted version.
        let change = Components.Schemas.ClientCommand(
            command_id: "cmd-change", device_id: "device-1",
            payload: .change_task_line(
                .init(
                    kind: .change_task_line, task_id: record.task_id, role: .implementer,
                    selection: .init(value1: UsageFixtures.agentSelection("claude-primary")))))
        let changed = try await client.submitCommand(body: .json(change)).ok.body.json
        guard case .change_task_line(let changeRecord) = changed.record, let line = changeRecord.line?.value1 else {
            Issue.record("expected a change_task_line record")
            return
        }
        #expect(line.version == 2)
        #expect(line.predecessor_id?.value1 == task.task_lines.first?.id)
    }

    /// Uploads bytes whose digest the caller states (the test target has no
    /// hashing dependency); the mock refuses a digest the bytes don't match.
    private func upload(_ client: Client, _ bytes: Data, digest: String) async throws -> String {
        let response = try await client.uploadAttachment(path: .init(digest: digest), body: .binary(HTTPBody(bytes)))
        switch response {
        case .created, .ok: return digest
        default:
            Issue.record("upload refused: \(response)")
            return digest
        }
    }

    private func submitTaskCommand(
        _ commandID: String, attachments: [Components.Schemas.TaskAttachmentInput]?
    ) -> Components.Schemas.ClientCommand {
        .init(
            command_id: commandID, device_id: "device-1",
            payload: .submit_task(
                .init(kind: .submit_task, project_id: "project-1", source: "Add retries.", attachments: attachments)))
    }

    @Test func submitTaskRecordsItsAttachmentsInOrder() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let png = Data([0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A]) + Data("pixels".utf8)
        let notes = Data("notes".utf8)
        let pngDigest = try await upload(
            client, png, digest: "sha256:4624836652c450f26fc11e7e372a59af7963ea7613e59ce92186c60c22301c97")
        let notesDigest = try await upload(
            client, notes, digest: "sha256:ab5aa97074c454a0632057e704220d9a6678fbf773a0a5806fc09b8173b07309")
        // A re-upload converges on the stored bytes.
        guard
            case .ok = try await client.uploadAttachment(
                path: .init(digest: notesDigest), body: .binary(HTTPBody(notes)))
        else {
            Issue.record("expected a converged re-upload")
            return
        }
        let attachments: [Components.Schemas.TaskAttachmentInput] = [
            .init(digest: notesDigest, name: "docs/notes.md", media_type: "text/markdown"),
            .init(digest: pngDigest, name: "screenshot.png", media_type: "text/plain"),
        ]
        let command = submitTaskCommand("cmd-attach", attachments: attachments)
        let result = try await client.submitCommand(body: .json(command)).ok.body.json
        let taskID = result.record.asSubmitTask.task_id
        let bootstrap = try await client.getSyncBootstrap().ok.body.json
        let task = try #require(bootstrap.tasks.first { $0.task.id == taskID }?.task)
        // Submitted order, the size of the stored bytes, and the media type
        // the bytes' signature decides, whatever the client claimed.
        #expect(
            task.attachments == [
                .init(
                    digest: notesDigest, name: "docs/notes.md", media_type: .application_sol_octet_hyphen_stream,
                    claimed_media_type: "text/markdown", size_bytes: Int64(notes.count)),
                .init(
                    digest: pngDigest, name: "screenshot.png", media_type: .image_sol_png,
                    claimed_media_type: "text/plain", size_bytes: Int64(png.count)),
            ])
        // An exact retry replays; a reordered list under the same id is refused.
        let replay = try await client.submitCommand(body: .json(command)).ok.body.json
        #expect(replay.record.asSubmitTask.task_id == taskID)
        let reordered = submitTaskCommand("cmd-attach", attachments: attachments.reversed())
        #expect(try await refusalStatus(client, reordered) == 400)
        // A task submitted without attachments shows none.
        let plain = try await client.submitCommand(body: .json(submitTaskCommand("cmd-plain", attachments: nil)))
            .ok.body.json.record.asSubmitTask.task_id
        let refreshed = try await client.getSyncBootstrap().ok.body.json
        #expect(refreshed.tasks.first { $0.task.id == plain }?.task.attachments == [])
    }

    @Test func submitTaskRefusesMalformedAttachments() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let stored = try await upload(
            client, Data("stored".utf8),
            digest: "sha256:87b04e58961f9a99d853d4046a0b5b793e7c3e4bbd21f5aca8fb17c20cdb1d8b")
        let bigImage = try await upload(
            client, Data([0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A]) + Data(count: 10 << 20),
            digest: "sha256:164d472e443d1ec943a4a2a972fb5c068f3d4f111364a3435735a449aecde518")
        func entry(
            _ name: String, digest: String? = nil, claim: String = "text/plain"
        )
            -> Components.Schemas.TaskAttachmentInput
        {
            .init(digest: digest ?? stored, name: name, media_type: claim)
        }
        let unstored = "sha256:" + String(repeating: "0", count: 64)
        let cases: [String: [Components.Schemas.TaskAttachmentInput]] = [
            "empty list": [],
            "unstored digest": [entry("a.txt", digest: unstored)],
            "malformed digest": [entry("a.txt", digest: "sha256:ABC")],
            "traversal": [entry("a/../../etc/passwd")],
            "absolute": [entry("/etc/passwd")],
            "empty segment": [entry("a//b")],
            "control character": [entry("a\u{0}b")],
            "long segment": [entry(String(repeating: "a", count: 256))],
            "long name": [entry(String(repeating: "a/", count: 512) + "a")],
            // A combining mark after "/" joins it in one Character; the
            // separator still counts, as it does in the daemon.
            "absolute behind a mark": [entry("/\u{0301}x")],
            "dot-dot behind a mark": [entry("../\u{0301}")],
            "duplicate name": [entry("a.txt"), entry("a.txt")],
            "name is a directory": [entry("docs"), entry("docs/a.txt")],
            "claim with parameters": [entry("a.txt", claim: "text/plain; charset=utf-8")],
            "uppercase claim": [entry("a.txt", claim: "Text/Plain")],
            "image over its limit": [entry("big.png", digest: bigImage, claim: "image/png")],
            "too many": (0...1000).map { entry("f\($0).txt") },
        ]
        for (name, list) in cases {
            let status = try await refusalStatus(client, submitTaskCommand("cmd-\(name)", attachments: list))
            #expect(status == 400, "\(name)")
        }
        let bootstrap = try await client.getSyncBootstrap().ok.body.json
        #expect(bootstrap.tasks.allSatisfy { $0.task.attachments.isEmpty })
    }

    @Test func submitTaskComparesAttachmentNamesByBytes() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let notes = try await upload(
            client, Data("notes".utf8),
            digest: "sha256:ab5aa97074c454a0632057e704220d9a6678fbf773a0a5806fc09b8173b07309")
        // The composed and decomposed forms of one name are distinct bytes, so
        // the daemon takes them as two names; Swift String equality would not.
        let both: [Components.Schemas.TaskAttachmentInput] = [
            .init(digest: notes, name: "\u{E9}.txt", media_type: "text/plain"),
            .init(digest: notes, name: "e\u{0301}.txt", media_type: "text/plain"),
        ]
        let command = submitTaskCommand("cmd-forms", attachments: both)
        _ = try await client.submitCommand(body: .json(command)).ok.body.json
        // Swapping the two forms changes the request's bytes, so the replay
        // conflicts as it does in the daemon.
        #expect(try await refusalStatus(client, submitTaskCommand("cmd-forms", attachments: both.reversed())) == 400)
        #expect(try await client.submitCommand(body: .json(command)).ok.body.json.record.asSubmitTask.task_id != "")
    }

    @Test func uploadAttachmentRefusesABodyThatDoesNotHashToItsDigest() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let digest = "sha256:" + String(repeating: "0", count: 64)
        guard
            case .unprocessableContent = try await client.uploadAttachment(
                path: .init(digest: digest), body: .binary(HTTPBody(Data("other".utf8))))
        else {
            Issue.record("expected 422 for a mismatched body")
            return
        }
    }

    @Test func taskTimelineRecordsEachLineVersionTheMockWrites() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let lines: [Components.Schemas.TaskLineInput] = [
            .init(role: .implementer, selection: UsageFixtures.agentSelection("claude-secondary")),
            .init(role: .reviewer, selection: UsageFixtures.agentSelection("codex-primary")),
        ]
        let submit = submitTaskCommand("cmd-lines", lines: lines)
        let taskID = try await client.submitCommand(body: .json(submit)).ok.body.json.record.asSubmitTask.task_id
        func lineEvents() async throws -> [Components.Schemas.TaskEvent] {
            try await client.getTaskTimeline(path: .init(task_id: taskID)).ok.body.json.events
                .filter { $0.kind == .task_line_set }
        }
        // The whole event is compared, so every detail the daemon leaves null
        // (run_id, campaign_id, and the rest) must be null here too.
        // The mock writes only selections, so no event names an agent.
        func expected(
            lineID: String, role: Components.Schemas.TaskLineRole, selection: Components.Schemas.TaskLineSelection?,
            version: Int, source: Components.Schemas.TaskLineSource,
            superseded: Components.Schemas.TaskLineSelection?, at: Date
        ) -> Components.Schemas.TaskEvent {
            .init(
                line: .init(
                    value1: .init(
                        line_id: lineID, role: role, agent: nil, selection: selection.map { .init(value1: $0) },
                        version: version, source: source, superseded_agent: nil,
                        superseded_selection: superseded.map { .init(value1: $0) }, provenance: nil)),
                kind: .task_line_set, recorded_at: at)
        }
        func change(_ commandID: String, agent: String?) async throws -> Components.Schemas.TaskLine? {
            let command = Components.Schemas.ClientCommand(
                command_id: commandID, device_id: "device-1",
                payload: .change_task_line(
                    .init(
                        kind: .change_task_line, task_id: taskID, role: .implementer,
                        selection: agent.map { .init(value1: UsageFixtures.agentSelection($0)) })))
            let result = try await client.submitCommand(body: .json(command)).ok.body.json
            guard case .change_task_line(let record) = result.record else {
                Issue.record("expected a change_task_line record")
                return nil
            }
            return record.line?.value1
        }

        // Events at one instant have no promised order, so match by role.
        let task = try #require(
            try await client.getSyncBootstrap().ok.body.json.tasks.first { $0.task.id == taskID }?.task)
        let submitted = try await lineEvents()
        #expect(submitted.count == 2)
        for line in task.task_lines {
            #expect(
                submitted.contains(
                    expected(
                        lineID: line.id, role: line.role, selection: line.selection?.value1, version: 1,
                        source: .submit_task, superseded: nil, at: line.set_at)))
        }

        // A change records version 2, superseding the submitted agent.
        let v2 = try #require(try await change("cmd-v2", agent: "claude-primary"))
        var events = try await lineEvents()
        #expect(events.count == 3)
        #expect(
            events.contains(
                expected(
                    lineID: v2.id, role: .implementer, selection: UsageFixtures.agentSelection("claude-primary"),
                    version: 2,
                    source: .client_line_change, superseded: UsageFixtures.agentSelection("claude-secondary"),
                    at: v2.set_at)))

        // A clear records a version with no agent; setting the role again
        // supersedes nothing.
        #expect(try await change("cmd-v3", agent: nil) == nil)
        #expect(try await change("cmd-v4", agent: "claude-secondary") != nil)
        events = try await lineEvents()
        let implementer = events.compactMap { $0.line?.value1 }.filter { $0.role == .implementer }
            .sorted { $0.version < $1.version }
        try #require(implementer.map(\.version) == [1, 2, 3, 4])
        #expect(
            implementer[2].selection == nil
                && implementer[2].superseded_selection?.value1 == UsageFixtures.agentSelection("claude-primary"))
        #expect(
            implementer[3].selection?.value1 == UsageFixtures.agentSelection("claude-secondary")
                && implementer[3].superseded_selection == nil)

        // The line the role already has, a replayed change, and a replayed
        // submit record nothing.
        _ = try await change("cmd-same", agent: "claude-secondary")
        _ = try await change("cmd-v2", agent: "claude-primary")
        _ = try await client.submitCommand(body: .json(submit))
        let after = try await lineEvents()
        #expect(after.count == events.count && Set(after) == Set(events))
    }

    @Test func submitTaskReplaysReorderedLinesAndConflictsOnChangedOnes() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let lines: [Components.Schemas.TaskLineInput] = [
            .init(role: .implementer, selection: UsageFixtures.agentSelection("claude-secondary")),
            .init(role: .reviewer, selection: UsageFixtures.agentSelection("codex-primary")),
        ]
        let first = try await client.submitCommand(body: .json(submitTaskCommand("cmd-1", lines: lines)))
            .ok.body.json
        let replay = try await client.submitCommand(
            body: .json(submitTaskCommand("cmd-1", lines: lines.reversed()))
        ).ok.body.json
        #expect(replay == first)

        let changed: [Components.Schemas.TaskLineInput] = [
            .init(role: .implementer, selection: UsageFixtures.agentSelection("claude-primary")),
            .init(role: .reviewer, selection: UsageFixtures.agentSelection("codex-primary")),
        ]
        #expect(try await refusalStatus(client, submitTaskCommand("cmd-1", lines: changed)) == 400)
        #expect(try await refusalStatus(client, submitTaskCommand("cmd-1", lines: nil)) == 400)
    }

    /// The mock refuses a selection the catalog doesn't serve as the daemon
    /// does: 400 naming the field and its leg, never the selection's text,
    /// and no write. An enrollment with no discovery record checks shape only.
    @Test func lineCommandsRefuseAnUnservedSelectionByField() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let taskID = try #require(try await client.getSyncBootstrap().ok.body.json.tasks.first?.task.id)
        let discovered = UsageFixtures.readingCollectorID
        func message(_ command: Components.Schemas.ClientCommand) async throws -> String? {
            guard case .badRequest(let refusal) = try await client.submitCommand(body: .json(command)) else {
                return nil
            }
            return try refusal.body.json.message
        }
        func change(_ id: String, _ selection: Components.Schemas.TaskLineSelection) -> Components.Schemas.ClientCommand
        {
            .init(
                command_id: id, device_id: "device-1",
                payload: .change_task_line(
                    .init(
                        kind: .change_task_line, task_id: taskID, role: .implementer,
                        selection: .init(value1: selection))))
        }
        // The daemon checks the selection before it asks whether the role
        // runs, so a running role still refuses by field.
        await server.setTaskLineRoleRunning(taskID: taskID, role: .implementer, running: true)
        let before = try await client.getSyncRevision().ok.body.json.revision
        for (id, selection, field) in [
            (
                "unknown-enrollment", UsageFixtures.selection("enrollment-unlisted-x", "claude-opus", "high"),
                "selection.enrollment_id"
            ),
            ("unknown-model", UsageFixtures.selection(discovered, "claude-unlisted-x", "high"), "selection.model_id"),
            ("unknown-effort", UsageFixtures.selection(discovered, "claude-sonnet", "max"), "selection.effort"),
        ] {
            let text = try #require(try await message(change(id, selection)), "\(id) was not refused 400")
            #expect(text.hasPrefix("malformed command: \(field): "), "\(id): \(text)")
            #expect(!text.contains("unlisted-x") && !text.contains("sonnet"), "\(id) echoed the selection")
        }
        let submit = submitTaskCommand(
            "cmd-unserved",
            lines: [
                .init(role: .implementer, selection: UsageFixtures.agentSelection("claude-primary")),
                .init(role: .reviewer, selection: UsageFixtures.selection(discovered, "claude-unlisted-x", "high")),
            ])
        let refused = try #require(try await message(submit))
        #expect(refused.hasPrefix("malformed command: task_lines[1].selection.model_id: "))
        #expect(try await client.getSyncRevision().ok.body.json.revision == before)
        await server.setTaskLineRoleRunning(taskID: taskID, role: .implementer, running: false)

        // A resolved model names its entry; harness_default is always served;
        // an undiscovered enrollment takes any well-formed model and effort.
        for (id, selection) in [
            ("resolved", UsageFixtures.selection(discovered, "claude-opus-5-5", "max")),
            ("harness-default", UsageFixtures.selection(discovered, "claude-sonnet", "harness_default")),
            ("undiscovered", UsageFixtures.selection(UsageFixtures.readingSecondEnrollmentID, "any-model", "any")),
        ] {
            _ = try await client.submitCommand(body: .json(change(id, selection))).ok
        }
    }

    @Test func submitTaskRejectsAnEmptyRepeatedOrMalformedLineList() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        #expect(try await refusalStatus(client, submitTaskCommand("cmd-empty", lines: [])) == 400)
        let repeated: [Components.Schemas.TaskLineInput] = [
            .init(role: .reviewer, selection: UsageFixtures.agentSelection("codex-primary")),
            .init(role: .reviewer, selection: UsageFixtures.agentSelection("claude-primary")),
        ]
        #expect(try await refusalStatus(client, submitTaskCommand("cmd-repeat", lines: repeated)) == 400)
        let misnamed: [Components.Schemas.TaskLineInput] = [
            .init(role: .reviewer, selection: .init(enrollment_id: "codex primary", model_id: "gpt", effort: "high"))
        ]
        #expect(try await refusalStatus(client, submitTaskCommand("cmd-misnamed", lines: misnamed)) == 400)
        let bootstrap = try await client.getSyncBootstrap().ok.body.json
        #expect(!bootstrap.tasks.contains { $0.task.id.hasPrefix("task-submitted-") })
    }
}

extension Components.Schemas.CommandResult.recordPayload {
    fileprivate var asSubmitTask: Components.Schemas.TaskSubmissionRecord {
        guard case .submit_task(let record) = self else {
            preconditionFailure("expected a submit_task record")
        }
        return record
    }
}

extension MockServerTests {
    /// The mock holds question_answers to the daemon's rules
    /// (signet TestSubmitQuestionAnswersPolicy) and records the message the
    /// daemon renders, so the client's result-trust check accepts it.
    @Test func questionAnswersFollowTheDaemonsRules() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before = try await client.getAttentionItem(path: .init(item_id: "item-agent_question")).ok.body.json
        let label = try #require(before.item.agent_question?.value1.decisions.first?.options.last?.label)

        func command(
            _ id: String, action: Components.Schemas.Action = .answer_and_retry,
            answers: [Components.Schemas.QuestionAnswer], note: String
        ) -> Components.Schemas.ClientCommand {
            var command = Self.command(id: id, against: before, action: action)
            command.payload.asDecision.question_answers = answers
            command.payload.asDecision.message = note
            if action == .answer_and_retry {
                command.payload.asDecision.answer_route = .init(value1: .retry_implementation)
            }
            return command
        }
        for (name, refused) in [
            ("empty set", command("cmd-qa-empty", answers: [], note: "")),
            (
                "unknown label",
                command("cmd-qa-unknown", answers: [.init(decision_index: 0, option_label: "Neither")], note: "")
            ),
            (
                "past the decisions",
                command("cmd-qa-past", answers: [.init(decision_index: 1, option_label: label)], note: "")
            ),
            (
                "other without a note",
                command("cmd-qa-other", answers: [.init(decision_index: 0, option_label: nil)], note: " ")
            ),
            (
                "note over the limit",
                command(
                    "cmd-qa-long", answers: [.init(decision_index: 0, option_label: label)],
                    note: String(repeating: "n", count: Components.Schemas.QuestionAnswer.maxNoteBytes + 1))
            ),
            (
                "stop",
                command(
                    "cmd-qa-stop", action: .stop, answers: [.init(decision_index: 0, option_label: label)], note: "")
            ),
        ] {
            let output = try await client.submitCommand(body: .json(refused))
            #expect(output.refusalStatus == 400, "\(name): \(output)")
        }

        let accepted = try await client.submitCommand(
            body: .json(command("cmd-qa", answers: [.init(decision_index: 0, option_label: label)], note: ""))
        ).ok.body.json
        #expect(accepted.record.asDecision.message == "Decision 1: \(label)\n")
        #expect(accepted.record.asDecision.question_answers == [.init(decision_index: 0, option_label: label)])

        // A daemon that doesn't list the feature predates the member.
        let older = MockServer()
        await older.setHealthFeatures(MockServer.servedFeatures.filter { $0 != .question_option_answers })
        let olderClient = APIClientFactory.mock(server: older)
        let unserved = try await olderClient.submitCommand(
            body: .json(command("cmd-qa-older", answers: [.init(decision_index: 0, option_label: label)], note: "")))
        #expect(unserved.refusalStatus == 400)
    }
}
