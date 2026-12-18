import Foundation
import FreesideAPI
import FreesideTestSupport
import Testing

@testable import FreesideModel

@Suite struct NotificationLinkTests {
    private func link(_ text: String) throws -> NotificationLink? {
        NotificationLink(try #require(URL(string: text)))
    }

    @Test func parsesAnItemLinkAsTheDaemonWritesIt() throws {
        #expect(
            try link("freeside://attention/items/item-42?channel=ntfy&attempt=3")
                == .attentionItem(itemID: "item-42", channel: "ntfy", attempt: 3))
        #expect(
            try link("freeside://attention/items/a%2Fb%20c?channel=ntfy&attempt=1")
                == .attentionItem(itemID: "a/b c", channel: "ntfy", attempt: 1))
        #expect(
            try link("freeside://attention/items/item-42?attempt=2&channel=ntfy")
                == .attentionItem(itemID: "item-42", channel: "ntfy", attempt: 2))
    }

    @Test func parsesTheInboxLink() throws {
        #expect(try link("freeside://inbox") == .inbox)
        #expect(try link("FREESIDE://inbox") == .inbox)
    }

    @Test(arguments: [
        "freeside://attention/items/item-42?channel=ntfy",
        "freeside://attention/items/item-42?channel=ntfy&attempt=",
        "freeside://attention/items/item-42?channel=ntfy&attempt=0",
        "freeside://attention/items/item-42?channel=ntfy&attempt=-1",
        "freeside://attention/items/item-42?channel=ntfy&attempt=+1",
        "freeside://attention/items/item-42?channel=ntfy&attempt=one",
        "freeside://attention/items/item-42?channel=ntfy&attempt=1.0",
        "freeside://attention/items/item-42?channel=ntfy&attempt=99999999999999999999",
        "freeside://attention/items/item-42?channel=ntfy&attempt=01",
        "freeside://attention/items/item-42?attempt=1",
        "freeside://attention/items/item-42?channel=&attempt=1",
        "freeside://attention/items/item-42?channel=..&attempt=1",
        "freeside://attention/items/item-42?channel=.&attempt=1",
        "freeside://attention/items/item-42?channel=ntfy&attempt=1&attempt=2",
        "freeside://attention/items/item-42?channel=ntfy&attempt=1&action=approve",
        "freeside://attention/items/?channel=ntfy&attempt=1",
        "freeside://attention/items/..?channel=ntfy&attempt=1",
        "freeside://attention/items/%2E%2E?channel=ntfy&attempt=1",
        "freeside://attention/items/.?channel=ntfy&attempt=1",
        "freeside://attention/items/a%00b?channel=ntfy&attempt=1",
        "freeside://attention/items?channel=ntfy&attempt=1",
        "freeside://attention/items/item-42/approve?channel=ntfy&attempt=1",
        "freeside://attention/item-42?channel=ntfy&attempt=1",
        "freeside://attention/tasks/item-42?channel=ntfy&attempt=1",
        "freeside://inbox/item-42",
        "freeside://inbox?attempt=1",
        "freeside://inbox/",
        "freeside://tasks",
        "freeside://",
        "freeside:inbox",
        "freeside://user@inbox",
        "freeside://inbox:80",
        "freeside://inbox:",
        "freeside://%69nbox",
        "freeside://attentio%6E/items/item-42?channel=ntfy&attempt=1",
        "freeside://ATTENTION/items/item-42?channel=ntfy&attempt=1",
        "freeside://inbox#fragment",
        "http://attention/items/item-42?channel=ntfy&attempt=1",
        "https://inbox",
    ])
    func refusesEveryOtherURL(_ text: String) throws {
        #expect(try link(text) == nil)
    }
}

@Suite @MainActor struct NotificationLinkOpeningTests {
    private static let itemID = "item-spec_approval"

    private func server() -> MockServer {
        MockServer(deliveries: [
            .init(
                as_of_revision: 1, entity_version: 1,
                delivery: .submitted(
                    .init(
                        item_id: Self.itemID, device_id: "device-7", channel: "ntfy", attempt: 1,
                        submitted_at: Date(timeIntervalSince1970: 1_752_000_000),
                        delivery_status: .submitted)))
        ])
    }

