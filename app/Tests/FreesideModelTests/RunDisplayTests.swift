import Foundation
import FreesideAPI
import Testing

@testable import FreesideModel

@Suite struct RunDisplayTests {
    @Test func labelsFallBackWithoutDisplayNames() {
        let now = RunFixtures.screenshotInstant
        var run = RunFixtures.defaultRuns()[0].run
        run.created_at = nil
        run.last_activity_at = nil
        run.display_names = nil
        #expect(RunDisplay.title(run) == "Verification · Round 1")
        #expect(RunDisplay.metaLine(run, now: now) == "freeside")
        run.display_names = .init(
            value1: .init(
                project: .init(text: "Project name", source: .name), task: .init(text: "#12", source: .name)))
        #expect(RunDisplay.metaLine(run, now: now) == "Project name · #12")
        run.display_names?.value1.project.text = ""
        run.display_names?.value1.task.text = ""
        #expect(RunDisplay.metaLine(run, now: now) == "freeside")
    }

    @Test func titleFallsBackToTheProjectWithoutStages() {
        var run = RunFixtures.defaultRuns()[0].run
        run.stages = []
        #expect(RunDisplay.title(run) == "freeside")
    }

    /// The observed #1184 case: a run submitted on day 1 whose last
    /// observation lands on day 2 sorts above a run submitted later on day 2
    /// with an earlier last observation. That is the comparator working as
    /// designed, so the order is pinned.
    @Test func lateObservationLiftsAnEarlierStartedRunAndTheCardsShowIt() {
        let now = MetaLineClock.now
        var runs = MetaLineClock.threeRuns()
        runs[0].run.created_at = MetaLineClock.instant(day: 4, hour: 14, minute: 25)
        runs[0].run.last_activity_at = MetaLineClock.instant(day: 6, hour: 3, minute: 1)
        runs[1].run.created_at = MetaLineClock.instant(day: 6, hour: 2, minute: 26)
        runs[1].run.last_activity_at = MetaLineClock.instant(day: 6, hour: 2, minute: 49)
        runs[2].run.created_at = MetaLineClock.instant(day: 4, hour: 14, minute: 35)
        runs[2].run.last_activity_at = MetaLineClock.instant(day: 4, hour: 15, minute: 14)

        let ordered = RunDisplay.sortedRuns(runs.reversed())

        #expect(ordered.map(\.run.id) == runs.map(\.run.id))
        let activity = ordered.compactMap(\.run.last_activity_at)
        #expect(activity.count == runs.count)
        #expect(activity == activity.sorted(by: >))
        // Each card names the instant that decided its place, so the order
        // reads off the list rather than only out of the comparator.
        let shown = ordered.map { RunDisplay.metaLine($0.run, now: now) }
        #expect(Set(shown).count == shown.count)
    }

    @Test func lastActiveIsRelativeUnderADayAndDatedFromADayOn() throws {
        let now = MetaLineClock.now
        func shown(_ secondsAgo: TimeInterval) throws -> String {
            var run = try MetaLineClock.run()
            run.last_activity_at = now.addingTimeInterval(-secondsAgo)
            return RunDisplay.metaLine(run, now: now)
        }

        #expect(try shown(30 * 60) == "freeside · \(RunFixtures.retryTaskName.text) · last active 30m ago")
        #expect(try shown(86_400 - 60) == "freeside · \(RunFixtures.retryTaskName.text) · last active 23h ago")
        // The dated form's text is locale-dependent, so assert its shape.
        let dated = try shown(86_400)
        #expect(dated.hasPrefix("freeside · \(RunFixtures.retryTaskName.text) · last active "))
        #expect(!dated.hasSuffix(" ago"))
    }

    @Test func datedCardsSeparateTheSameClockTimeOnDifferentDays() throws {
        let now = MetaLineClock.now
        var earlier = try MetaLineClock.run()
        earlier.last_activity_at = MetaLineClock.instant(day: 4, hour: 15, minute: 14)
        var later = try MetaLineClock.run()
        later.last_activity_at = MetaLineClock.instant(day: 5, hour: 15, minute: 14)

        #expect(RunDisplay.metaLine(earlier, now: now) != RunDisplay.metaLine(later, now: now))
    }

