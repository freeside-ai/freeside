import Foundation
import FreesideAPI
import Testing

@Suite struct MockCompleteTaskTests {
    private static func complete(
        _ id: String, _ snapshot: Components.Schemas.TaskSnapshot, epoch: String
    ) -> Components.Schemas.ClientCommand {
        .init(
            command_id: id, device_id: "device-mock", expected_entity_version: snapshot.entity_version,
            payload: .complete_task(
                .init(
                    kind: .complete_task, task_id: snapshot.task.id, project_id: snapshot.task.project_id,
                    expected_sync_epoch: epoch)))
    }

    private static func task(
        _ id: String, in client: Client
    ) async throws -> (snapshot: Components.Schemas.TaskSnapshot, epoch: String) {
        let bootstrap = try await client.getSyncBootstrap().ok.body.json
        return (try #require(bootstrap.tasks.first { $0.task.id == id }), bootstrap.sync_epoch)
    }

    @Test func aTaskWithWIPStartsCompletingUnderARequestedCancellation() async throws {
        let seeded = try #require(TaskFixtures.defaultTasks().first { $0.task.wip })
        let client = APIClientFactory.mock(server: MockServer())
        let (before, epoch) = try await Self.task(seeded.task.id, in: client)
        let command = Self.complete("complete-wip", before, epoch: epoch)
        let result = try await client.submitCommand(body: .json(command)).ok.body.json
        guard case .complete_task(let record) = result.record else {
            Issue.record("expected a complete_task record")
            return
        }
        let cancellation = try #require(record.cancellation?.value1)
        #expect(cancellation.state == .requested)
        #expect(record.episode_ordinal == cancellation.target.episode_ordinal)
        #expect(CommandResultTrust.accepts(result, for: command))

        let (after, _) = try await Self.task(seeded.task.id, in: client)
        #expect(after.task.lifecycle == .completing)
        #expect(after.task.wip)
        #expect(after.task.lifecycle_facts == before.task.lifecycle_facts)
        #expect(after.task.cancellation?.value1 == cancellation)

        let replay = try await client.submitCommand(body: .json(command)).ok.body.json
        #expect(replay == result)
    }

    @Test func aTaskWithoutWIPFinishesWithAnOperatorCompletedFact() async throws {
        let seeded = try #require(TaskFixtures.defaultTasks().first { !$0.task.wip })
        let client = APIClientFactory.mock(server: MockServer())
        let (before, epoch) = try await Self.task(seeded.task.id, in: client)
        let command = Self.complete("complete-idle", before, epoch: epoch)
        let result = try await client.submitCommand(body: .json(command)).ok.body.json
        guard case .complete_task(let record) = result.record else {
            Issue.record("expected a complete_task record")
            return
        }
        #expect(record.cancellation == nil)
        #expect(CommandResultTrust.accepts(result, for: command))

        let (after, _) = try await Self.task(seeded.task.id, in: client)
        let start = try #require(before.task.lifecycle_facts.lastIndex { $0.kind == .started })
        #expect(record.episode_ordinal == start + 1)
        #expect(after.task.lifecycle == .finished)
        #expect(!after.task.wip)
        #expect(after.task.cancellation == nil)
        let fact = try #require(after.task.lifecycle_facts.last)
        #expect(after.task.lifecycle_facts.count == before.task.lifecycle_facts.count + 1)
        #expect(fact.kind == .operator_completed)
        #expect(fact.run_id == before.task.lifecycle_facts[start].run_id)
        #expect(fact.binding_unit_id == nil)
    }

    @Test func aTaskThatNeverStartedIsRefused() async throws {
        var unstarted = try #require(TaskFixtures.defaultTasks().first { $0.task.wip })
        unstarted.task.lifecycle_facts = []
        let client = APIClientFactory.mock(server: MockServer(tasks: [unstarted]))
        let (before, epoch) = try await Self.task(unstarted.task.id, in: client)
        let output = try await client.submitCommand(
            body: .json(Self.complete("complete-unstarted", before, epoch: epoch)))
        #expect(try output.badRequest.body.json.message == "task has not started")
        let (after, _) = try await Self.task(unstarted.task.id, in: client)
        #expect(after.task == before.task)
    }
}
