#if os(macOS)
    import Foundation
    import FreesideAPI
    import FreesideTestSupport
    import OpenAPIRuntime

    @testable import FreesideCore
    @testable import FreesideModel

    /// The hosts list in each state the Daemon pane draws.
    @MainActor
    enum ExecutionHostsScreenshots {
        enum State {
            /// A daemon that doesn't serve the list.
            case unserved
            case loading
            case failed
            case listed([Components.Schemas.ExecutionHost])
        }

        /// The several-host fixtures, with a reason this app doesn't
        /// recognize on one more: between them the list draws every
        /// condition's words.
        static let everyCondition =
            ExecutionHostFixtures.hosts() + [
                .init(
                    id: "hd03c5b8e74f1a962", name: "new-mini", run_account: .init(name: "runner", daemon_owner: false),
                    conditions: [.init(condition: .unknown, since: RunFixtures.screenshotInstant)])
            ]

        /// The names a window gives its surfaces once those hosts are read.
        static let names = ExecutionHostNames(everyCondition)

        static func model(_ state: State) async -> ExecutionHostsModel {
            let server = MockServer()
            if case .unserved = state { await server.setHealthFeatures([]) }
            if case .listed(let hosts) = state { await server.setExecutionHosts(hosts) }
            let base = MockServerTransport(server: server)
            let transport: any ClientTransport =
                if case .failed = state {
                    StatusOverrideTransport(base: base, operationID: "listExecutionHosts", status: 500, once: OneShot())
                } else { base }
            // swift-format-ignore: NeverForceUnwrap
            let coordinator = SyncCoordinator(
                client: Client(serverURL: URL(string: "https://freeside.invalid")!, transport: transport),
                cache: InMemoryCacheStore())
            await coordinator.refresh()
            let model = coordinator.executionHosts
            if case .loading = state { return model }
            await model.loadIfStale()
            return model
        }
    }
#endif
