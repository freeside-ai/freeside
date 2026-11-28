import Foundation
import FreesideAPI
import OpenAPIRuntime
import Testing

@Suite struct SettingsReadTests {
    /// Decodes the mock's `GET /settings` fixture through the generated client,
    /// covering object, string-array, bare-string, and null values, and checks
    /// `/health` advertises `settings`.
    @Test func settingsSnapshotDecodesEveryValueShape() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)

        let health = try await client.getHealth().ok.body.json
        #expect(health.features?.contains(.settings) == true)

        let rev = try await client.getSyncRevision().ok.body.json.revision
        let snapshot = try await client.getSettings().ok.body.json
        #expect(snapshot.as_of_revision == rev)
        #expect(snapshot.instance.revision == 2)
        #expect(snapshot.instance.sections.map(\.section) == SettingsFixtures.instanceSectionNames)

        let instanceByName = Dictionary(uniqueKeysWithValues: snapshot.instance.sections.map { ($0.section, $0) })
        let hostTools = try #require(instanceByName["host_tools"])
        let hostToolsObject = try #require(hostTools.value?.value as? [String: (any Sendable)?])
        #expect(hostToolsObject["container"] as? String == "/usr/local/bin/container")
        #expect(hostTools.set_by == "cli:operator")
        #expect(hostTools.set_revision == 1)
        #expect(hostTools.set_at != nil)

        let seedRoot = try #require(instanceByName["seed_root"])
        #expect(seedRoot.value?.value as? String == "/rig/seed")
        #expect(seedRoot.set_revision == 2)

        let judgment = try #require(instanceByName["judgment"])
        #expect(judgment.value == nil)
        #expect(judgment.set_by == nil)
        #expect(judgment.set_at == nil)
        #expect(judgment.set_revision == nil)

        #expect(snapshot.projects.count == 1)
        let project = try #require(snapshot.projects.first)
        #expect(project.project_id == WorkflowPolicyFixtures.projectID)
        #expect(project.revision == 3)
        #expect(project.sections.map(\.section) == SettingsFixtures.projectSectionNames)

        let projectByName = Dictionary(uniqueKeysWithValues: project.sections.map { ($0.section, $0) })
        let repository = try #require(projectByName["repository"])
        let repoObject = try #require(repository.value?.value as? [String: (any Sendable)?])
        #expect(repoObject["repo"] as? String == "freeside-ai/freeside")
        #expect(repoObject["repository_id"] as? Int == 4242)
        #expect(repoObject["base_ref"] as? String == "main")

        let allowedPaths = try #require(projectByName["allowed_paths"])
        let pathsArray = try #require(allowedPaths.value?.value as? [(any Sendable)?])
        #expect(pathsArray.compactMap { $0 as? String } == ["daemon/**", "app/**"])

        let approvedRecipe = try #require(projectByName["approved_recipe"])
        #expect(approvedRecipe.value?.value as? String == AttentionFixtures.approvedRecipeDigest)

        let enabled = try #require(projectByName["enabled"])
        #expect(enabled.value == nil)
        #expect(enabled.set_by == nil)
        #expect(enabled.set_at == nil)
        #expect(enabled.set_revision == nil)
    }

    /// Verifies explicit JSON nulls from the Go daemon decode alongside object,
    /// array, and bare-string values into `SettingsSnapshot`.
    @Test func settingsSnapshotDecodesExplicitNullWirePayload() throws {
        let json = """
            {
              "as_of_revision": 7,
              "instance": {
                "revision": 2,
                "sections": [
                  {
                    "section": "host_tools",
                    "value": {"container": "/usr/local/bin/container"},
                    "set_by": "cli:operator",
                    "set_at": "2026-11-26T09:00:00Z",
                    "set_revision": 1
                  },
                  {
                    "section": "seed_root",
                    "value": "/rig/seed",
                    "set_by": "cli:operator",
                    "set_at": "2026-11-26T09:01:00Z",
                    "set_revision": 2
                  },
                  {
                    "section": "judgment",
                    "value": null,
                    "set_by": null,
                    "set_at": null,
                    "set_revision": null
                  }
                ]
              },
              "projects": [
                {
                  "project_id": "project-widgets",
                  "revision": 1,
                  "sections": [
                    {
                      "section": "allowed_paths",
                      "value": ["src/**", "docs/**"],
                      "set_by": "cli:operator",
                      "set_at": "2026-11-26T09:02:00Z",
                      "set_revision": 1
                    }
                  ]
                }
              ]
            }
            """
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        let decoded = try decoder.decode(Components.Schemas.SettingsSnapshot.self, from: Data(json.utf8))
        #expect(decoded.as_of_revision == 7)
        let hostTools = try #require(decoded.instance.sections[0].value?.value as? [String: (any Sendable)?])
        #expect(hostTools["container"] as? String == "/usr/local/bin/container")
        #expect(decoded.instance.sections[1].value?.value as? String == "/rig/seed")
        #expect(decoded.instance.sections[2].value == nil)
        #expect(decoded.instance.sections[2].set_revision == nil)
        let paths = try #require(decoded.projects[0].sections[0].value?.value as? [(any Sendable)?])
        #expect(paths.compactMap { $0 as? String } == ["src/**", "docs/**"])
    }
}
