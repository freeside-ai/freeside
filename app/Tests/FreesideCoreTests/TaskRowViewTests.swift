import Foundation
import FreesideAPI
import Testing

@testable import FreesideCore
@testable import FreesideModel

#if os(macOS)
    import AppKit
    import Observation
    import SwiftUI
#endif

@Suite struct TaskRowViewTests {
    @Test func publishedHandoffRequiresCurrentBoundReadiness() throws {
        let run = try #require(RunFixtures.defaultRuns().first { $0.run.id == RunFixtures.readyRunID })
        let task = try #require(TaskFixtures.defaultTasks().first { $0.task.id == run.run.task_id }).task
        let ready = AttentionFixtures.publishedTaskReady()
        for snapshots in [[run], []] {
            func heading(_ item: Components.Schemas.AttentionItemSnapshot) -> TaskDisplay.Position.Heading? {
                TaskDisplay.position(task, runs: snapshots, attentionItems: [item])?.heading
            }
            #expect(heading(ready)?.text == "Ready for Final Review")
            #expect(heading(ready)?.round == nil)
            #expect(
                heading(AttentionFixtures.publishedTaskReady(degraded: true))?.text
                    == "Ready for Final Review (Degraded)")
            let mutations: [(String, (inout Components.Schemas.AttentionItem) -> Void)] = [
                ("wrong project", { $0.project_id = "another-project" }),
                ("wrong type", { $0._type = .publish_blocked }),
                ("missing readiness", { $0.readiness = nil }),
                ("missing detail", { $0.readiness_detail = nil }),
                ("missing PR", { $0.pr_reference = nil }),
                ("missing head", { $0.pr_head_sha = "" }),
                ("different head", { $0.pr_head_sha = "different-head" }),
                ("different verdict", { $0.readiness?.value1.evaluation_set_digest = "different-evaluation" }),
                (
                    "invalidated",
                    { $0.readiness_invalidation = AttentionFixtures.staleReady().item.readiness_invalidation }
                ),
                (
                    "foreign task",
                    {
                        $0.subject = .run(
                            .init(subject_type: .run, subject_id: run.run.id, run_id: run.run.id, task_id: "other-task")
                        )
                    }
                ),
                (
                    "older run",
                    {
                        $0.subject = .run(
                            .init(subject_type: .run, subject_id: "older-run", run_id: "older-run", task_id: task.id))
                    }
                ),
                (
                    "missing task binding",
                    {
                        $0.subject = .run(.init(subject_type: .run, subject_id: run.run.id, run_id: run.run.id))
                    }
                ),
                (
                    "missing run binding",
                    {
                        $0.subject = .run(.init(subject_type: .run, subject_id: run.run.id, task_id: task.id))
                    }
                ),
                (
                    "task-only subject",
                    {
                        $0.subject = .task(.init(subject_type: .task, subject_id: task.id, task_id: task.id))
                    }
                ),
            ]
            for (name, mutate) in mutations {
                var changed = ready
                mutate(&changed.item)
                #expect(
                    heading(changed)?.label == "Verification"
                        || (snapshots.isEmpty && heading(changed)?.label == "Implementation"), "\(name)")
            }
            for status in Components.Schemas.ItemStatus.allCases where status != .open {
                var changed = ready
                changed.item.status = status
                #expect(heading(changed)?.label != "Ready for Final Review", "\(status)")
            }
        }
        #expect(TaskDisplay.isActive(task))
        #expect(TaskDisplay.position(task, runs: [run])?.heading?.text == "Verification · Round 1")
        #expect(
            TaskDisplay.position(task, runs: [run], attentionItems: [ready])?.rail
                == TaskDisplay.position(task, runs: [run])?.rail)
    }

    @Test func lifecycleAndHoldOverrideAnOldHandoff() throws {
        let snapshot = try #require(RunFixtures.defaultRuns().first { $0.run.id == RunFixtures.readyRunID })
        let task = try #require(TaskFixtures.defaultTasks().first { $0.task.id == snapshot.run.task_id }).task
        let items = [AttentionFixtures.publishedTaskReady()]
        let changes: [(inout Components.Schemas.Run) -> Void] =
            [
                { $0.lifecycle = .finished }, { $0.superseded_by = "successor" },
                { $0.hold_reason = .init(value1: .operation_stopped) },
                { $0.hold_reason = .init(value1: .verification_findings) },
                { $0.task_id = "foreign-task" }, { $0.project_id = "foreign-project" },
            ]
            + Components.Schemas.RunOutcome.allCases.filter { $0 != .published }.map { outcome in
                { $0.outcome = outcome }
            }
        for change in changes {
            var changed = snapshot
            change(&changed.run)
            #expect(
                TaskDisplay.position(task, runs: [changed], attentionItems: items)?.heading?.label == "Verification")
        }
        for runs in [[snapshot], []] {
            var held = task
            held.current_position?.value1.hold_reason = .init(value1: .operation_stopped)
            #expect(
                TaskDisplay.position(held, runs: runs, attentionItems: items)?.heading?.label
                    != "Ready for Final Review")
            var finished = task
            finished.lifecycle = .finished
            #expect(
                TaskDisplay.position(finished, runs: runs, attentionItems: items)?.heading?.label
                    != "Ready for Final Review")
        }
        var fallback = task
        fallback.current_position?.value1.round = 3
        #expect(TaskDisplay.position(fallback, runs: [])?.heading?.text == "Implementation · Round 3")
    }

    @Test func fixtureTasksAreNamedAndDistinguishable() throws {
        let freeside = TaskFixtures.defaultTasks().map(\.task).filter { $0.project_id == "freeside" }
        let names = freeside.map(\.display_names.task)

        #expect(freeside.count >= 3)
        #expect(Set(names.map(\.text)).count == names.count)
        let agent = try #require(names.first { $0.source == .agent })
        #expect(agent == RunFixtures.readyTaskName)
        let operatorNamed = try #require(freeside.first { $0.display_names.task.source == ._operator })
        #expect(operatorNamed.display_names.task == RunFixtures.retryTaskName)
        let fallback = try #require(freeside.first { $0.id == TaskFixtures.legacyTaskID })
        #expect(fallback.display_names.task == .init(text: TaskFixtures.legacyTaskID, source: .identifier))
        #expect(names.allSatisfy { $0.source != .name }, "a task name source is never `name`")
    }

    @Test func ambiguousTaskIDsFlagsRowsThatShareANameOrASourceIssue() throws {
        let base = try #require(TaskFixtures.defaultTasks().first)
        func snapshot(
            _ id: String, _ name: Components.Schemas.DisplayName, issue: (repositoryID: Int64, number: Int)? = nil
        ) -> Components.Schemas.TaskSnapshot {
            var snapshot = base
            snapshot.task.id = id
            snapshot.task.display_names.task = name
            let ref = issue.map {
                Components.Schemas.IssueSubjectRef(
                    repo: "freeside-ai/freeside", repository_id: $0.repositoryID, issue_number: $0.number)
            }
            snapshot.task.source = ref.map {
                .init(value1: .issue_subject(.init(kind: .issue_subject, issue_subject: $0)))
            }
            snapshot.task.issue = ref.map { .init(value1: $0) }
            return snapshot
        }
        let tasks = [
            snapshot("task-a", .init(text: "Fix the sync race", source: ._operator)),
            snapshot("task-b", .init(text: "Fix the sync race", source: ._operator)),
            snapshot("task-c", .init(text: "Unrelated work", source: ._operator)),
            snapshot("task-id-only", .init(text: "task-id-only", source: .identifier)),
            snapshot("task-d", .init(text: "Repair the rig", source: ._operator), issue: (1, 724)),
            snapshot("task-e", .init(text: "Repair the acceptance rig", source: .agent), issue: (1, 724)),
            snapshot("task-f", .init(text: "Other repository", source: ._operator), issue: (2, 724)),
            snapshot("task-g", .init(text: "Other issue", source: ._operator), issue: (1, 725)),
        ]
        #expect(TaskDisplay.ambiguousTaskIDs(tasks) == ["task-a", "task-b", "task-d", "task-e"])
    }

    @Test @MainActor func finishedRowsSpeakOutcomeAndNameTheirIssueOrShortID() throws {
        let retries = TaskFixtures.issueRetries().map(\.task)
        let rows = retries.map {
            FinishedRowView(
                subject: .task($0, status: TaskDisplay.lifecycleLabel($0).text, showsIdentifier: true),
                time: .listed($0))
        }
        #expect(rows.map(\.glyph) == ["minus.circle", "stop.circle", "checkmark.circle"])
        #expect(rows.map(\.spokenStatus) == [["Abandoned"], ["Stopped"], ["Finished"]])
        #expect(rows.map(\.context?.markers) == retries.map { [ShortIdentifier.short($0.id)] })
        let now = try #require(retries.map(\.last_activity_at).max()).addingTimeInterval(60)
        for (row, task) in zip(rows, retries) {
            let label = row.spokenLabel(at: now)
            #expect(label.components(separatedBy: ShortIdentifier.short(task.id)).count == 2, "\(label)")
            #expect(label.contains("created "), "\(label)")
            #expect(label.contains("freeside · Issue 80 · "), "\(label)")
        }

        let failed = FinishedRowView(
            subject: .task(retries[1], status: "Execution Failed", showsIdentifier: false), time: nil)
        #expect(failed.spokenStatus == ["Stopped", "Execution Failed"])
        #expect(failed.context?.markers == [])
        #expect(failed.spokenLabel(at: now).contains("freeside · Issue 80"))
        let legacy = try #require(TaskFixtures.defaultTasks().first { $0.task.id == TaskFixtures.legacyTaskID }).task
        #expect(
            FinishedRowView(
                subject: .task(legacy, status: "Finished", showsIdentifier: false), time: nil
            ).context == nil)
        let question = AttentionFixtures.fixture(type: .agent_question).item
        let item = FinishedRowView(subject: .item(question), time: nil)
        #expect(item.glyph == nil)
        #expect(item.context?.project == AttentionDisplay.rowContext(question).project.value)
    }

    @Test @MainActor func finishedRowsOfWithdrawnCardsNameTheirKindReasonAndSubject() throws {
        let subjects = ["batch-image-policy-adoption-a", "batch-image-policy-adoption-b"]
        let items = subjects.enumerated().map { index, subjectID in
            AttentionFixtures.withdrawnImagePolicyAdoption(
                id: "item-\(subjectID)", subjectID: subjectID, after: 600 * Double(index + 1)
            ).item
        }
        let now = AttentionFixtures.createdInstant.addingTimeInterval(86_400)
        let labels = items.map { FinishedRowView(subject: .item($0), time: .listed($0)).spokenLabel(at: now) }
        #expect(labels[0] != labels[1])
        for (label, (item, subjectID)) in zip(labels, zip(items, subjects)) {
            let reason = try #require(item.conclusion?.value1.reason)
            #expect(label.contains(AttentionDisplay.title(.effect_proposal)), "\(label)")
            #expect(label.contains(reason), "\(label)")
            #expect(label.contains(subjectID), "\(label)")
        }
        var agentNamed = items[0]
        agentNamed.display_names = .init(
            value1: .init(
                project: .init(text: "owner/repo", source: .name),
                task: .init(text: "Bound delivery retries", source: .agent)))
        #expect(
            FinishedRowView(subject: .item(agentNamed), time: nil).spokenLabel(at: now)
                .contains("owner/repo · Bound delivery retries, Agent"))
        #expect(!labels[0].contains("Agent"))

        let expired = AttentionFixtures.expiredPublishBlocked().item
        #expect(
            AttentionDisplay.finishedRowTitle(expired)
                == "Publish Blocked · Expired when the task's workflow was closed. The operator stopped the task.")
        let resolved = AttentionFixtures.resolvedSystemHealth().item
        #expect(
            AttentionDisplay.finishedRowTitle(resolved)
                == "System Health · Resolved when an execution driver was configured.")
        var decided = AttentionFixtures.decidedReviewDispute().item
        let decidedSentence = try #require(ConclusionDisplay.leadSentence(decided))
        #expect(AttentionDisplay.finishedRowTitle(decided) == "Review Dispute · \(decidedSentence)")
        decided.conclusion = nil
        #expect(AttentionDisplay.finishedRowTitle(decided) == "Review Dispute · This review dispute item is resolved.")
    }

    @Test func lookAlikeMarkerIsTimeThenShortIDWithYearOnlyWhenNotNow() throws {
        var task = try #require(TaskFixtures.defaultTasks().first).task
        task.id = "task-01JC4XQ2ZB8M5N7P9R3T6V8W0Y"
        let gmt = try #require(TimeZone(identifier: "GMT"))
        let locale = Locale(identifier: "en_US")
        task.created_at = Date(timeIntervalSince1970: 1_794_233_640)
        func marker(now: Date) -> String {
            TaskDisplay.lookAlikeMarker(task, now: now, locale: locale, timeZone: gmt)
                .replacing("\u{202F}", with: " ")
        }
        #expect(
            marker(now: task.created_at.addingTimeInterval(2 * 86_400)) == "created Nov 9, 2:14 PM · task-01JC4XQ2…")
        #expect(
            marker(now: task.created_at.addingTimeInterval(90 * 86_400))
                == "created Nov 9, 2026, 2:14 PM · task-01JC4XQ2…")
    }

    @Test func theRetryCampaignIsOneRowHoldingBothAttempts() throws {
        let holders = TaskFixtures.defaultTasks().filter {
            $0.task.run_ids.contains("run-freeside-656") || $0.task.run_ids.contains(RunFixtures.activeRunID)
        }

        #expect(holders.map(\.task.id) == [TaskFixtures.retryTaskID])
        let retry = try #require(holders.first).task
        #expect(retry.run_ids == ["run-freeside-656", RunFixtures.activeRunID])
        #expect(retry.current_position?.value1.run_id == RunFixtures.activeRunID)
    }

    @Test func ordersByActivityThenID() {
        let earlier = Date(timeIntervalSinceReferenceDate: 100)
        let later = Date(timeIntervalSinceReferenceDate: 200)
        let tasks = [("task-c", later), ("task-a", earlier), ("task-b", later)].map { id, activity in
            var snapshot = TaskFixtures.defaultTasks()[0]
            snapshot.task.id = id
            snapshot.task.last_activity_at = activity
            return snapshot
        }

        #expect(TaskDisplay.sortedTasks(tasks).map(\.task.id) == ["task-b", "task-c", "task-a"])
    }

    @Test func scopesUseLifecycleAndANullLifecycleCountsAsActive() throws {
        var tasks = TaskFixtures.defaultTasks()
        var unstarted = try #require(tasks.first)
        unstarted.task.id = "task-unstarted"
        unstarted.task.lifecycle = nil
        unstarted.task.current_position = nil
        unstarted.task.run_ids = []
        unstarted.task.campaign_ids = []
        tasks.append(unstarted)

        let list = UnifiedList(open: [], closed: [], tasks: tasks.reversed(), projectFilter: nil)
        let active = list.working.compactMap(\.taskSnapshot)
        let finished = list.finished.compactMap(\.taskSnapshot)

        #expect(active.contains { $0.task.id == unstarted.task.id })
        #expect(active.allSatisfy { $0.task.lifecycle != .finished })
        #expect(finished.allSatisfy { $0.task.lifecycle == .finished })
        #expect(finished.contains { $0.task.id == TaskFixtures.legacyTaskID })
        #expect(active.count + finished.count == tasks.count)
    }

    @Test func terminalLifecycleLabelsDoNotImplyCompletion() throws {
        var task = try #require(TaskFixtures.defaultTasks().first { $0.task.lifecycle == .active }).task
        #expect(TaskDisplay.lifecycleLabel(task).text == "Active")
        #expect(TaskDisplay.lifecycleLabel(task).systemImage == "circle.dotted")
        task.lifecycle = .finished
        #expect(TaskDisplay.lifecycleLabel(task).text == "Finished")
        #expect(TaskDisplay.lifecycleLabel(task).systemImage == "checkmark.circle")
        task.lifecycle = .stopped
        #expect(TaskDisplay.lifecycleLabel(task).text == "Stopped")
        #expect(TaskDisplay.lifecycleLabel(task).systemImage == "stop.circle")
        task.lifecycle = .abandoned
        #expect(TaskDisplay.lifecycleLabel(task).text == "Abandoned")
        #expect(TaskDisplay.lifecycleLabel(task).systemImage == "minus.circle")
        task.lifecycle = nil
        #expect(TaskDisplay.lifecycleLabel(task).text == "Active")
    }

    @Test func stoppedAndAbandonedTasksLeaveActiveCountsAndRemainInHistory() throws {
        let active = try #require(TaskFixtures.defaultTasks().first { $0.task.lifecycle == .active })
        let stopped = TaskFixtures.confirmedStopped(active)
        let abandoned = TaskFixtures.explicitlyAbandoned(active)
        var queued = active
        queued.task.lifecycle = nil
        queued.task.current_position = nil
        queued.task.run_ids = []
        queued.task.campaign_ids = []
        queued.task.lifecycle_facts = []
        queued.task.wip = false
        let stoppedQueued = TaskFixtures.confirmedStopped(queued)
        let tasks = [active, stopped, abandoned, queued, stoppedQueued]
        let list = UnifiedList(open: [], closed: [], tasks: tasks, projectFilter: nil)
        #expect(list.working.count == 2)
        #expect(list.finished.count == 3)
    }

    @Test func stageLineFollowsTheListedRunAndFallsBackToTheDaemonPosition() throws {
        let runs = RunFixtures.defaultRuns()
        let active = try #require(runs.first { $0.run.id == RunFixtures.activeRunID }).run
        let retry = try #require(TaskFixtures.defaultTasks().first { $0.task.id == TaskFixtures.retryTaskID }).task

        let listed = try #require(TaskDisplay.position(retry, runs: runs))
        #expect(listed.heading == .init(label: "Verification", round: "Round 1"))
        #expect(listed.heading?.text == RunDisplay.title(active))
        #expect(listed.rail.entries == RunDisplay.stageRail(active).entries)
        #expect(
            listed.rail.summary
                == "Specification approval history unavailable, Implementation completed, Review completed, Verification current"
        )
        #expect(listed.hold == "Verification findings block publication")

        let fallback = try #require(TaskDisplay.position(retry, runs: []))
        #expect(fallback.heading == .init(label: "Implementation", round: nil))
        #expect(fallback.hold == "Verification findings block publication")
        #expect(
            fallback.rail.entries.map { ($0.id, $0.state) }.map { "\($0.0):\($0.1)" }
                == ["specification:pending", "implementation:current", "review:pending", "verification:pending"])

        var positioned = retry
        positioned.current_position = .init(
            value1: .init(run_id: "run-elsewhere", stage: "implement", round: 3, hold_reason: nil))
        let daemonShaped = try #require(TaskDisplay.position(positioned, runs: []))
        #expect(daemonShaped.heading == .init(label: "Implementation", round: "Round 3"))
        #expect(daemonShaped.hold == nil)

        var unpositioned = retry
        unpositioned.current_position = nil
        #expect(TaskDisplay.position(unpositioned, runs: runs) == nil)
    }

    @Test func attachedWatchesFollowTheTasksRuns() throws {
        let tasks = TaskFixtures.defaultTasks()
        let schedules = RunFixtures.defaultSchedules()
        let retry = try #require(tasks.first { $0.task.id == TaskFixtures.retryTaskID }).task
        let ready = try #require(tasks.first { $0.task.id == "task-campaign-freeside-ready" }).task
        let legacy = try #require(tasks.first { $0.task.id == TaskFixtures.legacyTaskID }).task

        let retryWatches = TaskDisplay.armedSchedules(for: retry, in: schedules)
        #expect(retryWatches.map(\.schedule.run_id).allSatisfy { $0 == RunFixtures.activeRunID })
        #expect(Set(retryWatches.map(\.schedule.kind)) == [.pr_checks_deadline, .review_wait_threshold])
        #expect(retryWatches.allSatisfy { $0.schedule.status == .armed })
        #expect(TaskDisplay.armedSchedules(for: ready, in: schedules).isEmpty)
        #expect(TaskDisplay.armedSchedules(for: legacy, in: schedules).isEmpty)

        var fired = schedules
        for index in fired.indices { fired[index].schedule.status = .fired }
        #expect(TaskDisplay.armedSchedules(for: retry, in: fired).isEmpty)
    }

    @Test func metaLineCarriesProjectIssueAndLastActive() throws {
        let tasks = TaskFixtures.defaultTasks()
        let retry = try #require(tasks.first { $0.task.id == TaskFixtures.retryTaskID }).task
        let legacy = try #require(tasks.first { $0.task.id == TaskFixtures.legacyTaskID }).task
        let now = retry.last_activity_at.addingTimeInterval(30 * 60)

        #expect(TaskDisplay.metaLine(retry, now: now) == "freeside · #724 · last active 30m ago")
        let dated = TaskDisplay.metaLine(legacy, now: legacy.last_activity_at.addingTimeInterval(3 * 86_400))
        #expect(dated.hasPrefix("freeside · last active "))
        #expect(TaskDisplay.metaLine(retry, now: now, labelsActivity: false) == "freeside · #724 · 30m")
        let datedNow = legacy.last_activity_at.addingTimeInterval(3 * 86_400)
        #expect(
            TaskDisplay.metaLine(legacy, now: datedNow, labelsActivity: false)
                == "freeside · 3d")
        #expect(TaskDisplay.issueReference(legacy) == nil)
        #expect(TaskDisplay.sourceLine(retry) == "Source: freeside-ai/freeside#724")
        #expect(TaskDisplay.sourceLine(legacy) == "Source: none recorded")
    }

    #if os(macOS)
        @Test @MainActor func aWorkingRowSpeaksItsReferencesAndTheStageAndRoundItNoLongerDraws() throws {
            let fixture = TaskProgressFixtures.make("Implementation")
            let row = TaskDisplay.workingRow(
                fixture.task, position: fixture.position, stage: nil, pullRequest: 662)
            #expect(row.context.references == [.issue(654), .pullRequest(662)])
            let read = try AccessibilityInsertionProbe.measuredInsertion(
                of: TaskRowView(
                    task: fixture.task, position: fixture.position,
                    time: .init(.working, since: fixture.task.last_activity_at),
                    now: fixture.task.last_activity_at.addingTimeInterval(3 * 86_400), sectionRow: row))
            #expect(
                read.spoken == [
                    "IMPLEMENTING", "AGENT", "In Working for 3 days", "\(fixture.task.display_names.task.text)  AGENT",
                    "freeside · Issue 654 · Pull request 662 · Implementation · Round 1",
                    TaskDisplay.rowLines(fixture.task, position: fixture.position).all.dropFirst()
                        .joined(separator: ", "),
                ])
            #expect(read.recursing.isEmpty)
        }

        @Test(arguments: [nil, "created Aug 12, 2:40 AM · task-campaign…"]) @MainActor
        func aNeedsYouTaskRowSpeaksItsIssueAndTheStageAndRoundItNoLongerDraws(marker: String?) throws {
            let fixture = TaskProgressFixtures.make("Implementation")
            var item = AttentionFixtures.fixture(type: .spec_approval).item
            item.surface_first_opened_at = nil
            item.expires_when = AttentionFixtures.createdInstant.addingTimeInterval(2 * 86_400 + 2 * 3_600)
            let context = TaskDisplay.rowContext(fixture.task, position: fixture.position)
            let read = try AccessibilityInsertionProbe.measuredInsertion(
                of: InboxRowView(
                    item: item,
                    task: .init(
                        task: fixture.task, context: marker.map(context.followed) ?? context, otherDecisions: 2),
                    time: .listed(item, task: fixture.task), deadlineItem: item,
                    now: AttentionFixtures.createdInstant.addingTimeInterval(2 * 86_400)))
            #expect(
                read.spoken == [
                    "Unviewed", "SPEC APPROVAL", "2 more decisions", "In Needs You for 2 days",
                    "\(fixture.task.display_names.task.text)  AGENT",
                    (["freeside · Issue 654 · Implementation · Round 1"] + [marker].compactMap { $0 })
                        .joined(separator: " · "),
                    "Decision due 2h",
                ])
            #expect(read.recursing.isEmpty)
        }

        @Test @MainActor func aScopedRowSpeaksTheWorkUnitItNoLongerDraws() throws {
            let item = AttentionFixtures.fixture(type: .agent_question).item
            let names = AttentionDisplay.rowContext(item)
            let read = try AccessibilityInsertionProbe.measuredInsertion(
                of: InboxRowView(item: item, time: .listed(item), now: AttentionFixtures.createdInstant))
            #expect(read.spoken.last == "\(names.project.value) · \(try #require(names.workUnit).value)")
            #expect(read.recursing.isEmpty)
        }
    #endif

    #if os(macOS)
        @Test @MainActor func visibleRowsRequestHistoryWithoutSelection() throws {
            let fixture = TaskFixtures.approvedCampaign()
            let state = try TaskListProbeState(tasks: [fixture.task])
            let host = NSHostingView(rootView: TaskListProbe(state: state))
            let window = NSWindow(
                contentRect: NSRect(x: 0, y: 0, width: 400, height: 600),
                styleMask: [.titled], backing: .buffered, defer: false)
            window.contentView = host
            window.orderFront(nil)
            defer { window.orderOut(nil) }
            host.setFrameSize(NSSize(width: 400, height: 600))
            host.layoutSubtreeIfNeeded()
            try #require(pumpUntil { state.requests[fixture.task.task.id] == 1 })
            #expect(state.navigation.path.isEmpty)
            state.tasks[0].as_of_revision += 1
            try #require(pumpUntil { state.requests[fixture.task.task.id] == 2 })
            withExtendedLifetime(host) {}
        }

        @Test @MainActor func finishedSelectionSurvivesColdSnapshotLoad() throws {
            let state = try TaskListProbeState(selection: "task-campaign-freeside-completed")
            let host = NSHostingView(rootView: TaskListProbe(state: state))
            host.setFrameSize(NSSize(width: 400, height: 600))
            host.layoutSubtreeIfNeeded()
            try #require(pumpUntil { state.appeared })

            state.tasks = TaskFixtures.defaultTasks()
            try #require(pumpUntil { state.updates > 0 })
            #expect(state.navigation.taskSelection == "task-campaign-freeside-completed")
            withExtendedLifetime(host) {}
        }

        @Test @MainActor func lifecycleUpdateKeepsTheOpenDetailSelected() throws {
            let state = try TaskListProbeState(
                tasks: TaskFixtures.defaultTasks(), selection: TaskFixtures.retryTaskID)
            let host = NSHostingView(rootView: TaskListProbe(state: state))
            host.setFrameSize(NSSize(width: 400, height: 600))
            host.layoutSubtreeIfNeeded()
            try #require(pumpUntil { state.appeared })

            let index = try #require(state.tasks.firstIndex { $0.task.id == TaskFixtures.retryTaskID })
            state.tasks[index].task.lifecycle = .finished
            try #require(pumpUntil { state.updates > 0 })
            #expect(state.navigation.taskSelection == TaskFixtures.retryTaskID)
            withExtendedLifetime(host) {}
        }

        @MainActor private func pumpUntil(_ condition: () -> Bool) -> Bool {
            let deadline = Date().addingTimeInterval(2)
            while !condition(), Date() < deadline {
                RunLoop.main.run(until: Date().addingTimeInterval(0.01))
            }
            return condition()
        }
    #endif
}

