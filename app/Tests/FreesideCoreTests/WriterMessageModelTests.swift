import Foundation
import FreesideAPI
import FreesideTestSupport
import Testing

@testable import FreesideModel

/// #3633: the running sheet's composer offers a message only to a running
/// cordoned implementer, sends it as one `send_writer_message`, and shows
/// each answer; a send with no usable answer is kept for an explicit Retry.
@Suite @MainActor struct WriterMessageModelTests {
    private static let runID = RunFixtures.activeRunID
    /// The active run's running cordoned implementer.
    private static let running = "inv-\(RunFixtures.activeRunID)-2"
    /// Its first implementer: cordoned, and no longer observed.
    private static let ended = "inv-\(RunFixtures.activeRunID)-1"

    private func coordinator(_ server: MockServer = MockServer()) async -> SyncCoordinator {
        let result = SyncCoordinator(
            client: APIClientFactory.mock(server: server), device: DeviceIdentity(deviceID: "device-mock"),
            cache: InMemoryCacheStore(), submissionDaemonID: "mock")
        await result.refresh()
        await result.refreshTimeline(for: Self.runID)
        return result
    }

    private func model(
        _ coordinator: SyncCoordinator, run: String = runID, invocation: String = running
    ) -> WriterMessageModel {
        WriterMessageModel(coordinator: coordinator, runID: run, invocationID: invocation)
    }

    private func message(
        _ id: String, ordinal: Int64, state: Components.Schemas.OperatorMessageState,
        refusal: Components.Schemas.OperatorMessageRefusal? = nil
    ) -> Components.Schemas.OperatorMessage {
        .init(
            command_id: id, sender: "device:device-mock", run_id: Self.runID, invocation_id: Self.running,
            text: "text \(id)", ordinal: ordinal, recorded_at: Date(timeIntervalSince1970: 1_795_000_000),
            state: state, settled_at: state == .recorded ? nil : Date(timeIntervalSince1970: 1_795_000_001),
            refusal: refusal.map { .init(value1: $0) })
    }

    @Test func onlyARunningCordonedImplementerIsOffered() async throws {
        let coordinator = await coordinator()
        let timeline = try #require(coordinator.timelinesByRunID[Self.runID])
        let stages = try #require(coordinator.runs.first { $0.run.id == Self.runID }).run.stages
        func offers(
            _ id: String, _ timeline: Components.Schemas.RunTimeline?,
            _ stages: [Components.Schemas.Stage]
        ) -> Bool {
            WriterMessageModel.offersComposer(invocationID: id, timeline: timeline, stages: stages)
        }
        #expect(offers(Self.running, timeline, stages))
        // The production lane names its implementation stage `implement`.
        var implement = stages
        implement[0].name = "implement"
        #expect(offers(Self.running, timeline, implement))

        #expect(!offers(Self.ended, timeline, stages))
        // A reviewer the timeline doesn't observe.
        #expect(!offers("review-\(Self.runID)-1", timeline, stages))
        var unlisted = stages
        unlisted[0].attempts.removeAll { $0.invocation_id == Self.running }
        #expect(!offers(Self.running, timeline, unlisted))
        #expect(!offers(Self.running, nil, stages))
        var warded = timeline
        for index in warded.admissions.indices where warded.admissions[index].invocation_id == Self.running {
            warded.admissions[index].isolation_class = "fresh_vm_read_only_volume_handoff"
        }
        #expect(!offers(Self.running, warded, stages))
        var specification = stages
        specification[0].name = "specification"
        #expect(!offers(Self.running, timeline, specification))
        var stopped = timeline
        stopped.invocations[0].live = false
        #expect(!offers(Self.running, stopped, stages))
        var completed = timeline
        completed.invocations[0].status = .completed
        #expect(!offers(Self.running, completed, stages))
    }

