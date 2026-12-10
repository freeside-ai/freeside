import Foundation
import FreesideAPI
import Testing

@testable import FreesideCore
@testable import FreesideModel

@MainActor
@Suite struct ConfiguredProjectsSyncTests {
    private func makeCoordinator(
        server: MockServer, cache: CacheStore = InMemoryCacheStore()
    ) -> SyncCoordinator {
        SyncCoordinator(client: APIClientFactory.mock(server: server), cache: cache)
    }

    private func temporaryDiskCache() -> (DiskCacheStore, URL) {
        let directory = FileManager.default.temporaryDirectory
            .appendingPathComponent("freeside-projects-cache-tests-\(UUID().uuidString)")
        return (DiskCacheStore(directory: directory), directory)
    }

    @Test func bootstrapAdoptsConfiguredProjectsForComposerFilterAndRepair() async throws {
        let server = MockServer(
            workflowProjects: ["empty-project", "freeside"],
            projectRepositories: [
                "empty-project": "owner/empty-project",
                "freeside": "freeside-ai/freeside",
            ]
        )
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()

        let expected: [Components.Schemas.ConfiguredProject] = [
            .init(
                project_id: "empty-project", display_name: .init(text: "owner/empty-project", source: .name),
                repo: "owner/empty-project"),
            .init(
                project_id: "freeside", display_name: .init(text: "freeside-ai/freeside", source: .name),
                repo: "freeside-ai/freeside"),
        ]
        #expect(coordinator.configuredProjects == expected)
        #expect(cache.load()?.configuredProjects == expected)

        #expect(coordinator.composerProjects == ["empty-project", "freeside"])
        #expect(coordinator.composerProjectRepositories["empty-project"] == "owner/empty-project")

        #expect(coordinator.unifiedList.knownProjects.contains("empty-project"))
        #expect(coordinator.unifiedList.knownProjects.contains("freeside"))
        let listView = UnifiedListView(
            store: coordinator.store,
            tasks: coordinator.tasks,
            runs: coordinator.runs,
            configuredProjects: coordinator.configuredProjects?.map(\.project_id) ?? [],
            navigation: NavigationModel(launchInputs: .standard()),
            preferences: ListSectionPreferences())
        #expect(listView.list.knownProjects.contains("empty-project"))
        #expect(listView.list.knownProjects.contains("freeside"))

        coordinator.store.selectProjectFilter("empty-project")
        coordinator.store.repairProjectFilter()
        #expect(coordinator.store.projectID == "empty-project")
        await coordinator.bootstrap()
        #expect(coordinator.store.projectID == "empty-project")
    }

    @Test func launchProjectFilterOnListedEmptyProjectSurvivesFirstBootstrap() async throws {
        let server = MockServer(workflowProjects: ["empty-project", "freeside"])
        let coordinator = makeCoordinator(server: server)
        coordinator.store.applyLaunchProjectFilter("empty-project")

        await coordinator.bootstrap()

        #expect(coordinator.store.projectID == "empty-project")
    }

    @Test func heartbeatBootstrapsWhenProjectsChangeAtSameRevisionAndNeverAdoptsDirectly() async throws {
        let server = MockServer(workflowProjects: ["freeside"])
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()
        let initial = try #require(coordinator.cursors)

        let operations = ProjectOperationLog()
        await server.setBeforeRespond { await operations.append($0) }
        await coordinator.heartbeat()
        #expect(await !operations.ids.contains("getSyncBootstrap"))
        await server.setBeforeRespond(nil)

        await server.setWorkflowProjects(
            ["added-project", "freeside"], repositories: ["added-project": "owner/added"])
        await server.setBeforeRespond { operationID in
            if operationID == "getSyncBootstrap" { throw ProjectMockOutage() }
        }
        await coordinator.heartbeat()
        #expect(coordinator.configuredProjects?.map(\.project_id) == ["freeside"])

        await server.setBeforeRespond(nil)
        await coordinator.heartbeat()
        let expected: [Components.Schemas.ConfiguredProject] = [
            .init(
                project_id: "added-project", display_name: .init(text: "owner/added", source: .name),
                repo: "owner/added"),
            .init(project_id: "freeside", display_name: .init(text: "freeside", source: .identifier)),
        ]
        #expect(coordinator.configuredProjects == expected)
        #expect(coordinator.cursors == initial)
        #expect(coordinator.store.freshness == .fresh)
        #expect(cache.load()?.configuredProjects == expected)
    }

    @Test func heartbeatOmittingProjectsNeverTriggersBootstrap() async throws {
        let server = MockServer(workflowProjects: ["freeside"])
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        #expect(coordinator.configuredProjects?.map(\.project_id) == ["freeside"])

        await server.setServerRevisionTransform { revision in
            var copy = revision
            copy.projects = nil
            return copy
        }
        let operations = ProjectOperationLog()
        await server.setBeforeRespond { await operations.append($0) }
        await coordinator.heartbeat()

        #expect(await !operations.ids.contains("getSyncBootstrap"))
        #expect(coordinator.store.freshness == .fresh)
        #expect(coordinator.configuredProjects?.map(\.project_id) == ["freeside"])
    }