#if os(macOS)
    @MainActor @Observable private final class TaskListProbeState {
        var tasks: [Components.Schemas.TaskSnapshot]
        let navigation = NavigationModel(
            launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
        let preferences: ListSectionPreferences
        var appeared = false
        var updates = 0
        var requests: [String: Int] = [:]

        init(tasks: [Components.Schemas.TaskSnapshot] = [], selection: String? = nil) throws {
            self.tasks = tasks
            preferences = ListSectionPreferences(
                defaults: try #require(UserDefaults(suiteName: "TaskListProbe-\(UUID().uuidString)")))
            if let selection { navigation.route(to: .task(selection)) }
            store.replaceAll(with: [])
            preferences.workingExpanded = true
            preferences.finishedExpanded = true
        }
    }

    @MainActor private struct TaskListProbe: View {
        @Bindable var state: TaskListProbeState

        var body: some View {
            UnifiedListView(
                store: state.store, tasks: state.tasks,
                onLoadTimeline: { state.requests[$0, default: 0] += 1 },
                navigation: state.navigation, preferences: state.preferences
            )
            .onAppear { state.appeared = true }
            .onChange(of: state.tasks.map(\.task.id)) { state.updates += 1 }
            .onChange(of: state.tasks.map(\.task.lifecycle)) { state.updates += 1 }
        }
    }
#endif