    @Test func anUnobservedRunShowsNoTimeSegment() throws {
        let now = MetaLineClock.now
        var run = try MetaLineClock.run()
        run.last_activity_at = nil

        #expect(RunDisplay.metaLine(run, now: now) == "freeside · \(RunFixtures.retryTaskName.text)")
        #expect(RunDisplay.exactActivityTimestamp(run) == nil)
    }

    @Test func hoverCarriesTheExactActivityInstant() throws {
        var run = try MetaLineClock.run()
        let activity = MetaLineClock.instant(day: 6, hour: 3, minute: 1)
        run.last_activity_at = activity

        #expect(RunDisplay.exactActivityTimestamp(run) == activity.formatted(.iso8601))
    }

    /// One fixed clock and UTC instants for the meta-line and ordering
    /// tests, so neither the wall clock nor the host time zone can move
    /// a case across the 24-hour boundary.
    private enum MetaLineClock {
        /// Two days past the newest instant these tests use, so every
        /// fixed-date case lands on the dated side of the 24-hour boundary
        /// and the relative cases set their own offsets from here.
        static let now = instant(day: 8, hour: 14, minute: 0)

        /// 2026-09-01T00:00:00Z, offset arithmetically so the instants stay
        /// UTC whatever the host time zone is.
        private static let september = Date(timeIntervalSince1970: 1_788_220_800)

        static func instant(day: Int, hour: Int, minute: Int) -> Date {
            september.addingTimeInterval(
                TimeInterval((day - 1) * 86_400 + hour * 3_600 + minute * 60))
        }

        static func run() throws -> Components.Schemas.Run {
            try #require(RunFixtures.defaultRuns().first { $0.run.id == RunFixtures.activeRunID })
                .run
        }

        /// Three distinctly identified snapshots to order.
        static func threeRuns() -> [Components.Schemas.RunSnapshot] {
            (0..<3).map { index in
                var snapshot = RunFixtures.defaultRuns()[0]
                snapshot.run.id = "run-\(index)"
                return snapshot
            }
        }
    }

    @Test func stageRailFollowsExistingStagesAndOutcome() throws {
        let runs = RunFixtures.defaultRuns()
        func rail(_ id: String) throws -> [(String, DecisionStageRailPresentation.State)] {
            let run = try #require(runs.first { $0.run.id == id }).run
            return RunDisplay.stageRail(run).entries.map { ($0.title, $0.state) }
        }
        let known = ["Specification", "Implementation", "Review", "Verification"]

        let active = try rail(RunFixtures.activeRunID)
        #expect(active.map(\.0) == known)
        #expect(active.map(\.1) == [.pending, .completed, .completed, .current])

        let ready = try rail(RunFixtures.readyRunID)
        #expect(ready.map(\.0) == known)
        #expect(ready.map(\.1) == [.pending, .completed, .completed, .completed])
        #expect(
            RunDisplay.title(try #require(runs.first { $0.run.id == RunFixtures.readyRunID }).run)
                == "Verification · Round 1")

        let failed = try rail("run-oriole-121")
        #expect(failed.map(\.1) == [.pending, .pending, .pending, .failed])

        let completed = try rail(RunFixtures.completedRunID)
        #expect(completed.map(\.0) == known)
        #expect(completed.map(\.1) == [.pending, .completed, .completed, .completed])
        #expect(RunDisplay.title(RunFixtures.completedRun().run) == "Verification · Round 1")

        let legacy = try rail(RunFixtures.legacyRunID)
        #expect(legacy.map(\.1) == [.pending, .pending, .pending, .pending])
    }

    @Test func daemonShapedImplementStageIsTheImplementationStage() throws {
        var run = try #require(RunFixtures.defaultRuns().first { $0.run.id == RunFixtures.activeRunID }).run
        run.stages = run.stages.map { stage in
            var stage = stage
            stage.name = "implement"
            return stage
        }

        #expect(RunDisplay.title(run) == "Verification · Round 1")
        let rail = RunDisplay.stageRail(run)
        #expect(rail.entries.map(\.title) == ["Specification", "Implementation", "Review", "Verification"])
        #expect(rail.entries.map(\.state) == [.pending, .completed, .completed, .current])
    }

