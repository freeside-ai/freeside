import Foundation
import FreesideAPI
import Testing

@testable import FreesideCore

@MainActor
@Suite struct InboxPresentationTests {
    private func list(_ store: InboxStore) -> UnifiedList {
        UnifiedList(
            open: store.openSnapshots, closed: store.closedSnapshots, tasks: [],
            projectFilter: store.projectID)
    }

    @Test func theNeedsYouCountFollowsTheProjectFilter() throws {
        let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
        var snapshots = AttentionFixtures.defaultInbox()
        for index in snapshots.indices {
            snapshots[index].item.project_id = index.isMultiple(of: 3) ? "proj-a" : "proj-b"
            if index.isMultiple(of: 4) {
                snapshots[index].item.status = .resolved
            }
        }
        store.replaceAll(with: snapshots)

        var counts: [Int] = []
        for projectID in [String?.none, "proj-a", "proj-b"] {
            store.projectID = projectID
            let list = list(store)
            let count = try #require(UnifiedListView.needsYouCount(in: list, store: store))
            #expect(count == list.needsYou.count)
            counts.append(count)
        }
        #expect(counts[0] >= counts[1] + counts[2])
        #expect(counts[1] > 0 && counts[2] > 0)
    }

    @Test func countIsAbsentUntilTheListHasLoaded() {
        let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
        #expect(store.loadState == .idle)
        #expect(UnifiedListView.needsYouCount(in: list(store), store: store) == nil)

        store.replaceAll(with: [])
        #expect(UnifiedListView.needsYouCount(in: list(store), store: store) == 0)
    }

