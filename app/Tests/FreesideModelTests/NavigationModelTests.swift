import Foundation
import FreesideAPI
import FreesideTestSupport
import Testing

@testable import FreesideModel

@Suite @MainActor struct NavigationModelTests {
    private func list(
        _ store: InboxStore, tasks: [Components.Schemas.TaskSnapshot] = []
    ) -> UnifiedList {
        UnifiedList(
            open: store.openSnapshots, closed: store.closedSnapshots, tasks: tasks,
            projectFilter: store.projectID)
    }

    private func task(
        holding itemIDs: [String] = ["item-a"]
    ) -> (store: InboxStore, task: Components.Schemas.TaskSnapshot) {
        let task = TaskFixtures.defaultTasks()[0]
        let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
        store.replaceAll(
            with: itemIDs.enumerated().map { index, id in
                var snapshot = AttentionFixtures.fixture(type: .agent_question)
                snapshot.item.id = id
                snapshot.item.created_at = Date(timeIntervalSince1970: 1000 - Double(index))
                snapshot.item.subject = .task(
                    .init(subject_type: .task, subject_id: task.task.id, task_id: task.task.id))
                return snapshot
            })
        return (store, task)
    }

    @Test func aTaskLaunchOpensTheTask() {
        let navigation = NavigationModel(
            launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: TaskFixtures.retryTaskID))

