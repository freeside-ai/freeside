import Foundation
import OpenAPIRuntime
import Testing

@testable import FreesideAPI

/// Direct unit tests for the pure contract validators extracted from the
/// mock actor (#205). The transport-level suites reach these only as a
/// coarse HTTP 500/422, so any breach satisfies them; here each predicate
/// is pinned in isolation to the exact breach string it returns (and `nil`
/// for a valid input), so a regression that trips the wrong invariant, or
/// silently accepts a bad one, is caught at its source.
@Suite struct MockContractValidationTests {
    @Test func taskIdentityNameHistoryAndSourcesMatchDaemon() throws {
        let baseline = try #require(TaskFixtures.defaultTasks().first)
        // No default task is artifact-sourced, so none needs a served digest.
        for task in TaskFixtures.defaultTasks() {
            #expect(MockContractValidation.taskSnapshotBreach(task, serverRevision: 12, servedDigests: []) == nil)
        }
        let served: Set<String> = ["sha256:source-1"]
        var malformed = baseline
        malformed.task.display_names.task.source = .name
        #expect(
            MockContractValidation.taskSnapshotBreach(malformed, serverRevision: 12, servedDigests: [])
                == "invalid task name source")
        malformed = baseline
        malformed.task.run_ids.append(malformed.task.run_ids[0])
        #expect(
            MockContractValidation.taskSnapshotBreach(malformed, serverRevision: 12, servedDigests: [])
                == "invalid task run history")
        malformed = baseline
        malformed.task.current_position?.value1.run_id = "other-run"
        #expect(
            MockContractValidation.taskSnapshotBreach(malformed, serverRevision: 12, servedDigests: [])
                == "invalid task position")
        malformed = TaskFixtures.artifactSourced(baseline, artifactID: "source-1", digest: "sha256:source-1")
        #expect(MockContractValidation.taskSnapshotBreach(malformed, serverRevision: 12, servedDigests: served) == nil)
        malformed = TaskFixtures.artifactSourced(baseline, artifactID: "", digest: "sha256:source-1")
        #expect(
            MockContractValidation.taskSnapshotBreach(malformed, serverRevision: 12, servedDigests: served)
                == "empty task source artifact")
        malformed = TaskFixtures.artifactSourced(baseline, artifactID: "source-1", digest: "")
        #expect(
            MockContractValidation.taskSnapshotBreach(malformed, serverRevision: 12, servedDigests: served)
                == "empty task source digest")
        malformed = TaskFixtures.artifactSourced(baseline, artifactID: "source-1", digest: "sha256:unserved")
        #expect(
            MockContractValidation.taskSnapshotBreach(malformed, serverRevision: 12, servedDigests: served)
                == "task source digest not served")
        malformed.task.source = .init(
            value1: .issue_subject(
                .init(
                    kind: .issue_subject, work_item_artifact_digest: "sha256:source-1",
                    issue_subject: .init(repo: "owner/repo", repository_id: 123, issue_number: 42))))
        #expect(
            MockContractValidation.taskSnapshotBreach(malformed, serverRevision: 12, servedDigests: served)
                == "mixed task source arms")
        malformed.task.source = .init(
            value1: .issue_subject(
                .init(
                    kind: .issue_subject, issue_subject: .init(repo: "owner/repo", repository_id: 123, issue_number: 42)
                )))
        #expect(
            MockContractValidation.taskSnapshotBreach(malformed, serverRevision: 12, servedDigests: [])
                == "task issue differs from its intake issue")
        malformed.task.issue = .init(value1: .init(repo: "owner/repo", repository_id: 123, issue_number: 42))
        #expect(MockContractValidation.taskSnapshotBreach(malformed, serverRevision: 12, servedDigests: []) == nil)
        malformed.task.source = .init(
            value1: .issue_subject(
                .init(
                    kind: .issue_subject, issue_subject: .init(repo: "owner/repo", repository_id: 0, issue_number: 42)))
        )
        #expect(
            MockContractValidation.taskSnapshotBreach(malformed, serverRevision: 12, servedDigests: [])
                == "invalid task issue source")
        // A submitted task may carry the issue its text named; a task with no
        // source carries none.
        let submittedIssue = Components.Schemas.IssueSubjectRef(repo: "owner/repo", repository_id: 123, issue_number: 7)
        malformed = TaskFixtures.artifactSourced(
            baseline, artifactID: "source-1", digest: "sha256:source-1", issue: submittedIssue)
        #expect(MockContractValidation.taskSnapshotBreach(malformed, serverRevision: 12, servedDigests: served) == nil)
        malformed.task.issue = .init(value1: .init(repo: "owner/repo", repository_id: 0, issue_number: 7))
        #expect(
            MockContractValidation.taskSnapshotBreach(malformed, serverRevision: 12, servedDigests: served)
                == "invalid task issue")
        malformed.task.source = nil
        malformed.task.issue = .init(value1: submittedIssue)
        #expect(
            MockContractValidation.taskSnapshotBreach(malformed, serverRevision: 12, servedDigests: [])
                == "task issue without a source")
    }

    @Test func taskSubjectBindsItsIdentity() {
        var item = AttentionFixtures.fixture(type: .spec_approval).item
        item.subject = .task(.init(subject_type: .task, subject_id: "task-1", task_id: "task-1"))
        #expect(MockContractValidation.itemValidityBreach(item) == nil)
        item.subject = .task(.init(subject_type: .task, subject_id: "task-1", task_id: "task-2"))
        #expect(MockContractValidation.itemValidityBreach(item) == "invalid task subject")
    }

    /// The held-work finding (#3026) is a task-subject health notice the
    /// daemon could raise, so the screenshots draw a valid item.
    @Test func heldWorkFixtureIsAValidItem() {
        let item = AttentionFixtures.heldWorkSystemHealth().item
        #expect(MockContractValidation.itemValidityBreach(item) == nil)
        #expect(MockContractValidation.itemPolicyBreach(item) == nil)
    }

    @Test func taskTimelineMilestonesMatchDaemonValidation() throws {
        for source in RunFixtures.defaultTimelines() {
            #expect(MockContractValidation.taskTimelineObservationsBreach(source) == nil)
        }
        let source = try #require(RunFixtures.defaultTimelines().first { $0.run_id == RunFixtures.activeRunID })
        var invalid = source
        invalid.milestones[0].run_id = "another-run"
        #expect(MockContractValidation.taskTimelineObservationsBreach(invalid) == "milestone names another run")
        for invocation: String? in [nil, ""] {
            invalid = source
            invalid.milestones[0].invocation_id = invocation
            #expect(MockContractValidation.taskTimelineObservationsBreach(invalid) == "missing milestone invocation")
        }
        invalid = source
        invalid.milestones[0].recorded_at = daemonZeroInstant
        #expect(MockContractValidation.taskTimelineObservationsBreach(invalid) == "zero milestone instant")
        invalid = source
        invalid.milestones[0].terminal = .init(value1: .completed)
        #expect(
            MockContractValidation.taskTimelineObservationsBreach(invalid) == "milestone details disagree with kind")
        for kind: Components.Schemas.RunMilestoneKind in [
            .terminal_recorded, .execution_outcome_recorded, .publication_blocked,
        ] {
            invalid = source
            invalid.milestones[0].kind = kind
            #expect(
                MockContractValidation.taskTimelineObservationsBreach(invalid) == "milestone details disagree with kind"
            )
        }
        for status in Components.Schemas.ObservedInvocationStatus.allCases {
            invalid = source
            invalid.milestones[0].kind = .terminal_recorded
            invalid.milestones[0].terminal = .init(value1: status)
            let expected =
                status == .pending || status == .running ? "milestone terminal is not concluded or gone" : nil
            #expect(MockContractValidation.taskTimelineObservationsBreach(invalid) == expected)
        }
    }

    @Test func taskTimelineHoldSpansMatchDaemonValidation() throws {
        let source = try #require(RunFixtures.defaultTimelines().first { $0.hold != nil })
        var invalid = source
        invalid.hold?.value1.run_id = "another-run"
        #expect(MockContractValidation.taskTimelineObservationsBreach(invalid) == "hold names another run")
        invalid = source
        invalid.hold?.value1.invocation_id = ""
        #expect(MockContractValidation.taskTimelineObservationsBreach(invalid) == "empty hold invocation")
        invalid.hold?.value1.invocation_id = nil
        #expect(MockContractValidation.taskTimelineObservationsBreach(invalid) == nil)
        for first in [true, false] {
            invalid = source
            if first {
                invalid.hold?.value1.first_observed_at = daemonZeroInstant
            } else {
                invalid.hold?.value1.last_observed_at = daemonZeroInstant
            }
            #expect(MockContractValidation.taskTimelineObservationsBreach(invalid) == "zero hold instant")
        }
        invalid = source
        invalid.hold?.value1.last_observed_at = try #require(source.hold).value1.first_observed_at.addingTimeInterval(
            -1)
        #expect(MockContractValidation.taskTimelineObservationsBreach(invalid) == "hold span reads backwards")
    }

    @Test func taskTimelineCompletionRequiresRecordedMilestone() throws {
        let source = try #require(RunFixtures.defaultTimelines().first { $0.completion != nil })
        var invalid = source
        invalid.completion?.value1.pr_number = 0
        #expect(MockContractValidation.taskTimelineObservationsBreach(invalid) == "invalid task completion fact")
        invalid = source
        invalid.completion?.value1.merge_commit_sha = ""
        #expect(MockContractValidation.taskTimelineObservationsBreach(invalid) == "invalid task completion fact")
        invalid = source
        invalid.completion?.value1.recorded_at = daemonZeroInstant
        #expect(MockContractValidation.taskTimelineObservationsBreach(invalid) == "invalid task completion fact")
        invalid = source
        invalid.completion?.value1.pr_reference?.value1.repo = "repo"
        #expect(
            MockContractValidation.taskTimelineObservationsBreach(invalid) == "invalid completion pr_reference repo")
        invalid = source
        invalid.completion?.value1.pr_reference?.value1.number += 1
        #expect(
            MockContractValidation.taskTimelineObservationsBreach(invalid)
                == "completion pr_reference names another pull request")
        // An older daemon serves no reference; that is not a breach.
        invalid = source
        invalid.completion?.value1.pr_reference = nil
        #expect(MockContractValidation.taskTimelineObservationsBreach(invalid) == nil)
        invalid = source
        invalid.completion?.value1.recorded_at += 1
        #expect(
            MockContractValidation.taskTimelineObservationsBreach(invalid)
                == "completion fact disagrees with milestones")
        invalid = source
        invalid.milestones.removeAll { $0.kind == .work_unit_completed }
        #expect(
            MockContractValidation.taskTimelineObservationsBreach(invalid)
                == "completion fact disagrees with milestones")
        invalid = source
        invalid.completion = nil
        #expect(MockContractValidation.taskTimelineObservationsBreach(invalid) == "completion milestone has no fact")
    }

    /// The mock serves the hold history on every run timeline and task
    /// timeline run, and clocks on each one with a milestone, as this daemon
    /// does (#3236); one fixture run has both a cleared hold and a current
    /// one.
    @Test func servedRunTimeMatchesDaemonValidation() async throws {
        let server = MockServer()
        for source in RunFixtures.defaultTimelines() {
            let timeline = try #require(await server.runTimeline(id: source.run_id))
            #expect(timeline.hold_history != nil)
            #expect(timeline.clocks != nil || timeline.milestones.isEmpty)
            #expect(MockContractValidation.runTimeBreach(timeline) == nil)
        }
        for task in TaskFixtures.defaultTasks() {
            let timeline = try #require(try await server.taskTimeline(id: task.task.id))
            for run in timeline.sections.flatMap(\.runs) {
                #expect(run.hold_history != nil)
                #expect(run.clocks != nil || run.milestones.isEmpty)
            }
        }
        let held = try #require(await server.runTimeline(id: RunFixtures.activeRunID))
        let history = try #require(held.hold_history)
        #expect(history.count == 2 && history[0].cleared_at != nil && history[1].cleared_at == nil)

        var invalid = held
        invalid.hold_history?[0].run_id = "another-run"
        #expect(MockContractValidation.runTimeBreach(invalid) == "hold history names another run")
        invalid = held
        invalid.hold_history?[1].reason = .machine_capacity
        #expect(MockContractValidation.runTimeBreach(invalid) == "current hold disagrees with the last hold span")
        invalid = held
        invalid.hold_history?[1].cleared_at = held.hold?.value1.last_observed_at
        #expect(MockContractValidation.runTimeBreach(invalid) == "current hold disagrees with the last hold span")
        invalid = held
        invalid.hold = nil
        #expect(MockContractValidation.runTimeBreach(invalid) == "current hold disagrees with the last hold span")
        invalid = held
        invalid.hold_history?[0].cleared_at = nil
        #expect(MockContractValidation.runTimeBreach(invalid) == "open hold span is not the last")
        invalid = held
        invalid.hold_history?[0].cleared_at = held.hold_history?[0].first_observed_at
        #expect(MockContractValidation.runTimeBreach(invalid) == "hold span reads backwards")
        invalid = held
        invalid.clocks?.value1.active_seconds = (held.clocks?.value1.elapsed_seconds ?? 0) + 1
        #expect(MockContractValidation.runTimeBreach(invalid) == "active time exceeds elapsed time")
        invalid = held
        invalid.hold_history = nil
        #expect(MockContractValidation.runTimeBreach(invalid) == "missing hold history")
        invalid = held
        invalid.clocks = nil
        #expect(MockContractValidation.runTimeBreach(invalid) == "missing clocks")
    }

    /// A work-hours response breaks the contract when its dates skip or
    /// start elsewhere, when a day's or the totals' classes exceed the
    /// elapsed time, or when held reasons exceed the held time.
    @Test func workHoursBreaches() async throws {
        let server = MockServer()
        await server.setWorkHours(project: WorkStatusFixtures.project, days: WorkStatusFixtures.workHoursDays())
        let hours = try #require(
            await server.workHours(
                .init(from: "2026-08-10", days: 2, timeZoneName: "UTC", timeZone: .gmt, projectID: nil)))
        #expect(MockContractValidation.workHoursBreach(hours, from: "2026-08-10", days: 2) == nil)
        #expect(
            MockContractValidation.workHoursBreach(hours, from: "2026-08-09", days: 2)
                == "work hours dates don't run consecutively from from")
        var invalid = hours
        invalid.days.swapAt(0, 1)
        #expect(
            MockContractValidation.workHoursBreach(invalid, from: "2026-08-10", days: 2)
                == "work hours dates don't run consecutively from from")
        invalid = hours
        invalid.days[0].other_seconds += 1
        #expect(
            MockContractValidation.workHoursBreach(invalid, from: "2026-08-10", days: 2)
                == "work hours classes exceed elapsed time")
        invalid = hours
        invalid.totals.agent_working_seconds += 1
        #expect(
            MockContractValidation.workHoursBreach(invalid, from: "2026-08-10", days: 2)
                == "work hours classes exceed elapsed time")
        invalid = hours
        invalid.days[0].held_by_reason[0].seconds += 1
        #expect(
            MockContractValidation.workHoursBreach(invalid, from: "2026-08-10", days: 2)
                == "held reasons exceed held time")
        invalid = hours
        invalid.totals.held_by_reason[0].seconds += 1
        #expect(
            MockContractValidation.workHoursBreach(invalid, from: "2026-08-10", days: 2)
                == "held reasons exceed held time")
    }

    /// The mock's clocks follow the daemon's definition: the active run's
    /// first attempt works from minute 2 to its export at 18, its
    /// verification from 18 to its failure at 19, and the second attempt
    /// from 21 to the timeline's as_of at 35, still working.
    @Test func servedClocksFollowTheDaemonDefinition() async throws {
        let timeline = try #require(await MockServer().runTimeline(id: RunFixtures.activeRunID))
        let clocks = try #require(timeline.clocks?.value1)
        #expect(clocks.ended_at == nil)
        #expect(clocks.elapsed_seconds == 35 * 60)
        #expect(clocks.active_seconds == 16 * 60 + 1 * 60 + 14 * 60)
        #expect(
            clocks.active_intervals.map(\.ended_at) == [
                clocks.started_at.addingTimeInterval(18 * 60), clocks.started_at.addingTimeInterval(19 * 60), nil,
            ])
    }

    /// The port matches `TestRunClocksOf` in the daemon on the cases that
    /// order milestones unusually: overlap and nesting, an ending recorded
    /// after another start, an invocation ended by the next start, a finished
    /// run's unended invocation, and an ending at an earlier instant.
    @Test func clocksMatchTheDaemonCases() {
        let t0 = Date(timeIntervalSince1970: 1_786_502_400)
        func at(_ seconds: TimeInterval) -> Date { t0.addingTimeInterval(seconds) }
        func milestone(
            _ kind: Components.Schemas.RunMilestoneKind, _ invocation: String, _ seconds: TimeInterval
        ) -> Components.Schemas.RunMilestone {
            .init(
                run_id: "run-1", kind: kind, invocation_id: invocation,
                terminal: kind == .terminal_recorded ? .init(value1: .completed) : nil, recorded_at: at(seconds))
        }
        func submitted(_ seconds: TimeInterval) -> Components.Schemas.RunMilestone {
            milestone(.run_submitted, "submit", seconds)
        }
        func started(_ invocation: String, _ seconds: TimeInterval) -> Components.Schemas.RunMilestone {
            milestone(.invocation_started, invocation, seconds)
        }
        func exported(_ invocation: String, _ seconds: TimeInterval) -> Components.Schemas.RunMilestone {
            milestone(.execution_export_recorded, invocation, seconds)
        }
        struct Case {
            let milestones: [Components.Schemas.RunMilestone]
            let finished: Bool
            let elapsed: Int64
            let active: Int64
            let ends: [Date?]
        }
        let cases = [
            Case(
                milestones: [
                    submitted(0), started("inv-1", 10), started("inv-2", 12), exported("inv-1", 30),
                    started("inv-3", 14), exported("inv-3", 20), exported("inv-2", 35),
                ],
                finished: false, elapsed: 60, active: 25, ends: [at(30), at(35), at(20)]),
            Case(
                milestones: [submitted(0), started("inv-1", 10), started("inv-2", 30), exported("inv-2", 40)],
                finished: false, elapsed: 60, active: 30, ends: [at(30), at(40)]),
            Case(
                milestones: [submitted(0), started("inv-1", 10), milestone(.publication_ready, "inv-pub", 50)],
                finished: true, elapsed: 50, active: 40, ends: [at(50)]),
            Case(
                milestones: [submitted(0), started("inv-1", 20), exported("inv-1", 15)],
                finished: false, elapsed: 60, active: 0, ends: [at(20)]),
        ]
        for testCase in cases {
            let clocks = MockRunTime.clocks(testCase.milestones, finished: testCase.finished, asOf: at(60))
            #expect(clocks?.elapsed_seconds == testCase.elapsed)
            #expect(clocks?.active_seconds == testCase.active)
            #expect(clocks?.active_intervals.map(\.ended_at) == testCase.ends)
        }
    }

    @Test func runOutcomesMatchDaemonValidation() throws {
        for timeline in RunFixtures.defaultTimelines() {
            #expect(MockContractValidation.runOutcomesBreach(timeline.outcomes) == nil)
        }
        #expect(MockContractValidation.runOutcomesBreach(nil) == "missing outcome list")
        let source = RunFixtures.readyOutcomes
        #expect(Set(source.posts.map(\.state)) == [.completed, .capped])
        var invalid = source
        invalid.posts[0].issue_number = nil
        #expect(
            MockContractValidation.runOutcomesBreach(invalid) == "outcome post issue disagrees with its state")
        invalid = source
        invalid.posts[1].comment_id = nil
        #expect(
            MockContractValidation.runOutcomesBreach(invalid) == "outcome post comment disagrees with its state")
        invalid = source
        invalid.posts[2].notice = nil
        #expect(MockContractValidation.runOutcomesBreach(invalid) == "capped outcome post has no notice")
        invalid = source
        invalid.posts[2].refusal_reason = nil
        #expect(
            MockContractValidation.runOutcomesBreach(invalid) == "outcome post refusal disagrees with its state")
        invalid = source
        invalid.posts.append(.init(effect_kind: .issue_comment, finding_id: "finding-x", state: .unreadable))
        #expect(MockContractValidation.runOutcomesBreach(invalid) == "unreadable outcome post carries details")
        invalid = source
        invalid.findings[0].disposition = .unknown
        #expect(MockContractValidation.runOutcomesBreach(invalid) == "outcome finding was not set aside")
        invalid = source
        invalid.findings[0].reason = String(repeating: "a", count: 4097)
        #expect(MockContractValidation.runOutcomesBreach(invalid) == "outcome finding text over its bound")
    }

    @Test func taskCreationInstantMatchesDaemonValidation() throws {
        var invalid = try #require(TaskFixtures.defaultTasks().first)
        invalid.task.created_at = daemonZeroInstant
        #expect(
            MockContractValidation.taskSnapshotBreach(invalid, serverRevision: 12, servedDigests: [])
                == "zero task creation instant")
    }

    @Test func runSubjectRequiresTaskIdentityEvenWithoutRedundantRunID() {
        var item = AttentionFixtures.fixture(type: .spec_approval).item
        for runID: String? in [nil, "run-1"] {
            for taskID: String? in [nil, "", "task-1"] {
                item.subject = .run(
                    .init(subject_type: .run, subject_id: "run-1", run_id: runID, task_id: taskID))
                #expect(
                    MockContractValidation.itemValidityBreach(item)
                        == (taskID == "task-1" ? nil : "invalid run task_id"))
            }
        }
    }

    @Test func proposalSubjectCarriesTaskIdentityOnlyWhenRunScoped() {
        var item = AttentionFixtures.fixture(type: .spec_approval).item
        for taskID: String? in [nil, "", "task-1"] {
            item.subject = .proposal_batch(
                .init(subject_type: .proposal_batch, subject_id: "batch-1", run_id: "run-1", task_id: taskID))
            #expect(
                MockContractValidation.itemValidityBreach(item)
                    == (taskID == "task-1" ? nil : "invalid run-scoped proposal task_id"))
            item.subject = .proposal_batch(
                .init(subject_type: .proposal_batch, subject_id: "batch-1", task_id: taskID))
            #expect(
                MockContractValidation.itemValidityBreach(item)
                    == (taskID == nil ? nil : "unscoped task_id"))
        }
    }

    @Test func runAttemptLineageMatchesDaemonValidation() {
        let snapshot = RunFixtures.defaultRuns().first {
            $0.run.id == RunFixtures.activeRunID
        }!
        #expect(
            MockContractValidation.runSnapshotBreach(snapshot, serverRevision: 12) == nil)

        var missingReason = snapshot
        missingReason.run.attempt_reason = nil
        #expect(
            MockContractValidation.runSnapshotBreach(missingReason, serverRevision: 12)
                == "inconsistent production attempt lineage")

        var noncontiguous = snapshot
        noncontiguous.run.stages[0].attempts[1].number = 3
        #expect(
            MockContractValidation.runSnapshotBreach(noncontiguous, serverRevision: 12)
                == "invalid stage attempt")
    }

    @Test func runHoldUsagePoolIsPresentExactlyBesidePoolExhaustion() {
        let held = RunFixtures.defaultRuns().first {
            $0.run.id == RunFixtures.activeRunID
        }!
        #expect(held.run.hold_reason?.value1 == .verification_findings)
        #expect(held.run.hold_usage_pool == nil)

        var otherReasonWithPool = held
        otherReasonWithPool.run.hold_usage_pool = "pool-shared"
        #expect(
            MockContractValidation.runSnapshotBreach(otherReasonWithPool, serverRevision: 12)
                == "hold_usage_pool does not match hold_reason")

        var noHoldWithPool = held
        noHoldWithPool.run.hold_reason = nil
        noHoldWithPool.run.hold_usage_pool = "pool-shared"
        #expect(
            MockContractValidation.runSnapshotBreach(noHoldWithPool, serverRevision: 12)
                == "hold_usage_pool does not match hold_reason")

        var parked = held
        parked.run.hold_reason = .init(value1: .usage_pool_exhausted)
        #expect(
            MockContractValidation.runSnapshotBreach(parked, serverRevision: 12)
                == "hold_usage_pool does not match hold_reason")
        parked.run.hold_usage_pool = "pool-shared"
        #expect(MockContractValidation.runSnapshotBreach(parked, serverRevision: 12) == nil)
        parked.run.hold_usage_pool = ""
        #expect(
            MockContractValidation.runSnapshotBreach(parked, serverRevision: 12)
                == "empty hold_usage_pool")
    }

    // MARK: - itemValidityBreach

    @Test func validItemHasNoBreach() {
        let item = AttentionFixtures.fixture(type: .spec_approval).item
        #expect(MockContractValidation.itemValidityBreach(item) == nil)
    }

    @Test func evidenceMetadataBreachesNameTheFailedInvariant() throws {
        // The fixture carries valid §5.15 evidence and claim metadata.
        let clean = AttentionFixtures.fixture(type: .spec_approval).item
        #expect(MockContractValidation.itemValidityBreach(clean) == nil)

        // Evidence rides the run channel: a claim-sourced artifact is corrupt.
        var evidenceSourceMismatch = clean
        evidenceSourceMismatch.evidence_snapshot[0].metadata.source = .claim
        #expect(
            MockContractValidation.itemValidityBreach(evidenceSourceMismatch)
                == "evidence artifact art-log-spec_approval metadata source is not run")

        var negativeEvidenceSize = clean
        negativeEvidenceSize.evidence_snapshot[0].metadata.size_bytes = -1
        #expect(
            MockContractValidation.itemValidityBreach(negativeEvidenceSize)
                == "negative evidence metadata size_bytes")

        // Claims ride the claim channel: a run-sourced claim is corrupt.
        var claimSourceMismatch = clean
        claimSourceMismatch.agent_claims[0].metadata.source = .run
        #expect(
            MockContractValidation.itemValidityBreach(claimSourceMismatch)
                == "claim \(clean.agent_claims[0].label) metadata source is not claim")

        var negativeClaimSize = clean
        negativeClaimSize.agent_claims[0].metadata.size_bytes = -1
        #expect(
            MockContractValidation.itemValidityBreach(negativeClaimSize)
                == "negative claim metadata size_bytes")

        // An inline text claim's media type must equal its metadata media type.
        var textMediaMismatch = clean
        let specIndex = textMediaMismatch.agent_claims.firstIndex { $0.text != nil }
        textMediaMismatch.agent_claims[try #require(specIndex)].metadata.media_type = .text_sol_plain
        #expect(
            MockContractValidation.itemValidityBreach(textMediaMismatch)
                == "claim text media_type disagrees with metadata media_type")
    }

    @Test func capabilityManifestOffersUseTheDaemonCanonicalDigest() {
        let executionFailure = AttentionFixtures.fixture(type: .execution_failure).item
        #expect(MockContractValidation.itemValidityBreach(executionFailure) == nil)

        var forged = executionFailure
        forged.execution_failure?.value1.offered_manifests?[0].digest =
            MockContractValidation.sha256Digest(of: "descriptive label only")
        #expect(
            MockContractValidation.itemValidityBreach(forged)
                == "invalid execution_failure capability manifests")
    }

    /// domain.validateAlternateAgents: the action and its offers come
    /// together, sorted by enrollment, on a run's failure card.
    @Test func alternateAgentOffersComeWithTheirAction() {
        let quota = AttentionFixtures.quotaFailure().item
        #expect(MockContractValidation.itemValidityBreach(quota) == nil)

        var unoffered = quota
        unoffered.requested_decision.removeAll { $0 == .retry_with_alternate_agent }
        #expect(
            MockContractValidation.itemValidityBreach(unoffered)
                == "retry_with_alternate_agent does not match alternate_agents")
        var unsorted = quota
        unsorted.alternate_agents?.insert(
            .init(
                enrollment: "enrollment-zzz", pool: "codex-pool", harness: .codex_cli, model: "gpt-test",
                qualification: .different_pool), at: 0)
        #expect(MockContractValidation.itemValidityBreach(unsorted) == "invalid alternate_agents")
    }

    @Test func recommendationAndDecisionSurfaceBreachesNameTheFailedInvariant() {
        let finding = AttentionFixtures.fixture(type: .finding_adjudication).item
        #expect(MockContractValidation.itemValidityBreach(finding) == nil)

        var zeroEpoch = finding
        zeroEpoch.decision_surface.epoch = 0
        #expect(
            MockContractValidation.itemValidityBreach(zeroEpoch)
                == "non-positive decision_surface epoch")

        var emptySurfaceDigest = finding
        emptySurfaceDigest.decision_surface.digest = ""
        #expect(
            MockContractValidation.itemValidityBreach(emptySurfaceDigest)
                == "empty decision_surface digest")

        var unoffered = finding
        unoffered.recommendation?.value1.action = .approve
        #expect(
            MockContractValidation.itemValidityBreach(unoffered)
                == "recommendation action is not offered")

        var emptyReason = finding
        emptyReason.recommendation?.value1.reason = ""
        #expect(
            MockContractValidation.itemValidityBreach(emptyReason)
                == "empty recommendation reason")

        var noVariant = finding
        noVariant.recommendation?.value1.provenance.agent_judgment = nil
        #expect(
            MockContractValidation.itemValidityBreach(noVariant)
                == "recommendation provenance does not have exactly one variant")

        var twoVariants = finding
        twoVariants.recommendation?.value1.provenance.daemon_policy = .init(
            value1: .init(rule_digest: "sha256:rule", input_digest: "sha256:input"))
        #expect(
            MockContractValidation.itemValidityBreach(twoVariants)
                == "recommendation provenance does not have exactly one variant")

        var wrongVariant = finding
        wrongVariant.recommendation?.value1.source = .daemon_policy
        #expect(
            MockContractValidation.itemValidityBreach(wrongVariant)
                == "recommendation source and provenance disagree")

        var emptyAgentField = finding
        emptyAgentField.recommendation?.value1.provenance.agent_judgment?.value1.invocation_id = ""
        #expect(
            MockContractValidation.itemValidityBreach(emptyAgentField)
                == "empty agent-judgment recommendation field")

        var unboundArtifact = finding
        unboundArtifact.recommendation?.value1.provenance.agent_judgment?.value1.artifact_digest =
            "sha256:unbound"
        #expect(
            MockContractValidation.itemValidityBreach(unboundArtifact)
                == "recommendation artifact is not bound to the item")

        var daemonPolicy = AttentionFixtures.fixture(type: .spec_approval).item
        daemonPolicy.recommendation = .init(
            value1: .init(
                action: .approve,
                reason: "Use the deterministic default.",
                source: .daemon_policy,
                provenance: .init(
                    daemon_policy: .init(
                        value1: .init(rule_digest: "", input_digest: "sha256:input")))))
        #expect(
            MockContractValidation.itemValidityBreach(daemonPolicy)
                == "empty daemon-policy recommendation digest")

        var projectPolicy = AttentionFixtures.fixture(type: .spec_approval).item
        projectPolicy.recommendation = .init(
            value1: .init(
                action: .approve,
                reason: "Apply the resolved project policy.",
                source: .project_policy,
                provenance: .init(
                    project_policy: .init(
                        value1: .init(
                            policy_key: "",
                            resolved_policy_digest: "sha256:policy",
                            application_digest: "sha256:application")))))
        #expect(
            MockContractValidation.itemValidityBreach(projectPolicy)
                == "empty project-policy recommendation field")
    }

    @Test func healthPostureIsExplicitAndTypeScoped() {
        let fixture = AttentionFixtures.fixture(type: .system_health).item
        #expect(fixture.posture?.value1 == .advisory)
        #expect(MockContractValidation.itemValidityBreach(fixture) == nil)

        var missing = fixture
        missing.posture = nil
        #expect(
            MockContractValidation.itemValidityBreach(missing)
                == "system_health item lacks posture")

        var wrongType = AttentionFixtures.fixture(type: .spec_approval).item
        wrongType.posture = .init(value1: .blocking)
        #expect(
            MockContractValidation.itemValidityBreach(wrongType)
                == "posture on a non-system_health item")

        var supersededAdvisory = fixture
        supersededAdvisory.blocking_supersession = .init(
            value1: .init(kind: .backup_encryption_waiver, repository_id: 42))
        #expect(
            MockContractValidation.itemValidityBreach(supersededAdvisory)
                == "blocking_supersession on an advisory system_health item")
    }

    @Test func pullRequestReferenceIsExactAndTypeScoped() {
        let fixture = AttentionFixtures.fixture(type: .ready_for_final_review).item
        #expect(fixture.pr_reference?.value1.repo == "owner/repo")
        #expect(fixture.pr_reference?.value1.number == 123)
        #expect(MockContractValidation.itemValidityBreach(fixture) == nil)

        var missing = fixture
        missing.pr_reference = nil
        #expect(
            MockContractValidation.itemValidityBreach(missing)
                == "ready_for_final_review item lacks pr_reference")

        var wrongType = AttentionFixtures.fixture(type: .spec_approval).item
        wrongType.pr_reference = fixture.pr_reference
        #expect(
            MockContractValidation.itemValidityBreach(wrongType)
                == "pr_reference on an item that is neither ready_for_final_review nor publish_blocked")

        // A hold may carry the reference or not: it is optional there.
        var hold = AttentionFixtures.fixture(type: .publish_blocked).item
        #expect(MockContractValidation.itemValidityBreach(hold) == nil)
        hold.pr_reference = fixture.pr_reference
        #expect(MockContractValidation.itemValidityBreach(hold) == nil)
        hold.pr_reference?.value1.number = 0
        #expect(
            MockContractValidation.itemValidityBreach(hold)
                == "non-positive pr_reference number")

        var invalidRepo = fixture
        invalidRepo.pr_reference?.value1.repo = "owner/../repo"
        #expect(
            MockContractValidation.itemValidityBreach(invalidRepo)
                == "invalid pr_reference repo")

        var invalidNumber = fixture
        invalidNumber.pr_reference?.value1.number = 0
        #expect(
            MockContractValidation.itemValidityBreach(invalidNumber)
                == "non-positive pr_reference number")
    }

    @Test func readinessSummaryIsReadyScopedAndLegacyOptional() {
        let clean = AttentionFixtures.fixture(type: .ready_for_final_review).item
        #expect(MockContractValidation.itemValidityBreach(clean) == nil)
        #expect(clean.readiness?.value1._class == .ready_clean)

        let degraded = AttentionFixtures.degradedReady().item
        #expect(MockContractValidation.itemValidityBreach(degraded) == nil)

        var legacy = clean
        legacy.readiness = nil
        legacy.readiness_detail = nil
        #expect(MockContractValidation.itemValidityBreach(legacy) == nil)

        var emptyDigest = clean
        emptyDigest.readiness?.value1.evaluation_set_digest = ""
        #expect(
            MockContractValidation.itemValidityBreach(emptyDigest)
                == "empty readiness evaluation_set_digest")

        var wrongType = AttentionFixtures.fixture(type: .spec_approval).item
        wrongType.readiness = clean.readiness
        #expect(
            MockContractValidation.itemValidityBreach(wrongType)
                == "readiness on a non-ready_for_final_review item")
    }

    @Test func singleFindingAdjudicationFixturesAreValid() {
        for route in [Components.Schemas.AdjudicationRoute.remediate, .park_revision, .park_separate_work] {
            #expect(
                MockContractValidation.itemValidityBreach(
                    AttentionFixtures.findingAdjudicationFixture(route: route).item) == nil)
        }
    }

    @Test func readinessDetailIsBoundToReadinessAndTheHead() {
        let clean = AttentionFixtures.fixture(type: .ready_for_final_review).item
        #expect(MockContractValidation.itemValidityBreach(clean) == nil)
        #expect(MockContractValidation.itemValidityBreach(AttentionFixtures.degradedReady().item) == nil)
        #expect(MockContractValidation.itemValidityBreach(AttentionFixtures.staleReady().item) == nil)

        var legacy = clean
        legacy.readiness_detail = nil
        #expect(MockContractValidation.itemValidityBreach(legacy) == nil)

        var wrongType = AttentionFixtures.fixture(type: .spec_approval).item
        wrongType.readiness_detail = clean.readiness_detail
        #expect(
            MockContractValidation.itemValidityBreach(wrongType)
                == "readiness_detail on a non-ready_for_final_review item")

        var withoutSummary = clean
        withoutSummary.readiness = nil
        #expect(
            MockContractValidation.itemValidityBreach(withoutSummary)
                == "readiness_detail without readiness")

        var digestMismatch = clean
        digestMismatch.readiness_detail?.value1.evaluation_set_digest = "sha256:other"
        #expect(
            MockContractValidation.itemValidityBreach(digestMismatch)
                == "readiness_detail evaluation_set_digest disagrees with readiness")

        var headMismatch = clean
        headMismatch.readiness_detail?.value1.candidate_head = "feedface"
        #expect(
            MockContractValidation.itemValidityBreach(headMismatch)
                == "readiness_detail candidate_head disagrees with pr_head_sha")

        var classMismatch = AttentionFixtures.degradedReady().item
        classMismatch.readiness?.value1._class = .ready_clean
        #expect(
            MockContractValidation.itemValidityBreach(classMismatch)
                == "readiness_detail class disagrees with readiness")

        var blocked = AttentionFixtures.degradedReady().item
        blocked.readiness_detail?.value1.requirements[3].waiver = nil
        #expect(
            MockContractValidation.itemValidityBreach(blocked)
                == "readiness_detail implies blocked")

        var proofOnFailure = clean
        proofOnFailure.readiness_detail?.value1.requirements[0].state = .failed
        #expect(
            MockContractValidation.itemValidityBreach(proofOnFailure)
                == "readiness_detail proof disagrees with its state")

        var waiverOnPass = clean
        waiverOnPass.readiness_detail?.value1.requirements[0].waiver = .init(
            value1: .init(
                id: "waiver-1", dimension: "repo_change_policy",
                authority: .explicit_human_approval, granted_at: AttentionFixtures.createdInstant))
        #expect(
            MockContractValidation.itemValidityBreach(waiverOnPass)
                == "readiness_detail waiver on an ineligible requirement")

        var emptyProof = clean
        emptyProof.readiness_detail?.value1.requirements[0].proof_recipe_digest = .init(value1: "")
        #expect(
            MockContractValidation.itemValidityBreach(emptyProof)
                == "empty readiness_detail proof_recipe_digest")

        var zeroGrant = AttentionFixtures.degradedReady().item
        zeroGrant.readiness_detail?.value1.requirements[3].waiver?.value1.granted_at = Date(
            timeIntervalSince1970: -62_135_596_800)
        #expect(
            MockContractValidation.itemValidityBreach(zeroGrant)
                == "zero readiness_detail waiver granted_at")

        var unordered = clean
        unordered.readiness_detail?.value1.requirements.reverse()
        #expect(
            MockContractValidation.itemValidityBreach(unordered)
                == "readiness_detail requirements out of key order")
    }

    /// domain.ReadinessDetail.validateHandoff: the tip and merge the handoff
    /// checked agree with the bound base and the candidate head, and a detail
    /// recorded before they existed carries neither.
    @Test func readinessDetailHandoffAgreesWithBaseAndHead() {
        let clean = AttentionFixtures.fixture(type: .ready_for_final_review).item
        var moved = clean
        moved.readiness_detail = .init(
            value1: AttentionFixtures.movedTipReadinessDetail(head: clean.pr_head_sha))
        #expect(MockContractValidation.itemValidityBreach(moved) == nil)
        var legacy = clean
        legacy.readiness_detail?.value1.handoff_tip = nil
        #expect(MockContractValidation.itemValidityBreach(legacy) == nil)

        let cases: [(String, (inout Components.Schemas.ReadinessDetail) -> Void)] = [
            ("readiness_detail handoff_merge without handoff_tip", { $0.handoff_tip = nil }),
            ("empty readiness_detail handoff_tip", { $0.handoff_tip = "" }),
            ("readiness_detail handoff_tip moved without handoff_merge", { $0.handoff_merge = nil }),
            (
                "readiness_detail handoff_merge at an unchanged tip",
                {
                    $0.handoff_tip = $0.base.base_sha
                    $0.handoff_merge?.base_sha = $0.base.base_sha
                }
            ),
            ("empty readiness_detail handoff_merge", { $0.handoff_merge?.merge_sha = "" }),
            (
                "readiness_detail handoff_merge repeats a commit",
                { $0.handoff_merge?.merge_sha = $0.candidate_head }
            ),
            (
                "readiness_detail handoff_merge disagrees with handoff_tip or candidate_head",
                { $0.handoff_merge?.base_sha = "0badf00d" }
            ),
            (
                "readiness_detail handoff_merge disagrees with handoff_tip or candidate_head",
                { $0.handoff_merge?.head_sha = "0badf00d" }
            ),
        ]
        for (breach, mutate) in cases {
            var item = moved
            if var detail = item.readiness_detail?.value1 {
                mutate(&detail)
                item.readiness_detail = .init(value1: detail)
            }
            #expect(MockContractValidation.itemValidityBreach(item) == breach)
        }
    }

    @Test func reviewYieldHistoryIsTypeScopedConsistentAndLegacyOptional() {
        let ready = AttentionFixtures.fixture(type: .ready_for_final_review).item
        #expect(MockContractValidation.itemValidityBreach(ready) == nil)
        let diminishing = AttentionFixtures.fixture(type: .review_diminishing_returns).item
        #expect(MockContractValidation.itemValidityBreach(diminishing) == nil)

        for fixture in [ready, diminishing] {
            var legacy = fixture
            legacy.yield_history = nil
            #expect(MockContractValidation.itemValidityBreach(legacy) == nil)
        }

        for type in AttentionFixtures.phase1Types
        where type != .ready_for_final_review && type != .review_diminishing_returns {
            var wrongType = AttentionFixtures.fixture(type: type).item
            wrongType.yield_history = ready.yield_history
            #expect(
                MockContractValidation.itemValidityBreach(wrongType)
                    == "yield_history on an unsupported item type")
        }

        var inconsistent = ready
        inconsistent.yield_history?.value1.rounds[1].recurring_findings = 0
        #expect(
            MockContractValidation.itemValidityBreach(inconsistent)
                == "inconsistent review yield totals")

        var wrongTerminal = ready
        wrongTerminal.yield_history?.value1.terminal_outcome = .findings
        #expect(
            MockContractValidation.itemValidityBreach(wrongTerminal)
                == "review yield terminal outcome disagrees with final round")
    }

    @Test func reviewYieldDiffMetricsMirrorTheDomainPairValidation() throws {
        let diminishing = AttentionFixtures.fixture(type: .review_diminishing_returns).item
        #expect(MockContractValidation.itemValidityBreach(diminishing) == nil)
        let lastIndex = try #require(diminishing.yield_history?.value1.rounds.indices.last)

        var absent = diminishing
        absent.yield_history?.value1.rounds[lastIndex].diff_metrics = nil
        #expect(MockContractValidation.itemValidityBreach(absent) == nil)

        var negative = diminishing
        negative.yield_history?.value1.rounds[lastIndex].diff_metrics?.round.additions = -1
        #expect(
            MockContractValidation.itemValidityBreach(negative)
                == "invalid review yield diff_metrics")

        var emptyBase = diminishing
        emptyBase.yield_history?.value1.rounds[lastIndex].diff_metrics?.cumulative.base_sha = ""
        #expect(
            MockContractValidation.itemValidityBreach(emptyBase)
                == "invalid review yield diff_metrics")

        var splitHeads = diminishing
        splitHeads.yield_history?.value1.rounds[lastIndex].diff_metrics?.round.head_sha = "feedface"
        #expect(
            MockContractValidation.itemValidityBreach(splitHeads)
                == "review yield diff_metrics heads disagree")

        // Round 1's pairs share a base, so they must be one comparison.
        var disagreeing = diminishing
        disagreeing.yield_history?.value1.rounds[0].diff_metrics?.round.additions += 1
        #expect(
            MockContractValidation.itemValidityBreach(disagreeing)
                == "review yield diff_metrics pairs disagree over one comparison")
    }

    @Test func reviewYieldDriftVerdictIsRefusedOnTheLastRound() throws {
        for type in [
            Components.Schemas.AttentionType.ready_for_final_review, .review_diminishing_returns,
        ] {
            let item = AttentionFixtures.fixture(type: type).item
            #expect(MockContractValidation.itemValidityBreach(item) == nil)
            let lastIndex = try #require(item.yield_history?.value1.rounds.indices.last)

            for verdict in Components.Schemas.DriftVerdict.allCases {
                var onLast = item
                onLast.yield_history?.value1.rounds[lastIndex].drift_verdict = verdict
                #expect(
                    MockContractValidation.itemValidityBreach(onLast)
                        == "review yield drift_verdict on the last round")

                var onFirst = item
                onFirst.yield_history?.value1.rounds[0].drift_verdict = verdict
                #expect(MockContractValidation.itemValidityBreach(onFirst) == nil)
            }

            var unaudited = item
            for index in try #require(unaudited.yield_history?.value1.rounds.indices) {
                unaudited.yield_history?.value1.rounds[index].drift_verdict = nil
            }
            #expect(MockContractValidation.itemValidityBreach(unaudited) == nil)
        }
    }

    @Test func itemValidityBreachNamesTheFailedInvariant() {
        var empty = AttentionFixtures.fixture(type: .spec_approval).item
        empty.id = ""
        #expect(MockContractValidation.itemValidityBreach(empty) == "empty id")

        var noProject = AttentionFixtures.fixture(type: .spec_approval).item
        noProject.project_id = ""
        #expect(MockContractValidation.itemValidityBreach(noProject) == "empty project_id")

        var zeroVersion = AttentionFixtures.fixture(type: .spec_approval).item
        zeroVersion.item_version = 0
        #expect(MockContractValidation.itemValidityBreach(zeroVersion) == "non-positive item_version")

        var zeroCreatedAt = AttentionFixtures.fixture(type: .spec_approval).item
        zeroCreatedAt.created_at = daemonZeroInstant
        #expect(MockContractValidation.itemValidityBreach(zeroCreatedAt) == "zero created_at")

        // A head-bound evidence artifact must name the same head as the
        // item; only the item's head moves here, so the binding diverges.
        var headMismatch = AttentionFixtures.fixture(type: .spec_approval).item
        headMismatch.pr_head_sha = "deadbeef"
        #expect(
            MockContractValidation.itemValidityBreach(headMismatch)
                == "head-bound evidence names a different head than the item")

        // A second evidence entry reusing the first's id trips the
        // duplicate check inside the evidence loop.
        var duplicateEvidence = AttentionFixtures.fixture(type: .spec_approval).item
        duplicateEvidence.evidence_snapshot.append(duplicateEvidence.evidence_snapshot[0])
        #expect(
            MockContractValidation.itemValidityBreach(duplicateEvidence)
                == "duplicate evidence artifact id")

        // artifact_digests must be the sorted, deduplicated union of every
        // rendered digest; dropping one breaks the canonical-union invariant.
        var wrongUnion = AttentionFixtures.fixture(type: .spec_approval).item
        wrongUnion.artifact_digests = []
        #expect(
            MockContractValidation.itemValidityBreach(wrongUnion)
                == "artifact_digests is not the canonical union of rendered digests")
    }

    @Test func specificationRevisionFactsAreBoundAndTypeScoped() throws {
        let fixture = AttentionFixtures.revisedSpecification().item
        #expect(MockContractValidation.itemValidityBreach(fixture) == nil)

        var unaddressed = fixture
        let emptyDigest = MockContractValidation.addressalsDigest([])
        unaddressed.spec_revision?.value1.claimed_addressals = []
        unaddressed.spec_revision?.value1.addressals_digest = emptyDigest
        let unaddressedClaim = try #require(
            unaddressed.agent_claims.firstIndex { $0.label == "Addressals" })
        unaddressed.agent_claims[unaddressedClaim].digest = emptyDigest
        unaddressed.artifact_digests = Array(
            Set(
                unaddressed.evidence_snapshot.map(\.digest)
                    + unaddressed.agent_claims.map(\.digest))
        ).sorted()
        #expect(MockContractValidation.itemValidityBreach(unaddressed) == nil)

        var wrongType = fixture
        wrongType._type = .agent_question
        #expect(
            MockContractValidation.itemValidityBreach(wrongType)
                == "spec_revision facts on a different item type")

        var tamperedComment = fixture
        tamperedComment.spec_revision?.value1.prior_comments[0].body = "Different feedback"
        #expect(
            MockContractValidation.itemValidityBreach(tamperedComment)
                == "invalid spec_revision comment")

        var unknownAddressal = fixture
        unknownAddressal.spec_revision?.value1.claimed_addressals[0].comment_id = "unknown"
        #expect(
            MockContractValidation.itemValidityBreach(unknownAddressal)
                == "invalid spec_revision addressal")

        var tamperedClaim = fixture
        let claimIndex = try #require(
            tamperedClaim.agent_claims.firstIndex { $0.label == "Addressals" })
        tamperedClaim.agent_claims[claimIndex].digest = "sha256:different"
        tamperedClaim.artifact_digests = Array(
            Set(
                tamperedClaim.evidence_snapshot.map(\.digest)
                    + tamperedClaim.agent_claims.map(\.digest))
        ).sorted()
        #expect(
            MockContractValidation.itemValidityBreach(tamperedClaim)
                == "spec_revision Addressals claim mismatch")
    }

    @Test func reviewRecoveryBindingIsExactAndTypeScoped() {
        let fixture = AttentionFixtures.fixture(type: .review_contradiction).item
        #expect(MockContractValidation.itemValidityBreach(fixture) == nil)

        var missing = fixture
        missing.review_recovery_binding = nil
        #expect(
            MockContractValidation.itemValidityBreach(missing)
                == "review_contradiction item lacks review_recovery_binding")

        var wrongType = AttentionFixtures.fixture(type: .spec_approval).item
        wrongType.review_recovery_binding = fixture.review_recovery_binding
        #expect(
            MockContractValidation.itemValidityBreach(wrongType)
                == "review_recovery_binding on a non-review_contradiction item")

        var empty = fixture
        empty.review_recovery_binding?.value1.invocation_id = ""
        #expect(
            MockContractValidation.itemValidityBreach(empty)
                == "empty review_recovery_binding field")

        var zeroRound = fixture
        zeroRound.review_recovery_binding?.value1.round = 0
        #expect(
            MockContractValidation.itemValidityBreach(zeroRound)
                == "non-positive review recovery round")

        var wrongHead = fixture
        wrongHead.pr_head_sha = "deadbeef"
        #expect(
            MockContractValidation.itemValidityBreach(wrongHead)
                == "review recovery binding disagrees with item subject or head")
    }

    @Test func reviewConfigurationRecoveryIsExactAndTypeScoped() {
        let fixture = AttentionFixtures.fixture(type: .review_configuration).item
        #expect(MockContractValidation.itemValidityBreach(fixture) == nil)

        var missing = fixture
        missing.review_configuration_recovery = nil
        #expect(
            MockContractValidation.itemValidityBreach(missing)
                == "review_configuration item lacks review_configuration_recovery")

        var wrongType = AttentionFixtures.fixture(type: .spec_approval).item
        wrongType.review_configuration_recovery = fixture.review_configuration_recovery
        #expect(
            MockContractValidation.itemValidityBreach(wrongType)
                == "review_configuration_recovery on a non-review_configuration item")

        var empty = fixture
        empty.review_configuration_recovery?.value1.superseded_profile_digest = ""
        #expect(
            MockContractValidation.itemValidityBreach(empty)
                == "empty review_configuration_recovery field")

        var zeroRound = fixture
        zeroRound.review_configuration_recovery?.value1.round = 0
        #expect(
            MockContractValidation.itemValidityBreach(zeroRound)
                == "non-positive review configuration recovery round")

        var zeroRepository = fixture
        zeroRepository.review_configuration_recovery?.value1.repository_id = 0
        #expect(
            MockContractValidation.itemValidityBreach(zeroRepository)
                == "non-positive review configuration recovery repository_id")

        var wrongHead = fixture
        wrongHead.pr_head_sha = "deadbeef"
        #expect(
            MockContractValidation.itemValidityBreach(wrongHead)
                == "review configuration recovery disagrees with item subject or head")
    }

    @Test func codexReenrollmentRecoveryIsExactAndTypeScoped() {
        let fixture = AttentionFixtures.fixture(type: .system_health).item
        #expect(MockContractValidation.itemValidityBreach(fixture) == nil)

        var wrongType = AttentionFixtures.fixture(type: .spec_approval).item
        wrongType.codex_reenrollment_recovery_binding =
            fixture.codex_reenrollment_recovery_binding
        #expect(
            MockContractValidation.itemValidityBreach(wrongType)
                == "codex_reenrollment_recovery_binding on a non-system_health item")

        var empty = fixture
        empty.codex_reenrollment_recovery_binding?.value1.auth_store_digest = ""
        #expect(
            MockContractValidation.itemValidityBreach(empty)
                == "empty codex_reenrollment_recovery_binding field")

        var zeroFence = fixture
        zeroFence.codex_reenrollment_recovery_binding?.value1.lease_fence = 0
        #expect(
            MockContractValidation.itemValidityBreach(zeroFence)
                == "non-positive codex re-enrollment lease fence")

        var missingAction = fixture
        missingAction.requested_decision.removeAll { $0 == .resolve_reenrollment }
        #expect(
            MockContractValidation.itemValidityBreach(missingAction)
                == "codex re-enrollment binding lacks resolve_reenrollment")

        var missingBinding = fixture
        missingBinding.codex_reenrollment_recovery_binding = nil
        #expect(
            MockContractValidation.itemValidityBreach(missingBinding)
                == "resolve_reenrollment lacks codex re-enrollment binding")
    }

    @Test func hostLossBindingIsExactAndTypeScoped() {
        var offered = AttentionFixtures.fixture(type: .system_health).item
        offered.codex_reenrollment_recovery_binding = nil
        offered.requested_decision = [.acknowledge, .declare_host_lost]
        offered.host_loss_binding = .init(
            value1: .init(
                host_id: "mac-studio",
                launches: [
                    .init(invocation_id: "invocation-1", auth_identity_id: "claude-primary"),
                    .init(invocation_id: "invocation-2", auth_identity_id: nil),
                ]))
        #expect(MockContractValidation.itemValidityBreach(offered) == nil)

        var wrongType = AttentionFixtures.fixture(type: .spec_approval).item
        wrongType.host_loss_binding = offered.host_loss_binding
        #expect(
            MockContractValidation.itemValidityBreach(wrongType)
                == "host_loss_binding on a non-system_health item")

        var unsorted = offered
        unsorted.host_loss_binding?.value1.launches.reverse()
        #expect(MockContractValidation.itemValidityBreach(unsorted) == "invalid host_loss_binding")

        var missingAction = offered
        missingAction.requested_decision.removeAll { $0 == .declare_host_lost }
        #expect(
            MockContractValidation.itemValidityBreach(missingAction)
                == "host loss binding lacks declare_host_lost")

        var missingBinding = offered
        missingBinding.host_loss_binding = nil
        #expect(
            MockContractValidation.itemValidityBreach(missingBinding)
                == "declare_host_lost lacks host loss binding")
    }

    /// The mock refuses a cordoned-launch fact the daemon couldn't write
    /// (domain.CordonedLaunchHold.Validate), on both reads that carry it.
    @Test func cordonedLaunchFactIsExactAndReasonScoped() async throws {
        let valid = ExecutionHostFixtures.hold(runID: RunFixtures.activeRunID)
        #expect(MockContractValidation.cordonedLaunchBreach(valid) == nil)
        #expect(MockContractValidation.cordonedLaunchBreach(nil) == nil)

        typealias Fact = Components.Schemas.CordonedLaunchHold
        let malformed: [(String, (inout Fact) -> Void)] = [
            ("cordoned launch fact names no host", { $0.hosts = [] }),
            ("negative cordoned launches ahead", { $0.ahead = -1 }),
            ("empty cordoned launch host", { $0.hosts[0].host_id = "" }),
            ("cordoned launch host repeated or out of order", { $0.hosts.swapAt(1, 2) }),
            ("cordoned launch host repeated or out of order", { $0.hosts[2].host_id = $0.hosts[1].host_id }),
            ("unknown cordoned launch host condition", { $0.hosts[3].conditions = [.unknown] }),
            ("cordoned launch host condition repeated or out of order", { $0.hosts[2].conditions.reverse() }),
            (
                "cordoned launch host condition repeated or out of order",
                { $0.hosts[3].conditions = [.unreachable, .unreachable] }
            ),
            ("cordoned launch count does not match its condition", { $0.hosts[0].cordoned_count = nil }),
            (
                "cordoned launch count does not match its condition",
                { $0.hosts[3].cordoned_count = .init(value1: .init(running: 1, limit: 1)) }
            ),
            ("negative cordoned launch count", { $0.hosts[0].cordoned_count?.value1.running = -1 }),
            ("negative cordoned launch count", { $0.hosts[0].cordoned_count?.value1.limit = -1 }),
            ("cordoned launch count is not full", { $0.hosts[0].cordoned_count?.value1.running = 1 }),
            ("cordoned launch fact has an open host and no launch ahead", { $0.ahead = 0 }),
        ]
        for (breach, change) in malformed {
            var hold = valid
            change(&hold.cordoned_launch!.value1)
            #expect(MockContractValidation.cordonedLaunchBreach(hold) == breach)
        }

        var misplaced = valid
        misplaced.reason = .machine_capacity
        #expect(
            MockContractValidation.cordonedLaunchBreach(misplaced) == "cordoned launch fact beside another hold reason")

        var timeline = ExecutionHostFixtures.heldTimeline()
        let held = MockServer(timelines: [timeline])
        #expect(try await held.runTimelineStatus(timeline.run_id) == 200)
        #expect(MockContractValidation.taskTimelineObservationsBreach(timeline) == nil)
        timeline.hold?.value1.cordoned_launch?.value1.ahead = -1
        #expect(try await MockServer(timelines: [timeline]).runTimelineStatus(timeline.run_id) == 500)
        #expect(
            MockContractValidation.taskTimelineObservationsBreach(timeline) == "negative cordoned launches ahead")
    }

    @Test func findingAdjudicationBindingIsExactAndTypeScoped() {
        let fixture = AttentionFixtures.fixture(type: .finding_adjudication).item
        #expect(MockContractValidation.itemValidityBreach(fixture) == nil)
        #expect(fixture.finding_adjudication?.value1.proposals[1].producer == .engine_model)

        var missing = fixture
        missing.finding_adjudication = nil
        #expect(
            MockContractValidation.itemValidityBreach(missing)
                == "finding_adjudication item lacks its binding")

        var wrongType = AttentionFixtures.fixture(type: .spec_approval).item
        wrongType.finding_adjudication = fixture.finding_adjudication
        #expect(
            MockContractValidation.itemValidityBreach(wrongType)
                == "finding_adjudication binding on a different item type")

        var noProposals = fixture
        noProposals.finding_adjudication?.value1.proposals = []
        #expect(
            MockContractValidation.itemValidityBreach(noProposals)
                == "finding_adjudication has no proposals")

        var repeatedRoute = fixture
        repeatedRoute.finding_adjudication?.value1.proposals[0].offered_alternatives[0].route =
            .decline
        #expect(
            MockContractValidation.itemValidityBreach(repeatedRoute)
                == "finding_adjudication alternative repeats the recommended route")

        var modelWithoutConfidence = fixture
        modelWithoutConfidence.finding_adjudication?.value1.proposals[0].confidence = nil
        #expect(
            MockContractValidation.itemValidityBreach(modelWithoutConfidence)
                == "finding_adjudication model proposal lacks confidence")

        var blankExplanations = fixture
        blankExplanations.finding_adjudication?.value1.proposals[0].cited_rules = [""]
        blankExplanations.finding_adjudication?.value1.proposals[0].assumptions = ["  "]
        blankExplanations.finding_adjudication?.value1.proposals[0].open_questions = ["\n"]
        #expect(MockContractValidation.itemValidityBreach(blankExplanations) == nil)

        var modelAllowed = fixture
        modelAllowed.finding_adjudication?.value1.proposals[0].goal_relationship = .required
        modelAllowed.finding_adjudication?.value1.proposals[0].compatibility = .init(value1: .allowed)
        modelAllowed.finding_adjudication?.value1.proposals[0].route = .remediate
        modelAllowed.finding_adjudication?.value1.proposals[0].offered_alternatives = []
        #expect(
            MockContractValidation.itemValidityBreach(modelAllowed)
                == "finding_adjudication model proposal mints allowed")

        var engineWithConfidence = fixture
        engineWithConfidence.finding_adjudication?.value1.proposals[0].producer = .engine
        engineWithConfidence.finding_adjudication?.value1.proposals[0].goal_relationship = .required
        engineWithConfidence.finding_adjudication?.value1.proposals[0].compatibility = .init(
            value1: .allowed)
        engineWithConfidence.finding_adjudication?.value1.proposals[0].route = .remediate
        engineWithConfidence.finding_adjudication?.value1.proposals[0].offered_alternatives = []
        #expect(
            MockContractValidation.itemValidityBreach(engineWithConfidence)
                == "finding_adjudication engine proposal carries confidence")

        var engineOutsideFastPath = fixture
        engineOutsideFastPath.finding_adjudication?.value1.proposals[0].producer = .engine
        engineOutsideFastPath.finding_adjudication?.value1.proposals[0].confidence = nil
        #expect(
            MockContractValidation.itemValidityBreach(engineOutsideFastPath)
                == "finding_adjudication engine proposal is not the deterministic fast path")

        var mixedWithoutConfidence = fixture
        mixedWithoutConfidence.finding_adjudication?.value1.proposals[1].confidence = nil
        #expect(
            MockContractValidation.itemValidityBreach(mixedWithoutConfidence)
                == "finding_adjudication mixed-origin proposal lacks confidence")

        var mixedOutsideRemediation = fixture
        mixedOutsideRemediation.finding_adjudication?.value1.proposals[1].goal_relationship =
            .adjacent
        mixedOutsideRemediation.finding_adjudication?.value1.proposals[1].compatibility = nil
        mixedOutsideRemediation.finding_adjudication?.value1.proposals[1].route = ._defer
        #expect(
            MockContractValidation.itemValidityBreach(mixedOutsideRemediation)
                == "finding_adjudication mixed-origin proposal is not allowed remediation")

        var noAlternatives = fixture
        noAlternatives.finding_adjudication?.value1.proposals[0].offered_alternatives = []
        #expect(
            MockContractValidation.itemValidityBreach(noAlternatives)
                == "finding_adjudication has no offered alternatives")
        noAlternatives.requested_decision.removeAll { $0 == .choose_alternative_route }
        #expect(MockContractValidation.itemValidityBreach(noAlternatives) == nil)

        var incompatibleRoute = fixture
        incompatibleRoute.finding_adjudication?.value1.proposals[0]
            .offered_alternatives[0].route = ._defer
        #expect(
            MockContractValidation.itemValidityBreach(incompatibleRoute)
                == "finding_adjudication alternative is incompatible with proposal axes")

        var emptyConsequence = fixture
        emptyConsequence.finding_adjudication?.value1.proposals[0]
            .offered_alternatives[0].consequence = ""
        #expect(
            MockContractValidation.itemValidityBreach(emptyConsequence)
                == "finding_adjudication alternative has an empty consequence")

        var blankConsequence = fixture
        blankConsequence.finding_adjudication?.value1.proposals[0]
            .offered_alternatives[0].consequence = "  \n"
        #expect(
            MockContractValidation.itemValidityBreach(blankConsequence)
                == "finding_adjudication alternative has an empty consequence")

        // finding_message may be empty (an unfingerprintable finding), and the
        // second proposal carries the nullable review-level location, so both
        // pass validation; a present finding_location must be well-formed.
        var emptyMessage = fixture
        emptyMessage.finding_adjudication?.value1.proposals[0].finding_message = ""
        #expect(MockContractValidation.itemValidityBreach(emptyMessage) == nil)

        var invalidLocationRange = fixture
        invalidLocationRange.finding_adjudication?.value1.proposals[0].finding_location = .init(
            value1: .init(path: "daemon/a.go", start_line: 5, end_line: 2))
        #expect(
            MockContractValidation.itemValidityBreach(invalidLocationRange)
                == "finding_adjudication proposal has an invalid finding location range")

        var emptyLocationPath = fixture
        emptyLocationPath.finding_adjudication?.value1.proposals[0].finding_location = .init(
            value1: .init(path: "", start_line: 1, end_line: 1))
        #expect(
            MockContractValidation.itemValidityBreach(emptyLocationPath)
                == "finding_adjudication proposal has an empty finding location path")

        var wholeFileLocation = fixture
        wholeFileLocation.finding_adjudication?.value1.proposals[0].finding_location = .init(
            value1: .init(path: "daemon/a.go", start_line: 0, end_line: 0))
        #expect(MockContractValidation.itemValidityBreach(wholeFileLocation) == nil)
    }

    @Test func findingAdjudicationMixedOriginProducerRoundTrips() throws {
        let binding = AttentionFixtures.fixture(type: .finding_adjudication).item
            .finding_adjudication!.value1

        let encoded = try JSONEncoder().encode(binding)
        let decoded = try JSONDecoder().decode(
            Components.Schemas.FindingAdjudicationBinding.self, from: encoded)

        #expect(decoded == binding)
        #expect(decoded.proposals[1].producer == .engine_model)
    }

    // The text-claim carrier (#217): the daemon recomputes the claim digest
    // over the content bytes, so the mirrored checks here are the empty
    // content, the byte cap, and the binding rule. The invalid-media-type
    // and invalid-UTF-8 arms are unrepresentable over the generated shapes
    // (the enum pins the two media types; Swift String is always valid
    // UTF-8). The happy path rides validItemHasNoBreach: every non-mechanical
    // fixture now carries a text claim.
    @Test func textClaimBreachesNameTheFailedInvariant() {
        // The fixture's summary claim is agent_claims[1]; index 0 stays the
        // referenced screenshot claim.
        var tampered = AttentionFixtures.fixture(type: .spec_approval).item
        tampered.agent_claims[1].text?.content = "tampered summary"
        #expect(
            MockContractValidation.itemValidityBreach(tampered)
                == "claim digest does not match its text content")

        var emptyContent = AttentionFixtures.fixture(type: .spec_approval).item
        emptyContent.agent_claims[1].text?.content = ""
        #expect(
            MockContractValidation.itemValidityBreach(emptyContent)
                == "empty claim text content")

        // Inline text is barred from the high-sensitivity tier (§5.14
        // no-high-sensitivity-at-rest: CachedState persists item metadata
        // to disk); only the provenance flips, so the sensitivity bar is
        // the one invariant the seed breaks.
        var highSensitivity = AttentionFixtures.fixture(type: .spec_approval).item
        highSensitivity.agent_claims[1].provenance = .head_bound(
            .init(
                producer_class: .agent,
                producer_invocation_id: "inv-high",
                head_binding: .head_bound,
                source_head_sha: "cafebabe",
                verification_recipe_digest: nil,
                sensitivity_class: .high_sensitivity
            ))
        #expect(
            MockContractValidation.itemValidityBreach(highSensitivity)
                == "high-sensitivity claim carries inline text")

        // The digest is recomputed over the oversize content so the size cap
        // is the one invariant the seed breaks.
        var oversize = AttentionFixtures.fixture(type: .spec_approval).item
        let bigContent = String(repeating: "a", count: 65537)
        oversize.agent_claims[1].text?.content = bigContent
        oversize.agent_claims[1].digest = MockContractValidation.sha256Digest(of: bigContent)
        #expect(
            MockContractValidation.itemValidityBreach(oversize)
                == "claim text exceeds the inline size cap")

        // size_bytes must equal the inline content's UTF-8 length (mirrors the
        // daemon's ErrClaimTextSizeMismatch): perturb only the metadata size so
        // the size binding is the one invariant the seed breaks.
        var wrongSize = AttentionFixtures.fixture(type: .spec_approval).item
        wrongSize.agent_claims[1].metadata.size_bytes += 1
        #expect(
            MockContractValidation.itemValidityBreach(wrongSize)
                == "claim size_bytes disagrees with its text content length")
    }

    // Pins the derivation to a fixed vector (FIPS 180-2 "abc"), so the Swift
    // twin and domain.ClaimText.ComputeDigest can only agree or both be
    // wrong in the same published way.
    @Test func sha256DigestMatchesTheKnownVector() {
        #expect(
            MockContractValidation.sha256Digest(of: "abc")
                == "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad")
    }

    @Test func addressalsDigestUsesGoSlashEscaping() {
        let addressals = [
            Components.Schemas.SpecAddressalClaim(
                comment_id: "comment/1", response: "Updated path/to/spec")
        ]
        let goJSON = #"[{"comment_id":"comment/1","response":"Updated path/to/spec"}]"#

        #expect(
            MockContractValidation.addressalsDigest(addressals)
                == MockContractValidation.sha256Digest(of: goJSON))
    }

    /// The daemon stores an adjudicate_findings message as Go's
    /// `json.Marshal([]signet.FindingRouteChoice)` of the trimmed choices;
    /// the reference bytes come from that call. A trust gate that disagreed
    /// would reject every reasoned decision the daemon accepted.
    @Test func findingRoutesMessageMatchesGoBytes() {
        let routes: [Components.Schemas.FindingRouteChoice] = [
            .init(finding_id: "finding-2", route: ._defer),
            .init(
                finding_id: "finding-1", route: .decline,
                reason: "  Not <b>this</b> & \"that\":\na/b \\ é \u{2028} done.\n "),
        ]
        let goJSON =
            #"[{"finding_id":"finding-1","route":"decline","reason":"Not \u003cb\u003ethis\u003c/b\u003e \u0026 \"that\":\na/b \\ é \u2028 done."},{"finding_id":"finding-2","route":"defer"}]"#

        #expect(CommandResultTrust.findingRoutesMessage(routes) == goJSON)
    }

    /// domain.AlternateAgentChoice.Message is Go's json.Marshal of the three
    /// fields, an empty string for a null model or effort; the daemon refuses
    /// any other byte form, so the trust gate's must match it.
    @Test func alternateAgentChoiceMessageMatchesGoBytes() {
        #expect(
            CommandResultTrust.alternateAgentChoiceMessage(
                .init(enrollment_id: "claude-b/claude_code", model_id: "claude-opus-4-5", effort: "high"))
                == #"{"enrollment_id":"claude-b/claude_code","model_id":"claude-opus-4-5","effort":"high"}"#)
        #expect(
            CommandResultTrust.alternateAgentChoiceMessage(.init(enrollment_id: "a<b>&c", model_id: nil, effort: nil))
                == #"{"enrollment_id":"a\u003cb\u003e\u0026c","model_id":"","effort":""}"#)
    }

    /// Go's json.Marshal output for this input, captured from go1.26: it
    /// escapes a `<`, `>`, or `&` even when a combining mark follows, uses
    /// the short forms for \b and \f, and leaves DEL and non-ASCII raw.
    @Test func goJSONStringEscapesPerScalarAsGoDoes() {
        let input = "a<\u{0338}b>\u{0338}&\u{0301} \"q\" \\ / \n\r\t\u{08}\u{0C}\u{01}\u{1F}\u{7F} é \u{2028}\u{2029} 😀"
        let goJSON =
            #""a\u003c\#u{0338}b\u003e\#u{0338}\u0026\#u{0301} \"q\" \\ / \n\r\t\b\f\u0001\u001f\#u{7F} é \u2028\u2029 😀""#
        // Bytes, not String ==, which compares by canonical equivalence.
        #expect(Array(MockContractValidation.goJSONString(input).utf8) == Array(goJSON.utf8))
    }

    @Test func findingRouteReasonIsSendableOnlyTrimmedAndBounded() {
        typealias Choice = Components.Schemas.FindingRouteChoice
        #expect(Choice.sendableReason("  Out of scope.\n") == "Out of scope.")
        #expect(Choice.sendableReason(" \n\t ") == nil)
        #expect(Choice.sendableReason(String(repeating: "é", count: 1024)) != nil)
        #expect(Choice.sendableReason(String(repeating: "é", count: 1024) + "a") == nil)
    }

    // Every fixture passes the full validity check, each text claim's digest
    // recomputes from its content, and the summary claim appears exactly on
    // the types that carry §9's summary layer (the purely mechanical
    // system_health, and the exact one-carrier task and effect proposals,
    // carry no agent claims and so stay text-free).
    @Test(arguments: AttentionFixtures.phase1Types)
    func fixtureTextClaimsBindTheirContent(type: Components.Schemas.AttentionType) {
        let item = AttentionFixtures.fixture(type: type).item
        #expect(MockContractValidation.itemValidityBreach(item) == nil)
        for claim in item.agent_claims {
            guard let text = claim.text else { continue }
            #expect(claim.digest == MockContractValidation.sha256Digest(of: text.content))
        }
        let hasText = item.agent_claims.contains { $0.text != nil }
        #expect(
            hasText
                == (type != .system_health
                    && type != .task_proposal && type != .effect_proposal))
    }

    // blocked is retired (plan revision 84): the mock refuses an open item
    // of the type as the daemon's domain validation does, and a closed one
    // stays valid so history from before the retirement still loads.
    @Test func retiredBlockedItemIsValidOnlyClosed() {
        var blocked = AttentionFixtures.fixture(type: .blocked).item
        #expect(!blocked.agent_claims.contains { $0.text != nil })
        for status in Components.Schemas.ItemStatus.allCases {
            blocked.status = status
            #expect(
                MockContractValidation.itemValidityBreach(blocked)
                    == (status == .open ? "retired attention type cannot be open" : nil))
        }
    }

    // MARK: - itemPolicyBreach

    @Test func validPolicyHasNoBreach() {
        let item = AttentionFixtures.fixture(type: .spec_approval).item
        #expect(MockContractValidation.itemPolicyBreach(item) == nil)
    }

    @Test func blockedOffersNothingAndAnyActionIsRejected() {
        let blocked = AttentionFixtures.fixture(type: .blocked).item
        #expect(blocked.requested_decision.isEmpty)
        #expect(MockContractValidation.itemPolicyBreach(blocked) == nil)

        var blockedWithAction = blocked
        blockedWithAction.requested_decision = [.stop]
        #expect(
            MockContractValidation.itemPolicyBreach(blockedWithAction)
                == "action stop is not allowed for blocked")
    }

    @Test func holdOffersOpenPROnlyWithItsPullRequest() {
        let published = AttentionFixtures.publishBlockedAfterPublication().item
        #expect(MockContractValidation.itemValidityBreach(published) == nil)
        #expect(MockContractValidation.itemPolicyBreach(published) == nil)

        var unpublished = AttentionFixtures.fixture(type: .publish_blocked).item
        #expect(MockContractValidation.itemPolicyBreach(unpublished) == nil)
        unpublished.requested_decision = [.inspect_trust_failure, .open_pr]
        #expect(
            MockContractValidation.itemPolicyBreach(unpublished)
                == "action open_pr is not allowed for publish_blocked without a pr_reference")
    }

    @Test func nonBlockedMustOfferAnAllowedAction() {
        var empty = AttentionFixtures.fixture(type: .spec_approval).item
        empty.requested_decision = []
        #expect(MockContractValidation.itemPolicyBreach(empty) == "no offered actions")

        // `retry` is an execution_failure action, outside spec_approval's set.
        var stray = AttentionFixtures.fixture(type: .spec_approval).item
        stray.requested_decision = [.retry]
        #expect(
            MockContractValidation.itemPolicyBreach(stray)
                == "action retry is not allowed for spec_approval")
    }

    // MARK: - validate (command well-formedness)

    @Test func validCommandDoesNotThrow() throws {
        let snapshot = AttentionFixtures.fixture(type: .spec_approval)
        try MockContractValidation.validate(command(against: snapshot))
    }

    /// #936 (plan revision 44) removed choose_alternate_profile from the Action
    /// vocabulary. The generated decoder reads the string as `unknown`, as it
    /// reads any action it doesn't declare, and the mock's request boundary
    /// refuses a body that carries `unknown`, as the daemon refuses an action it
    /// doesn't register. The well-formed sibling proves the action token is the
    /// only difference.
    @Test func retiredChooseAlternateProfileFailsCommandDecode() throws {
        let snapshot = AttentionFixtures.fixture(type: .publish_blocked)
        var valid = command(against: snapshot)
        valid.payload.asDecision.action = .rerun_trust_evaluation
        let encoded = try JSONEncoder().encode(valid)
        let sibling = try JSONDecoder().decode(Components.Schemas.ClientCommand.self, from: encoded)
        #expect(!MockContractValidation.carriesUnknownMember(sibling))

        let retired = String(decoding: encoded, as: UTF8.self)
            .replacingOccurrences(
                of: "\"rerun_trust_evaluation\"", with: "\"choose_alternate_profile\"")
        let decoded = try JSONDecoder().decode(
            Components.Schemas.ClientCommand.self, from: Data(retired.utf8))
        #expect(decoded.payload.asDecision.action == .unknown)
        #expect(MockContractValidation.carriesUnknownMember(decoded))
    }

    /// Each leg of a line's selection reaches a harness argv, so the mock
    /// checks it as the daemon's ValidLaunchOptionValue does.
    @Test func aLineChangeRefusesAMalformedSelectionLeg() throws {
        func change(_ selection: Components.Schemas.TaskLineSelection) -> Components.Schemas.ClientCommand {
            .init(
                command_id: "line", device_id: "device-1",
                payload: .change_task_line(
                    .init(
                        kind: .change_task_line, task_id: "task-1", role: .implementer,
                        selection: .init(value1: selection))))
        }
        let valid = UsageFixtures.agentSelection("claude-primary")
        try MockContractValidation.validate(change(valid))
        for bad in ["", "-flag", "two words", "tab\there", "nul\u{0}", String(repeating: "m", count: 257)] {
            for leg in [\Components.Schemas.TaskLineSelection.enrollment_id, \.model_id, \.effort] {
                expectMalformed(reason: "empty task or malformed selection") {
                    var selection = valid
                    selection[keyPath: leg] = bad
                    return change(selection)
                }
            }
        }
        try MockContractValidation.validate(change(.init(enrollment_id: "é/claude_code", model_id: "m", effort: "e")))
    }

    @Test func malformedCommandThrowsWithTheReason() {
        let snapshot = AttentionFixtures.fixture(type: .spec_approval)

        expectMalformed(reason: "empty command_id") {
            var c = command(against: snapshot)
            c.command_id = ""
            return c
        }
        expectMalformed(reason: "empty device_id") {
            var c = command(against: snapshot)
            c.device_id = ""
            return c
        }
        expectMalformed(reason: "empty item_id") {
            var c = command(against: snapshot)
            c.payload.asDecision.item_id = ""
            return c
        }
        expectMalformed(reason: "non-positive item_version") {
            var c = command(against: snapshot)
            c.payload.asDecision.item_version = 0
            return c
        }
        expectMalformed(reason: "non-positive expected_entity_version") {
            var c = command(against: snapshot)
            c.expected_entity_version = 0
            return c
        }
        expectMalformed(reason: "empty artifact digest") {
            var c = command(against: snapshot)
            c.payload.asDecision.artifact_digests = [""]
            return c
        }
        expectMalformed(reason: "empty attachment digest") {
            var c = command(against: snapshot)
            c.payload.asDecision.attachments = [""]
            return c
        }
        expectMalformed(reason: "duplicate attachment digest") {
            var c = command(against: snapshot)
            c.payload.asDecision.attachments = ["sha256:a", "sha256:a"]
            return c
        }

        let adjudication = AttentionFixtures.fixture(type: .finding_adjudication)
        expectMalformed(reason: "invalid alternative_choices") {
            var c = command(against: adjudication)
            c.payload.asDecision.action = .choose_alternative_route
            return c
        }
        expectMalformed(reason: "finding adjudication input on accept") {
            var c = command(against: adjudication)
            c.payload.asDecision.action = .accept_recommended_route
            c.payload.asDecision.alternative_choices = [
                .init(finding_id: "review-finding-17", route: ._defer)
            ]
            return c
        }
        expectMalformed(reason: "invalid task_proposal_revision") {
            var c = command(against: AttentionFixtures.fixture(type: .task_proposal))
            c.payload.asDecision.action = .start_with_changes
            c.payload.asDecision.task_proposal_revision = .init(
                value1: .init(
                    intent: .implement_subject,
                    expected_cost_units: 25,
                    scope: .init(
                        component_count: 2,
                        declared_path_count: 3,
                        touches_control_plane: false
                    )
                )
            )
            c.payload.asDecision.alternative_choices = [
                .init(finding_id: "review-finding-17", route: .dispute)
            ]
            return c
        }
        expectMalformed(reason: "invalid snooze_until") {
            var c = command(against: AttentionFixtures.fixture(type: .task_proposal))
            c.payload.asDecision.action = .snooze
            c.payload.asDecision.snooze_until = Date(timeIntervalSince1970: 1_786_506_245)
            c.payload.asDecision.alternative_choices = [
                .init(finding_id: "review-finding-17", route: .dispute)
            ]
            return c
        }
    }

    /// signet decisionMessage: an alternate-agent retry carries the choice
    /// alone, and no other action carries one.
    @Test func alternateAgentInputIsTheChoiceAlone() throws {
        let quota = AttentionFixtures.quotaFailure()
        var valid = command(against: quota)
        valid.payload.asDecision.action = .retry_with_alternate_agent
        valid.payload.asDecision.alternate_agent_choice = .init(
            value1: .init(enrollment_id: UsageFixtures.readingSecondEnrollmentID, model_id: "claude-opus", effort: nil))
        try MockContractValidation.validateActionInput(valid)

        expectMalformed(reason: "invalid alternate agent selection") {
            var c = valid
            c.payload.asDecision.alternate_agent_choice = nil
            return c
        }
        expectMalformed(reason: "invalid alternate agent selection") {
            var c = valid
            c.payload.asDecision.alternate_agent_choice?.value1.effort = ""
            return c
        }
        expectMalformed(reason: "invalid alternate agent selection") {
            var c = valid
            c.payload.asDecision.message = "please"
            return c
        }
        expectMalformed(reason: "alternate_agent_choice on unrelated action") {
            var c = valid
            c.payload.asDecision.action = .retry
            return c
        }
    }

    @Test func effectProposalRevisionInputIsApproveWithChangesScoped() throws {
        let effect = AttentionFixtures.fixture(type: .effect_proposal)
        // A well-formed approve_with_changes carrying the closure arm validates.
        var valid = command(against: effect)
        valid.payload.asDecision.action = .approve_with_changes
        valid.payload.asDecision.effect_proposal_revision = .init(
            value1: .init(source_issue_closure: .init(resolves: true)))
        try MockContractValidation.validateActionInput(valid)

        // approve_with_changes without the revision arm is malformed.
        expectMalformed(reason: "invalid effect_proposal_revision") {
            var c = command(against: effect)
            c.payload.asDecision.action = .approve_with_changes
            return c
        }
        // The revision arm on any other action is refused.
        expectMalformed(reason: "proposal input on unrelated action") {
            var c = command(against: effect)
            c.payload.asDecision.action = .approve
            c.payload.asDecision.effect_proposal_revision = .init(
                value1: .init(source_issue_closure: .init(resolves: true)))
            return c
        }
    }

    // MARK: - snapshotBreach (metadata + evidence policy re-gate)

    @Test func validSnapshotUnderApprovedRecipeHasNoBreach() {
        let snapshot = AttentionFixtures.fixture(type: .spec_approval)
        #expect(
            MockContractValidation.snapshotBreach(
                snapshot, approvedRecipes: [AttentionFixtures.approvedRecipeDigest]) == nil)
    }

    @Test func snapshotBreachReGatesMetadataAndPolicy() {
        let approved: Set<String> = [AttentionFixtures.approvedRecipeDigest]

        var zeroEntity = AttentionFixtures.fixture(type: .spec_approval)
        zeroEntity.entity_version = 0
        #expect(
            MockContractValidation.snapshotBreach(zeroEntity, approvedRecipes: approved)
                == "non-positive entity_version")

        var zeroRevision = AttentionFixtures.fixture(type: .spec_approval)
        zeroRevision.as_of_revision = 0
        #expect(
            MockContractValidation.snapshotBreach(zeroRevision, approvedRecipes: approved)
                == "non-positive as_of_revision")

        // The evidence gate re-runs against the trusted approved set, never
        // the row's word: an empty set approves nothing.
        let unapproved = AttentionFixtures.fixture(type: .spec_approval)
        #expect(
            MockContractValidation.snapshotBreach(unapproved, approvedRecipes: [])
                == "evidence artifact art-log-spec_approval recipe is not approved")

        // publish_eligible is policy-computed; under an approved recipe a
        // stale false is corrupt reconstructed data.
        var staleBit = AttentionFixtures.fixture(type: .spec_approval)
        staleBit.item.evidence_snapshot[0].publish_eligible = false
        #expect(
            MockContractValidation.snapshotBreach(staleBit, approvedRecipes: approved)
                == "evidence artifact art-log-spec_approval carries a stale publish_eligible bit")
    }

    // MARK: - timingBreach

    @Test func zeroDeliveryTimingHasNoBreach() {
        let timing = Components.Schemas.TimingSummary(
            delivery_count: 0,
            first_submitted_at: nil,
            first_accepted_at: nil,
            first_opened_at: nil,
            submit_to_first_open: nil
        )
        #expect(MockContractValidation.timingBreach(timing) == nil)
    }

    @Test func fullyDerivedTimingWithAgreeingSpanHasNoBreach() {
        let submitted = Date(timeIntervalSince1970: 1_752_000_000)
        let opened = submitted.addingTimeInterval(60)
        let timing = Components.Schemas.TimingSummary(
            delivery_count: 1,
            first_submitted_at: submitted,
            first_accepted_at: nil,
            first_opened_at: opened,
            submit_to_first_open: 60 * 1_000_000_000
        )
        #expect(MockContractValidation.timingBreach(timing) == nil)
    }

    @Test func timingBreachNamesTheFailedInvariant() {
        let submitted = Date(timeIntervalSince1970: 1_752_000_000)
        let opened = submitted.addingTimeInterval(60)

        #expect(
            MockContractValidation.timingBreach(
                .init(
                    delivery_count: -1, first_submitted_at: nil, first_accepted_at: nil,
                    first_opened_at: nil, submit_to_first_open: nil)) == "negative delivery_count")

        #expect(
            MockContractValidation.timingBreach(
                .init(
                    delivery_count: 0, first_submitted_at: submitted, first_accepted_at: nil,
                    first_opened_at: nil, submit_to_first_open: nil))
                == "timing without deliveries carries endpoints")

        #expect(
            MockContractValidation.timingBreach(
                .init(
                    delivery_count: 1, first_submitted_at: nil, first_accepted_at: nil,
                    first_opened_at: nil, submit_to_first_open: nil))
                == "deliveries without first_submitted_at")

        #expect(
            MockContractValidation.timingBreach(
                .init(
                    delivery_count: 1, first_submitted_at: submitted,
                    first_accepted_at: submitted.addingTimeInterval(-1), first_opened_at: nil,
                    submit_to_first_open: nil)) == "first_accepted_at before first_submitted_at")

        #expect(
            MockContractValidation.timingBreach(
                .init(
                    delivery_count: 1, first_submitted_at: submitted, first_accepted_at: nil,
                    first_opened_at: opened, submit_to_first_open: nil))
                == "submit_to_first_open missing")

        #expect(
            MockContractValidation.timingBreach(
                .init(
                    delivery_count: 1, first_submitted_at: submitted, first_accepted_at: nil,
                    first_opened_at: opened, submit_to_first_open: 1))
                == "submit_to_first_open disagrees with its endpoints")
    }

    // MARK: - deliveryBreach

    @Test func validDeliveryHasNoBreach() {
        let delivery = submittedDelivery()
        #expect(
            MockContractValidation.deliveryBreach(
                delivery, serverRevision: 1, hasParentItem: true) == nil)
    }

    @Test func deliveryBreachNamesTheFailedInvariant() {
        var zeroEntity = submittedDelivery()
        zeroEntity.entity_version = 0
        #expect(
            MockContractValidation.deliveryBreach(
                zeroEntity, serverRevision: 1, hasParentItem: true) == "non-positive entity_version")

        // The row's as_of_revision may not run ahead of the server.
        #expect(
            MockContractValidation.deliveryBreach(
                submittedDelivery(), serverRevision: 0, hasParentItem: true)
                == "as_of_revision outside the server revision")

        #expect(
            MockContractValidation.deliveryBreach(
                submittedDelivery(attempt: 0), serverRevision: 1, hasParentItem: true)
                == "non-positive attempt")

        // A delivery row exists only for an existing item; an orphan is
        // unrepresentable daemon state.
        #expect(
            MockContractValidation.deliveryBreach(
                submittedDelivery(), serverRevision: 1, hasParentItem: false) == "no parent item")

        // submitted_at is required and never the type's zero instant.
        #expect(
            MockContractValidation.deliveryBreach(
                submittedDelivery(submittedAt: daemonZeroInstant), serverRevision: 1,
                hasParentItem: true) == "submitted_at is unset")
    }

    @Test func submitTaskRejectsMalformedOperatorNames() {
        func submit(name: String) -> Components.Schemas.ClientCommand {
            .init(
                command_id: "cmd-1", device_id: "device-1",
                payload: .submit_task(
                    .init(kind: .submit_task, project_id: "project-1", source: "Body.", name: name)))
        }
        // The mock mirrors the daemon's operator-name bound (blank, multiline,
        // over 60 code points). The daemon's credential check has no mock
        // counterpart, so it is not exercised here.
        expectMalformed(reason: "blank name") { submit(name: "   ") }
        expectMalformed(reason: "multiline name") { submit(name: "line one\nline two") }
        expectMalformed(reason: "name exceeds 60 characters") { submit(name: String(repeating: "a", count: 61)) }
    }

    // MARK: - Helpers

    /// A well-formed client command bound to `snapshot`, matching the
    /// transport suite's builder shape.
    private func command(
        against snapshot: Components.Schemas.AttentionItemSnapshot
    ) -> Components.Schemas.ClientCommand {
        .init(
            command_id: "cmd-1",
            device_id: "device-mock",
            expected_entity_version: snapshot.entity_version,
            expected_bindings: .init(additionalProperties: [:]),
            payload: .decision(
                .init(
                    kind: .decision,
                    item_id: snapshot.item.id,
                    action: snapshot.item.requested_decision[0],
                    item_version: snapshot.item.item_version,
                    pr_head_sha: snapshot.item.pr_head_sha,
                    artifact_digests: snapshot.item.artifact_digests
                ))
        )
    }

    private func expectMalformed(
        reason: String,
        _ build: () -> Components.Schemas.ClientCommand,
        sourceLocation: SourceLocation = #_sourceLocation
    ) {
        #expect(sourceLocation: sourceLocation) {
            try MockContractValidation.validate(build())
        } throws: { error in
            guard let malformed = error as? MockServer.MalformedCommandError else { return false }
            return malformed.reason == reason
        }
    }

    private func submittedDelivery(
        attempt: Int = 1,
        submittedAt: Date = Date(timeIntervalSince1970: 1_752_000_000)
    ) -> Components.Schemas.AttentionDeliverySnapshot {
        .init(
            as_of_revision: 1,
            entity_version: 1,
            delivery: .submitted(
                .init(
                    item_id: "item-spec_approval",
                    device_id: "device-1",
                    channel: "ntfy",
                    attempt: attempt,
                    submitted_at: submittedAt,
                    delivery_status: .submitted
                ))
        )
    }

    /// Go's `time.Time{}` zero instant ("0001-01-01T00:00:00Z"), which
    /// `AttentionDelivery.Validate` rejects as an unset submitted_at.
    // swift-format-ignore: NeverForceUnwrap
    private var daemonZeroInstant: Date {
        var components = DateComponents()
        components.year = 1
        components.month = 1
        components.day = 1
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "UTC")!
        return calendar.date(from: components)!
    }

    /// The closed defaults show one card per conclusion cause, and each
    /// passes the mock's mirror of the daemon's conclusion rules (#2097).
    @Test func closedInboxCoversEveryConclusionCause() {
        let closed = AttentionFixtures.closedInbox()
        #expect(
            closed.map { $0.item.conclusion?.value1.cause }
                == [.decision, .expired, .superseded, .resolved_by_daemon])
        for snapshot in closed {
            let breach = MockContractValidation.snapshotBreach(
                snapshot, approvedRecipes: [AttentionFixtures.approvedRecipeDigest])
            #expect(breach == nil, "\(snapshot.item.id): \(breach ?? "")")
        }
        #expect(
            MockContractValidation.itemValidityBreach(AttentionFixtures.staleReady().item) == nil)
    }

    /// Elapsed publication deadlines mirror domain.validateElapsedDeadlines
    /// (#2752): only on the ready item, each publication kind once, a
    /// positive length, and never elapsed before the deadline.
    @Test func elapsedDeadlinesMirrorTheDomainRules() {
        let ready = AttentionFixtures.readyWithElapsedChecksDeadline().item
        #expect(MockContractValidation.itemValidityBreach(ready) == nil)
        let entry = ready.elapsed_deadlines![0]

        var review = ready
        review.elapsed_deadlines = [
            entry,
            .init(
                kind: .review_wait_threshold, armed_at: entry.armed_at, deadline_seconds: 86_400,
                elapsed_at: entry.armed_at.addingTimeInterval(86_400)),
        ]
        #expect(MockContractValidation.itemValidityBreach(review) == nil)

        var wrongType = AttentionFixtures.fixture(type: .spec_approval).item
        wrongType.elapsed_deadlines = [entry]
        #expect(
            MockContractValidation.itemValidityBreach(wrongType)
                == "elapsed_deadlines on a different item type")

        var early = entry
        early.elapsed_at = entry.armed_at.addingTimeInterval(1_799)
        var unknownKind = entry
        unknownKind.kind = .janitor
        var zeroLength = entry
        zeroLength.deadline_seconds = 0
        for bad: [Components.Schemas.ElapsedDeadline] in [[], [entry, entry], [early], [unknownKind], [zeroLength]] {
            var item = ready
            item.elapsed_deadlines = bad
            #expect(MockContractValidation.itemValidityBreach(item) == "invalid elapsed_deadlines")
        }
    }

    /// The required check mirrors domain.validateRequiredCheck (#3598):
    /// only on the ready item, on its head, with a failure class and failed
    /// jobs exactly when it failed, within the domain's bounds.
    @Test func requiredCheckMirrorsTheDomainRules() {
        let ready = AttentionFixtures.readyWithFailedRequiredCheck().item
        #expect(MockContractValidation.itemValidityBreach(ready) == nil)
        let check = ready.required_check!.value1

        var pending = check
        pending.state = .pending
        pending.failure_class = nil
        pending.failed_jobs = nil
        var passingItem = ready
        passingItem.required_check = .init(value1: pending)
        #expect(MockContractValidation.itemValidityBreach(passingItem) == nil)

        var wrongType = AttentionFixtures.fixture(type: .spec_approval).item
        wrongType.required_check = .init(value1: check)
        #expect(
            MockContractValidation.itemValidityBreach(wrongType)
                == "required_check on a different item type")

        var noClass = check
        noClass.failure_class = nil
        var pendingWithJobs = pending
        pendingWithJobs.failed_jobs = ["a"]
        var noJobs = check
        noJobs.failed_jobs = []
        var tooMany = check
        tooMany.failed_jobs = Array(repeating: "a", count: 11)
        var longName = check
        longName.failed_jobs = [String(repeating: "é", count: 101)]
        var otherHead = check
        otherHead.head_sha = "0000000000000000000000000000000000000000"
        var overReruns = check
        overReruns.reruns = 3
        for bad in [noClass, pendingWithJobs, noJobs, tooMany, longName, otherHead, overReruns] {
            var item = ready
            item.required_check = .init(value1: bad)
            #expect(MockContractValidation.itemValidityBreach(item) == "invalid required_check")
        }
    }
}

extension MockServer {
    fileprivate func runTimelineStatus(_ runID: String) async throws -> Int {
        switch try await APIClientFactory.mock(server: self).getRunTimeline(path: .init(run_id: runID)) {
        case .ok: 200
        case .undocumented(let status, _): status
        default: 0
        }
    }
}