    #if os(macOS)
        @Test func thePanelCountsTheHeadsRowsOnceTheListHasLoaded() async throws {
            let held = TaskFixtures.defaultTasks()[0].task
            func item(_ id: String, taskID: String, project: String) -> Components.Schemas.AttentionItemSnapshot {
                var snapshot = AttentionFixtures.fixture(type: .agent_question)
                snapshot.item.id = id
                snapshot.item.project_id = project
                snapshot.item.subject = .task(
                    .init(subject_type: .task, subject_id: taskID, task_id: taskID))
                return snapshot
            }
            let items = [
                item("item-a", taskID: held.id, project: "proj-a"),
                item("item-b", taskID: held.id, project: "proj-a"),
                item("item-c", taskID: "task-not-held", project: "proj-b"),
            ]
            let server = MockServer(items: items)
            let coordinator = SyncCoordinator(
                client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
            #expect(DaemonMenuPanel.NeedsYouCount(coordinator: coordinator) == nil)

            await coordinator.bootstrap()
            #expect(coordinator.store.openSnapshots.count == 3)
            #expect(DaemonMenuPanel.NeedsYouCount(coordinator: coordinator)?.rows == 2)

            coordinator.store.projectID = "proj-b"
            #expect(DaemonMenuPanel.NeedsYouCount(coordinator: coordinator)?.rows == 1)
            coordinator.store.projectID = "proj-empty"
            #expect(DaemonMenuPanel.NeedsYouCount(coordinator: coordinator)?.rows == 0)

            coordinator.store.projectID = "proj-b"
            var answered = try #require(coordinator.store.snapshotsByID["item-c"])
            answered.entity_version += 1
            answered.item.item_version += 1
            answered.item.status = .resolved
            let resolved = answered
            await server.setBootstrapTransform { snapshot in
                var copy = snapshot
                copy.attention_items = copy.attention_items.map { $0.item.id == "item-c" ? resolved : $0 }
                return copy
            }
            await coordinator.bootstrap()
            #expect(DaemonMenuPanel.NeedsYouCount(coordinator: coordinator)?.rows == 0)
            #expect(coordinator.unifiedList.needsYou.isEmpty)
            coordinator.store.projectID = nil
            #expect(DaemonMenuPanel.NeedsYouCount(coordinator: coordinator)?.rows == 1)
        }

        @Test func thePanelsSystemHealthLineCountsOpenFindings() async throws {
            let server = findingsServer()
            let coordinator = SyncCoordinator(
                client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
            #expect(DaemonMenuPanel.SystemHealthCount(coordinator: coordinator) == nil)

            await coordinator.bootstrap()
            let pane = SystemHealthFindings(
                open: coordinator.store.openSnapshots, closed: coordinator.store.closedSnapshots)
            #expect(pane.openCount == 2)
            #expect(DaemonMenuPanel.SystemHealthCount(coordinator: coordinator)?.open == pane.openCount)

            coordinator.store.projectID = "proj-empty"
            #expect(DaemonMenuPanel.SystemHealthCount(coordinator: coordinator)?.open == 2)

            try await acknowledge("item-system_health", through: coordinator, server: server)
            await coordinator.heartbeat()
            #expect(coordinator.store.snapshotsByID["item-system_health"]?.item.status == .open)
            #expect(DaemonMenuPanel.SystemHealthCount(coordinator: coordinator)?.open == 2)
        }

        @Test func theSystemHealthLineIsAbsentAtZeroOrBeforeLoad() {
            func panel(_ count: DaemonMenuPanel.SystemHealthCount?) -> DaemonMenuPanel {
                DaemonMenuPanel(
                    state: .unsupervised, actionError: nil, needsYou: nil, systemHealth: count,
                    actions: .init(
                        openApp: {}, showNeedsYou: {}, showSystemHealth: {}, openStopItem: { _ in }, pairDevice: {},
                        start: {}, stop: {}, openApprovalSettings: {}, quit: {}))
            }
            #expect(panel(nil).openFindings == nil)
            #expect(panel(.init(open: 0)).openFindings == nil)
            #expect(panel(.init(open: 3)).openFindings == 3)
        }

        @Test func pairADeviceIsOfferedWithASupervisedDaemonAndEnabledWhileRunning() {
            func panel(_ state: DaemonMenuState) -> DaemonMenuPanel {
                DaemonMenuPanel(
                    state: state, actionError: nil, needsYou: nil,
                    actions: .init(
                        openApp: {}, showNeedsYou: {}, showSystemHealth: {}, openStopItem: { _ in }, pairDevice: {},
                        start: {}, stop: {}, openApprovalSettings: {}, quit: {}))
            }
            let running = panel(.running(DaemonHealth(version: "1.0.0", startedAt: .now), restartObserved: false))
            #expect(running.offersPairDevice && running.canPairDevice)
            for state in [DaemonMenuState.stopped, .unreachable, .needsApproval, .checking, .unavailable] {
                #expect(panel(state).offersPairDevice)
                #expect(!panel(state).canPairDevice)
            }
            #expect(!panel(.unsupervised).offersPairDevice)
        }

        @Test func thePanelsStoppedNoticeMatchesTheInWindowPresentation() async throws {
            let server = MockServer(
                items: AttentionFixtures.defaultInbox().filter {
                    $0.item.id != AttentionFixtures.blockingSystemHealth().item.id
                })
            let coordinator = SyncCoordinator(
                client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
            await coordinator.bootstrap()
            let now = Date()
            #expect(DaemonMenuPanel.StoppedNotice(coordinator: coordinator, now: now) == nil)

            let snapshot = try #require(await server.snapshot(itemID: "item-system_health"))
            let command = Components.Schemas.ClientCommand(
                command_id: "cmd-stop",
                device_id: coordinator.store.device.deviceID,
                expected_entity_version: snapshot.entity_version,
                expected_bindings: .init(additionalProperties: [:]),
                payload: .decision(
                    .init(
                        kind: .decision, item_id: "item-system_health", action: .stop_unattended,
                        item_version: snapshot.item.item_version,
                        pr_head_sha: snapshot.item.pr_head_sha,
                        artifact_digests: snapshot.item.artifact_digests)))
            _ = try await coordinator.store.client.submitCommand(body: .json(command)).ok.body.json
            await coordinator.heartbeat()

            let stoppedAt = Date()
            let notice = try #require(DaemonMenuPanel.StoppedNotice(coordinator: coordinator, now: stoppedAt))
            let presentation = try #require(
                UnattendedStoppedPresentation.make(
                    operation: coordinator.unattendedOperation,
                    freshness: coordinator.store.freshness,
                    lastUpdatedAt: coordinator.lastUpdatedAt, now: stoppedAt,
                    reason: { coordinator.store.openItemReason($0) },
                    diagnosticCode: { coordinator.store.openItemDiagnosticCode($0) }))
            #expect(notice.sentence == presentation.message)
            #expect(notice.actionTitle == presentation.actionTitle)
            #expect(notice.itemID == presentation.itemID)
            #expect(notice.itemID != nil)
        }

        @Test func startChecksReadAsCheckingInThePanelAndLeaveTheStatusItemUnmarked() async throws {
            let server = MockServer(items: [AttentionFixtures.startChecksRunning()])
            let coordinator = SyncCoordinator(
                client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
            await coordinator.bootstrap()
            let now = Date()
            let notice = try #require(DaemonMenuPanel.StoppedNotice(coordinator: coordinator, now: now))
            #expect(notice.keyword == "Checking")
            #expect(notice.tone == .neutral)
            #expect(
                notice.sentence
                    == "The daemon is running its start-up checks. New work waits until they finish.")
            #expect(coordinator.unattendedStoppedMessage(at: now) == nil)

            let panel = DaemonMenuPanel(
                state: .running(DaemonHealth(version: "1.0.0", startedAt: .now), restartObserved: false),
                actionError: nil, needsYou: nil, unattendedStopped: notice,
                actions: .init(
                    openApp: {}, showNeedsYou: {}, showSystemHealth: {}, openStopItem: { _ in },
                    pairDevice: {}, start: {}, stop: {}, openApprovalSettings: {}, quit: {}))
            #expect(panel.stopAction(for: notice) == nil)
            #expect(!panel.keyboardOrder.contains(.stopAction))
        }

        @Test(
            arguments: [
                ("Review to Resume", "item-stop-notice"),
                ("Open System Health", nil),
            ] as [(String, String?)])
        func theStoppedActionForwardsTheTargetItemID(title: String, itemID: String?) throws {
            var received: [String?] = []
            let notice = DaemonMenuPanel.StoppedNotice(
                sentence: "Unattended operation is stopped by operator decision.",
                actionTitle: title,
                itemID: itemID)
            let panel = DaemonMenuPanel(
                state: .unsupervised, actionError: nil, needsYou: nil, unattendedStopped: notice,
                actions: .init(
                    openApp: {}, showNeedsYou: {}, showSystemHealth: {},
                    openStopItem: { received.append($0) }, pairDevice: {}, start: {}, stop: {},
                    openApprovalSettings: {}, quit: {}))
            let action = try #require(panel.stopAction(for: notice))
            #expect(action.label == title)
            #expect(!action.isHighlighted)
            action.handler()
            #expect(received == [itemID])

            let highlighted = try #require(
                panel.screenshotHighlighting(.stopAction).stopAction(for: notice))
            #expect(highlighted.isHighlighted)
        }

        @Test func keyboardOrderPlacesTheStopActionBeforeTheLifecycleControl() throws {
            let running = DaemonMenuState.running(
                DaemonHealth(version: "1.0.0", startedAt: .now), restartObserved: false)
            let notice = DaemonMenuPanel.StoppedNotice(
                sentence: "Unattended operation is stopped by operator decision.",
                actionTitle: "Review to Resume",
                itemID: "item-stop-notice")
            func panel(stopped: DaemonMenuPanel.StoppedNotice?) -> DaemonMenuPanel {
                DaemonMenuPanel(
                    state: running, actionError: nil, needsYou: .init(rows: 1),
                    unattendedStopped: stopped,
                    actions: .init(
                        openApp: {}, showNeedsYou: {}, showSystemHealth: {}, openStopItem: { _ in },
                        pairDevice: {}, start: {}, stop: {}, openApprovalSettings: {}, quit: {}))
            }
            let withStop = panel(stopped: notice).keyboardOrder
            let stopIndex = try #require(withStop.firstIndex(of: .stopAction))
            let controlIndex = try #require(withStop.firstIndex(of: .control))
            #expect(controlIndex == stopIndex + 1)

            let withoutStop = panel(stopped: nil).keyboardOrder
            #expect(!withoutStop.contains(.stopAction))
        }

        @Test func stoppingTheDaemonFromTheKeyboardPassesThroughItsConfirmation() {
            func panel(_ state: DaemonMenuState) -> DaemonMenuPanel {
                DaemonMenuPanel(
                    state: state, actionError: nil, needsYou: nil,
                    actions: .init(
                        openApp: {}, showNeedsYou: {}, showSystemHealth: {}, openStopItem: { _ in },
                        pairDevice: {}, start: {}, stop: {}, openApprovalSettings: {}, quit: {}))
            }
            let running = panel(.running(DaemonHealth(version: "1.0.0", startedAt: .now), restartObserved: false))
            #expect(running.keyboardOrder.suffix(2) == [.control, .quit])
            #expect(
                running.screenshotConfirmingStop().keyboardOrder.suffix(3) == [.cancelStop, .confirmStop, .quit])
            #expect(!panel(.stopped).screenshotConfirmingStop().confirmsStop)
        }
    #endif