        #expect(navigation.path == [.task(TaskFixtures.retryTaskID)])
        #expect(navigation.taskSelection == TaskFixtures.retryTaskID)
        #expect(navigation.runSelection == nil)
        #expect(navigation.attentionSelection == nil)
    }

    private func launch(
        devices: Bool = false, routing: Bool = false, usage: Bool = false, systemHealth: Bool = false,
        selection: String? = nil
    ) -> NavigationModel {
        NavigationModel(
            launchInputs: LaunchInputs(
                colorSchemeRaw: nil, selectionRaw: selection, devicesPresented: devices,
                routingPresented: routing, usagePresented: usage, systemHealthPresented: systemHealth))
    }

    @Test func aPlainLaunchSelectsGeneralAndAsksForNoSettings() {
        let plain = launch()
        #expect(plain.settingsPane == .general)
        #expect(plain.settingsRoute.isEmpty)
        #expect(!plain.settingsWindowRequested)
    }

    @Test func eachSettingsLaunchSelectsItsPanePushesItAndAsksForTheWindow() {
        for (navigation, pane) in [
            (launch(devices: true), NavigationModel.SettingsPage.devices),
            (launch(routing: true), .agents),
            (launch(systemHealth: true), .systemHealth),
        ] {
            #expect(navigation.settingsPane == pane)
            #expect(navigation.settingsRoute == [.list, .pane(pane)])
            #expect(navigation.settingsWindowRequested)
        }
    }

    @Test func aUsageLaunchPushesUsageAndAsksForItsWindowAndNoSettings() {
        for navigation in [launch(usage: true), launch(usage: true, systemHealth: true)] {
            #expect(navigation.phoneRoute == [.usage])
            #expect(navigation.usageWindowRequested)
            #expect(!navigation.settingsWindowRequested)
            #expect(navigation.settingsPane == .general)

            navigation.consumeUsageWindowRequest()
            #expect(!navigation.usageWindowRequested)
        }
    }

    @Test func devicesBeatsRoutingBeatsUsageAtLaunch() {
        #expect(launch(devices: true, routing: true).settingsPane == .devices)
        for (navigation, pane) in [
            (launch(devices: true, usage: true), NavigationModel.SettingsPage.devices),
            (launch(routing: true, usage: true), .agents),
        ] {
            #expect(navigation.phoneRoute == [.settings(.list), .settings(.pane(pane))])
            #expect(navigation.settingsWindowRequested)
            #expect(!navigation.usageWindowRequested)
        }
    }

    @Test func usagePushesOverTheListAndBackReturnsToIt() {
        let navigation = launch()
        let revision = navigation.operatorNavigationRevision
        navigation.openUsage()
        #expect(navigation.phoneRoute == [.usage])
        #expect(navigation.operatorNavigationRevision > revision)

        navigation.openSystemHealth()
        #expect(navigation.phoneRoute == [.usage, .settings(.list), .settings(.pane(.systemHealth))])

        navigation.setPhoneRoute([.usage])
        #expect(navigation.settingsRoute.isEmpty)
        #expect(navigation.usagePushed)

        navigation.setPhoneRoute([])
        #expect(!navigation.usagePushed)
        #expect(navigation.phoneRoute.isEmpty)
    }

    @Test func scopedTasksPushOverWorkStatusAndBackReturnsToIt() {
        let navigation = launch()
        navigation.showScopedTasks()
        #expect(navigation.phoneRoute.isEmpty)

        navigation.route(to: .workStatus)
        navigation.showScopedTasks()
        #expect(navigation.phoneRoute == [.destination(.workStatus), .scopedTasks])

        navigation.setPhoneRoute([.destination(.workStatus)])
        #expect(!navigation.scopedTasksPushed)
        #expect(navigation.path == [.workStatus])

        navigation.showScopedTasks()
        navigation.route(to: .task(TaskFixtures.retryTaskID))
        #expect(navigation.phoneRoute == [.destination(.task(TaskFixtures.retryTaskID))])
    }

    @Test func aLinkedItemLeavesUsage() {
        let navigation = launch()
        navigation.openUsage()
        navigation.route(toLinkedItem: "item-a")
        #expect(navigation.phoneRoute == [.destination(.attentionItem("item-a"))])
    }

    @Test func aFindingRowPushesItsCardOverTheSystemHealthPane() {
        let navigation = launch()
        navigation.openFinding("finding-a")
        #expect(navigation.settingsRoute == [.list, .pane(.systemHealth), .finding("finding-a")])
        #expect(navigation.settingsPane == .systemHealth)
        #expect(navigation.settingsFinding == "finding-a")
        #expect(navigation.path.isEmpty)

        navigation.closeFinding()
        #expect(navigation.settingsRoute == [.list, .pane(.systemHealth)])
        #expect(navigation.settingsFinding == nil)
        navigation.closeFinding()
        #expect(navigation.settingsRoute == [.list, .pane(.systemHealth)])
    }

    @Test func openingSystemHealthLandsOnThePaneWithOrWithoutAFinding() {
        let navigation = launch()
        navigation.route(to: .attentionItem("item-a"))
        navigation.selectSettingsPane(.daemon)
        let revision = navigation.operatorNavigationRevision

        navigation.openSystemHealth(finding: "finding-a")
        #expect(navigation.settingsRoute == [.list, .pane(.systemHealth), .finding("finding-a")])
        #expect(navigation.settingsPane == .systemHealth)
        #expect(navigation.settingsFinding == "finding-a")
        #expect(
            navigation.phoneRoute == [
                .destination(.attentionItem("item-a")),
                .settings(.list), .settings(.pane(.systemHealth)), .settings(.finding("finding-a")),
            ])
        #expect(navigation.operatorNavigationRevision > revision)

        navigation.selectSettingsPane(.daemon)
        navigation.openSystemHealth()
        #expect(navigation.settingsRoute == [.list, .pane(.systemHealth)])
        #expect(navigation.settingsPane == .systemHealth)
        #expect(navigation.settingsFinding == nil)
        #expect(navigation.path == [.attentionItem("item-a")])
    }

    @Test func choosingAPaneOrRoutingAwayLeavesTheFindingSeat() {
        let navigation = launch()
        navigation.openFinding("finding-a")
        navigation.selectSettingsPane(.daemon)
        #expect(navigation.settingsFinding == nil)
        #expect(navigation.settingsPane == .daemon)

        navigation.openFinding("finding-a")
        navigation.selectSettingsPane(.systemHealth)
        #expect(navigation.settingsFinding == nil)
        #expect(navigation.settingsPane == .systemHealth)

        navigation.openFinding("finding-a")
        navigation.route(toLinkedItem: "item-a")
        #expect(navigation.settingsRoute.isEmpty)
        #expect(navigation.settingsFinding == nil)
    }

    @Test func aSettingsLaunchOpensOverItsSelection() {
        let navigation = launch(devices: true, selection: TaskFixtures.retryTaskID)
        #expect(navigation.path == [.task(TaskFixtures.retryTaskID)])
        #expect(navigation.settingsRoute == [.list, .pane(.devices)])
    }

    @Test func openingSettingsAfterALaunchKeepsTheSelectedPane() {
        let navigation = launch(devices: true)
        navigation.consumeSettingsWindowRequest()
        #expect(!navigation.settingsWindowRequested)

        navigation.setSettingsRoute([])
        navigation.openSettings()
        #expect(navigation.settingsRoute == [.list])
        #expect(navigation.settingsPane == .devices)
    }

    @Test func aPaneRowPushesItsPaneAndAPopKeepsIt() {
        let navigation = launch()
        navigation.openSettings()
        navigation.pushSettingsPane(.daemon)
        #expect(navigation.settingsRoute == [.list, .pane(.daemon)])
        #expect(navigation.settingsPane == .daemon)

        navigation.setSettingsRoute([.list])
        #expect(navigation.settingsRoute == [.list])
        #expect(navigation.settingsPane == .daemon)

        navigation.setSettingsRoute([])
        #expect(navigation.settingsRoute.isEmpty)
        #expect(navigation.settingsPane == .daemon)
    }

    @Test func theSourceListSelectsAPaneWithoutPushingOne() {
        let navigation = launch()
        navigation.selectSettingsPane(.notifications)
        #expect(navigation.settingsPane == .notifications)
        #expect(navigation.settingsRoute.isEmpty)
    }

    @Test func settingsStaysOffTheTaskRoute() {
        let navigation = launch(selection: TaskFixtures.retryTaskID)
        navigation.openSettings()
        navigation.pushSettingsPane(.workflow)
        #expect(navigation.path == [.task(TaskFixtures.retryTaskID)])
        #expect(navigation.taskSelection == TaskFixtures.retryTaskID)

        navigation.returnToList()
        #expect(navigation.settingsRoute.isEmpty)
        #expect(navigation.path == [.task(TaskFixtures.retryTaskID)])
    }

    @Test func returningToTheListLeavesSettingsAndTheUsagePageUnderIt() {
        let navigation = launch()
        navigation.openUsage()
        navigation.openSystemHealth()

        navigation.returnToList()
        #expect(navigation.phoneRoute.isEmpty)
    }

    @Test func theSlotRowLeavesUsageAndAsksForItsWaitersOnce() {
        let navigation = launch(selection: TaskFixtures.retryTaskID)
        navigation.openUsage()
        #expect(navigation.slotWaitersRequest == nil)

        navigation.showSlotWaiters(pool: "pool-a")
        #expect(navigation.slotWaitersRequest == "pool-a")
        #expect(navigation.phoneRoute == [.destination(.task(TaskFixtures.retryTaskID))])

        navigation.consumeSlotWaitersRequest()
        #expect(navigation.slotWaitersRequest == nil)
    }

    @Test func aRouteLeavesTheSettingsPath() {
        let navigation = launch()
        navigation.pushSettingsPane(.devices)
        navigation.route(toLinkedItem: "item-a")
        #expect(navigation.path == [.attentionItem("item-a")])
        #expect(navigation.settingsRoute.isEmpty)
        #expect(navigation.settingsPane == .devices)
    }

    @Test func theOneStackCarriesTheTaskRouteThenTheSettingsPath() {
        let navigation = launch()
        navigation.setPhoneRoute([.destination(.task(TaskFixtures.retryTaskID))])
        #expect(navigation.path == [.task(TaskFixtures.retryTaskID)])

        navigation.openSettings()
        navigation.pushSettingsPane(.devices)
        #expect(
            navigation.phoneRoute == [
                .destination(.task(TaskFixtures.retryTaskID)), .settings(.list), .settings(.pane(.devices)),
            ])

        navigation.setPhoneRoute(Array(navigation.phoneRoute.dropLast()))
        #expect(navigation.settingsRoute == [.list])
        #expect(navigation.path == [.task(TaskFixtures.retryTaskID)])
        navigation.setPhoneRoute(Array(navigation.phoneRoute.dropLast()))
        #expect(navigation.settingsRoute.isEmpty)
        #expect(navigation.path == [.task(TaskFixtures.retryTaskID)])
        #expect(navigation.settingsPane == .devices)
    }

    @Test func aLaunchComposerIsOfferedToItsItemUntilConsumed() {
        let navigation = NavigationModel(
            launchInputs: LaunchInputs(
                colorSchemeRaw: nil, selectionRaw: "item-spec_approval",
                composerRaw: "request_changes"))

        #expect(
            navigation.launchComposer
                == .init(itemID: "item-spec_approval", composer: .requestChanges))
        #expect(navigation.launchComposer(for: "item-spec_approval") == .requestChanges)
        #expect(navigation.launchComposer(for: "item-agent_question") == nil)

        navigation.route(to: .attentionItem("item-agent_question"))
        navigation.route(to: .attentionItem("item-spec_approval"))
        #expect(navigation.launchComposer(for: "item-spec_approval") == .requestChanges)

        navigation.consumeLaunchComposer()
        #expect(navigation.launchComposer == nil)
        #expect(navigation.launchComposer(for: "item-spec_approval") == nil)
    }

    @Test func aLaunchWithoutAComposerRequestsNone() {
        let navigation = NavigationModel(
            launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: "item-spec_approval"))

        #expect(navigation.attentionSelection == "item-spec_approval")
        #expect(navigation.launchComposer == nil)
    }

    @Test func aRunLaunchLinkOpensItsTaskWithTheRunPushed() {
        let navigation = NavigationModel(
            launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: RunFixtures.activeRunID))

        #expect(
            navigation.path == [
                .task(TaskFixtures.retryTaskID),
                .run(taskID: TaskFixtures.retryTaskID, runID: RunFixtures.activeRunID),
            ])
        #expect(navigation.taskSelection == TaskFixtures.retryTaskID)
        #expect(navigation.runSelection == RunFixtures.activeRunID)
    }

    @Test func anItemLaunchStaysRoutedAsALinkDoes() {
        let navigation = NavigationModel(
            launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: "item-spec_approval"))

        #expect(navigation.path == [.attentionItem("item-spec_approval")])
        #expect(navigation.linkedItemID == "item-spec_approval")
    }

    @Test func theStackDrivesTheSelectionsAndARepairIsNotOperatorNavigation() {
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        let revision = navigation.operatorNavigationRevision
        let task = NavigationModel.Destination.task(TaskFixtures.retryTaskID)
        let run = NavigationModel.Destination.run(
            taskID: TaskFixtures.retryTaskID, runID: RunFixtures.activeRunID)

        navigation.setPath([task, run])
        #expect(navigation.taskSelection == TaskFixtures.retryTaskID)
        #expect(navigation.runSelection == RunFixtures.activeRunID)
        #expect(navigation.operatorNavigationRevision == revision + 1)

        navigation.setPath([task])
        #expect(navigation.runSelection == nil)
        #expect(navigation.taskSelection == TaskFixtures.retryTaskID)

        navigation.repairSelection(in: list(InboxStore(client: APIClientFactory.mock(server: MockServer()))))
        #expect(navigation.taskSelection == nil)
        #expect(navigation.operatorNavigationRevision == revision + 2)
    }

    @Test func macSelectionDropsTheRunAndCloseRunReturnsToTheTask() {
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        navigation.route(to: .run(taskID: TaskFixtures.retryTaskID, runID: RunFixtures.activeRunID))

        navigation.closeRun()
        #expect(navigation.runSelection == nil)
        #expect(navigation.taskSelection == TaskFixtures.retryTaskID)
        #expect(navigation.path == [.task(TaskFixtures.retryTaskID)])

        navigation.route(to: .run(taskID: TaskFixtures.retryTaskID, runID: RunFixtures.activeRunID))
        navigation.select(.task(TaskFixtures.retryTaskID))
        #expect(navigation.runSelection == RunFixtures.activeRunID, "reselecting the same task keeps its run")
        navigation.select(.task(TaskFixtures.legacyTaskID))
        #expect(navigation.runSelection == nil)
        #expect(navigation.path == [.task(TaskFixtures.legacyTaskID)])
        navigation.select(nil)
        #expect(navigation.path.isEmpty)
    }

    @Test func oneRouteHoldsAnItemOrATaskNeverBoth() {
        let navigation = NavigationModel(
            launchInputs: LaunchInputs(
                colorSchemeRaw: nil,
                selectionRaw: "item-spec_approval"))

        navigation.route(to: .run(taskID: TaskFixtures.retryTaskID, runID: RunFixtures.activeRunID))
        #expect(navigation.attentionSelection == nil)
        #expect(navigation.taskSelection == TaskFixtures.retryTaskID)

        navigation.route(to: .attentionItem("item-blocked"))
        #expect(navigation.path == [.attentionItem("item-blocked")])
        #expect(navigation.taskSelection == nil)
        #expect(navigation.runSelection == nil)
    }

    @Test func aLinkedItemStaysRoutedWhenTheListDoesNotHoldIt() {
        let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
        store.replaceAll(with: AttentionFixtures.defaultInbox().filter { $0.item.id == "item-blocked" })
        let navigation = NavigationModel(launchInputs: .standard())

        navigation.route(toLinkedItem: "item-spec_approval")
        navigation.repairSelection(in: list(store))
        #expect(navigation.path == [.attentionItem("item-spec_approval")])

        navigation.route(to: .attentionItem("item-blocked"))
        navigation.route(to: .attentionItem("item-spec_approval"))
        #expect(navigation.linkedItemID == nil)
        navigation.repairSelection(in: list(store))
        #expect(navigation.path.isEmpty)
    }

    @Test func aLinkedCardClosesOnceTheListThatHeldItLosesItsTask() {
        let (store, task) = task()
        let navigation = NavigationModel(launchInputs: .standard())

        navigation.route(toLinkedItem: "item-a")
        navigation.noteLinkedItem(in: list(store, tasks: [task]))
        navigation.repairSelection(in: list(store, tasks: [task]))
        #expect(navigation.path == [.attentionItem("item-a")])

        navigation.repairSelection(in: list(store))
        #expect(navigation.path.isEmpty)

        navigation.route(toLinkedItem: "item-a")
        navigation.repairSelection(in: list(store))
        #expect(navigation.path == [.attentionItem("item-a")])
    }

    @Test func aLinkedCardWithoutATaskSurvivesAFilterThatHidesIt() throws {
        let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
        var card = AttentionFixtures.fixture(type: .agent_question)
        card.item.subject = .project(.init(subject_type: .project, subject_id: card.item.project_id))
        store.replaceAll(with: [card])
        let navigation = NavigationModel(launchInputs: .standard())

        navigation.route(toLinkedItem: card.item.id)
        navigation.noteLinkedItem(in: list(store))
        #expect(list(store).holds(.item(card.item.id)))
        store.projectID = "another-project"
        #expect(!list(store).holds(.item(card.item.id)))
        navigation.repairSelection(in: list(store))
        #expect(navigation.path == [.attentionItem(card.item.id)])
    }

    @Test func aFindingOpenedFromTheStoppedNoticeStaysRouted() {
        let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
        let finding = AttentionFixtures.blockingSystemHealth()
        store.replaceAll(with: [finding])
        let navigation = NavigationModel(launchInputs: .standard())

        navigation.route(to: .attentionItem(finding.item.id))
        navigation.repairSelection(in: list(store), previouslyOpen: [finding.item.id])
        #expect(navigation.path == [.attentionItem(finding.item.id)])

        var resolved = finding
        resolved.item.status = .resolved
        store.replaceAll(with: [resolved])
        navigation.repairSelection(in: list(store), previouslyOpen: [finding.item.id])
        #expect(navigation.path == [.attentionItem(finding.item.id)])
    }

    @Test func leavingALinkedItemEndsItsExemption() {
        let navigation = NavigationModel(launchInputs: .standard())

        navigation.route(toLinkedItem: "item-spec_approval")
        #expect(navigation.linkedItemID == "item-spec_approval")
        navigation.route(to: .attentionItem("item-spec_approval"))
        #expect(navigation.linkedItemID == "item-spec_approval")

        navigation.setPath([])
        #expect(navigation.linkedItemID == nil)

        navigation.route(toLinkedItem: "item-spec_approval")
        navigation.select(.attentionItem("item-blocked"))
        #expect(navigation.linkedItemID == nil)
    }

    @Test func everyLinkIsCountedEvenOneThatChangesNoRoute() {
        let launched = NavigationModel(
            launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: "item-spec_approval"))
        #expect(launched.linkOpenings == 1)

        let navigation = NavigationModel(launchInputs: .standard())
        #expect(navigation.linkOpenings == 0)
        navigation.route(toLinkedItem: "item-spec_approval")
        #expect(navigation.linkOpenings == 1)

        navigation.route(toLinkedItem: "item-spec_approval")
        #expect(navigation.linkOpenings == 2)
        #expect(navigation.path == [.attentionItem("item-spec_approval")])
        #expect(navigation.linkedItemID == "item-spec_approval")

        navigation.route(toLinkedItem: "item-blocked")
        #expect(navigation.linkOpenings == 3)
        #expect(navigation.path == [.attentionItem("item-blocked")])
        #expect(navigation.linkedItemID == "item-blocked")

        navigation.route(to: .task(TaskFixtures.retryTaskID))
        navigation.select(.attentionItem("item-spec_approval"))
        navigation.setPath([])
        #expect(navigation.linkOpenings == 3)
    }

    @Test func aTaskThatLeavesTheListTakesItsRunWithIt() {
        let (store, task) = task()
        let navigation = NavigationModel(launchInputs: .standard())
        navigation.route(to: .run(taskID: task.task.id, runID: "run-1"))

        navigation.repairSelection(in: list(store, tasks: [task]))
        #expect(navigation.runSelection == "run-1")

        navigation.repairSelection(in: list(store, tasks: []))
        #expect(navigation.path.isEmpty)
    }

    @Test func theLastOpenItemResolvingMovesTheRouteToItsTask() throws {
        let (store, task) = task()
        let navigation = NavigationModel(launchInputs: .standard())
        navigation.route(to: .attentionItem("item-a"))
        let revision = navigation.operatorNavigationRevision
        let previouslyOpen = Set(store.openSnapshots.map(\.item.id))

        var resolved = try #require(store.snapshotsByID["item-a"])
        resolved.item.status = .resolved
        store.replaceAll(with: [resolved])

        navigation.repairSelection(in: list(store, tasks: [task]), previouslyOpen: previouslyOpen)
        #expect(navigation.path == [.task(task.task.id)])
        #expect(navigation.operatorNavigationRevision == revision)
    }

    @Test func anItemResolvingBesideASiblingMovesTheRouteToTheSibling() throws {
        let (store, task) = task(holding: ["item-a", "item-b"])
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        navigation.route(to: .attentionItem("item-a"))
        let previouslyOpen = Set(store.openSnapshots.map(\.item.id))
        let revision = navigation.operatorNavigationRevision

        var resolved = try #require(store.snapshotsByID["item-a"])
        resolved.item.status = .resolved
        store.replaceAll(with: [resolved, try #require(store.snapshotsByID["item-b"])])
        navigation.repairSelection(in: list(store, tasks: [task]), previouslyOpen: previouslyOpen)

        #expect(navigation.path == [.attentionItem("item-b")])
        #expect(
            navigation.advanceAfterConclusion(
                itemID: "item-a", expectedOperatorNavigationRevision: revision,
                advancesToNextItem: true, list: list(store, tasks: [task])) == .advanced)
    }

    @Test func aClosedItemOpenedOnPurposeStaysOpen() throws {
        let (store, task) = task()
        var resolved = try #require(store.snapshotsByID["item-a"])
        resolved.item.status = .resolved
        store.replaceAll(with: [resolved])
        let navigation = NavigationModel(launchInputs: .standard())

        navigation.route(to: .attentionItem("item-a"))
        navigation.repairSelection(in: list(store, tasks: [task]))

        #expect(navigation.path == [.attentionItem("item-a")])
    }

    @Test func aResolvedScopedItemStaysSelectedInFinished() throws {
        let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
        var scoped = AttentionFixtures.fixture(type: .agent_question)
        scoped.item.id = "item-scoped"
        store.replaceAll(with: [scoped])
        let navigation = NavigationModel(launchInputs: .standard())
        navigation.route(to: .attentionItem("item-scoped"))
        let previouslyOpen = Set(store.openSnapshots.map(\.item.id))

        scoped.item.status = .resolved
        store.replaceAll(with: [scoped])
        let after = list(store)
        navigation.repairSelection(in: after, previouslyOpen: previouslyOpen)

        #expect(navigation.path == [.attentionItem("item-scoped")])
        #expect(after.finished.map(\.id) == [.item("item-scoped")])
    }

    @Test(arguments: [false, true])
    func aSupersededScopedProposalKeepsOnlyALinkedCardOpen(openedFromLink: Bool) throws {
        let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
        let superseded = AttentionFixtures.supersededEffectProposal()
        let successor = AttentionFixtures.fixture(type: .effect_proposal)
        var selected = successor
        selected.item.id = superseded.item.id
        store.replaceAll(with: [selected])
        let navigation = NavigationModel(launchInputs: .standard())
        if openedFromLink {
            navigation.route(toLinkedItem: selected.item.id)
        } else {
            navigation.route(to: .attentionItem(selected.item.id))
        }
        let previouslyOpen = Set(store.openSnapshots.map(\.item.id))

        store.replaceAll(with: [superseded, successor])
        let after = list(store)
        navigation.repairSelection(in: after, previouslyOpen: previouslyOpen)

        #expect(navigation.path == (openedFromLink ? [.attentionItem(selected.item.id)] : []))
        #expect(after.finished.isEmpty)
        #expect(after.needsYou.map(\.id) == [.item(successor.item.id)])
        let kept = try #require(store.snapshotsByID[superseded.item.id])
        #expect(kept.item.status == .superseded)
        #expect(kept.item.conclusion == superseded.item.conclusion)
    }

    @Test func conclusionAdvancesAlongNeedsYouThenRendersInboxClear() async throws {
        let server = MockServer()
        let store = await makeStore(server: server)
        let navigation = NavigationModel(
            launchInputs: LaunchInputs(
                colorSchemeRaw: nil,
                selectionRaw: "item-spec_approval"))
        let expectedNext = try #require(
            store.rows.first { $0.item.id != "item-spec_approval" }?.item.id)

        #expect(
            navigation.advanceAfterConclusion(
                itemID: "item-spec_approval",
                expectedOperatorNavigationRevision: navigation.operatorNavigationRevision,
                advancesToNextItem: true,
                list: list(store)) == .advanced)
        #expect(navigation.attentionSelection == expectedNext)

        store.replaceAll(with: [])
        navigation.route(to: .attentionItem("item-spec_approval"))
        #expect(
            navigation.advanceAfterConclusion(
                itemID: "item-spec_approval",
                expectedOperatorNavigationRevision: navigation.operatorNavigationRevision,
                advancesToNextItem: true,
                list: list(store)) == .inboxClear)
        #expect(navigation.attentionSelection == nil)
        #expect(navigation.path.isEmpty)
    }

    @Test func conclusionKeepsItsTaskSelectedWithoutThePreference() throws {
        let (store, task) = task()
        let navigation = NavigationModel(launchInputs: .standard())
        navigation.route(to: .attentionItem("item-a"))
        var resolved = try #require(store.snapshotsByID["item-a"])
        resolved.item.status = .resolved
        store.replaceAll(with: [resolved])

        #expect(
            navigation.advanceAfterConclusion(
                itemID: "item-a",
                expectedOperatorNavigationRevision: navigation.operatorNavigationRevision,
                advancesToNextItem: false,
                list: list(store, tasks: [task])) == .returnedToList)
        #expect(navigation.path == [.task(task.task.id)])
    }

    @Test func conclusionAfterTheListMovedTheRouteToTheTaskIsTheSameRoute() throws {
        let (store, task) = task()
        let navigation = NavigationModel(launchInputs: .standard())
        navigation.route(to: .attentionItem("item-a"))
        let revision = navigation.operatorNavigationRevision
        let previouslyOpen = Set(store.openSnapshots.map(\.item.id))
        var resolved = try #require(store.snapshotsByID["item-a"])
        resolved.item.status = .resolved
        store.replaceAll(with: [resolved])
        let after = list(store, tasks: [task])
        navigation.repairSelection(in: after, previouslyOpen: previouslyOpen)

        #expect(
            navigation.advanceAfterConclusion(
                itemID: "item-a", expectedOperatorNavigationRevision: revision,
                advancesToNextItem: false, list: after) == .returnedToList)
        #expect(navigation.path == [.task(task.task.id)])
    }

    @Test func conclusionOpensTheTasksNextItemWithoutThePreference() {
        let (store, task) = task(holding: ["item-a", "item-b"])
        let navigation = NavigationModel(launchInputs: .standard())
        navigation.route(to: .attentionItem("item-a"))

        #expect(
            navigation.advanceAfterConclusion(
                itemID: "item-a",
                expectedOperatorNavigationRevision: navigation.operatorNavigationRevision,
                advancesToNextItem: false,
                list: list(store, tasks: [task])) == .returnedToList)
        #expect(navigation.path == [.attentionItem("item-b")])
    }

    @Test func conclusionKeepsAScopedItemSelectedInFinished() throws {
        var scoped = AttentionFixtures.fixture(type: .task_proposal)
        scoped.item.status = .resolved
        scoped.item.decided_at = nil
        let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
        store.replaceAll(with: [scoped])
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        navigation.route(to: .attentionItem(scoped.item.id))

        let result = navigation.advanceAfterConclusion(
            itemID: scoped.item.id,
            expectedOperatorNavigationRevision: navigation.operatorNavigationRevision,
            advancesToNextItem: true, list: list(store))

        #expect(result == .returnedToList)
        #expect(navigation.path == [.attentionItem(scoped.item.id)])
    }

    @Test func conclusionDoesNotOverrideManualNavigationDuringTheDelay() async {
        let server = MockServer()
        let store = await makeStore(server: server)
        let navigation = NavigationModel(
            launchInputs: LaunchInputs(
                colorSchemeRaw: nil,
                selectionRaw: "item-spec_approval"))

        let expectedRevision = navigation.operatorNavigationRevision
        navigation.route(to: .attentionItem("item-blocked"))
        #expect(
            navigation.advanceAfterConclusion(
                itemID: "item-spec_approval",
                expectedOperatorNavigationRevision: expectedRevision,
                advancesToNextItem: false,
                list: list(store)) == .cancelled)
        #expect(navigation.attentionSelection == "item-blocked")

        let runExpectedRevision = navigation.operatorNavigationRevision
        navigation.route(to: .run(taskID: TaskFixtures.retryTaskID, runID: RunFixtures.activeRunID))
        #expect(
            navigation.advanceAfterConclusion(
                itemID: "item-spec_approval",
                expectedOperatorNavigationRevision: runExpectedRevision,
                advancesToNextItem: false,
                list: list(store)) == .cancelled)
        #expect(navigation.taskSelection == TaskFixtures.retryTaskID)
    }

    @Test func openingSettingsDuringTheDelayCancelsTheConclusionAdvance() async {
        let server = MockServer()
        let store = await makeStore(server: server)
        let navigation = NavigationModel(
            launchInputs: LaunchInputs(
                colorSchemeRaw: nil,
                selectionRaw: "item-spec_approval"))

        let expectedRevision = navigation.operatorNavigationRevision
        navigation.openSettings()
        #expect(
            navigation.advanceAfterConclusion(
                itemID: "item-spec_approval",
                expectedOperatorNavigationRevision: expectedRevision,
                advancesToNextItem: true,
                list: list(store)) == .cancelled)
        #expect(navigation.settingsRoute == [.list])
        #expect(navigation.attentionSelection == "item-spec_approval")
    }

    @Test func macSelectionSynchronizesItsPathBeforeConclusionAdvance() async {
        let store = await makeStore(server: MockServer())
        let navigation = NavigationModel(
            launchInputs: LaunchInputs(
                colorSchemeRaw: nil,
                selectionRaw: "item-spec_approval"))

        navigation.select(.attentionItem("item-blocked"))
        let expectedRevision = navigation.operatorNavigationRevision

        #expect(navigation.attentionSelection == "item-blocked")
        #expect(navigation.path == [.attentionItem("item-blocked")])
        #expect(
            navigation.advanceAfterConclusion(
                itemID: "item-blocked",
                expectedOperatorNavigationRevision: expectedRevision,
                advancesToNextItem: true,
                list: list(store)) == .advanced)
    }

    @Test func conclusionDoesNotOverrideBackNavigationAfterItemDisappears() async {
        let store = await makeStore(server: MockServer())
        let navigation = NavigationModel(
            launchInputs: LaunchInputs(
                colorSchemeRaw: nil,
                selectionRaw: "item-spec_approval"))
        let expectedRevision = navigation.operatorNavigationRevision

        navigation.setPath([])

        #expect(
            navigation.advanceAfterConclusion(
                itemID: "item-spec_approval",
                expectedOperatorNavigationRevision: expectedRevision,
                advancesToNextItem: false,
                list: list(store)) == .cancelled)
    }

    @Test func conclusionDoesNotOverrideFilterDrivenNavigationRepair() async {
        let store = await makeStore(server: MockServer())
        let navigation = NavigationModel(
            launchInputs: LaunchInputs(
                colorSchemeRaw: nil,
                selectionRaw: "item-spec_approval"))
        let expectedRevision = navigation.operatorNavigationRevision

        navigation.recordOperatorNavigation()

        #expect(
            navigation.advanceAfterConclusion(
                itemID: "item-spec_approval",
                expectedOperatorNavigationRevision: expectedRevision,
                advancesToNextItem: false,
                list: list(store)) == .cancelled)
    }

    @Test func conclusionDoesNotOverrideAnAwayAndBackNavigationSequence() async {
        let store = await makeStore(server: MockServer())
        let navigation = NavigationModel(
            launchInputs: LaunchInputs(
                colorSchemeRaw: nil,
                selectionRaw: "item-spec_approval"))
        let expectedRevision = navigation.operatorNavigationRevision

        navigation.route(to: .attentionItem("item-blocked"))
        navigation.route(to: .attentionItem("item-spec_approval"))

        #expect(
            navigation.advanceAfterConclusion(
                itemID: "item-spec_approval",
                expectedOperatorNavigationRevision: expectedRevision,
                advancesToNextItem: false,
                list: list(store)) == .cancelled)
    }

    @Test func automaticDisappearanceStillAllowsConclusionAdvance() async {
        let store = await makeStore(server: MockServer())
        let navigation = NavigationModel(
            launchInputs: LaunchInputs(
                colorSchemeRaw: nil,
                selectionRaw: "item-spec_approval"))
        let expectedRevision = navigation.operatorNavigationRevision

        navigation.repairSelection(in: UnifiedList(open: [], closed: [], tasks: [], projectFilter: nil))

        #expect(
            navigation.advanceAfterConclusion(
                itemID: "item-spec_approval",
                expectedOperatorNavigationRevision: expectedRevision,
                advancesToNextItem: true,
                list: list(store)) == .advanced)
    }

    @Test func nextAndPreviousMoveAlongNeedsYouRows() {
        let (store, task) = task(holding: ["item-a", "item-b"])
        var scoped = AttentionFixtures.fixture(type: .agent_question)
        scoped.item.id = "item-scoped"
        scoped.item.created_at = Date(timeIntervalSince1970: 1)
        store.replaceAll(with: store.openSnapshots + [scoped])
        let rows = list(store, tasks: [task])
        let navigation = NavigationModel(launchInputs: .standard())

        navigation.moveAttentionSelection(by: 1, list: rows)
        #expect(navigation.path == [.attentionItem("item-a")])

        navigation.moveAttentionSelection(by: 1, list: rows)
        #expect(navigation.path == [.attentionItem("item-scoped")])

        navigation.moveAttentionSelection(by: 1, list: rows)
        #expect(navigation.path == [.attentionItem("item-scoped")], "the last row holds")

        navigation.moveAttentionSelection(by: -1, list: rows)
        #expect(navigation.path == [.attentionItem("item-a")])
    }

    @Test func arrowKeysStepPastNeedsYouIntoTheSections() throws {
        let (store, task) = task(holding: ["item-a"])
        let rows = list(store, tasks: TaskFixtures.defaultTasks())
        let quiet = try #require(rows.working.first ?? rows.finished.first)
        let drawn = rows.needsYou + [quiet]
        let navigation = NavigationModel(launchInputs: .standard())
        #expect(rows.needsYou.map(\.id) == [.task(task.task.id)])

        navigation.moveSelection(by: 1, along: drawn, list: rows)
        #expect(navigation.path == [.attentionItem("item-a")])

        navigation.moveSelection(by: 1, along: drawn, list: rows)
        #expect(navigation.path == [quiet.destination], "j and k stop at Needs You; the arrow keys go on")

        navigation.moveSelection(by: 1, along: drawn, list: rows)
        #expect(navigation.path == [quiet.destination], "the last row holds")

        navigation.moveSelection(by: -1, along: drawn, list: rows)
        #expect(navigation.path == [.attentionItem("item-a")])
    }

    @Test func anItemItsTaskOwnsLeadsTheTasksPage() {
        let (store, task) = task(holding: ["item-a", "item-b"])
        let rows = list(store, tasks: [task])

        #expect(
            NavigationModel.surface(for: .attentionItem("item-b"), in: rows)
                == .taskPage(taskID: task.task.id, leadingItemID: "item-b"))
        #expect(
            NavigationModel.surface(for: .task(task.task.id), in: rows)
                == .taskPage(taskID: task.task.id, leadingItemID: nil))
        #expect(rows.destination(forTask: task.task.id) == .attentionItem("item-a"))
    }

    @Test func aQuietTasksLinkOpensItsPage() {
        let (store, task) = task(holding: [])
        #expect(list(store, tasks: [task]).destination(forTask: task.task.id) == .task(task.task.id))
    }

    @Test func aResolvedItemItsTaskOwnsLeadsThePageInItsCurrentState() {
        let (store, task) = task()
        var resolved = AttentionFixtures.closedByDaemon(
            AttentionFixtures.fixture(type: .agent_question), id: "item-resolved", cause: .expired, after: 60,
            reason: "Expired.")
        resolved.item.subject = .task(
            .init(subject_type: .task, subject_id: task.task.id, task_id: task.task.id))
        store.replaceAll(with: store.orderedSnapshots + [resolved])

        #expect(
            NavigationModel.surface(for: .attentionItem("item-resolved"), in: list(store, tasks: [task]))
                == .taskPage(taskID: task.task.id, leadingItemID: "item-resolved"))
    }

    @Test func anItemNoHeldTaskOwnsIsItsCardAlone() {
        let (store, _) = task()
        #expect(
            NavigationModel.surface(for: .attentionItem("item-a"), in: list(store))
                == .card(itemID: "item-a"))
    }

    @Test func theOneStackPushesATaskAScopedItemAndADeepLink() {
        let (store, task) = task()
        let list = list(store, tasks: [task])
        let scoped = self.list(store)
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))

        navigation.setPath([.task(task.task.id)])
        #expect(navigation.path == [.task(task.task.id)])
        #expect(
            NavigationModel.surface(for: navigation.path[0], in: list)
                == .taskPage(taskID: task.task.id, leadingItemID: nil))

        navigation.setPath([.attentionItem("item-a")])
        #expect(navigation.path == [.attentionItem("item-a")])
        #expect(NavigationModel.surface(for: navigation.path[0], in: scoped) == .card(itemID: "item-a"))

        navigation.setPath([])
        navigation.route(toLinkedItem: "item-a")
        #expect(navigation.path == [.attentionItem("item-a")])
        #expect(navigation.linkedItemID == "item-a")
        #expect(
            NavigationModel.surface(for: navigation.path[0], in: list)
                == .taskPage(taskID: task.task.id, leadingItemID: "item-a"))
    }

    @Test func aQuietTasksPageHasNoLeadingCard() {
        let (store, task) = task(holding: [])
        #expect(
            NavigationModel.surface(for: .task(task.task.id), in: list(store, tasks: [task]))
                == .taskPage(taskID: task.task.id, leadingItemID: nil))
    }

    @Test func theLastOpenItemResolvingKeepsThePageAndDropsTheCard() {
        let (store, task) = task()
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        navigation.route(to: .attentionItem("item-a"))

        store.replaceAll(with: [
            AttentionFixtures.closedByDaemon(
                store.orderedSnapshots[0], id: "item-a", cause: .expired, after: 60, reason: "Expired.")
        ])
        let rows = list(store, tasks: [task])
        navigation.repairSelection(in: rows, previouslyOpen: ["item-a"])

        #expect(
            navigation.detailSurface(in: rows)
                == .taskPage(taskID: task.task.id, leadingItemID: nil))
    }

    @Test func aRunSurfacesOverItsTask() {
        let (store, task) = task(holding: [])
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        navigation.route(to: .run(taskID: task.task.id, runID: "run-a"))

        #expect(
            navigation.detailSurface(in: list(store, tasks: [task]))
                == .run(taskID: task.task.id, runID: "run-a"))
    }

    @Test func aRunOpenedFromThePageReturnsToItsLeadingCard() {
        let (store, task) = task(holding: ["item-a", "item-b"])
        let rows = list(store, tasks: [task])
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        navigation.route(to: .attentionItem("item-b"))

        navigation.openRun(taskID: task.task.id, runID: "run-a")
        #expect(navigation.detailSurface(in: rows) == .run(taskID: task.task.id, runID: "run-a"))
        #expect(navigation.holdsCard(in: rows))

        navigation.closeRun()
        #expect(
            navigation.detailSurface(in: rows)
                == .taskPage(taskID: task.task.id, leadingItemID: "item-b"))
    }

    @Test func anEarlierCardOpensOverThePageAndReturnsToIt() {
        let (store, task) = task(holding: ["item-a", "item-b"])
        let rows = list(store, tasks: [task])
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        navigation.route(to: .task(task.task.id))
        #expect(navigation.earlierCardSelection == nil)

        navigation.openEarlierCard(itemID: "item-b")
        #expect(navigation.path == [.task(task.task.id), .attentionItem("item-b")])
        #expect(navigation.earlierCardSelection == "item-b")
        #expect(navigation.taskSelection == task.task.id)
        #expect(navigation.holdsCard(in: rows), "the layer's card is work in progress")
        #expect(
            navigation.detailSurface(in: rows) == .taskPage(taskID: task.task.id, leadingItemID: "item-b"))
        #expect(navigation.phoneRoute == [.destination(.task(task.task.id)), .destination(.attentionItem("item-b"))])

        navigation.openEarlierCard(itemID: "item-a")
        #expect(navigation.path == [.task(task.task.id), .attentionItem("item-a")])

        navigation.closeEarlierCard()
        #expect(navigation.path == [.task(task.task.id)])
        let revision = navigation.operatorNavigationRevision
        navigation.closeEarlierCard()
        #expect(navigation.operatorNavigationRevision == revision, "no layer, nothing to close")

        navigation.route(to: .attentionItem("item-a"))
        navigation.openEarlierCard(itemID: "item-b")
        #expect(navigation.attentionSelection == "item-a")
        #expect(navigation.earlierCardSelection == "item-b")
    }

    @Test func aRunOpenedFromAnEarlierCardReplacesTheLayer() {
        let (_, task) = task()
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        navigation.route(to: .task(task.task.id))
        navigation.openEarlierCard(itemID: "item-a")

        navigation.openRun(taskID: task.task.id, runID: "run-a")
        #expect(navigation.path == [.task(task.task.id), .run(taskID: task.task.id, runID: "run-a")])
        #expect(navigation.earlierCardSelection == nil)
        navigation.closeEarlierCard()
        #expect(navigation.runSelection == "run-a")
    }

    @Test func anItemResolvingUnderARunKeepsTheRunOpen() {
        let (store, task) = task()
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        navigation.route(to: .attentionItem("item-a"))
        navigation.openRun(taskID: task.task.id, runID: "run-a")

        store.replaceAll(with: [
            AttentionFixtures.closedByDaemon(
                store.orderedSnapshots[0], id: "item-a", cause: .expired, after: 60, reason: "Expired.")
        ])
        navigation.repairSelection(in: list(store, tasks: [task]), previouslyOpen: ["item-a"])

        #expect(navigation.path == [.task(task.task.id), .run(taskID: task.task.id, runID: "run-a")])
    }

    @Test func aNewerItemDoesNotSwapTheCardLeadingATask() {
        let (store, task) = task(holding: ["item-new", "item-lead"])
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        navigation.route(to: .attentionItem("item-lead"))

        navigation.repairSelection(in: list(store, tasks: [task]), previouslyOpen: ["item-lead"])

        #expect(navigation.path == [.attentionItem("item-lead")])
    }

    @Test func anItemOpeningLeavesATaskRouteOnThePage() {
        let (store, task) = task(holding: ["item-new"])
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        navigation.route(to: .task(task.task.id))
        let rows = list(store, tasks: [task])

        navigation.repairSelection(in: rows, previouslyOpen: [])

        #expect(navigation.path == [.task(task.task.id)])
        #expect(navigation.detailSurface(in: rows) == .taskPage(taskID: task.task.id, leadingItemID: nil))
    }

    @Test func aQuietTaskHoldsNoCard() {
        let (store, task) = task(holding: [])
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        navigation.route(to: .task(task.task.id))
        #expect(!navigation.holdsCard(in: list(store, tasks: [task])))
    }

    @Test func aTaskRouteWithOpenItemsHoldsNoCard() {
        let (store, task) = task(holding: ["item-a"])
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        navigation.route(to: .task(task.task.id))
        #expect(!navigation.holdsCard(in: list(store, tasks: [task])))
    }

    @Test func workStatusSurvivesRepairAndSelectsNoRow() {
        let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
        store.selectProjectFilter(WorkStatusFixtures.otherProject)
        store.selectNarrowing(.position(.notStarted))
        let list = UnifiedList(
            open: WorkStatusFixtures.openItems(), closed: [], tasks: WorkStatusFixtures.tasks(),
            projectFilter: store.projectID, narrowing: store.narrowing)
        let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
        navigation.route(to: .workStatus)
        navigation.repairSelection(in: list)

        #expect(navigation.path == [.workStatus])
        #expect(navigation.attentionSelection == nil)
        #expect(navigation.taskSelection == nil)
        #expect(navigation.detailSurface(in: list) == .workStatus)
        #expect(!navigation.holdsCard(in: list))
    }

    private let scopedItemID = "item-under-work-status"

    private func synced(
        server: MockServer = MockServer()
    ) async throws -> (coordinator: SyncCoordinator, navigation: NavigationModel, quietTaskID: String) {
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        await coordinator.bootstrap()
        var scoped = AttentionFixtures.fixture(type: .agent_question)
        scoped.item.id = scopedItemID
        scoped.item.subject = .project(.init(subject_type: .project, subject_id: scoped.item.project_id))
        #expect(coordinator.store.apply(scoped))
        let quiet = try #require(coordinator.unifiedList.working.first?.taskSnapshot)
        return (coordinator, NavigationModel(launchInputs: .standard()), quiet.task.id)
    }

    private func revealSelection(_ navigation: NavigationModel, in coordinator: SyncCoordinator) {
        let store = coordinator.store
        store.applyListFilters(
            UnifiedList.filters(
                .init(projectID: store.projectID, narrowing: store.narrowing, keptSelection: store.keptSelection),
                showing: coordinator.unifiedList.selection(
                    attentionItemID: navigation.attentionSelection, taskID: navigation.taskSelection),
                open: store.openSnapshots, closed: store.closedSnapshots, tasks: coordinator.tasks,
                runs: coordinator.runs))
    }

    @Test func backFromWorkStatusRestoresTheTaskRunOrEmptyColumnItReplaced() async throws {
        let (coordinator, navigation, taskID) = try await synced()
        let paths: [[NavigationModel.Destination]] = [
            [.task(taskID)],
            [.task(taskID), .run(taskID: taskID, runID: "run-a")],
            [.attentionItem(scopedItemID)],
            [],
        ]
        for path in paths {
            navigation.setPath(path)
            navigation.route(to: .workStatus)
            #expect(navigation.showsWorkStatus)
            #expect(navigation.pagePath == path)
            navigation.leaveWorkStatus(in: coordinator)
            #expect(navigation.path == path)
            #expect(navigation.pagePath == path)
        }
        #expect(navigation.abandonedPages == 0)
        navigation.leaveWorkStatus(in: coordinator)
        #expect(navigation.path.isEmpty)
    }

    @Test func backFromWorkStatusRestoresALinkedCardAsALink() async throws {
        let (coordinator, navigation, _) = try await synced()
        navigation.route(toLinkedItem: "item-not-in-the-list")
        let openings = navigation.linkOpenings

        navigation.route(to: .workStatus)
        #expect(navigation.linkedItemID == nil)
        navigation.leaveWorkStatus(in: coordinator)

        #expect(navigation.path == [.attentionItem("item-not-in-the-list")])
        #expect(navigation.linkedItemID == "item-not-in-the-list")
        #expect(navigation.linkOpenings == openings)
    }

    @Test func backFromWorkStatusDropsALinkedCardWhoseTaskLeft() async throws {
        let server = MockServer()
        let (coordinator, navigation, taskID) = try await synced(server: server)
        var owned = AttentionFixtures.fixture(type: .agent_question)
        owned.item.id = "item-owned"
        owned.item.subject = .task(.init(subject_type: .task, subject_id: taskID, task_id: taskID))
        #expect(coordinator.store.apply(owned))
        navigation.route(toLinkedItem: owned.item.id)
        navigation.noteLinkedItem(in: coordinator.unifiedList)
        #expect(coordinator.unifiedList.taskID(ofItem: owned.item.id) == taskID)
        navigation.route(to: .workStatus)

        await server.setBootstrapTransform { snapshot in
            var copy = snapshot
            copy.tasks.removeAll { $0.task.id == taskID }
            return copy
        }
        await coordinator.bootstrap()
        navigation.leaveWorkStatus(in: coordinator)
        #expect(navigation.path.isEmpty)
    }

    @Test func backFromWorkStatusKeepsThePageWhileTheListReloads() async throws {
        let (coordinator, navigation, _) = try await synced()
        navigation.route(to: .attentionItem(scopedItemID))
        navigation.route(to: .workStatus)
        coordinator.store.discardSnapshots()

        navigation.leaveWorkStatus(in: coordinator)
        #expect(navigation.path == [.attentionItem(scopedItemID)])
    }

    @Test func aCountChosenInWorkStatusSurvivesBackAndHoldsTheRestoredRow() async throws {
        let (coordinator, navigation, taskID) = try await synced()
        let pages: [(NavigationModel.Destination, UnifiedSelection)] = [
            (.task(taskID), .task(taskID)), (.attentionItem(scopedItemID), .item(scopedItemID)),
        ]
        for (destination, row) in pages {
            navigation.route(to: destination)
            navigation.route(to: .workStatus)
            coordinator.store.selectNarrowing(.position(.notStarted))
            #expect(!coordinator.unifiedList.holds(row))

            navigation.leaveWorkStatus(in: coordinator)
            revealSelection(navigation, in: coordinator)

            #expect(navigation.path == [destination])
            #expect(coordinator.store.narrowing == .position(.notStarted))
            #expect(coordinator.unifiedList.holds(row))
            coordinator.store.selectNarrowing(nil)
        }
    }

    @Test func backFromWorkStatusLeavesTheColumnEmptyWhenTheTaskIsGoneAndKeepsTheCount() async throws {
        let server = MockServer()
        let (coordinator, navigation, taskID) = try await synced(server: server)
        navigation.route(to: .task(taskID))
        navigation.route(to: .workStatus)
        coordinator.store.selectNarrowing(.position(.waitingOnYou))
        await server.setBootstrapTransform { snapshot in
            var copy = snapshot
            copy.tasks.removeAll { $0.task.id == taskID }
            return copy
        }
        await coordinator.bootstrap()

        navigation.leaveWorkStatus(in: coordinator)
        #expect(navigation.path.isEmpty)
        #expect(coordinator.store.narrowing == .position(.waitingOnYou))
    }

    @Test func backFromWorkStatusLeavesTheColumnEmptyWhenAProjectFilterHidesThePage() async throws {
        let (coordinator, navigation, taskID) = try await synced(
            server: MockServer(workflowProjects: ["empty-project", "freeside"]))
        for destination in [NavigationModel.Destination.task(taskID), .attentionItem(scopedItemID)] {
            navigation.route(to: destination)
            navigation.route(to: .workStatus)
            coordinator.store.selectProjectFilter("empty-project")
            coordinator.store.selectNarrowing(.position(.waitingOnYou))

            navigation.leaveWorkStatus(in: coordinator)
            #expect(navigation.path.isEmpty)
            #expect(coordinator.store.projectID == "empty-project")
            #expect(coordinator.store.narrowing == .position(.waitingOnYou))
            coordinator.store.selectProjectFilter(nil)
            coordinator.store.selectNarrowing(nil)
        }
    }

    @Test func workStatusKeepsThePageWhenPressedAgainAndForgetsItWhenLeftAnotherWay() async throws {
        let (coordinator, navigation, taskID) = try await synced()
        navigation.route(to: .task(taskID))
        navigation.route(to: .workStatus)
        navigation.route(to: .workStatus)
        #expect(navigation.pagePath == [.task(taskID)])
        #expect(navigation.abandonedPages == 0)

        navigation.select(.attentionItem(scopedItemID))
        #expect(navigation.abandonedPages == 1)
        #expect(!navigation.showsWorkStatus)
        #expect(navigation.pagePath == [.attentionItem(scopedItemID)])
        navigation.leaveWorkStatus(in: coordinator)
        #expect(navigation.path == [.attentionItem(scopedItemID)])

        navigation.setPath([])
        navigation.route(to: .workStatus)
        navigation.leaveWorkStatus(in: coordinator)
        #expect(navigation.path.isEmpty)
    }
}