    private func session(_ server: MockServer, paired: Bool = true) throws -> AppSession {
        let credential = try #require(
            DeviceCredential(
                deviceID: "device-7", token: testDeviceToken(for: "device-7"), ntfySubscription: .mock))
        return AppSession(
            client: APIClientFactory.mock(server: server),
            credentials: InMemoryCredentialStore(credential: paired ? credential : nil),
            cache: InMemoryCacheStore())
    }

    private func openedAttempts(_ server: MockServer) async throws -> [Int] {
        try await APIClientFactory.mock(server: server)
            .listAttentionItemDeliveries(path: .init(item_id: Self.itemID)).ok.body.json
            .compactMap {
                if case .opened(let row) = $0.delivery { row.attempt } else { nil }
            }
    }

    @Test func anItemLinkReportsItsReceiptBeforeItShowsTheCard() async throws {
        let server = server()
        let session = try session(server)
        let navigation = NavigationModel(launchInputs: .standard())
        let (arrived, release) = (AsyncGate(), AsyncGate())
        await server.setBeforeRespond { operationID in
            guard operationID == "reportDeliveryOpened" else { return }
            await arrived.open()
            await release.wait()
        }

        let opening = Task {
            await session.open(
                .attentionItem(itemID: Self.itemID, channel: "ntfy", attempt: 1), in: navigation,
                receiptBound: .seconds(60))
        }
        await arrived.wait()
        #expect(navigation.path.isEmpty)

        await release.open()
        await opening.value
        #expect(navigation.path == [.attentionItem(Self.itemID)])
        #expect(navigation.linkedItemID == Self.itemID)
        #expect(try await openedAttempts(server) == [1])
    }

    @Test func aReceiptThatOutlastsItsBoundDoesNotHoldTheCard() async throws {
        let server = server()
        let session = try session(server)
        let navigation = NavigationModel(launchInputs: .standard())
        let never = AsyncGate()
        await server.setBeforeRespond { operationID in
            if operationID == "reportDeliveryOpened" { await never.wait() }
        }

        await session.open(
            .attentionItem(itemID: Self.itemID, channel: "ntfy", attempt: 1), in: navigation,
            receiptBound: .milliseconds(20))

        #expect(navigation.path == [.attentionItem(Self.itemID)])
        await never.open()
    }

    @Test func aRepeatLinkToTheRoutedItemIsCountedSoTheRootOpensItsCard() async throws {
        let session = try session(server())
        let navigation = NavigationModel(launchInputs: .standard())
        let link = NotificationLink.attentionItem(itemID: Self.itemID, channel: "ntfy", attempt: 1)

        await session.open(link, in: navigation, receiptBound: .seconds(60))
        #expect(navigation.path == [.attentionItem(Self.itemID)])
        let openings = navigation.linkOpenings

        await session.open(link, in: navigation, receiptBound: .seconds(60))
        #expect(navigation.linkOpenings == openings + 1)
        #expect(navigation.path == [.attentionItem(Self.itemID)])
        #expect(navigation.linkedItemID == Self.itemID)
    }

    private func openWithHeldReceipt(
        _ session: AppSession, _ server: MockServer, in navigation: NavigationModel
    ) async -> (opening: Task<Void, Never>, release: AsyncGate) {
        let (arrived, release) = (AsyncGate(), AsyncGate())
        await server.setBeforeRespond { operationID in
            guard operationID == "reportDeliveryOpened" else { return }
            await arrived.open()
            await release.wait()
        }
        let opening = Task {
            await session.open(
                .attentionItem(itemID: Self.itemID, channel: "ntfy", attempt: 1), in: navigation,
                receiptBound: .seconds(60))
        }
        await arrived.wait()
        await server.setBeforeRespond(nil)
        return (opening, release)
    }

    @Test func aNewerLinkWinsOverAnOlderOneStillWaiting() async throws {
        let server = server()
        let session = try session(server)
        let navigation = NavigationModel(launchInputs: .standard())
        let (older, release) = await openWithHeldReceipt(session, server, in: navigation)

        await session.open(
            .attentionItem(itemID: "item-newer", channel: "ntfy", attempt: 1), in: navigation)
        #expect(navigation.path == [.attentionItem("item-newer")])

        await release.open()
        await older.value
        #expect(navigation.path == [.attentionItem("item-newer")])
    }

    @Test func theInboxLinkWinsOverAnOlderItemLinkStillWaiting() async throws {
        let server = server()
        let session = try session(server)
        let navigation = NavigationModel(launchInputs: .standard())
        let (older, release) = await openWithHeldReceipt(session, server, in: navigation)

        await session.open(.inbox, in: navigation)

        await release.open()
        await older.value
        #expect(navigation.path.isEmpty)
    }

    @Test func operatorNavigationDuringTheWaitWinsOverTheLink() async throws {
        let server = server()
        let session = try session(server)
        let navigation = NavigationModel(launchInputs: .standard())
        let (opening, release) = await openWithHeldReceipt(session, server, in: navigation)

        navigation.route(to: .task("task-other"))

        await release.open()
        await opening.value
        #expect(navigation.path == [.task("task-other")])
    }

    @Test func anItemLinkOverUnsentWorkReportsItsReceiptAndShowsItsCardOnceTheSheetCloses() async throws {
        let server = server()
        let session = try session(server)
        let navigation = NavigationModel(launchInputs: .standard())
        let opens = NotificationOpenLog(defaults: nil)
        navigation.route(to: .task("task-1"))
        var hasUnsentWork = true
        navigation.holdLinks(for: UUID()) { hasUnsentWork }

        await session.open(
            .attentionItem(itemID: Self.itemID, channel: "ntfy", attempt: 1), in: navigation, recording: opens)
        #expect(navigation.path == [.task("task-1")])
        #expect(navigation.holdsLink)
        #expect(try await openedAttempts(server) == [1])
        #expect(opens.openedAt(deviceID: "device-7") != nil)

        navigation.showHeldLink()
        #expect(navigation.path == [.task("task-1")] && navigation.holdsLink)

        hasUnsentWork = false
        #expect(navigation.path == [.task("task-1")])
        navigation.showHeldLink()
        #expect(navigation.path == [.attentionItem(Self.itemID)])
        #expect(navigation.linkedItemID == Self.itemID)
        #expect(!navigation.holdsLink)
    }

    @Test func theInboxLinkOverUnsentWorkWaitsForTheSheetToClose() async throws {
        let session = try session(server())
        let navigation = NavigationModel(launchInputs: .standard())
        navigation.route(to: .run(taskID: "task-1", runID: "run-1"))
        let held = navigation.path
        let sheet = UUID()
        navigation.holdLinks(for: sheet) { true }

        await session.open(.inbox, in: navigation)
        #expect(navigation.path == held)

        navigation.stopHoldingLinks(for: sheet)
        navigation.showHeldLink()
        #expect(navigation.path.isEmpty)
    }

    @Test func aSheetWithNothingUnsentDoesNotHoldALink() async throws {
        let session = try session(server())
        let navigation = NavigationModel(launchInputs: .standard())
        navigation.route(to: .task("task-1"))
        navigation.holdLinks(for: UUID()) { false }

        await session.open(
            .attentionItem(itemID: Self.itemID, channel: "ntfy", attempt: 1), in: navigation)

        #expect(navigation.path == [.attentionItem(Self.itemID)])
        #expect(!navigation.holdsLink)
    }

    @Test(arguments: [false, true])
    func theNewestLinkWinsAmongThoseHeld(olderReceiptIsLate: Bool) async throws {
        let server = server()
        let session = try session(server)
        let navigation = NavigationModel(launchInputs: .standard())
        navigation.route(to: .task("task-1"))
        let sheet = UUID()
        navigation.holdLinks(for: sheet) { true }
        let (older, release) = await openWithHeldReceipt(session, server, in: navigation)
        if !olderReceiptIsLate {
            await release.open()
            await older.value
        }

        await session.open(
            .attentionItem(itemID: "item-newer", channel: "ntfy", attempt: 1), in: navigation)
        await release.open()
        await older.value
        navigation.stopHoldingLinks(for: sheet)
        navigation.showHeldLink()

        #expect(navigation.path == [.attentionItem("item-newer")])
    }

    @Test func operatorNavigationDropsAHeldLink() async throws {
        let session = try session(server())
        let navigation = NavigationModel(launchInputs: .standard())
        navigation.route(to: .task("task-1"))
        let sheet = UUID()
        navigation.holdLinks(for: sheet) { true }
        await session.open(
            .attentionItem(itemID: Self.itemID, channel: "ntfy", attempt: 1), in: navigation)

        navigation.route(to: .task("task-other"))
        #expect(!navigation.holdsLink)
        navigation.stopHoldingLinks(for: sheet)
        navigation.showHeldLink()

        #expect(navigation.path == [.task("task-other")])
    }

    @Test(arguments: [
        NotificationLink.inbox,
        .attentionItem(itemID: "item-spec_approval", channel: "ntfy", attempt: 1),
    ])
    func anOpenedLinkIsLoggedForThisDevice(_ link: NotificationLink) async throws {
        let session = try session(server())
        let opens = NotificationOpenLog(defaults: nil)
        #expect(opens.openedAt(deviceID: "device-7") == nil)

        await session.open(link, in: NavigationModel(launchInputs: .standard()), recording: opens)

        #expect(opens.openedAt(deviceID: "device-7") != nil)
    }

    @Test func aRefusedReceiptStillShowsTheCard() async throws {
        let server = server()
        let session = try session(server)
        let navigation = NavigationModel(launchInputs: .standard())

        await session.open(
            .attentionItem(itemID: Self.itemID, channel: "ntfy", attempt: 9), in: navigation)

        #expect(navigation.path == [.attentionItem(Self.itemID)])
        #expect(try await openedAttempts(server).isEmpty)
    }

    @Test func aSystemHealthItemLinkOpensItsCardOverTheSystemHealthPane() async throws {
        let findingID = AttentionFixtures.blockingSystemHealth().item.id
        let session = try session(server())
        try await bootstrap(session)
        let navigation = NavigationModel(launchInputs: .standard())

        await session.open(
            .attentionItem(itemID: findingID, channel: "ntfy", attempt: 1), in: navigation)

        #expect(navigation.settingsRoute == [.list, .pane(.systemHealth), .finding(findingID)])
        #expect(navigation.settingsFinding == findingID)
        #expect(navigation.path.isEmpty)
        #expect(navigation.linkedItemID == nil)
    }

    @Test(arguments: [
        AttentionFixtures.fixture(type: .task_proposal).item.id,
        "item-not-synced",
    ])
    func anyOtherItemLinkOpensTheInboxCard(itemID: String) async throws {
        let session = try session(server())
        try await bootstrap(session)
        let navigation = NavigationModel(launchInputs: .standard())

        await session.open(
            .attentionItem(itemID: itemID, channel: "ntfy", attempt: 1), in: navigation)

        #expect(navigation.path == [.attentionItem(itemID)])
        #expect(navigation.settingsRoute.isEmpty)
    }

    private func bootstrap(_ session: AppSession) async throws {
        guard case .ready(let coordinator) = session.phase else {
            Issue.record("the session is not paired")
            return
        }
        await coordinator.bootstrap()
        #expect(coordinator.store.loadState == .loaded)
    }

    @Test func theInboxLinkShowsTheListAsItStands() async throws {
        let session = try session(server())
        let navigation = NavigationModel(launchInputs: .standard())

        await session.open(.inbox, in: navigation)

        #expect(navigation.path.isEmpty)
    }

    @Test func theInboxLinkLeavesAnOpenCardOpen() async throws {
        let session = try session(server())
        let navigation = NavigationModel(launchInputs: .standard())
        navigation.route(to: .attentionItem(Self.itemID))

        await session.open(.inbox, in: navigation)

        #expect(navigation.path == [.attentionItem(Self.itemID)])
    }

    @Test func theInboxLinkReturnsToTheListFromATask() async throws {
        let session = try session(server())
        let navigation = NavigationModel(launchInputs: .standard())
        navigation.route(to: .run(taskID: "task-1", runID: "run-1"))

        await session.open(.inbox, in: navigation)

        #expect(navigation.path.isEmpty)
    }

    @Test func anUnpairedSessionIgnoresALink() async throws {
        let server = server()
        let session = try session(server, paired: false)
        let navigation = NavigationModel(launchInputs: .standard())

        await session.open(
            .attentionItem(itemID: Self.itemID, channel: "ntfy", attempt: 1), in: navigation)

        #expect(navigation.path.isEmpty)
        #expect(try await openedAttempts(server).isEmpty)
    }

    @Test func anUnpairedSessionLogsNothing() async throws {
        let session = try session(server(), paired: false)
        let opens = NotificationOpenLog(defaults: nil)

        await session.open(.inbox, in: NavigationModel(launchInputs: .standard()), recording: opens)

        #expect(opens.openedAt(deviceID: "device-7") == nil)
    }
}