    @Test func aDeliveredMessageClearsTheDraftAndShowsAtOnce() async {
        let model = model(await coordinator())
        model.draft = "Keep the change to rig/."
        #expect(model.canSend)

        await model.send()

        #expect(model.draft.isEmpty && model.failure == nil && !model.hasUnanswered)
        let shown = model.messages(merging: [])
        #expect(shown.map(\.text) == ["Keep the change to rig/."])
        #expect(shown.first?.state == .delivered)
        #expect(WriterMessageModel.stateLabel(shown[0]) == "Delivered")
    }

    @Test func aRefusedRecordKeepsTheDraftAndSaysWhy() async {
        let model = model(await coordinator(), invocation: Self.ended)
        model.draft = "Too late."

        await model.send()

        #expect(model.draft == "Too late.")
        #expect(model.failure == "Not sent. The run had ended.")
        #expect(!model.hasUnanswered && model.canSend)
    }

    @Test func aRefusalOrUnknownWriterKeepsTheDraft() async {
        let coordinator = await coordinator()
        let warded = model(coordinator, run: RunFixtures.readyRunID, invocation: "inv-\(RunFixtures.readyRunID)-1")
        warded.draft = "Hello."
        await warded.send()
        #expect(warded.draft == "Hello.")
        #expect(warded.failure == "The daemon refused the message: invocation is not a cordoned writer of the run")
        #expect(!warded.hasUnanswered)

        let unknown = model(coordinator, invocation: "inv-unknown")
        unknown.draft = "Hello."
        await unknown.send()
        #expect(unknown.draft == "Hello.")
        #expect(unknown.failure == "The daemon no longer knows this run’s writer. Nothing was sent.")
        #expect(!unknown.hasUnanswered)
    }

    @Test func anUnansweredSendIsRetriedWithTheSameCommand() async {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let lost = InjectedFailures(times: 1)
        await server.setAfterRespond { operation in
            if operation == "submitCommand" { try await lost.consume() }
        }
        let model = model(coordinator)
        model.draft = "Run the rig tests."

        await model.send()

        #expect(model.draft == "Run the rig tests.")
        #expect(model.hasUnanswered && model.canRetry && !model.canSend)
        #expect(model.failure == "The daemon didn’t answer. Retry sends the same message again.")

        await model.retry()

        // The daemon recorded the first send; the retry replays it.
        let held = await server.operatorMessages(runID: Self.runID, invocationID: Self.running)
        #expect(held.count == 1)
        #expect(model.draft.isEmpty && !model.hasUnanswered && model.failure == nil)
        #expect(model.messages(merging: []).map(\.command_id) == held.map(\.command_id))
    }

    @Test func editingTheDraftMakesItANewMessage() async {
        let server = MockServer()
        let coordinator = await coordinator(server)
        await server.setAfterRespond { operation in
            if operation == "submitCommand" { throw InjectedFailure() }
        }
        let model = model(coordinator)
        model.draft = "First."
        await model.send()
        #expect(model.hasUnanswered)
        model.draft = "First, then the tests."
        // The Retry notice goes with Retry.
        #expect(!model.hasUnanswered && model.canSend && model.failure == nil)
    }

    @Test func theTranscriptReadSettlesAnUnansweredSend() async {
        let server = MockServer()
        let coordinator = await coordinator(server)
        await server.setAfterRespond { operation in
            if operation == "submitCommand" { throw InjectedFailure() }
        }
        // The daemon recorded and delivered it; only the answer was lost.
        let delivered = model(coordinator)
        delivered.draft = "Run the rig tests."
        await delivered.send()
        #expect(delivered.hasUnanswered)
        delivered.settle(polled: await server.operatorMessages(runID: Self.runID, invocationID: Self.running))
        #expect(delivered.draft.isEmpty && !delivered.hasUnanswered && delivered.failure == nil)

        // A refused record keeps the text and says why, as its answer would.
        let refused = model(coordinator, invocation: Self.ended)
        refused.draft = "Too late."
        await refused.send()
        refused.settle(polled: await server.operatorMessages(runID: Self.runID, invocationID: Self.ended))
        #expect(refused.draft == "Too late." && !refused.hasUnanswered)
        #expect(refused.failure == "Not sent. The run had ended.")
    }

