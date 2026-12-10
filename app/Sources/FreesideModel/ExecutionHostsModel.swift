import Foundation
import FreesideAPI
import Observation

@MainActor
@Observable
package final class ExecutionHostsModel {
    package enum LoadState: Equatable {
        case loading
        case loaded
        case failed(String)
    }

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

    fileprivate struct Source: Equatable {
        let syncEpoch: String
        let revision: Int64
    }

    package private(set) var loadState: LoadState = .loading
    package private(set) var hosts: [Components.Schemas.ExecutionHost] = []
    package private(set) var names = ExecutionHostNames()

    static let loadFailureMessage = "Couldn't load the execution hosts."
    static let unpairedMessage = "This device is no longer paired with the daemon."

    @ObservationIgnored private let coordinator: SyncCoordinator
    @ObservationIgnored private var loadGeneration = 0
    @ObservationIgnored private var loadedSource: Source?
    @ObservationIgnored private var loading: (key: LoadKey, task: Task<Void, Never>)?

    package init(coordinator: SyncCoordinator) { self.coordinator = coordinator }

    package var served: Bool { coordinator.daemonFeatures.contains(.execution_hosts) }

    package var loadKey: LoadKey {
        LoadKey(served: served, source: source, freshness: coordinator.store.freshness)
    }

    private var source: Source? {
        coordinator.cursors.map { .init(syncEpoch: $0.syncEpoch, revision: $0.highestObservedServerRevision) }
    }

    package func loadIfStale() async {
        guard served else {
            discard()
            return
        }
        guard let source, loadState != .loaded || loadedSource != source else { return }
        if let loading, loading.key.source == source {
            await loading.task.value
            if case .failed = loadState, loading.key != loadKey { await loadIfStale() }
            return
        }
        await load(source)
    }

    package func reload() async {
        guard served, let source else { return }
        await load(source)
    }

    func discard() {
        loadGeneration += 1
        loading = nil
        loadedSource = nil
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
        case .forbidden, .undocumented, nil:
            fail(Self.loadFailureMessage)
        }
    }

    private func fail(_ message: String) {
        hosts = []
        loadedSource = nil
        loadState = .failed(message)
    }
}
