import Foundation
import FreesideAPI
import FreesideCore
import Testing

@Suite(.serialized, .enabled(if: EphemeralDaemon.isConfigured))
@MainActor
struct EphemeralDaemonClientTests {
    @Test func liveWriterTaskPairsSurvivesARestartStreamsAndTakesSteering() async throws {
        let daemon = try await EphemeralDaemon.start()
        defer { daemon.shutDown() }
        let taskID = try daemon.submitScenarioTask()
        let firstRun = try #require(daemon.readiness)

        let credentials = InMemoryCredentialStore()
        let pairing = PairingModel(
            client: APIClientFactory.live(serverURL: firstRun.apiURL), credentials: credentials,
            pairingCode: firstRun.pairingCode, displayName: "Ephemeral client suite")
        await pairing.refreshFacts()
        #expect(pairing.facts?.granted_scope == ._operator)
        let paired = try #require(await pairing.pair(), "pairing failed: \(pairing.phase)")
        let storedMatchesGrant = try credentials.load() == paired
        #expect(storedMatchesGrant)

        let beforeRestart = Self.coordinator(serverURL: firstRun.apiURL, credential: paired)
        let itemID = try await daemon.waitFor("the task's open spec_approval card") {
            await beforeRestart.refresh()
            return Self.openSpecApproval(in: beforeRestart.store, taskID: taskID)
        }

        try await daemon.restart()
        let secondRun = try #require(daemon.readiness)
        #expect(secondRun.runID != firstRun.runID)
        let saved = try #require(try credentials.load())
        let coordinator = Self.coordinator(serverURL: secondRun.apiURL, credential: saved)
        await coordinator.refresh()
        #expect(coordinator.store.freshness == .fresh)

        let decision = DecisionModel(store: coordinator.store, itemID: itemID)
        await decision.validate()
        #expect(decision.actionsEnabled)
        await decision.submit(.approve)
        #expect(decision.phase == .applied, "approve: \(decision.submissionError ?? "no error")")
        await coordinator.refresh()
        #expect(coordinator.store.snapshotsByID[itemID]?.item.status == .resolved)

        let (runID, invocationID) = try await daemon.waitFor("the implementation writer to offer the composer") {
            await Self.composingWriter(on: coordinator, taskID: taskID)
        }

        var buffer = LiveTranscriptBuffer()
        try await daemon.waitFor("a live transcript answer with records") { () async throws -> Void? in
            let answer = try await Self.read(coordinator, runID: runID, invocationID: invocationID, after: buffer.end)
            guard let live = answer.flatMap(Self.liveRecords) else { return nil }
            buffer.append(live)
            return ()
        }
        let streamedEnd = buffer.end
        let streamedEntries = AgentTranscriptPresentation(bytes: buffer.bytes, streamEnded: false).entries.count
        #expect(streamedEntries > 0)

        let messages = WriterMessageModel(coordinator: coordinator, runID: runID, invocationID: invocationID)
        let text = "Ephemeral client steering \(UUID().uuidString)"
        messages.draft = text
        #expect(messages.canSend)
        await messages.send()
        #expect(messages.failure == nil)
        let sent = try #require(messages.sent.first)
        #expect(messages.sent.count == 1)
        #expect(sent.state == .delivered)
        #expect(sent.text == text)

        let acknowledged = try await daemon.waitFor(
            "a second live transcript answer with new records", every: .milliseconds(200)
        ) { () async throws -> Components.Schemas.InvocationTranscript? in
            let answer = try await Self.read(coordinator, runID: runID, invocationID: invocationID, after: buffer.end)
            guard let answer, let live = Self.liveRecords(answer) else { return nil }
            buffer.append(live)
            return answer
        }
        #expect(buffer.end > streamedEnd)
        #expect(acknowledged.format == .claude_stream_json)
        let acknowledgedEntries = AgentTranscriptPresentation(bytes: buffer.bytes, streamEnded: false).entries.count
        #expect(acknowledgedEntries > streamedEntries)
        let polled = try #require(acknowledged.operator_messages.first { $0.command_id == sent.command_id })
        #expect(polled.state == .delivered)
        #expect(polled.text == text)
    }

    private static func coordinator(serverURL: URL, credential: DeviceCredential) -> SyncCoordinator {
        let token = credential.token
        return SyncCoordinator(
            client: APIClientFactory.live(serverURL: serverURL, token: { token }),
            device: DeviceIdentity(deviceID: credential.deviceID), cache: InMemoryCacheStore())
    }

    private static func openSpecApproval(in store: InboxStore, taskID: String) -> String? {
        store.snapshotsByID.values.first { snapshot in
            snapshot.item._type == .spec_approval && snapshot.item.status == .open
                && Self.taskID(of: snapshot.item.subject) == taskID
        }?.item.id
    }

    private static func taskID(of subject: Components.Schemas.Subject) -> String? {
        switch subject {
        case .run(let run), .proposal_batch(let run): run.task_id
        case .task(let task): task.task_id
        case .project, .system: nil
        }
    }

    private static func composingWriter(on coordinator: SyncCoordinator, taskID: String) async -> (String, String)? {
        await coordinator.refreshRuns()
        for snapshot in coordinator.runs where snapshot.run.task_id == taskID {
            let runID = snapshot.run.id
            await coordinator.refreshTimeline(for: runID)
            let stages = coordinator.runs.first { $0.run.id == runID }?.run.stages ?? []
            let invocations = stages.flatMap(\.attempts).map(\.invocation_id)
            if let writer = invocations.first(where: {
                WriterMessageModel.offersComposer(
                    invocationID: $0, timeline: coordinator.timelinesByRunID[runID], stages: stages)
            }) {
                return (runID, writer)
            }
        }
        return nil
    }

    private static func read(
        _ coordinator: SyncCoordinator, runID: String, invocationID: String, after: Int64
    ) async throws -> Components.Schemas.InvocationTranscript? {
        do {
            return try await coordinator.invocationTranscript(runID: runID, invocationID: invocationID, after: after)
        } catch SyncCoordinator.InvocationTranscriptReadError.unavailable {
            return nil
        }
    }

    private static func liveRecords(
        _ answer: Components.Schemas.InvocationTranscript
    ) -> Components.Schemas.LiveTranscript? {
        guard answer.availability == .live, let live = answer.live?.value1, !live.records.data.isEmpty else {
            return nil
        }
        return live
    }
}