    @Test func theGearBadgeIsThePanesOpenCount() async throws {
        let coordinator = SyncCoordinator(
            client: APIClientFactory.mock(server: findingsServer()), cache: InMemoryCacheStore())
        #expect(FreesideRootView.settingsBadge(openFindings: coordinator.openFindingCount) == nil)

        await coordinator.bootstrap()
        let pane = SystemHealthFindings(
            open: coordinator.store.openSnapshots, closed: coordinator.store.closedSnapshots)
        #expect(pane.openCount == 2)
        #expect(coordinator.openFindingCount == pane.openCount)
        #expect(FreesideRootView.settingsBadge(openFindings: coordinator.openFindingCount) == "2")

        let none = SyncCoordinator(
            client: APIClientFactory.mock(
                server: MockServer(items: [AttentionFixtures.resolvedSystemHealth()])),
            cache: InMemoryCacheStore())
        await none.bootstrap()
        #expect(none.openFindingCount == 0)
        #expect(FreesideRootView.settingsBadge(openFindings: none.openFindingCount) == nil)
    }

    private func findingsServer() -> MockServer {
        MockServer(items: [
            AttentionFixtures.blockingSystemHealth(),
            AttentionFixtures.fixture(type: .system_health),
            AttentionFixtures.resolvedSystemHealth(),
            AttentionFixtures.fixture(type: .agent_question),
        ])
    }