    @Test func bootstrapOmittingProjectsFallsBackToSyncedEntities() async throws {
        let server = MockServer(workflowProjects: ["empty-project"])
        await server.setBootstrapTransform { snapshot in
            var copy = snapshot
            copy.projects = nil
            return copy
        }
        await server.setServerRevisionTransform { revision in
            var copy = revision
            copy.projects = nil
            return copy
        }
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()

        #expect(coordinator.configuredProjects == nil)
        #expect(coordinator.composerProjects == TaskDisplay.knownProjects(in: coordinator.tasks))
        #expect(!coordinator.unifiedList.knownProjects.contains("empty-project"))

        let operations = ProjectOperationLog()
        await server.setBeforeRespond { await operations.append($0) }
        await coordinator.heartbeat()
        #expect(await !operations.ids.contains("getSyncBootstrap"))
    }

    @Test func relaunchRestoresConfiguredProjectsAndEmptyListDistinctFromAbsent() async throws {
        let (diskCache, directory) = temporaryDiskCache()
        defer { try? FileManager.default.removeItem(at: directory) }

        let server = MockServer(
            workflowProjects: ["alpha"], projectRepositories: ["alpha": "owner/alpha"])
        let coordinator = makeCoordinator(server: server, cache: diskCache)
        await coordinator.bootstrap()

        let relaunched = makeCoordinator(server: server, cache: diskCache)
        #expect(
            relaunched.configuredProjects == [
                .init(project_id: "alpha", display_name: .init(text: "owner/alpha", source: .name), repo: "owner/alpha")
            ])
        #expect(relaunched.store.freshness == .unvalidated)

        let emptyServer = MockServer(workflowProjects: [])
        let emptyCoordinator = makeCoordinator(server: emptyServer, cache: diskCache)
        await emptyCoordinator.bootstrap()
        #expect(emptyCoordinator.configuredProjects == [])

        let relaunchedEmpty = makeCoordinator(server: emptyServer, cache: diskCache)
        #expect(relaunchedEmpty.configuredProjects == [])
        #expect(relaunchedEmpty.composerProjects == [])

        let operations = ProjectOperationLog()
        await emptyServer.setBeforeRespond { await operations.append($0) }
        await relaunchedEmpty.heartbeat()
        #expect(await !operations.ids.contains("getSyncBootstrap"))
    }

    @Test func legacyCacheWithoutConfiguredProjectsLoadsNilAndHeartbeatFillsIt() async throws {
        let (diskCache, directory) = temporaryDiskCache()
        defer { try? FileManager.default.removeItem(at: directory) }

        let server = MockServer(
            workflowProjects: ["empty-project", "freeside"],
            projectRepositories: ["empty-project": "owner/empty-project"]
        )
        await makeCoordinator(server: server, cache: diskCache).bootstrap()

        let file = directory.appendingPathComponent("cache.json")
        var object = try #require(
            try JSONSerialization.jsonObject(with: Data(contentsOf: file)) as? [String: Any])
        var state = try #require(object["state"] as? [String: Any])
        state.removeValue(forKey: "configuredProjects")
        object["state"] = state
        try JSONSerialization.data(withJSONObject: object).write(to: file)

        let relaunched = makeCoordinator(server: server, cache: diskCache)
        #expect(relaunched.configuredProjects == nil)
        let cursors = try #require(relaunched.cursors)

        await relaunched.heartbeat()
        #expect(relaunched.configuredProjects?.map(\.project_id) == ["empty-project", "freeside"])
        #expect(relaunched.cursors == cursors)
        #expect(relaunched.store.freshness == .fresh)
    }

    @Test func newEpochDiscardsConfiguredProjects() async throws {
        let server = MockServer(workflowProjects: ["freeside"])
        let cache = InMemoryCacheStore()
        let coordinator = makeCoordinator(server: server, cache: cache)
        await coordinator.bootstrap()
        #expect(coordinator.configuredProjects != nil)

        await server.rotateEpoch()
        await server.setBeforeRespond { operationID in
            if operationID == "getSyncBootstrap" { throw ProjectMockOutage() }
        }
        await coordinator.heartbeat()

        #expect(coordinator.cursors == nil)
        #expect(coordinator.configuredProjects == nil)
        #expect(makeCoordinator(server: server, cache: cache).configuredProjects == nil)
    }

    @Test func filterSurvivesBootstrapThatDelistsProjectAndBringsItsFirstTask() async throws {
        let server = MockServer(items: [], runs: [], tasks: [], workflowProjects: ["empty-project"])
        let coordinator = makeCoordinator(server: server)
        await coordinator.bootstrap()
        coordinator.store.selectProjectFilter("empty-project")
        #expect(coordinator.store.projectID == "empty-project")
        #expect(coordinator.tasks.isEmpty)

        var firstTask = try #require(TaskFixtures.defaultTasks().first)
        firstTask.task.project_id = "empty-project"
        let arrivedTask = firstTask
        await server.setWorkflowProjects([])
        await server.setBootstrapTransform { snapshot in
            var copy = snapshot
            copy.tasks = [arrivedTask]
            return copy
        }

        await coordinator.bootstrap()
        #expect(coordinator.configuredProjects == [])
        #expect(coordinator.tasks.map(\.task.project_id) == ["empty-project"])
        #expect(coordinator.store.projectID == "empty-project")
    }
}

private actor ProjectOperationLog {
    private(set) var ids: [String] = []

    func append(_ id: String) {
        ids.append(id)
    }
}

private struct ProjectMockOutage: Error {}
