import Foundation
import FreesideAPI
import FreesideTestSupport
import HTTPTypes
import OpenAPIRuntime
import Testing

@testable import FreesideModel

@Suite @MainActor struct WriterMessageModelTests {
    private static let runID = RunFixtures.activeRunID
    private static let running = "inv-\(RunFixtures.activeRunID)-2"
    private static let ended = "inv-\(RunFixtures.activeRunID)-1"

    private func coordinator(_ server: MockServer = MockServer()) async -> SyncCoordinator {
        await coordinator(client: APIClientFactory.mock(server: server))
    }

    private func coordinator(client: any APIProtocol) async -> SyncCoordinator {
        let result = SyncCoordinator(
            client: client, device: DeviceIdentity(deviceID: "device-mock"),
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
        var implement = stages
        implement[0].name = "implement"
        #expect(offers(Self.running, timeline, implement))

        #expect(!offers(Self.ended, timeline, stages))
        var reviewing = timeline
        reviewing.invocations.append(
            .init(
                invocation_id: "review-\(Self.runID)-1", run_id: Self.runID, status: .running, live: true,
                observed_at: timeline.as_of))
        #expect(!offers("review-\(Self.runID)-1", reviewing, stages))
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

        let held = await server.operatorMessages(runID: Self.runID, invocationID: Self.running)
        #expect(held.count == 1)
        #expect(model.draft.isEmpty && !model.hasUnanswered && model.failure == nil)
        #expect(model.messages(merging: []).map(\.command_id) == held.map(\.command_id))
    }

    private nonisolated static let refusedRetries: [(refusal: RefusingTransport.Refusal, notice: String)] = [
        (.init(status: .unauthorized), "The daemon didn’t answer. Retry sends the same message again."),
        (.init(status: .forbidden), "The daemon didn’t answer. Retry sends the same message again."),
        (
            .init(status: .badRequest, body: #"{"message": "not now."}"#),
            "The daemon refused the retry: not now. The first send may still have arrived."
        ),
        (
            .init(
                status: .badRequest, body: #"{"message": "unserved", "reason": "unknown_command_kind"}"#),
            "This daemon doesn't support this command yet. Update the daemon to use it. "
                + "The first send may still have arrived."
        ),
        (
            .init(status: .badRequest, body: #"{"message": ""}"#),
            "The daemon refused the retry (status 400). The first send may still have arrived."
        ),
        (
            .init(status: .notFound),
            "The daemon no longer knows this run’s writer. The first send may still have arrived."
        ),
    ]

    @Test(arguments: refusedRetries)
    fileprivate func aRefusedRetryLeavesTheFirstSendUnanswered(refusal: RefusingTransport.Refusal, notice: String) async
    {
        let server = MockServer()
        let refusals = RefusingTransport(base: MockServerTransport(server: server))
        let coordinator = await coordinator(client: refusals.client)
        let lost = InjectedFailures(times: 1)
        await server.setAfterRespond { operation in
            if operation == "submitCommand" { try await lost.consume() }
        }
        let model = model(coordinator)
        model.draft = "Run the rig tests."
        await model.send()
        await refusals.refuse(with: refusal)
        await model.retry()

        #expect(model.hasUnanswered && !model.canSend)
        #expect(model.exit == .abandonUnanswered)
        #expect(model.failure == notice)
        let blocked = [.unauthorized, .forbidden].contains(refusal.status)
        #expect(model.canRetry == !blocked)
        #expect(
            model.unavailableReason == (blocked ? "Pair this device again before sending a message." : nil))

        await model.send()
        let held = await server.operatorMessages(runID: Self.runID, invocationID: Self.running)
        #expect(held.count == 1)
        model.settle(polled: held)
        #expect(model.exit == .close && model.draft.isEmpty && model.failure == nil)
    }

    @Test func aRefusedRetryCanBeRetriedWithTheSameCommand() async {
        let server = MockServer()
        let refusals = RefusingTransport(base: MockServerTransport(server: server))
        let coordinator = await coordinator(client: refusals.client)
        let lost = InjectedFailures(times: 1)
        await server.setAfterRespond { operation in
            if operation == "submitCommand" { try await lost.consume() }
        }
        let model = model(coordinator)
        model.draft = "Run the rig tests."
        await model.send()
        await refusals.refuse(with: .init(status: .notFound))
        await model.retry()
        await refusals.refuse(with: nil)
        await model.retry()

        let held = await server.operatorMessages(runID: Self.runID, invocationID: Self.running)
        #expect(held.count == 1)
        #expect(model.messages(merging: []).map(\.command_id) == held.map(\.command_id))
        #expect(model.exit == .close && model.failure == nil)
    }

    @Test func aRefusedEditStillRemembersTheUnansweredSend() async {
        let server = MockServer()
        let refusals = RefusingTransport(base: MockServerTransport(server: server))
        let coordinator = await coordinator(client: refusals.client)
        let lost = InjectedFailures(times: 1)
        await server.setAfterRespond { operation in
            if operation == "submitCommand" { try await lost.consume() }
        }
        let model = model(coordinator)
        model.draft = "First."
        await model.send()
        model.draft = "First, then the tests."
        await refusals.refuse(with: .init(status: .notFound))
        await model.send()

        #expect(model.failure == "The daemon no longer knows this run’s writer. Nothing was sent.")
        #expect(model.canSend && model.exit == .abandonUnanswered)
        model.draft = "First."
        #expect(model.canRetry && !model.canSend)
        #expect(model.failure == "The daemon didn’t answer. Retry sends the same message again.")

        model.draft = "First, then the tests."
        model.settle(polled: await server.operatorMessages(runID: Self.runID, invocationID: Self.running))
        #expect(model.exit == .discardDraft && model.draft == "First, then the tests.")
        await refusals.refuse(with: nil)
        await model.send()
        #expect(model.exit == .close)
        #expect(
            await server.operatorMessages(runID: Self.runID, invocationID: Self.running).map(\.text)
                == ["First.", "First, then the tests."])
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
        #expect(!model.hasUnanswered && model.canSend && model.failure == nil)
    }

    @Test func theTranscriptReadSettlesAnUnansweredSend() async {
        let server = MockServer()
        let coordinator = await coordinator(server)
        await server.setAfterRespond { operation in
            if operation == "submitCommand" { throw InjectedFailure() }
        }
        let delivered = model(coordinator)
        delivered.draft = "Run the rig tests."
        await delivered.send()
        #expect(delivered.hasUnanswered)
        delivered.settle(polled: await server.operatorMessages(runID: Self.runID, invocationID: Self.running))
        #expect(delivered.draft.isEmpty && !delivered.hasUnanswered && delivered.failure == nil)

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
        await model.send()
        await model.retry()
        #expect(model.sending)
        await gate.open()
        await sending.value
        #expect(!model.sending && model.draft.isEmpty)
        #expect(await server.operatorMessages(runID: Self.runID, invocationID: Self.running).count == 1)
    }

    @Test func theExitFollowsWhatClosingWouldLose() async {
        let server = MockServer()
        let coordinator = await coordinator(server)
        let gate = AsyncGate()
        await server.setBeforeRespond { operation in
            if operation == "submitCommand" { await gate.wait() }
        }
        await server.setAfterRespond { operation in
            if operation == "submitCommand" { throw InjectedFailure() }
        }
        let model = model(coordinator)
        #expect(model.exit == .close)
        model.draft = " \n"
        #expect(model.exit == .close)
        model.draft = "Once."
        #expect(model.exit == .discardDraft)

        let sending = Task { await model.send() }
        while !model.sending { await Task.yield() }
        #expect(model.exit == .awaitAnswer)
        await gate.open()
        await sending.value
        #expect(model.exit == .abandonUnanswered)
        model.draft = "Edited."
        #expect(model.exit == .abandonUnanswered)

        model.settle(polled: await server.operatorMessages(runID: Self.runID, invocationID: Self.running))
        #expect(model.exit == .discardDraft)
        model.draft = ""
        #expect(model.exit == .close)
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
            (
                .incompatible(.daemonBelowLevel(reportedLevel: 1, daemonVersion: "0.1")),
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
        let polledBefore = message(sentID, ordinal: 1, state: .recorded)
        let other = message("other", ordinal: 2, state: .refused, refusal: .input_closed)
        let joined = model.messages(merging: [other, polledBefore])
        #expect(joined.map(\.command_id) == [sentID, "other"])
        #expect(joined.map(\.state) == [.delivered, .refused])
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
        #expect(
            WriterMessageModel.stateLabel(message("m", ordinal: 1, state: .recorded))
                == "Recorded, waiting for delivery")
        #expect(WriterMessageModel.stateLabel(message("m", ordinal: 1, state: .unknown)) == "Status unknown")
    }
}

private actor RefusingTransport: ClientTransport {
    struct Refusal {
        let status: HTTPResponse.Status
        var body = #"{"message": "not now"}"#
    }

    private let base: MockServerTransport
    private var refusal: Refusal?

    init(base: MockServerTransport) { self.base = base }

    nonisolated var client: Client {
        // swift-format-ignore: NeverForceUnwrap
        Client(
            serverURL: URL(string: "https://freeside.invalid")!,
            configuration: APIClientFactory.configuration, transport: self)
    }

    func refuse(with refusal: Refusal?) { self.refusal = refusal }

    func send(
        _ request: HTTPRequest, body: HTTPBody?, baseURL: URL, operationID: String
    ) async throws -> (HTTPResponse, HTTPBody?) {
        guard let refusal, operationID == "submitCommand" else {
            return try await base.send(request, body: body, baseURL: baseURL, operationID: operationID)
        }
        return (
            HTTPResponse(status: refusal.status, headerFields: [.contentType: "application/json"]),
            HTTPBody(refusal.body)
        )
    }
}