    private func acknowledge(
        _ itemID: String, through coordinator: SyncCoordinator, server: MockServer
    ) async throws {
        let snapshot = try #require(await server.snapshot(itemID: itemID))
        let command = Components.Schemas.ClientCommand(
            command_id: "cmd-ack",
            device_id: coordinator.store.device.deviceID,
            expected_entity_version: snapshot.entity_version,
            expected_bindings: .init(additionalProperties: [:]),
            payload: .decision(
                .init(
                    kind: .decision, item_id: itemID, action: .acknowledge,
                    item_version: snapshot.item.item_version,
                    pr_head_sha: snapshot.item.pr_head_sha,
                    artifact_digests: snapshot.item.artifact_digests)))
        _ = try await coordinator.store.client.submitCommand(body: .json(command)).ok.body.json
    }

    @Test func anEmptyListSaysWhichFilterEmptiedItAndOffersToClearIt() {
        let empty = UnifiedList(open: [], closed: [], tasks: [], projectFilter: "freeside")
        let filter = ListPlaceholder.filterName(projectID: "freeside", narrowing: .waitingForSlot(pool: "Pool B"))
        func placeholder(
            isLoaded: Bool = true, filter: String? = nil, justCleared: Bool = false, isCurrent: Bool = true,
            workIsStopped: Bool = false
        ) -> ListPlaceholder {
            .make(
                list: empty, isLoaded: isLoaded, filter: filter, justCleared: justCleared, isCurrent: isCurrent,
                workIsStopped: workIsStopped)
        }
        let filtered = placeholder(filter: filter)
        #expect(filtered.action == .clearFilter)
        #expect(
            filtered.description
                == "The list shows only tasks in freeside marked “Waiting for a slot on Pool B”.")
        #expect(placeholder(filter: filter, isCurrent: false).description.contains("last successful refresh"))
        #expect(placeholder().title == "You're caught up")
        #expect(placeholder(isCurrent: false).title == "No decisions waiting")
        #expect(placeholder(workIsStopped: true).title == "No decisions waiting")
        #expect(placeholder(isLoaded: false) == .nothingOpen)
        #expect(ListPlaceholder.filterName(projectID: nil, narrowing: nil) == nil)
    }

    @Test func theToolsRowStatesTheFilter() {
        #expect(UnifiedListView.filterState(projectID: nil) == "All Projects")
        #expect(UnifiedListView.filterState(projectID: "freeside") == "freeside")
        #expect(UnifiedListView.filterState(projectID: UnifiedList.noProject) == "No Project")
    }

    @Test func theFilterButtonIsActiveWhenFilteredOrOpen() {
        #expect(!UnifiedListView.filterIsActive(projectID: nil, isPresented: false))
        #expect(UnifiedListView.filterIsActive(projectID: nil, isPresented: true))
        #expect(UnifiedListView.filterIsActive(projectID: "freeside", isPresented: false))
        #expect(UnifiedListView.filterIsActive(projectID: UnifiedList.noProject, isPresented: false))
    }

    @Test func aMonogramReadsTheProjectsLastWord() {
        #expect(ProjectFilterPopover.monogram("freeside") == "FR")
        #expect(ProjectFilterPopover.monogram("freeside-ai/oriole") == "OR")
        #expect(ProjectFilterPopover.monogram("free_as_bird") == "BI")
        #expect(ProjectFilterPopover.monogram("x") == "X")
    }

    @Test func firstLoadStateNamesFailingSyncAndConnectingInFlight() {
        let tried = Date(timeIntervalSince1970: 1_795_120_200)
        #expect(UnifiedListView.firstLoadState(freshness: .unvalidated, lastAttemptAt: nil) == .connecting)
        #expect(UnifiedListView.firstLoadState(freshness: .fresh, lastAttemptAt: tried) == .connecting)
        #expect(
            UnifiedListView.firstLoadState(freshness: .unreachable, lastAttemptAt: tried)
                == .failing(title: "Can't reach the daemon", lastAttemptAt: tried))
        #expect(
            UnifiedListView.firstLoadState(freshness: .unreachable, lastAttemptAt: nil)
                == .failing(title: "Can't reach the daemon", lastAttemptAt: nil))
        #expect(
            UnifiedListView.firstLoadState(freshness: .syncFailing, lastAttemptAt: tried)
                == .failing(title: "Sync failing", lastAttemptAt: tried))
        #expect(
            UnifiedListView.firstLoadState(freshness: .unauthenticated, lastAttemptAt: tried)
                == .failing(title: "Device access revoked", lastAttemptAt: tried))
        #expect(
            UnifiedListView.firstLoadState(
                freshness: .incompatible(.appBelowFloor(floor: 4, daemonVersion: "1.0.0")),
                lastAttemptAt: tried)
                == .failing(title: "App needs an update", lastAttemptAt: tried))
        #expect(
            UnifiedListView.firstLoadState(
                freshness: .incompatible(.daemonBelowLevel(reportedLevel: 1, daemonVersion: "1.0.0")),
                lastAttemptAt: tried)
                == .failing(title: "Daemon needs an update", lastAttemptAt: tried))
    }

    @Test func firstLoadAttemptDescriptionOmitsTheTimeLineWithoutAStampedAttempt() {
        let now = Date(timeIntervalSince1970: 1_795_120_230)
        let tried = Date(timeIntervalSince1970: 1_795_120_200)
        let locale = Locale(identifier: "en_US_POSIX")
        let utc = TimeZone.gmt
        #expect(
            UnifiedListView.firstLoadAttemptDescription(
                lastAttemptAt: nil, now: now, locale: locale, timeZone: utc) == nil)
        #expect(
            UnifiedListView.firstLoadAttemptDescription(
                lastAttemptAt: tried, now: now, locale: locale, timeZone: utc)
                == "Last tried \(FreesideFormat.shortTime(tried, now: now, locale: locale, timeZone: utc))")
    }
}