    @Test func stageRailMarksEarlierStagesCompletedAndSummarizesEveryDot() throws {
        var run = try #require(RunFixtures.defaultRuns().first { $0.run.id == RunFixtures.activeRunID }).run
        run.stages.insert(
            .init(id: "stage-spec", run_id: run.id, name: "specification", attempts: []), at: 0)
        let rail = RunDisplay.stageRail(run)

        #expect(rail.entries.map(\.state) == [.completed, .completed, .completed, .current])
        #expect(
            rail.summary
                == "Specification completed, Implementation completed, Review completed, Verification current")
    }

    @Test(arguments: [
        Components.Schemas.RunHoldReason.verification_findings, .trust_blocked, .base_advanced,
        .recipe_revoked, .scope_conflict, .publication_environment, .external_conflict,
        .verification_memory_limit,
    ])
    func publicationCycleHoldsAdvanceToVerification(hold: Components.Schemas.RunHoldReason) {
        var run = RunFixtures.defaultRuns()[0].run
        run.hold_reason = .init(value1: hold)

        #expect(RunDisplay.title(run) == "Verification · Round 1")
        #expect(RunDisplay.stageRail(run).entries.map(\.state) == [.pending, .completed, .completed, .current])
    }

    @Test(arguments: [
        Components.Schemas.RunHoldReason.operation_stopped, .admission_policy_refused,
        .input_unavailable, .identity_parallelism, .usage_pool_exhausted, .quota_window_exhausted,
        .machine_capacity,
    ])
    func preImplementationHoldsKeepImplementationCurrent(hold: Components.Schemas.RunHoldReason) {
        var run = RunFixtures.defaultRuns()[0].run
        run.hold_reason = .init(value1: hold)

        #expect(RunDisplay.title(run) == "Implementation · Round 2")
        #expect(RunDisplay.stageRail(run).entries.map(\.state) == [.pending, .current, .pending, .pending])
    }

    @Test func publicationSignalsTakePrecedenceOverEarlierHolds() {
        let cases:
            [(
                Components.Schemas.RunOutcome, Components.Schemas.RunMilestoneKind,
                DecisionStageRailPresentation.State
            )] = [
                (.completed, .invocation_started, .completed),
                (.published, .publication_blocked, .completed),
                (.pending, .work_unit_completed, .completed),
                (.pending, .publication_ready, .completed),
                (.failed, .publication_ready, .completed),
                (.pending, .publication_blocked, .current),
                (.blocked, .invocation_started, .current),
            ]
        for (outcome, milestone, state) in cases {
            var run = RunFixtures.defaultRuns()[0].run
            run.hold_reason = .init(value1: .admission_policy_refused)
            run.outcome = outcome
            run.latest_milestone = .init(value1: milestone)

            #expect(RunDisplay.title(run) == "Verification · Round 1")
            #expect(RunDisplay.stageRail(run).entries.map(\.state) == [.pending, .completed, .completed, state])
        }
    }

    @Test func verificationRoundsCountImplementationPassesInsteadOfAttempts() {
        var run = RunFixtures.refreshedHistoryRun().run
        run.stages[0].name = "implementation"
        run.stages.insert(.init(id: "spec", run_id: run.id, name: "specification", attempts: []), at: 0)

        #expect(RunDisplay.title(run) == "Verification · Round 2")
        run.latest_milestone = .init(value1: .invocation_started)
        #expect(RunDisplay.title(run) == "Implementation · Round 1")
        run.stages[run.stages.count - 1].attempts = []
        #expect(RunDisplay.title(run) == "Implementation")
    }

    /// A verification milestone places the run in Verification until its
    /// next writer starts (#3446).
    @Test func verificationMilestonesPlaceTheRunInVerification() {
        var run = RunFixtures.defaultRuns()[0].run
        run.hold_reason = nil
        run.outcome = .pending
        for milestone in [Components.Schemas.RunMilestoneKind.verification_started, .verification_passed] {
            run.latest_milestone = .init(value1: milestone)
            #expect(RunDisplay.title(run) == "Verification · Round 1")
        }
        run.latest_milestone = .init(value1: .verification_failed)
        #expect(RunDisplay.workflowPhase(run)?.stage == .verification)
        run.latest_milestone = .init(value1: .invocation_started)
        #expect(RunDisplay.workflowPhase(run)?.stage == .implementation)
    }

    /// A round in progress requested after the newest verification result
    /// reads as Review; a finished round, or one the result follows, doesn't.
    @Test func anOpenReviewRoundAfterTheNewestVerificationResultReadsAsReview() {
        let base = Date(timeIntervalSince1970: 1_786_502_400)
        let passed = Components.Schemas.RunMilestone(
            run_id: "run-1", kind: .verification_passed, invocation_id: "verify-1", recorded_at: base)
        let after = RunFixtures.reviewRound(.running, round: 2, requestedAt: base.addingTimeInterval(60))
        let before = RunFixtures.reviewRound(.pending, round: 2, requestedAt: base.addingTimeInterval(-60))
        let done = RunFixtures.reviewRound(.completed, round: 2, requestedAt: base.addingTimeInterval(60))

        #expect(RunDisplay.openReviewRound([done, after], milestones: [passed]) == 2)
        #expect(RunDisplay.openReviewRound([before], milestones: [passed]) == nil)
        #expect(RunDisplay.openReviewRound([done], milestones: [passed]) == nil)
        // A run that recorded no verification result: any round in progress.
        #expect(RunDisplay.openReviewRound([before], milestones: []) == 2)

        let run = RunFixtures.defaultRuns()[0].run
        #expect(
            RunDisplay.stageHeading(run, openReviewRound: 2).map { "\($0.label) · \($0.round ?? "")" }
                == "Review · Round 2")
    }

    @Test func nonProductionStagesKeepTheirRecordedPosition() {
        var run = RunFixtures.defaultRuns()[0].run
        run.stages[0].name = "publication"

        #expect(RunDisplay.workflowPhase(run) == nil)
        #expect(RunDisplay.title(run) == "Publication · Round 2")
        #expect(RunDisplay.stageRail(run).entries.map(\.state) == [.pending, .pending, .pending, .pending, .current])
        let specification = RunFixtures.handedOffSpecificationRun().run
        #expect(RunDisplay.workflowPhase(specification) == nil)
        #expect(RunDisplay.title(specification) == "Specification")
    }

    /// A specification invocation may be a research continuation or a
    /// Discuss reply, so more of them is no new round (#1462).
    @Test func specificationHeadingCountsNoInvocationRound() throws {
        var run = RunFixtures.handedOffSpecificationRun().run
        let attempt = try #require(run.stages[0].attempts.first)
        run.stages[0].attempts = (1...3).map { number in
            var next = attempt
            next.number = number
            next.invocation_id = "inv-spec-\(number)"
            return next
        }
        #expect(RunDisplay.stageHeading(run)?.label == "Specification")
        #expect(RunDisplay.stageHeading(run)?.round == nil)
        #expect(RunDisplay.title(run) == "Specification")
    }

    @Test func attemptIdentityResolvesSuccessorAndSuppressesStaleHold() throws {
        let runs = RunFixtures.defaultRuns()
        let active = try #require(runs.first { $0.run.id == RunFixtures.activeRunID }).run
        var parent = try #require(runs.first { $0.run.id == "run-freeside-656" }).run
        #expect(RunDisplay.identityLine(active, runs: runs) == "Attempt 2")
        #expect(RunDisplay.identityLine(parent, runs: runs) == "Attempt 1 · superseded by attempt 2")
        #expect(RunDisplay.identityLine(parent, runs: []) == "Attempt 1 · superseded by run-freeside-657")
        parent.hold_reason = .init(value1: .verification_findings)
        #expect(RunDisplay.secondaryLine(parent, runs: runs) == .supersession("Superseded by attempt 2"))
        #expect(RunDisplay.label(parent.outcome) == "Failed")
        var noCampaign = active
        noCampaign.campaign_id = nil
        noCampaign.attempt_number = nil
        #expect(RunDisplay.identityLine(noCampaign, runs: runs) == nil)
    }

    @Test func specificationHandoffUsesSourceFactsWithOrWithoutSuccessor() {
        let run = RunFixtures.handedOffSpecificationRun().run
        let runs = RunFixtures.defaultRuns()
        #expect(
            RunDisplay.identityLine(run, runs: runs)
                == "Specification · handed off to implementation (attempt 1)")
        #expect(
            RunDisplay.secondaryLine(run, runs: runs)
                == .supersession("Handed off to implementation (attempt 1)"))
        #expect(
            RunDisplay.identityLine(run, runs: [])
                == "Specification · handed off to implementation (run-freeside-654)")
        #expect(
            RunDisplay.secondaryLine(run)
                == .supersession("Handed off to implementation (run-freeside-654)"))
        let rail = RunDisplay.stageRail(run)
        #expect(rail.entries.map(\.state) == [.completed, .pending, .pending, .pending])
        #expect(rail.summary == "Specification completed, Implementation pending, Review pending, Verification pending")
    }

    @Test func handoffRequiresBoundCampaignSpecificationShape() {
        let bound = RunFixtures.handedOffSpecificationRun().run
        var unbound = bound
        unbound.superseded_by = nil
        unbound.lifecycle = .active
        unbound.outcome = .pending
        #expect(RunDisplay.identityLine(unbound, runs: []) == "Attempt 1")
        #expect(RunDisplay.secondaryLine(unbound) == .milestone("Run Submitted"))
        #expect(RunDisplay.stageRail(unbound).entries.first?.state == .current)

        var noCampaign = bound
        noCampaign.campaign_id = nil
        var noAttempt = bound
        noAttempt.attempt_number = nil
        var mixed = bound
        mixed.stages.append(.init(id: "implement", run_id: bound.id, name: "implement", attempts: []))
        var noStages = bound
        noStages.stages = []
        var active = bound
        active.lifecycle = .active
        var implementation = bound
        implementation.stages[0].name = "implement"
        for run in [noCampaign, noAttempt, mixed, noStages, active, implementation] {
            #expect(
                RunDisplay.secondaryLine(run, runs: RunFixtures.defaultRuns())
                    == .supersession("Superseded by attempt 1"))
            #expect(!(RunDisplay.identityLine(run, runs: []) ?? "").contains("handed off"))
        }
        // An equal-number successor on an implementation is still not a handoff.
        #expect(
            RunDisplay.identityLine(implementation, runs: RunFixtures.defaultRuns())
                == "Attempt 1 · superseded by attempt 1")
    }

    @Test func stageRailRespectsLifecycleWithoutInventingSuccess() {
        let outcomes: [(Components.Schemas.RunOutcome, DecisionStageRailPresentation.State)] = [
            (.pending, .pending), (.blocked, .pending), (.unobserved, .pending),
            (.failed, .failed), (.lost, .failed), (.completed, .completed), (.published, .completed),
            (.handed_off, .completed), (.stopped, .pending), (.abandoned, .pending),
        ]
        for (outcome, finishedState) in outcomes {
            for specification in [false, true] {
                var run =
                    specification
                    ? RunFixtures.handedOffSpecificationRun().run : RunFixtures.defaultRuns()[0].run
                run.lifecycle = .finished
                run.superseded_by = "successor"
                run.outcome = outcome
                let expected: DecisionStageRailPresentation.State =
                    specification && outcome == .pending ? .completed : finishedState
                let rail = RunDisplay.stageRail(run)
                let expectedStates: [DecisionStageRailPresentation.State] =
                    specification
                    ? [expected, .pending, .pending, .pending] : [.pending, .completed, .completed, expected]
                #expect(rail.entries.map(\.state) == expectedStates)
                #expect(!rail.entries.contains { $0.state == .current })
                #expect(!rail.summary.contains("current"))

                run.lifecycle = .active
                run.superseded_by = nil
                let activeState: DecisionStageRailPresentation.State =
                    outcome == .pending || outcome == .blocked ? .current : finishedState
                let activeStates: [DecisionStageRailPresentation.State] =
                    specification
                    ? [activeState, .pending, .pending, .pending] : [.pending, .completed, .completed, activeState]
                #expect(RunDisplay.stageRail(run).entries.map(\.state) == activeStates)
            }
        }
    }

    @Test func spendUsesAttentionCardWording() throws {
        let active = RunFixtures.defaultRuns()[0].run
        let cost = try #require(active.billable_cost_so_far?.value1)
        #expect(RunDisplay.spendLine(active) == "USD 8.50 across 1 invocation, still accruing")
        #expect(RunDisplay.spendLine(active) == AttentionDisplay.costSoFar(cost))
        #expect(RunDisplay.spendLine(RunFixtures.completedRun().run) == "USD 23.75 across 2 invocations")
        var absent = active
        absent.billable_cost_so_far = nil
        #expect(RunDisplay.spendLine(absent) == nil)
    }

    @Test func admissionFactsRenderAsTheAdmissionRecordedThem() {
        let writer = RunFixtures.writerAdmission("inv-1", at: RunFixtures.screenshotInstant)
        #expect(RunDisplay.admissionLine(writer) == "Claude Code · claude-opus-5-5 · effort high")
        let rows = RunDisplay.admissionRows(writer)
        #expect(
            rows.map(\.label) == [
                "Harness", "Model", "Effort", "Enrollment", "Selection", "Cost Owner", "Credential Mode",
                "Egress Profile", "Isolation Class", "Operating Mode",
            ])
        #expect(
            rows.map(\.value) == [
                "Claude Code", "claude-opus-5-5", "High", "anthropic-a/claude_code", "sha256:eeeeeeeeeeee…",
                "platform-team", "Subscription, contained", "Provider only",
                "Warded: fresh VM, read-only volume handoff", "Unattended",
            ])
    }

    /// A cordoned invocation names its class on the run page, so a cordoned
    /// run never reads as warded (`docs/plan.md` §5.7, Cordoned Runs).
    @Test func aCordonedInvocationReadsAsCordoned() throws {
        let active = try #require(RunFixtures.defaultTimelines().first { $0.run_id == RunFixtures.activeRunID })
        let admission = try #require(RunDisplay.admission(for: "inv-\(RunFixtures.activeRunID)-2", in: active))
        #expect(
            RunDisplay.admissionRows(admission).first { $0.label == "Isolation Class" }?.value
                == "Cordoned: host process on the owner's account")
    }

    /// An attempt's host in the line, the profile, and the fold: none for an
    /// admission without one or on the daemon's own host when that's the only
    /// one known, and one for every other (#2168).
    @Test(
        arguments: [
            (nil, true, nil, nil),
            ("daemon", false, nil, nil),
            ("daemon", true, "Daemon's host", "Daemon's host"),
            (ExecutionHostFixtures.studioID, true, "studio", "host studio"),
            // Not loaded, or no longer listed: its id.
            (ExecutionHostFixtures.studioID, false, ExecutionHostFixtures.studioID, "host h1a5c0de94b7e2f03"),
            ("h-removed", true, "h-removed", "host h-removed"),
        ] as [(String?, Bool, String?, String?)])
    func anAttemptNamesItsHost(id: String?, several: Bool, row: String?, phrase: String?) {
        let names = ExecutionHostNames(several ? ExecutionHostFixtures.hosts() : [MockServer.daemonHost])
        var writer = RunFixtures.writerAdmission("inv-1", at: RunFixtures.screenshotInstant)
        writer.execution_host_id = id
        let base = "Claude Code · claude-opus-5-5 · effort high"
        #expect(RunDisplay.admissionLine(writer, hosts: names) == phrase.map { "\(base) · \($0)" } ?? base)
        for rows in [
            RunDisplay.profileRows(writer, hosts: names), RunDisplay.admissionRows(writer, hosts: names),
            RunDisplay.admissionDetailRows(writer, hosts: names),
        ] {
            #expect(rows.first { $0.label == "Host" }?.value == row)
            #expect(rows.contains { $0.label == "Host" } == (row != nil))
        }
        // Under the isolation it belongs with.
        if row != nil {
            #expect(
                RunDisplay.admissionDetailRows(writer, hosts: names).map(\.label).suffix(3) == [
                    "Isolation Class", "Host", "Operating Mode",
                ])
        }
    }

    /// A cordoned attempt on another host never reads as the owner's
    /// account: it names that host's, or none when the host isn't known.
    @Test(
        arguments: [
            (nil, "Cordoned: host process on the owner's account"),
            ("daemon", "Cordoned: host process on the owner's account"),
            (ExecutionHostFixtures.atticID, "Cordoned: host process on the builder account"),
            ("h-removed", "Cordoned: host process"),
        ] as [(String?, String)])
    func aCordonedAttemptNamesItsHostsAccount(id: String?, label: String) {
        let names = ExecutionHostNames(ExecutionHostFixtures.hosts())
        var writer = RunFixtures.writerAdmission(
            "inv-1", at: RunFixtures.screenshotInstant, isolationClass: "cordoned_host_process")
        writer.execution_host_id = id
        #expect(
            RunDisplay.profileRows(writer, hosts: names).first { $0.label == "Isolation Class" }?.value == label)
        // A ward's label doesn't turn on the host.
        writer.isolation_class = "fresh_vm_read_only_volume_handoff"
        #expect(
            RunDisplay.profileRows(writer, hosts: names).first { $0.label == "Isolation Class" }?.value
                == "Warded: fresh VM, read-only volume handoff")
    }

    /// A fact the admission did not record reads as unavailable, never as a
    /// value from current configuration (#979).
    @Test func unrecordedAdmissionFactsReadUnavailable() {
        let legacy = RunFixtures.legacyAdmission("inv-1", at: RunFixtures.screenshotInstant)
        #expect(RunDisplay.admissionLine(legacy) == nil)
        let values = Dictionary(uniqueKeysWithValues: RunDisplay.admissionRows(legacy).map { ($0.label, $0.value) })
        for label in ["Harness", "Model", "Effort", "Enrollment", "Selection", "Cost Owner"] {
            #expect(values[label] == RunDisplay.unavailable)
        }
        #expect(values["Operating Mode"] == "Attended")
        #expect(values["Isolation Class"] == "Warded: fresh VM, read-only volume handoff")
        var unknown = legacy
        unknown.isolation_class = "future_backend"
        #expect(RunDisplay.admissionRows(unknown).first { $0.label == "Isolation Class" }?.value == "future_backend")
    }

    @Test func aReviewShowsItsIndependenceFromEachWritingRole() {
        let review = RunFixtures.reviewerAdmission(
            "review-1", at: RunFixtures.screenshotInstant, implementer: .differed, remediator: .unknown)
        let rows = RunDisplay.admissionRows(review)
        #expect(
            rows.filter { $0.label == "Independence" }.map(\.value) == [
                "Differed from implementer", "Unknown against remediator",
            ])
        // A review admission records no containment facts, so no class.
        #expect(rows.first { $0.label == "Credential Mode" }?.value == RunDisplay.unavailable)
        #expect(rows.first { $0.label == "Isolation Class" }?.value == RunDisplay.unavailable)
        #expect(rows.first { $0.label == "Enrollment" }?.value == "openai-a/codex_cli")
        #expect(rows.first { $0.label == "Selection" }?.value == "sha256:ffffffffffff…")
        var matched = review
        matched.independence = [.init(writing_role: .implementer, lineage: .matched)]
        #expect(RunDisplay.admissionRows(matched).last?.value == "Matched implementer")
    }

    @Test func aClampedEffortNamesWhatTheHarnessWasPassed() {
        var facts = RunFixtures.writerAdmission("inv-1", at: RunFixtures.screenshotInstant)
        facts.requested_effort = .init(value1: .max)
        facts.native_effort = "xhigh"
        #expect(RunDisplay.admissionRows(facts).first { $0.label == "Effort" }?.value == "Max (passed as xhigh)")
        facts.requested_effort = nil
        #expect(RunDisplay.admissionRows(facts).first { $0.label == "Effort" }?.value == "xhigh")
    }

    /// The fold leaves out what the summary line states, and keeps every
    /// other fact in `admissionRows` order (#3680).
    @Test func admissionDetailsLeaveOutWhatTheSummaryLineStates() {
        let writer = RunFixtures.writerAdmission("inv-1", at: RunFixtures.screenshotInstant)
        let rows = RunDisplay.admissionDetailRows(writer)
        #expect(
            rows.map(\.label) == [
                "Enrollment", "Selection", "Cost Owner", "Credential Mode", "Egress Profile", "Isolation Class",
                "Operating Mode",
            ])
        #expect(rows.map(\.value) == Array(RunDisplay.admissionRows(writer).dropFirst(3).map(\.value)))
        #expect(
            RunDisplay.admissionDetailsSummary(rows)
                == "enrollment · selection · cost owner · credential mode · 3 more")
    }

    /// A fact the summary line could not state stays in the fold as
    /// unavailable (#979).
    @Test func admissionDetailsKeepUnrecordedProfileFacts() {
        let legacy = RunFixtures.legacyAdmission("inv-1", at: RunFixtures.screenshotInstant)
        let rows = RunDisplay.admissionDetailRows(legacy)
        #expect(rows.map(\.label) == RunDisplay.admissionRows(legacy).map(\.label))
        #expect(rows.prefix(3).map(\.value) == Array(repeating: RunDisplay.unavailable, count: 3))
    }

    /// The summary line shows only the requested effort, so a clamp keeps
    /// its Effort row, and so does an effort recorded only by its native name.
    @Test func admissionDetailsKeepAnEffortTheSummaryLineDoesNotState() {
        var facts = RunFixtures.writerAdmission("inv-1", at: RunFixtures.screenshotInstant)
        facts.requested_effort = .init(value1: .max)
        facts.native_effort = "xhigh"
        #expect(
            RunDisplay.admissionDetailRows(facts).first { $0.label == "Effort" }?.value == "Max (passed as xhigh)")
        facts.requested_effort = nil
        #expect(RunDisplay.admissionDetailRows(facts).first { $0.label == "Effort" }?.value == "xhigh")
    }

    @Test func aReviewsAdmissionDetailsSummaryCountsItsIndependenceRows() {
        var review = RunFixtures.reviewerAdmission(
            "review-1", at: RunFixtures.screenshotInstant, implementer: .differed, remediator: .unknown)
        review.independence = [.init(writing_role: .implementer, lineage: .differed)]
        let rows = RunDisplay.admissionDetailRows(review)
        #expect(rows.last?.value == "Differed from implementer")
        #expect(
            RunDisplay.admissionDetailsSummary(rows)
                == "enrollment · selection · cost owner · credential mode · 4 more")
    }

    @Test func theLatestExecutionAdmissionSkipsReviewsAndOtherRoles() throws {
        let active = try #require(RunFixtures.defaultTimelines().first { $0.run_id == RunFixtures.activeRunID })
        #expect(
            RunDisplay.latestExecutionAdmission(active, role: .implementer)?.invocation_id
                == "inv-\(RunFixtures.activeRunID)-2")
        #expect(RunDisplay.latestExecutionAdmission(active, role: .specifier) == nil)
        #expect(RunDisplay.admission(for: "review-\(RunFixtures.activeRunID)-1", in: active)?.kind == .review)
        var reviewsOnly = active
        reviewsOnly.admissions.removeAll { $0.kind == .execution }
        #expect(RunDisplay.latestExecutionAdmission(reviewsOnly, role: .implementer) == nil)
        let refreshed = RunFixtures.refreshedHistoryTimeline()
        #expect(
            RunDisplay.latestExecutionAdmission(refreshed, role: .implementer)?.invocation_id
                == "inv-\(RunFixtures.refreshedRunID)-2")
    }

    @Test func outcomeVocabularyStaysUnchanged() {
        let cases: [(Components.Schemas.RunOutcome, String)] = [
            (.pending, "In Progress"), (.published, "Ready"), (.completed, "Merged"),
            (.failed, "Failed"), (.lost, "Lost"), (.blocked, "Blocked"), (.unobserved, "Not Observed"),
            (.handed_off, "Handed Off"), (.stopped, "Stopped"), (.abandoned, "Abandoned"),
        ]
        for (outcome, label) in cases { #expect(RunDisplay.label(outcome) == label) }
    }

    @Test func milestoneLabelNamesTheInvocationEnding() {
        // An invocation ending is not the task finishing, so the label must
        // not read as a finished task; every other kind keeps its raw name.
        #expect(RunDisplay.label(Components.Schemas.RunMilestoneKind.terminal_recorded) == "Invocation Ended")
        #expect(RunDisplay.label(Components.Schemas.RunMilestoneKind.publication_ready) == "Publication Ready")
        #expect(RunDisplay.label(Components.Schemas.RunMilestoneKind.work_unit_completed) == "Work Unit Completed")
    }

    @Test func harnessLabelNamesEachClient() {
        let cases: [(Components.Schemas.HarnessClientKind, String)] = [
            (.claude_code, "Claude Code"), (.codex_cli, "Codex CLI"),
            (.antigravity_cli, "Antigravity CLI"), (.unknown, "Unknown"),
        ]
        for (client, label) in cases { #expect(RunDisplay.label(client) == label) }
    }
}
