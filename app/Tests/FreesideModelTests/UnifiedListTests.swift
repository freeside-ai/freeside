import Foundation
import FreesideAPI
import Testing

@testable import FreesideModel

@Suite struct UnifiedListTests {
    private typealias Item = Components.Schemas.AttentionItemSnapshot
    private typealias TaskRow = Components.Schemas.TaskSnapshot

    private func task(
        _ id: String, project: String = "freeside",
        lifecycle: Components.Schemas.Task.lifecyclePayload? = .active, activity: TimeInterval = 0,
        completed: TimeInterval? = nil
    ) -> TaskRow {
        var snapshot = TaskFixtures.defaultTasks()[0]
        snapshot.task.id = id
        snapshot.task.project_id = project
        snapshot.task.lifecycle = lifecycle
        snapshot.task.last_activity_at = Date(timeIntervalSince1970: activity)
        if let completed {
            let runID = "run-\(id)"
            snapshot.task.run_ids = [runID]
            snapshot.task.cancellation = nil
            snapshot.task.lifecycle_facts = [
                .init(kind: .started, run_id: runID, recorded_at: .distantPast),
                .init(
                    kind: .completed, run_id: runID, binding_unit_id: "unit-\(id)",
                    recorded_at: Date(timeIntervalSince1970: completed)),
            ]
        }
        return snapshot
    }

    private func item(
        _ id: String, status: Components.Schemas.ItemStatus = .open, project: String = "freeside",
        created: TimeInterval = 0
    ) -> Item {
        var snapshot = AttentionFixtures.fixture(type: .agent_question)
        snapshot.item.id = id
        snapshot.item.status = status
        snapshot.item.project_id = project
        snapshot.item.created_at = Date(timeIntervalSince1970: created)
        snapshot.item.decided_at = nil
        return snapshot
    }

    private func taskItem(_ id: String, task taskID: String, created: TimeInterval = 0) -> Item {
        var snapshot = item(id, created: created)
        snapshot.item.subject = .task(.init(subject_type: .task, subject_id: taskID, task_id: taskID))
        return snapshot
    }

    private func runItem(_ id: String, task taskID: String?) -> Item {
        var snapshot = item(id)
        snapshot.item.subject = .run(
            .init(subject_type: .run, subject_id: "run-1", run_id: "run-1", task_id: taskID))
        return snapshot
    }

    private func systemItem(_ id: String) -> Item {
        var snapshot = item(id, project: "")
        snapshot.item.subject = .system(.init(subject_type: .system, subject_id: "system"))
        return snapshot
    }

    private func projectItem(_ id: String, project: String) -> Item {
        var snapshot = item(id, project: project)
        snapshot.item.subject = .project(.init(subject_type: .project, subject_id: project))
        return snapshot
    }

    private func proposal(_ base: Item, status: Components.Schemas.ItemStatus) -> Item {
        var snapshot = base
        snapshot.item._type = .effect_proposal
        snapshot.item.status = status
        return snapshot
    }

    @Test func aTaskWithOpenItemsIsOneRowLedByItsNewest() {
        let list = UnifiedList(
            open: [
                taskItem("newest", task: "task-a", created: 30),
                projectItem("scoped", project: "freeside"),
                taskItem("older", task: "task-a", created: 10),
            ],
            closed: [], tasks: [task("task-a")], projectFilter: nil)

        #expect(list.needsYou.map(\.id) == [.task("task-a"), .item("scoped")])
        #expect(list.needsYou.first?.destination == .attentionItem("newest"))
        #expect(list.working.isEmpty)
    }

