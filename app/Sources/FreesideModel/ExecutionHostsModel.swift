import Foundation
import FreesideAPI
import Observation

/// The daemon's execution hosts, read through `GET /execution-hosts` when the
/// daemon serves it. The coordinator owns the one instance, so Settings and
/// every surface that names a host share one read.
///
/// The list is a partial read outside bootstrap, and the model never caches
/// it. A change to a host moves the server revision, so a newer observed
/// revision makes the rows stale.
@MainActor
@Observable
package final class ExecutionHostsModel {
    package enum LoadState: Equatable {
        case loading
        case loaded
        case failed(String)
    }

    /// What moves when a surface should ask again. Freshness is in it so a
    /// read that failed while the daemon couldn't be reached is retried once
    /// it answers, though nothing moved the revision.
    package struct LoadKey: Equatable {
        fileprivate let served: Bool
        fileprivate let source: Source?
        private let freshness: InboxStore.Freshness

        fileprivate init(served: Bool, source: Source?, freshness: InboxStore.Freshness) {
            self.served = served
            self.source = source
            self.freshness = freshness
        }
    }

    /// The daemon state a read answers for.
    fileprivate struct Source: Equatable {
        let syncEpoch: String
        let revision: Int64
    }

    package private(set) var loadState: LoadState = .loading
    /// The hosts of the last read that succeeded, in the daemon's order;
    /// empty once a later one fails.
    package private(set) var hosts: [Components.Schemas.ExecutionHost] = []
    /// What a run, a hold, or a card names a host by. Unlike `hosts` it
    /// outlives a failed reload: a name read earlier still reads better than
    /// an id. It goes when the cache does.
    package private(set) var names = ExecutionHostNames()

    static let loadFailureMessage = "Couldn't load the execution hosts."
    static let unpairedMessage = "This device is no longer paired with the daemon."

    @ObservationIgnored private let coordinator: SyncCoordinator
    @ObservationIgnored private var loadGeneration = 0
    @ObservationIgnored private var loadedSource: Source?
    /// The read in progress, shared by every surface that asks for the same
    /// state. Not a surface's own task: a page that closes mid-read must not
    /// take the answer from one still on screen.
    @ObservationIgnored private var loading: (key: LoadKey, task: Task<Void, Never>)?

    package init(coordinator: SyncCoordinator) { self.coordinator = coordinator }

    /// Whether the daemon serves the list (`GET /health`'s `features` lists
    /// `execution_hosts`).
    package var served: Bool { coordinator.daemonFeatures.contains(.execution_hosts) }

    package var loadKey: LoadKey {
        LoadKey(served: served, source: source, freshness: coordinator.store.freshness)
    }

    private var source: Source? {
        coordinator.cursors.map { .init(syncEpoch: $0.syncEpoch, revision: $0.highestObservedServerRevision) }
    }

    /// Loads when the rows don't answer for the daemon state sync has
    /// observed. A daemon that doesn't serve the list is sent no request.
    package func loadIfStale() async {
        guard served else {
            discard()
            return
        }
        guard let source, loadState != .loaded || loadedSource != source else { return }
        if let loading, loading.key.source == source {
            await loading.task.value
            // The read began before something this pass was asked to answer
            // for, such as the daemon coming back, so its failure isn't the
            // answer.
            if case .failed = loadState, loading.key != loadKey { await loadIfStale() }
            return
        }
        await load(source)
    }

    /// Reads again whatever has loaded, for the list's Refresh.
    package func reload() async {
        guard served, let source else { return }
        await load(source)
    }

    /// Drops everything the list said: the coordinator discarded the cache it
    /// belongs to, or the daemon no longer serves it.
    func discard() {
        loadGeneration += 1
        loading = nil
        loadedSource = nil
        // Assigned only when they differ: this runs on every load a daemon
        // without the feature skips, and an assignment redraws its readers.
        if !hosts.isEmpty { hosts = [] }
        if names != ExecutionHostNames() { names = ExecutionHostNames() }
        if loadState != .loading { loadState = .loading }
    }

    private func load(_ source: Source) async {
        loadGeneration += 1
        let generation = loadGeneration
        if hosts.isEmpty { loadState = .loading }
        let task = Task { await read(source, generation: generation) }
        loading = (loadKey, task)
        await task.value
    }

    private func read(_ source: Source, generation: Int) async {
        let output = try? await coordinator.store.client.listExecutionHosts()
        // A newer read or a discarded cache owns the state now.
        guard generation == loadGeneration else { return }
        loading = nil
        switch output {
        case .ok(let ok):
            guard let answered = try? ok.body.json else {
                fail(Self.loadFailureMessage)
                return
            }
            hosts = answered
            names = ExecutionHostNames(answered)
            loadedSource = source
            loadState = .loaded
        case .undocumented(401, _):
            fail(Self.unpairedMessage)
            coordinator.store.publish(.unauthenticated)
        case .undocumented, nil:
            fail(Self.loadFailureMessage)
        }
    }

    private func fail(_ message: String) {
        hosts = []
        loadedSource = nil
        loadState = .failed(message)
    }
}
