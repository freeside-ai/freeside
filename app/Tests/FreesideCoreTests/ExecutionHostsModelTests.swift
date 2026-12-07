import Foundation
import FreesideAPI
import FreesideTestSupport
import HTTPTypes
import OpenAPIRuntime
import Testing

@testable import FreesideCore
@testable import FreesideModel

/// Counts the host list's reads, answers the next one with `failure` when
/// set, and can hold reads open until released.
private actor HostListControl {
    private(set) var reads = 0
    var failure: Int?
    private var failsOnce = false
    private var holds = false
    private var held: [CheckedContinuation<Void, Never>] = []
    private var heldWaiter: CheckedContinuation<Void, Never>?

    func fail(_ status: Int?) { failure = status }
    func failOnce(_ status: Int) { (failure, failsOnce) = (status, true) }
    func holdReads() { holds = true }

    func enter() async -> Int? {
        reads += 1
        if holds {
            await withCheckedContinuation { continuation in
                held.append(continuation)
                heldWaiter?.resume()
                heldWaiter = nil
            }
        }
        defer { if failsOnce { (failure, failsOnce) = (nil, false) } }
        return failure
    }

    func waitUntilHeld() async {
        guard held.isEmpty else { return }
        await withCheckedContinuation { heldWaiter = $0 }
    }

    func release() {
        holds = false
        for continuation in held { continuation.resume() }
        held = []
    }
}

private struct HostListTransport: ClientTransport {
    let base: MockServerTransport
    let control: HostListControl

    func send(
        _ request: HTTPRequest, body: HTTPBody?, baseURL: URL, operationID: String
    ) async throws -> (HTTPResponse, HTTPBody?) {
        guard operationID == "listExecutionHosts" else {
            return try await base.send(request, body: body, baseURL: baseURL, operationID: operationID)
        }
        // The answer is read before a held read waits, so it's the one the
        // daemon gave when asked.
        let answer = try await base.send(request, body: body, baseURL: baseURL, operationID: operationID)
        if let status = await control.enter() { return (HTTPResponse(status: .init(code: status)), nil) }
        return answer
    }
}

@Suite @MainActor struct ExecutionHostsModelTests {
    private let server = MockServer()
    private let control = HostListControl()

    private func synced() async -> SyncCoordinator {
        // swift-format-ignore: NeverForceUnwrap
        let client = Client(
            serverURL: URL(string: "https://freeside.invalid")!,
            transport: HostListTransport(base: MockServerTransport(server: server), control: control))
        let coordinator = SyncCoordinator(client: client, cache: InMemoryCacheStore())
        await coordinator.refresh()
        return coordinator
    }

    @Test func aDaemonThatDoesNotListHostsIsSentNoRead() async {
        await server.setHealthFeatures(MockServer.servedFeatures.filter { $0 != .execution_hosts })
        let coordinator = await synced()
        let model = coordinator.executionHosts

        #expect(!model.served)
        await model.loadIfStale()
        await model.reload()

        #expect(await control.reads == 0)
        #expect(model.loadState == .loading)
        #expect(model.hosts.isEmpty)
    }

    @Test func listsTheHostsOncePerRevision() async {
        let model = await synced().executionHosts
        #expect(model.loadState == .loading)

        await model.loadIfStale()
        await model.loadIfStale()

        #expect(model.loadState == .loaded)
        #expect(model.hosts == [MockServer.daemonHost])
        #expect(!model.names.includesOtherHosts)
        #expect(await control.reads == 1)
    }

    /// A host write moves the revision, so the key surfaces load on changes
    /// and the rows are read again.
    @Test func aHostWriteMovesTheRevisionSoRowsAreReadAgain() async {
        let coordinator = await synced()
        let model = coordinator.executionHosts
        await model.loadIfStale()
        let key = model.loadKey

        await server.setExecutionHosts(ExecutionHostFixtures.hosts())
        await coordinator.refresh()
        #expect(model.loadKey != key)
        await model.loadIfStale()

        #expect(model.hosts == ExecutionHostFixtures.hosts())
        #expect(model.names[ExecutionHostFixtures.studioID]?.name == "studio")
        #expect(await control.reads == 2)
    }