    @Test func aTaskRowCountsItsOtherOpenDecisions() {
        var concluded = taskItem("concluded", task: "several", created: 5)
        concluded.item.status = .resolved
        let list = UnifiedList(
            open: [
                taskItem("alone", task: "one", created: 40),
                taskItem("newer", task: "two", created: 30), taskItem("older", task: "two", created: 20),
                taskItem("first", task: "several", created: 15), taskItem("second", task: "several", created: 10),
                taskItem("third", task: "several", created: 8), concluded,
                projectItem("scoped", project: "freeside"),
            ],
            closed: [], tasks: [task("one"), task("two"), task("several")], projectFilter: nil)

        let counts = Dictionary(uniqueKeysWithValues: list.needsYou.map { ($0.id, $0.otherOpenDecisionCount) })
        #expect(
            counts == [.task("one"): 0, .task("two"): 1, .task("several"): 2, .item("scoped"): 0])
        #expect(UnifiedRow.moreDecisionsSpoken(1) == "1 more decision")
        #expect(UnifiedRow.moreDecisionsSpoken(2) == "2 more decisions")
    }

    @Test func eachSubjectThatNamesAHeldTaskJoinsIt() {
        var batch = runItem("batch", task: "task-a")
        batch.item.subject = .proposal_batch(
            .init(subject_type: .proposal_batch, subject_id: "batch", task_id: "task-a"))
        let list = UnifiedList(
            open: [runItem("run", task: "task-a"), batch, taskItem("task", task: "task-a")],
            closed: [], tasks: [task("task-a")], projectFilter: nil)

        #expect(list.needsYou.map(\.id) == [.task("task-a")])
    }

    @Test func anItemNamingATaskTheClientDoesNotHoldStandsAlone() {
        let list = UnifiedList(
            open: [runItem("orphan", task: "task-missing"), runItem("no-task", task: nil)],
            closed: [], tasks: [], projectFilter: nil)

        #expect(list.needsYou.map(\.id) == [.item("orphan"), .item("no-task")])
    }

    @Test func aTerminalTaskWithAnOpenItemIsInNeedsYouAlone() {
        let list = UnifiedList(
            open: [taskItem("item", task: "task-done")], closed: [],
            tasks: [task("task-done", lifecycle: .finished)], projectFilter: nil)

        #expect(list.needsYou.map(\.id) == [.task("task-done")])
        #expect(list.finished.isEmpty)
    }

    @Test func finishedPagesItsNewestRowsAndCountsWhatRemains() {
        let list = UnifiedList(
            open: [], closed: [],
            tasks: (0..<40).map { task("task-\($0)", lifecycle: .finished, completed: TimeInterval($0)) },
            projectFilter: nil)

        let first = FinishedPage(list.finished, limit: FinishedPage.initialLimit)
        #expect(first.rows.map(\.id) == (30..<40).reversed().map { .task("task-\($0)") })
        #expect(first.hiddenCount == 30)
        #expect(first.nextStep == 25)

        let second = FinishedPage(list.finished, limit: FinishedPage.initialLimit + FinishedPage.step)
        #expect(second.rows.count == 35)
        #expect(second.nextStep == 5)

        let all = FinishedPage(list.finished, limit: 100)
        #expect(all.rows.count == 40)
        #expect(all.hiddenCount == 0)

        let held = FinishedPage(list.finished, limit: FinishedPage.initialLimit, holding: .task("task-20"))
        #expect(held.rows.last?.id == .task("task-20"))
        #expect(held.rows.count == 20)
        #expect(held.hiddenCount == 20)
        let within = FinishedPage(list.finished, limit: FinishedPage.initialLimit, holding: .task("task-35"))
        #expect(within.rows.count == 10)
    }

    @Test func quietTasksSplitByLifecycleAndOpenTheirTimelines() {
        let list = UnifiedList(
            open: [], closed: [],
            tasks: [
                task("task-working"), task("task-unstarted", lifecycle: nil),
                task("task-finished", lifecycle: .finished),
                task("task-abandoned", lifecycle: .abandoned),
                task("task-stopped", lifecycle: .stopped),
            ],
            projectFilter: nil)

        #expect(Set(list.working.map(\.id)) == [.task("task-working"), .task("task-unstarted")])
        #expect(
            Set(list.finished.map(\.id))
                == [.task("task-finished"), .task("task-abandoned"), .task("task-stopped")])
        #expect(Set(list.working.map(\.destination)) == [.task("task-working"), .task("task-unstarted")])
    }

    @Test func finishedMergesTasksAndClosedScopedItemsNewestFirst() {
        var decided = projectItem("decided", project: "freeside")
        decided.item.status = .resolved
        decided.item.decided_at = Date(timeIntervalSince1970: 20)
        var expired = projectItem("expired", project: "freeside")
        expired.item.status = .expired
        expired.item.conclusion = .init(
            value1: .init(cause: .expired, concluded_at: Date(timeIntervalSince1970: 40), reason: "Expired"))
        let list = UnifiedList(
            open: [], closed: [decided, expired],
            tasks: [
                task("task-old", lifecycle: .finished, completed: 10),
                task("task-new", lifecycle: .finished, completed: 30),
            ],
            projectFilter: nil)

        #expect(
            list.finished.map(\.id) == [
                .item("expired"), .task("task-new"), .item("decided"), .task("task-old"),
            ])
    }

    @Test func finishedOrdersByCompletionRatherThanLaterActivity() {
        let list = UnifiedList(
            open: [], closed: [],
            tasks: [
                task("a", lifecycle: .finished, activity: 40, completed: 10),
                task("b", lifecycle: .finished, activity: 20, completed: 20),
            ],
            projectFilter: nil)

        #expect(list.finished.map(\.id) == [.task("b"), .task("a")])
    }

    @Test(arguments: [nil, "freeside"])
    func supersededEffectProposalsLeaveFinishedToCompletedWork(projectFilter: String?) {
        let withdrawn = (0..<FinishedPage.initialLimit + 2).map {
            proposal(
                item(
                    "withdrawn-\($0)", project: $0 == 0 ? "only-superseded" : "freeside",
                    created: TimeInterval(100 + $0)), status: .superseded)
        }
        let absentTask = proposal(taskItem("absent-task", task: "task-absent", created: 200), status: .superseded)
        let heldTask = proposal(taskItem("held-task", task: "task-done", created: 201), status: .superseded)
        var resolved = proposal(item("resolved"), status: .resolved)
        resolved.item.decided_at = Date(timeIntervalSince1970: 30)
        var otherType = item("other-type", status: .superseded)
        otherType.item.decided_at = Date(timeIntervalSince1970: 20)
        otherType.item._type = .task_proposal

        let list = UnifiedList(
            open: [], closed: withdrawn + [absentTask, heldTask, otherType, resolved],
            tasks: [task("task-done", lifecycle: .finished, completed: 10)],
            projectFilter: projectFilter)

        let expected: [UnifiedSelection] = [.item("resolved"), .item("other-type"), .task("task-done")]
        #expect(list.finished.map(\.id) == expected)
        let page = FinishedPage(list.finished, limit: FinishedPage.initialLimit)
        #expect(page.rows.map(\.id) == expected)
        #expect(page.hiddenCount == 0)
        #expect(list.taskID(ofItem: "held-task") == "task-done")
        #expect(list.knownProjects == ["freeside"])
    }

    @Test func openEffectProposalsStayInNeedsYouWithOrWithoutTheirTask() {
        let held = proposal(taskItem("held", task: "task-a", created: 2), status: .open)
        let absent = proposal(taskItem("absent", task: "task-absent", created: 1), status: .open)
        let list = UnifiedList(open: [held, absent], closed: [], tasks: [task("task-a")], projectFilter: nil)

        #expect(list.needsYou.map(\.id) == [.task("task-a"), .item("absent")])
        #expect(list.openItems(inTask: "task-a").map(\.item.id) == ["held"])
    }

    @Test func aClosedItemOfAHeldTaskLeavesTheList() {
        var closed = taskItem("closed", task: "task-a")
        closed.item.status = .resolved
        let list = UnifiedList(open: [], closed: [closed], tasks: [task("task-a")], projectFilter: nil)

        #expect(list.finished.isEmpty)
        #expect(list.selection(attentionItemID: "closed", taskID: nil) == .task("task-a"))
    }

    @Test func aProjectFilterKeepsSystemRowsAndFollowsProjectRows() {
        let open = [
            systemItem("system"), projectItem("mine", project: "freeside"),
            projectItem("other", project: "oriole"), taskItem("other-task-item", task: "task-other"),
        ]
        let tasks = [task("task-mine"), task("task-other", project: "oriole")]
        let list = UnifiedList(open: open, closed: [], tasks: tasks, projectFilter: "freeside")

        #expect(list.needsYou.map(\.id) == [.item("system"), .item("mine")])
        #expect(list.working.map(\.id) == [.task("task-mine")])
    }

    @Test func systemHealthFindingsStayOutOfEverySection() {
        func finding(_ id: String, status: Components.Schemas.ItemStatus = .open, task taskID: String? = nil) -> Item {
            var snapshot = AttentionFixtures.fixture(type: .system_health)
            snapshot.item.id = id
            snapshot.item.status = status
            if let taskID {
                snapshot.item.subject = .task(.init(subject_type: .task, subject_id: taskID, task_id: taskID))
            }
            return snapshot
        }
        var blocking = AttentionFixtures.blockingSystemHealth()
        blocking.item.created_at = Date(timeIntervalSince1970: 50)
        var proposal = projectItem("proposal", project: "project-a")
        proposal.item._type = .task_proposal
        proposal.item.created_at = Date(timeIntervalSince1970: 100)
        let list = UnifiedList(
            open: [
                blocking, finding("advisory"), finding("on-task", task: "task-a"), proposal, systemItem("system"),
            ],
            closed: [finding("resolved", status: .resolved, task: "task-done")],
            tasks: [task("task-a"), task("task-done", lifecycle: .finished)], projectFilter: nil)

        #expect(list.needsYou.map(\.id) == [.item("proposal"), .item("system")])
        #expect(list.working.map(\.id) == [.task("task-a")])
        #expect(list.finished.map(\.id) == [.task("task-done")])
        #expect(list.rows.allSatisfy { $0.openItems.allSatisfy { $0.item._type != .system_health } })
        #expect(list.nextOpenItemID(excluding: "system") == "proposal")
        #expect(list.nextOpenItemID(excluding: "proposal") == "system")
    }

    @Test func aBlockingFindingAloneLeavesNeedsYouEmpty() {
        let list = UnifiedList(
            open: [AttentionFixtures.blockingSystemHealth()], closed: [], tasks: [], projectFilter: nil)

        #expect(list.needsYou.isEmpty)
        #expect(list.rows.isEmpty)
    }

    @Test func theProjectFilterOffersNoProjectWhoseOnlyItemsAreFindings() {
        var finding = AttentionFixtures.fixture(type: .system_health)
        finding.item.id = "finding"
        finding.item.project_id = "project-findings"
        var unscoped = AttentionFixtures.fixture(type: .system_health)
        unscoped.item.id = "unscoped"
        unscoped.item.project_id = UnifiedList.noProject
        unscoped.item.subject = .project(.init(subject_type: .project, subject_id: "none"))
        let list = UnifiedList(
            open: [finding, unscoped, projectItem("question", project: "project-work")], closed: [],
            tasks: [], projectFilter: nil)

        #expect(list.knownProjects == ["project-work"])
        #expect(!list.offersNoProject)
        #expect(list.isFinding(itemID: "finding"))
        #expect(!list.isFinding(itemID: "question"))
    }

    @Test func aFilteredOutTaskKeepsItsItemsFromReadingAsScopedRows() {
        let list = UnifiedList(
            open: [taskItem("item", task: "task-other")], closed: [],
            tasks: [task("task-other", project: "oriole")], projectFilter: "freeside")

        #expect(list.rows.isEmpty)
    }

    @Test func noProjectKeepsScopedItemsWithoutAProjectAndNoTask() {
        var unnamed = projectItem("unnamed", project: "")
        unnamed.item.subject = .project(.init(subject_type: .project, subject_id: ""))
        let list = UnifiedList(
            open: [unnamed, projectItem("named", project: "freeside")], closed: [],
            tasks: [task("task-a")], projectFilter: UnifiedList.noProject)

        #expect(list.needsYou.map(\.id) == [.item("unnamed")])
        #expect(list.working.isEmpty)
    }

    @Test func noProjectIsOfferedOnlyWhenAHeldItemNamesNone() {
        let tasks = [task("task-a")]
        #expect(
            !UnifiedList(
                open: [projectItem("named", project: "freeside")], closed: [], tasks: tasks,
                projectFilter: nil
            ).offersNoProject)
        #expect(
            UnifiedList(open: [], closed: [systemItem("system")], tasks: tasks, projectFilter: nil)
                .offersNoProject)
        var underTask = taskItem("under-task", task: "task-a")
        underTask.item.project_id = ""
        #expect(!UnifiedList(open: [underTask], closed: [], tasks: tasks, projectFilter: nil).offersNoProject)
    }

    @Test func knownProjectsUnionItemsAndTasksWhateverTheFilter() {
        let list = UnifiedList(
            open: [projectItem("item", project: "beta"), systemItem("system")],
            closed: [projectItem("closed", project: "gamma")],
            tasks: [task("task-a", project: "alpha"), task("task-b", project: "beta")],
            projectFilter: "alpha")

        #expect(list.knownProjects == ["alpha", "beta", "gamma"])
    }

    @Test func knownProjectsUnionsConfiguredProjectsWithSyncedEntities() {
        let list = UnifiedList(
            open: [projectItem("item", project: "beta")],
            closed: [],
            tasks: [task("task-a", project: "alpha")],
            configuredProjects: ["delta", "alpha"],
            projectFilter: "delta")

        #expect(list.knownProjects == ["alpha", "beta", "delta"])
    }

    @Test func composerProjectsUsesConfiguredListWhenPresentAndFallsBackWhenAbsent() {
        let tasks = [task("task-a", project: "retired"), task("task-b", project: "freeside")]
        let configured: [Components.Schemas.ConfiguredProject] = [
            .init(project_id: "empty-project", display_name: .init(text: "empty-project", source: .identifier)),
            .init(project_id: "freeside", display_name: .init(text: "freeside-ai/freeside", source: .name)),
        ]

        #expect(TaskDisplay.composerProjects(configured: configured, tasks: tasks) == ["empty-project", "freeside"])
        #expect(TaskDisplay.composerProjects(configured: [], tasks: tasks) == [])
        #expect(TaskDisplay.composerProjects(configured: nil, tasks: tasks) == ["freeside", "retired"])
    }

    @Test func projectRepositoriesComeFromNamedProjectDisplayNames() {
        var named = task("task-a", project: "alpha")
        named.task.display_names.project = .init(text: "freeside-ai/freeside", source: .name)
        var fallback = task("task-b", project: "beta")
        fallback.task.display_names.project = .init(text: "beta", source: .identifier)
        #expect(TaskDisplay.projectRepositories(in: [named, fallback]) == ["alpha": "freeside-ai/freeside"])

        let configured: [Components.Schemas.ConfiguredProject] = [
            .init(project_id: "empty-named", display_name: .init(text: "owner/empty-named", source: .name)),
            .init(project_id: "empty-id", display_name: .init(text: "empty-id", source: .identifier)),
        ]
        #expect(
            TaskDisplay.projectRepositories(configured: configured, in: [named, fallback]) == [
                "alpha": "freeside-ai/freeside",
                "empty-named": "owner/empty-named",
            ])
    }

    @Test func nextItemSkipsTheConcludedItemAndOneConcludedLocally() {
        var concluded = taskItem("concluded", task: "task-a", created: 30)
        concluded.item.status = .resolved
        let list = UnifiedList(
            open: [
                concluded, taskItem("current", task: "task-b", created: 20),
                taskItem("next", task: "task-a", created: 10),
            ],
            closed: [], tasks: [task("task-a"), task("task-b")], projectFilter: nil)

        #expect(list.nextOpenItemID(excluding: "current") == "next")
        #expect(list.nextOpenItemID(inTask: "task-a", excluding: "current") == "next")
        #expect(list.nextOpenItemID(inTask: "task-b", excluding: "current") == nil)
    }

    @Test func conclusionAdvanceStaysInsideTheFilteredProject() {
        let list = UnifiedList(
            open: [
                projectItem("other", project: "oriole"), projectItem("current", project: "freeside"),
                projectItem("same", project: "freeside"),
            ],
            closed: [], tasks: [], projectFilter: "freeside")

        #expect(list.nextOpenItemID(excluding: "current") == "same")
    }

    @Test func workingKeywordsFollowTheStageAndNeverHideAStatus() {
        var snapshot = TaskFixtures.defaultTasks()[0].task
        snapshot.lifecycle = .active
        snapshot.cancellation = nil
        func row(_ status: String, stage: Components.Schemas.StageName?) -> TaskDisplay.SectionRow {
            TaskDisplay.workingRow(
                snapshot,
                position: position(status: status),
                stage: stage.map { .init(stage: $0, round: nil) })
        }
        #expect(row("In Progress", stage: .specification).keyword == "Specifying")
        #expect(row("In Progress", stage: .implementation).keyword == "Implementing")
        #expect(row("In Progress", stage: .review).keyword == "Reviewing")
        #expect(row("In Progress", stage: .verification).keyword == "Verifying")
        #expect(row("Queued", stage: .implementation).keyword == "Parked")
        #expect(row("On Hold", stage: .implementation).keyword == "Parked")
        #expect(row("Execution Failed", stage: .implementation).keyword == "Execution Failed")
        #expect(row("Stopping", stage: .review).keyword == "Stopping")
    }

    @Test func issueRetriesShowTheirOutcomeAndShareTheirIssue() {
        #expect(
            [.finished, .stopped, .abandoned, .active].map { TaskDisplay.outcome(task("t", lifecycle: $0).task) }
                == [.finished, .stopped, .abandoned, nil])

        var retries = TaskFixtures.issueRetries()
        retries[0].task.display_names.task = .init(text: "An earlier agent name", source: .agent)
        #expect(
            retries.map { TaskDisplay.finishedContext($0.task, showsIdentifier: false) }
                == Array(
                    repeating: .init(
                        project: "freeside", references: [.issue(80)], spoken: "freeside · Issue 80"), count: 3))
        #expect(
            retries.map { TaskDisplay.finishedContext($0.task, showsIdentifier: true) }
                == retries.map {
                    let id = ShortIdentifier.short($0.task.id)
                    return .init(
                        project: "freeside", references: [.issue(80)], markers: [id],
                        spoken: "freeside · Issue 80 · \(id)")
                })
        #expect(
            TaskDisplay.finishedContext(retries[0].task, pullRequest: 105, showsIdentifier: false)?.references
                == [.issue(80), .pullRequest(105)])
        var other = task("task-other", lifecycle: .finished)
        other.task.source = nil
        other.task.issue = nil
        #expect(TaskDisplay.finishedContext(other.task, showsIdentifier: false) == nil)
        other.task.id = "task-01JC4XQ2ZB8M5N7P9R3T6V8W0Y"
        #expect(
            TaskDisplay.finishedContext(other.task, showsIdentifier: true)?.spoken
                == "\(TaskDisplay.projectName(other.task)) · task-01JC4XQ2…")
        other.task.id = "task-other"
        #expect(TaskDisplay.ambiguousTaskIDs(retries + [other]) == Set(retries.map(\.task.id)))

        let list = UnifiedList(open: [], closed: [], tasks: retries, projectFilter: nil)
        #expect(list.finished.map(\.id) == retries.reversed().map { .task($0.task.id) })
    }

    @Test func aParkedRowNamesItsHoldAndAFinishedRowIsFaint() throws {
        var snapshot = try #require(TaskFixtures.defaultTasks().first { $0.task.issue != nil }).task
        let issue = try #require(snapshot.issue).value1.issue_number
        snapshot.cancellation = nil
        let parked = TaskDisplay.workingRow(
            snapshot, position: position(status: "On Hold", hold: .usage_pool_exhausted), stage: nil,
            pullRequest: 9)
        let hold = RunDisplay.label(.usage_pool_exhausted)
        #expect(parked.context.markers == [hold])
        #expect(
            parked.context.spoken
                == "\(TaskDisplay.projectName(snapshot)) · Issue \(issue) · Pull request 9 · \(hold)")
        #expect(TaskDisplay.finishedRow(snapshot, position: nil).cut == .faint)
    }

    @Test func aPositionFilterHoldsExactlyTheTasksItsCountHolds() throws {
        let open = WorkStatusFixtures.openItems()
        let tasks = WorkStatusFixtures.tasks()
        var closed = projectItem("closed-scoped", project: WorkStatusFixtures.project)
        closed.item.status = .resolved
        for projectFilter in [nil, WorkStatusFixtures.project, WorkStatusFixtures.otherProject] {
            let status = WorkStatus(open: open, tasks: tasks, projectFilter: projectFilter)
            try #require(!status.groups.isEmpty)
            for group in status.groups {
                let list = UnifiedList(
                    open: open, closed: [closed], tasks: tasks, projectFilter: projectFilter,
                    narrowing: .position(group.position))
                #expect(list.rows.map(\.id) == group.taskIDs.map(UnifiedSelection.task), "\(group.position)")
                #expect(list.finished.isEmpty)
            }
        }
    }

    private func filters(
        _ current: UnifiedList.Filters, showing selection: UnifiedSelection?,
        tasks: [Components.Schemas.TaskSnapshot] = WorkStatusFixtures.tasks(),
        runs: [Components.Schemas.RunSnapshot] = []
    ) -> UnifiedList.Filters {
        UnifiedList.filters(
            current, showing: selection, open: WorkStatusFixtures.openItems(), closed: [], tasks: tasks, runs: runs)
    }

    @Test func aRouteToAHiddenRowDropsTheFiltersThatHideIt() {
        let review = UnifiedList.Filters(projectID: nil, narrowing: .position(.stage("review")))
        #expect(filters(review, showing: .task("task-spec")) == .init(projectID: nil, narrowing: nil))
        #expect(filters(review, showing: .item("item-project")) == .init(projectID: nil, narrowing: nil))

        let freesideReview = UnifiedList.Filters(
            projectID: WorkStatusFixtures.project, narrowing: .position(.stage("review")))
        #expect(
            filters(freesideReview, showing: .task("task-spec"))
                == .init(projectID: WorkStatusFixtures.project, narrowing: nil))
        #expect(
            filters(freesideReview, showing: .task("task-other-project")) == .init(projectID: nil, narrowing: nil))
        #expect(filters(freesideReview, showing: .task("no-such-task")) == freesideReview)
    }

    @Test func theSelectedRowStaysUnderThePositionFilterAfterItMoves() throws {
        let implementation = UnifiedList.Filters(projectID: nil, narrowing: .position(.stage("implementation")))
        let selected = filters(implementation, showing: .task("task-implement"))
        #expect(selected.keptSelection == .task("task-implement"))
        #expect(selected.narrowing == .position(.stage("implementation")))

        var tasks = WorkStatusFixtures.tasks()
        let index = try #require(tasks.firstIndex { $0.task.id == "task-implement" })
        tasks[index].task.current_position = .init(
            value1: .init(run_id: "run-task-implement", stage: "review", round: nil, hold_reason: nil))
        let moved = UnifiedList(
            open: WorkStatusFixtures.openItems(), closed: [], tasks: tasks, projectFilter: nil,
            narrowing: .position(.stage("implementation")), keeping: selected.keptSelection)
        #expect(moved.rows.map(\.id) == [.task("task-implement"), .task("task-implementation")])
        #expect(filters(selected, showing: .task("task-implement"), tasks: tasks) == selected)

        #expect(filters(selected, showing: nil, tasks: tasks).keptSelection == nil)
        #expect(
            filters(selected, showing: .task("task-implementation"), tasks: tasks).keptSelection
                == .task("task-implementation"))
        #expect(filters(.init(projectID: nil, narrowing: nil), showing: .task("task-spec")).keptSelection == nil)
    }

    @Test func aKeptScopedItemStaysUnderAPositionFilterWithinItsProject() {
        var closed = projectItem("closed-scoped", project: WorkStatusFixtures.project)
        closed.item.status = .resolved
        func rows(keeping kept: UnifiedSelection, project: String? = nil) -> [UnifiedSelection] {
            UnifiedList(
                open: WorkStatusFixtures.openItems(), closed: [closed], tasks: WorkStatusFixtures.tasks(),
                projectFilter: project, narrowing: .position(.stage("implementation")), keeping: kept
            ).rows.map(\.id)
        }
        let counted: [UnifiedSelection] = [.task("task-implement"), .task("task-implementation")]
        #expect(rows(keeping: .item("item-project")) == [.item("item-project")] + counted)
        #expect(rows(keeping: .item("closed-scoped")) == counted + [.item("closed-scoped")])
        #expect(rows(keeping: .item("closed-scoped"), project: WorkStatusFixtures.otherProject).isEmpty)

        let kept = UnifiedList.Filters(
            projectID: nil, narrowing: .position(.stage("implementation")), keptSelection: .item("item-project"))
        #expect(filters(kept, showing: .item("item-project")) == kept)
        #expect(filters(kept, showing: counted[0]).keptSelection == counted[0])
    }

    private func run(_ id: String, task taskID: String, waitingOn pool: String?) -> Components.Schemas.RunSnapshot {
        var snapshot = RunFixtures.defaultRuns()[0]
        snapshot.run.id = id
        snapshot.run.task_id = taskID
        snapshot.run.hold_reason = pool.map { _ in .init(value1: .usage_pool_exhausted) }
        snapshot.run.hold_usage_pool = pool
        return snapshot
    }

    private func slotWaiters(
        runs: [Components.Schemas.RunSnapshot], keeping keptSelection: UnifiedSelection? = nil
    ) -> [UnifiedSelection] {
        UnifiedList(
            open: WorkStatusFixtures.openItems(), closed: [], tasks: WorkStatusFixtures.tasks(), runs: runs,
            projectFilter: nil, narrowing: .waitingForSlot(pool: "pool-a"), keeping: keptSelection
        ).rows.map(\.id)
    }

    @Test func aSlotNarrowingHoldsOneRowPerTaskWaitingOnThePool() {
        let runs = [
            run("run-capacity-1", task: "task-capacity", waitingOn: "pool-a"),
            run("run-capacity-2", task: "task-capacity", waitingOn: "pool-a"),
            run("run-implement", task: "task-implement", waitingOn: "pool-a"),
            run("run-parallel", task: "task-parallel", waitingOn: "pool-b"),
            run("run-spec", task: "task-spec", waitingOn: nil),
        ]
        #expect(slotWaiters(runs: runs) == [.task("task-implement"), .task("task-capacity")])
        #expect(slotWaiters(runs: []).isEmpty)
    }

    @Test func aTaskLeavesTheSlotNarrowingWhenItsLastHoldClearsUnlessKept() {
        let waiting = [
            run("run-capacity-1", task: "task-capacity", waitingOn: "pool-a"),
            run("run-capacity-2", task: "task-capacity", waitingOn: "pool-a"),
            run("run-implement", task: "task-implement", waitingOn: "pool-a"),
        ]
        var oneCleared = waiting
        oneCleared[0] = run("run-capacity-1", task: "task-capacity", waitingOn: nil)
        #expect(slotWaiters(runs: oneCleared) == [.task("task-implement"), .task("task-capacity")])

        var bothCleared = oneCleared
        bothCleared[1] = run("run-capacity-2", task: "task-capacity", waitingOn: nil)
        #expect(slotWaiters(runs: bothCleared) == [.task("task-implement")])

        let narrowing = UnifiedList.Filters(projectID: nil, narrowing: .waitingForSlot(pool: "pool-a"))
        let selected = filters(narrowing, showing: .task("task-capacity"), runs: waiting)
        #expect(selected.keptSelection == .task("task-capacity"))
        #expect(
            slotWaiters(runs: bothCleared, keeping: selected.keptSelection)
                == [.task("task-implement"), .task("task-capacity")])
        #expect(filters(selected, showing: .task("task-capacity"), runs: bothCleared) == selected)
    }

    private func position(
        status: String, hold: Components.Schemas.RunHoldReason? = nil
    ) -> TaskDisplay.Position {
        TaskDisplay.Position(
            heading: nil, rail: .init(entries: [], summary: ""), holdReason: hold, status: status)
    }
}