    @Test func aSendInFlightCannotBeRepeated() async {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let gate = AsyncGate()
        await server.setBeforeRespond { operation in
            if operation == "submitCommand" { await gate.wait() }
        }
        let model = model(coordinator)
        model.draft = "Once."
        let sending = Task { await model.send() }
        while !model.sending { await Task.yield() }
        #expect(!model.canSend)
        await gate.open()
        await sending.value
        #expect(!model.sending && model.draft.isEmpty)
    }

    @Test func theTextMustHoldACharacterAndFitTheBound() {
        #expect(!WriterMessageModel.isSendable(""))
        #expect(!WriterMessageModel.isSendable(" \n\t "))
        #expect(WriterMessageModel.isSendable(String(repeating: "é", count: 4096)))
        #expect(!WriterMessageModel.isSendable(String(repeating: "é", count: 4096) + "x"))
    }

    @Test func eachUnavailableStateSaysWhy() async {
        let coordinator = await coordinator()
        let model = model(coordinator)
        model.draft = "Hello."
        #expect(model.unavailableReason == nil && model.canSend)
        let cases: [(InboxStore.Freshness, String)] = [
            (.unreachable, "Offline. Connect to the daemon before sending a message."),
            (.unauthenticated, "Pair this device again before sending a message."),
            (.syncFailing, "The run isn't current. Refresh before sending a message."),
            // Last: only a health read clears a compatibility verdict.
            (
                .incompatible(.daemonBelowLevel(level: 1, daemonVersion: "0.1")),
                "Update the app or the daemon before sending a message."
            ),
        ]
        for (freshness, reason) in cases {
            coordinator.store.publish(freshness)
            #expect(model.unavailableReason == reason)
            #expect(!model.canSend)
        }
    }

    @Test func messagesJoinByCommandAndASettledStateWins() async {
        let model = model(await coordinator())
        model.draft = "Sent here."
        await model.send()
        let sentID = model.messages(merging: []).first?.command_id ?? ""
        // The poll read the message before it settled: the delivered answer wins.
        let polledBefore = message(sentID, ordinal: 1, state: .recorded)
        let other = message("other", ordinal: 2, state: .refused, refusal: .input_closed)
        let joined = model.messages(merging: [other, polledBefore])
        #expect(joined.map(\.command_id) == [sentID, "other"])
        #expect(joined.map(\.state) == [.delivered, .refused])
        // A polled settled state stands over the answer.
        let polledRefused = message(sentID, ordinal: 1, state: .refused, refusal: .not_taken)
        #expect(model.messages(merging: [polledRefused]).map(\.state) == [.refused])
    }

    @Test func eachStateAndRefusalHasAPlainLabel() {
        let labels: [(Components.Schemas.OperatorMessageRefusal?, String)] = [
            (.run_ended, "Refused: The run had ended"),
            (.input_closed, "Refused: The agent had finished its turn and stopped taking messages"),
            (.not_streamed, "Refused: This run doesn’t take messages"),
            (.not_taken, "Refused: The run didn’t take it in time"),
            (.not_started, "Refused: The agent hadn’t started yet"),
            (.delivery_unknown, "Refused: A restart lost track of whether it arrived"),
            (.unknown, "Refused: For a reason this app doesn’t know"),
            (nil, "Refused: For a reason this app doesn’t know"),
        ]
        for (refusal, label) in labels {
            #expect(WriterMessageModel.stateLabel(message("m", ordinal: 1, state: .refused, refusal: refusal)) == label)
        }
        #expect(WriterMessageModel.stateLabel(message("m", ordinal: 1, state: .recorded)) == "Waiting")
        #expect(WriterMessageModel.stateLabel(message("m", ordinal: 1, state: .unknown)) == "Status unknown")
    }
}
