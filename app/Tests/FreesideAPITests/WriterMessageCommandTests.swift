import Foundation
import FreesideAPI
import Testing

/// #3633: the mock daemon's send_writer_message, in the daemon's order
/// (signet.sendOperatorMessage), and the transcript read's operator_messages.
@Suite struct WriterMessageCommandTests {
    private static let runID = RunFixtures.activeRunID
    /// The active run's running cordoned implementer.
    private static let running = "inv-\(RunFixtures.activeRunID)-2"
    /// The active run's first implementer: cordoned, and no longer observed.
    private static let ended = "inv-\(RunFixtures.activeRunID)-1"

    private func message(
        _ id: String, run: String = runID, invocation: String = running, text: String = "Keep the change to rig/."
    ) -> Components.Schemas.ClientCommand {
        .init(
            command_id: id, device_id: "device-1",
            payload: .send_writer_message(
                .init(kind: .send_writer_message, run_id: run, invocation_id: invocation, text: text)))
    }

    private func record(_ result: Components.Schemas.CommandResult) -> Components.Schemas.OperatorMessageRecord? {
        guard case .send_writer_message(let record) = result.record else { return nil }
        return record
    }

    private func operatorMessages(_ client: Client) async throws -> [Components.Schemas.OperatorMessage] {
        try await client.getInvocationTranscript(path: .init(run_id: Self.runID, invocation_id: Self.running))
            .ok.body.json.operator_messages
    }

    @Test func aRunningWriterTakesTheMessageAndTheTranscriptReadServesIt() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let revision = try await client.getSyncRevision().ok.body.json.revision
        let first = message("first")
        let result = try await client.submitCommand(body: .json(first)).ok.body.json
        let sent = try #require(record(result))
        #expect(CommandResultTrust.accepts(result, for: first))
        #expect(sent.state == .delivered && sent.refusal == nil && sent.settled_at != nil)
        #expect(sent.ordinal == 1 && sent.sender == "device:device-1")
        // The record isn't synchronized, so the revision doesn't move.
        #expect(try await client.getSyncRevision().ok.body.json.revision == revision)

        let then = message("second", text: "Then run the tests.")
        let second = try #require(record(try await client.submitCommand(body: .json(then)).ok.body.json))
        #expect(second.ordinal == 2)
        let served = try await operatorMessages(client)
        #expect(served.map(\.command_id) == ["first", "second"])
        #expect(served.map(\.ordinal) == [1, 2])
        #expect(served.first?.text == "Keep the change to rig/." && served.first?.state == .delivered)
    }

    @Test func aRepeatedCommandReplaysItsRecordAndAReusedOneIsRefused() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let command = message("once")
        let result = try await client.submitCommand(body: .json(command)).ok.body.json
        #expect(try await client.submitCommand(body: .json(command)).ok.body.json == result)
        let reused = try await client.submitCommand(body: .json(message("once", text: "Another body.")))
        #expect(reused.statusCode == 400)
        #expect(try await operatorMessages(client).count == 1)
    }

    @Test func anEndedWriterRefusesTheMessageAsRunEnded() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let command = message("late", invocation: Self.ended)
        let result = try await client.submitCommand(body: .json(command)).ok.body.json
        let refused = try #require(record(result))
        #expect(CommandResultTrust.accepts(result, for: command))
        #expect(refused.state == .refused && refused.refusal?.value1 == .run_ended)
        // The mock's timeline observes no ended invocation, so its transcript
        // read finds none to serve; the record is held all the same.
        let held = await server.operatorMessages(runID: Self.runID, invocationID: Self.ended)
        #expect(held.map(\.state) == [.refused])
    }

    @Test func textThatIsBlankOrOverTheBoundRecordsNothing() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let over = String(repeating: "é", count: MockServer.maxWriterMessageBytes / 2) + "x"
        for (id, text) in [("blank", " \n\t "), ("over", over)] {
            #expect(try await client.submitCommand(body: .json(message(id, text: text))).statusCode == 400)
        }
        // At the bound exactly, the message is taken.
        let atBound = String(repeating: "é", count: MockServer.maxWriterMessageBytes / 2)
        #expect(try await client.submitCommand(body: .json(message("bound", text: atBound))).statusCode == 200)
        #expect(try await operatorMessages(client).map(\.command_id) == ["bound"])
    }

    /// A warded writer is refused; a reviewer has no execution admission, so
    /// the daemon finds no writer to name, as for an unknown invocation.
    @Test func anInvocationThatIsNotACordonedWriterOfTheRunIsRefused() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let warded = message(
            "warded", run: RunFixtures.readyRunID, invocation: "inv-\(RunFixtures.readyRunID)-1")
        #expect(try await client.submitCommand(body: .json(warded)).statusCode == 400)
        let reviewer = message("reviewer", invocation: "review-\(RunFixtures.activeRunID)-1")
        #expect(try await client.submitCommand(body: .json(reviewer)).statusCode == 404)
        #expect(try await client.submitCommand(body: .json(message("run", run: "run-unknown"))).statusCode == 404)
        let unknown = message("invocation", invocation: "inv-unknown")
        #expect(try await client.submitCommand(body: .json(unknown)).statusCode == 404)
        // An invocation of another run is unknown to this one.
        let other = message("other", invocation: "inv-\(RunFixtures.readyRunID)-1")
        #expect(try await client.submitCommand(body: .json(other)).statusCode == 404)
        #expect(try await operatorMessages(client).isEmpty)
    }
}

extension Operations.submitCommand.Output {
    fileprivate var statusCode: Int {
        switch self {
        case .ok: 200
        case .badRequest: 400
        case .unauthorized: 401
        case .forbidden: 403
        case .notFound: 404
        case .conflict: 409
        case .contentTooLarge: 413
        case .internalServerError: 500
        case .undocumented(let status, _): status
        }
    }
}