    /// Never the rows of an earlier read as if they were current, but a name
    /// read earlier still names its host.
    @Test(arguments: [500, 404]) func aFailedReloadDropsTheRowsAndKeepsTheNames(_ status: Int) async {
        await server.setExecutionHosts(ExecutionHostFixtures.hosts())
        let model = await synced().executionHosts
        await model.loadIfStale()

        await control.fail(status)
        await model.reload()

        #expect(model.loadState == .failed(ExecutionHostsModel.loadFailureMessage))
        #expect(model.hosts.isEmpty)
        #expect(model.names == ExecutionHostNames(ExecutionHostFixtures.hosts()))

        // A failure is stale at any revision, so the next pass retries it.
        await control.fail(nil)
        await model.loadIfStale()
        #expect(model.loadState == .loaded)
        #expect(model.hosts == ExecutionHostFixtures.hosts())
    }

    @Test func aRefusedCredentialEndsThePairing() async {
        let coordinator = await synced()
        await control.fail(401)

        await coordinator.executionHosts.loadIfStale()

        #expect(coordinator.executionHosts.loadState == .failed(ExecutionHostsModel.unpairedMessage))
        #expect(coordinator.executionHosts.hosts.isEmpty)
        #expect(coordinator.store.freshness == .unauthenticated)
    }

    /// Two surfaces asking for the same state share one read, and the one
    /// that goes away first doesn't take the answer with it.
    @Test func surfacesShareOneReadThatOutlivesEither() async {
        let model = await synced().executionHosts
        await control.holdReads()
        let first = Task { await model.loadIfStale() }
        await control.waitUntilHeld()
        let second = Task { await model.loadIfStale() }
        first.cancel()
        await control.release()
        await first.value
        await second.value

        #expect(model.loadState == .loaded)
        #expect(await control.reads == 1)
    }

    /// A pass the daemon's return asked for doesn't settle for the failure
    /// of a read from before it.
    @Test func aPassJoiningAReadFromBeforeTheDaemonReturnedRetriesIt() async {
        let coordinator = await synced()
        let model = coordinator.executionHosts
        await control.holdReads()
        await control.failOnce(500)
        let before = Task { await model.loadIfStale() }
        await control.waitUntilHeld()
        let key = model.loadKey

        coordinator.store.publish(.unreachable)
        #expect(model.loadKey != key)
        let after = Task { await model.loadIfStale() }
        for _ in 0..<10 { await Task.yield() }
        #expect(await control.reads == 1)
        await control.release()
        await before.value
        await after.value

        #expect(model.loadState == .loaded)
        #expect(await control.reads == 2)
    }

    /// An answer overtaken by a newer read never replaces it.
    @Test func aLateAnswerOvertakenByANewerReadIsDropped() async {
        let coordinator = await synced()
        let model = coordinator.executionHosts
        await control.holdReads()
        let late = Task { await model.loadIfStale() }
        await control.waitUntilHeld()

        await server.setExecutionHosts(ExecutionHostFixtures.hosts())
        await coordinator.refresh()
        let newer = Task { await model.loadIfStale() }
        while await control.reads < 2 { await Task.yield() }
        await control.release()
        await late.value
        await newer.value

        #expect(model.hosts == ExecutionHostFixtures.hosts())
        #expect(model.loadState == .loaded)
    }

    /// A new sync epoch discards the cache, and the rows, the names, and any
    /// read in progress with it.
    @Test func aNewSyncEpochDropsTheRowsAndTheReadInProgress() async {
        await server.setExecutionHosts(ExecutionHostFixtures.hosts())
        let coordinator = await synced()
        let model = coordinator.executionHosts
        await model.loadIfStale()
        await control.holdReads()
        let late = Task { await model.reload() }
        await control.waitUntilHeld()

        await server.setExecutionHosts([MockServer.daemonHost])
        await server.restoreAttentionState(items: AttentionFixtures.defaultInbox(), revision: 1)
        await coordinator.refresh()
        #expect(model.hosts.isEmpty)
        #expect(model.names == ExecutionHostNames())
        #expect(model.loadState == .loading)

        await control.release()
        await late.value
        #expect(model.hosts.isEmpty)

        await model.loadIfStale()
        #expect(model.hosts == [MockServer.daemonHost])
    }

    /// The daemon came back on a build without the list: the section goes,
    /// and what it said with it.
    @Test func aDaemonThatStopsListingHostsDropsTheRows() async {
        await server.setExecutionHosts(ExecutionHostFixtures.hosts())
        let coordinator = await synced()
        let model = coordinator.executionHosts
        await model.loadIfStale()

        await server.setHealthFeatures([])
        await coordinator.refresh()
        await model.loadIfStale()

        #expect(model.hosts.isEmpty)
        #expect(model.names == ExecutionHostNames())
    }
}
