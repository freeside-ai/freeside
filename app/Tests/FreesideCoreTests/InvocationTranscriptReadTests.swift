import Foundation
import FreesideAPI
import FreesideTestSupport
import HTTPTypes
import OpenAPIRuntime
import Testing

@testable import FreesideCore
@testable import FreesideModel

private struct RewrittenTranscriptTransport: ClientTransport {
    let base: MockServerTransport
    let rewrite: @Sendable (inout [String: Any]) -> Void

    func send(
        _ request: HTTPRequest,
        body: HTTPBody?,
        baseURL: URL,
        operationID: String
    ) async throws -> (HTTPResponse, HTTPBody?) {
        let (response, responseBody) = try await base.send(
            request, body: body, baseURL: baseURL, operationID: operationID)
        guard operationID == "getInvocationTranscript", let responseBody else { return (response, responseBody) }
        let data = try await Data(collecting: responseBody, upTo: 1 << 20)
        guard var object = try JSONSerialization.jsonObject(with: data) as? [String: Any] else {
            return (response, HTTPBody(data))
        }
        rewrite(&object)
        return (response, HTTPBody(try JSONSerialization.data(withJSONObject: object)))
    }
}

private actor HeldTranscriptTransport: ClientTransport {
    private let base: MockServerTransport
    private var arrived = false
    private var released = false
    private var arrivedWaiter: CheckedContinuation<Void, Never>?
    private var releaseWaiter: CheckedContinuation<Void, Never>?

    init(base: MockServerTransport) {
        self.base = base
    }

    func waitUntilArrived() async {
        if arrived { return }
        await withCheckedContinuation { arrivedWaiter = $0 }
    }

    func release() {
        released = true
        releaseWaiter?.resume()
        releaseWaiter = nil
    }

    private func holdOnce() async {
        if arrived { return }
        arrived = true
        arrivedWaiter?.resume()
        arrivedWaiter = nil
        if released { return }
        await withCheckedContinuation { releaseWaiter = $0 }
    }

    nonisolated func send(
        _ request: HTTPRequest,
        body: HTTPBody?,
        baseURL: URL,
        operationID: String
    ) async throws -> (HTTPResponse, HTTPBody?) {
        let answer = try await base.send(
            request, body: body, baseURL: baseURL, operationID: operationID)
        if operationID == "getInvocationTranscript" {
            await holdOnce()
        }
        return answer
    }
}

@Suite @MainActor struct InvocationTranscriptReadTests {
    private let server = MockServer(
        timelines: RunFixtures.defaultTimelines() + [RunFixtures.refreshedHistoryTimeline()])

    private func coordinator(
        rewrite: (@Sendable (inout [String: Any]) -> Void)? = nil, status: Int? = nil,
        transport overrideTransport: (any ClientTransport)? = nil
    ) -> SyncCoordinator {
        let base = MockServerTransport(server: server)
        var transport: any ClientTransport = overrideTransport ?? base
        if let rewrite { transport = RewrittenTranscriptTransport(base: base, rewrite: rewrite) }
        if let status {
            transport = StatusOverrideTransport(
                base: base, operationID: "getInvocationTranscript", status: status, once: OneShot())
        }
        // swift-format-ignore: NeverForceUnwrap
        let client = Client(
            serverURL: URL(string: "https://freeside.invalid")!, configuration: APIClientFactory.configuration,
            transport: transport)
        return SyncCoordinator(client: client, cache: InMemoryCacheStore())
    }

    private static func producer(_ transcript: Components.Schemas.InvocationTranscript) -> String? {
        switch transcript.transcript?.value1.provenance {
        case .head_bound(let provenance): provenance.producer_invocation_id
        case .head_independent(let provenance): provenance.producer_invocation_id
        case nil: nil
        }
    }

    @Test func readsAnEndedWritersTranscriptAndPrompt() async throws {
        let coordinator = coordinator()
        let completed = "inv-\(RunFixtures.completedRunID)-1"
        let finished = try await coordinator.invocationTranscript(
            runID: RunFixtures.completedRunID, invocationID: completed)
        #expect(finished.availability == .available)
        #expect(finished.transcript?.value1.digest == RunFixtures.finishedTranscriptDigest)
        #expect(finished.transcript?.value1.metadata.media_type == .application_sol_jsonl)
        #expect(Self.producer(finished) == completed)
        #expect(finished.prompt == RunFixtures.writerPrompt)
        #expect(finished.format == .claude_stream_json)

        let failedID = "inv-\(RunFixtures.refreshedRunID)-1"
        let failed = try await coordinator.invocationTranscript(
            runID: RunFixtures.refreshedRunID, invocationID: failedID)
        #expect(failed.availability == .available)
        #expect(failed.transcript?.value1.metadata.media_type == .text_sol_plain)
        #expect(Self.producer(failed) == failedID)
    }

    @Test func aRunningWriterReadsLiveAndRefusesABadOffset() async throws {
        let coordinator = coordinator()
        let runID = RunFixtures.activeRunID
        let invocationID = "inv-\(runID)-2"
        let first = try await coordinator.invocationTranscript(runID: runID, invocationID: invocationID)
        let live = try #require(first.live?.value1)
        #expect(first.availability == .live)
        #expect(first.transcript == nil)
        #expect(first.prompt == RunFixtures.writerPrompt)
        #expect(live.start == 0)
        #expect(Array(live.records.data) == Array(RunFixtures.runningTranscript.utf8))

        let next = try await coordinator.invocationTranscript(
            runID: runID, invocationID: invocationID, after: live.end)
        #expect(next.live?.value1.start == live.end)
        #expect(next.live?.value1.records.data.isEmpty == true)
        #expect(next.prompt == nil)

        await #expect(throws: SyncCoordinator.InvocationTranscriptReadError.offsetRefused) {
            try await coordinator.invocationTranscript(runID: runID, invocationID: invocationID, after: 3)
        }
    }

    @Test func heldPromptKeepsLoadedPromptOnIncrementalNilAndReplacesOtherwise() {
        #expect(RunningTranscriptSheet.heldPrompt("loaded", answered: nil, after: 42) == "loaded")
        #expect(RunningTranscriptSheet.heldPrompt("loaded", answered: "newer", after: 42) == "newer")
        #expect(RunningTranscriptSheet.heldPrompt("loaded", answered: "fresh", after: 0) == "fresh")
        #expect(RunningTranscriptSheet.heldPrompt("loaded", answered: nil, after: 0) == nil)
    }

    @Test func refusesALiveRangeThatDoesNotContinue() async throws {
        let runID = RunFixtures.activeRunID
        let invocationID = "inv-\(runID)-2"
        let rewrites: [@Sendable (inout [String: Any]) -> Void] = [
            { object in
                var live = object["live"] as? [String: Any] ?? [:]
                live["start"] = 1
                object["live"] = live
            },
            { $0["live"] = NSNull() },
            { $0["availability"] = "withheld" },
        ]
        for rewrite in rewrites {
            await #expect(throws: SyncCoordinator.InvocationTranscriptReadError.bindingMismatch) {
                try await coordinator(rewrite: rewrite).invocationTranscript(runID: runID, invocationID: invocationID)
            }
        }
        let skipped = try await coordinator(rewrite: { object in
            var live = object["live"] as? [String: Any] ?? [:]
            live["start"] = 9
            live["omitted_before"] = true
            object["live"] = live
        }).invocationTranscript(runID: runID, invocationID: invocationID)
        #expect(skipped.live?.value1.start == 9)
    }

    @Test func aMissingOrUnknownFormatReadsAsUnknownAndANullOneFails() async throws {
        let runID = RunFixtures.activeRunID
        let invocationID = "inv-\(runID)-2"
        let cases:
            [(
                @Sendable (inout [String: Any]) -> Void, Components.Schemas.InvocationTranscriptFormat,
                AgentTranscriptPresentation.Format
            )] = [
                ({ $0["format"] = nil }, .unknown, .raw),
                ({ $0["format"] = "jsonrpc_v9" }, .unknown, .raw),
                ({ $0["format"] = "acp" }, .acp, .acp),
            ]
        for (rewrite, format, reader) in cases {
            let answer = try await coordinator(rewrite: rewrite).invocationTranscript(
                runID: runID, invocationID: invocationID)
            #expect(answer.format == format)
            #expect(Array(answer.live?.value1.records.data ?? []) == Array(RunFixtures.runningTranscript.utf8))
            #expect(AgentTranscriptPresentation.Format(answer.format) == reader)
            let shown = AgentTranscriptPresentation(
                bytes: Array(RunFixtures.runningTranscript.utf8), streamEnded: false, format: reader)
            #expect(shown.entries.isEmpty)
        }
        await #expect(throws: (any Error).self) {
            try await coordinator(rewrite: { $0["format"] = NSNull() }).invocationTranscript(
                runID: runID, invocationID: invocationID)
        }
        await #expect(throws: (any Error).self) {
            try await coordinator(rewrite: { $0["availability"] = nil }).invocationTranscript(
                runID: runID, invocationID: invocationID)
        }
    }

    @Test func notFoundReadsAsUnavailable() async throws {
        let coordinator = coordinator()
        let reviewer = try #require(
            RunFixtures.refreshedHistoryTimeline().review?.value1.rounds.first?.invocation_id)
        for (runID, invocationID) in [
            (RunFixtures.completedRunID, "inv-missing"),
            (RunFixtures.completedRunID, "inv-\(RunFixtures.refreshedRunID)-1"),
            (RunFixtures.refreshedRunID, reviewer),
        ] {
            await #expect(throws: SyncCoordinator.InvocationTranscriptReadError.unavailable) {
                try await coordinator.invocationTranscript(runID: runID, invocationID: invocationID)
            }
        }
    }

    @Test func anUndocumentedStatusIsAFailedRead() async {
        await #expect(throws: SyncCoordinator.InvocationTranscriptReadError.failed) {
            try await coordinator(status: 500).invocationTranscript(
                runID: RunFixtures.completedRunID, invocationID: "inv-\(RunFixtures.completedRunID)-1")
        }
    }

    @Test func refusesAnAnswerBoundElsewhere() async throws {
        let rewrites: [@Sendable (inout [String: Any]) -> Void] = [
            { $0["run_id"] = "run-elsewhere" },
            { $0["invocation_id"] = "inv-elsewhere" },
            { object in
                var claim = object["transcript"] as? [String: Any] ?? [:]
                var provenance = claim["provenance"] as? [String: Any] ?? [:]
                provenance["producer_invocation_id"] = "inv-elsewhere"
                claim["provenance"] = provenance
                object["transcript"] = claim
            },
            { object in
                var claim = object["transcript"] as? [String: Any] ?? [:]
                claim["label"] = "freeside.summary"
                object["transcript"] = claim
            },
        ]
        for rewrite in rewrites {
            await #expect(throws: SyncCoordinator.InvocationTranscriptReadError.bindingMismatch) {
                try await coordinator(rewrite: rewrite).invocationTranscript(
                    runID: RunFixtures.completedRunID, invocationID: "inv-\(RunFixtures.completedRunID)-1")
            }
        }
    }

    @Test func aSameEpochBootstrapMidReadKeepsTheTranscript() async throws {
        let transport = HeldTranscriptTransport(base: MockServerTransport(server: server))
        let coordinator = coordinator(transport: transport)
        await coordinator.bootstrap()
        let beforeGeneration = coordinator.cacheGeneration
        let runID = RunFixtures.activeRunID
        let invocationID = "inv-\(runID)-2"

        let read = Task {
            try await coordinator.invocationTranscript(runID: runID, invocationID: invocationID)
        }
        await transport.waitUntilArrived()
        await server.requestUpdateDrain()
        await coordinator.bootstrap()
        #expect(coordinator.cacheGeneration > beforeGeneration)
        await transport.release()

        let answer = try await read.value
        let live = try #require(answer.live?.value1)
        #expect(answer.availability == .live)
        #expect(Array(live.records.data) == Array(RunFixtures.runningTranscript.utf8))
    }

    @Test func anEpochChangeMidReadDiscardsTheTranscript() async throws {
        let transport = HeldTranscriptTransport(base: MockServerTransport(server: server))
        let coordinator = coordinator(transport: transport)
        await coordinator.bootstrap()
        let beforeEpoch = try #require(coordinator.cursors?.syncEpoch)
        let runID = RunFixtures.activeRunID
        let invocationID = "inv-\(runID)-2"

        let read = Task {
            try await coordinator.invocationTranscript(runID: runID, invocationID: invocationID)
        }
        await transport.waitUntilArrived()
        await server.rotateEpoch(revision: 1)
        await coordinator.bootstrap()
        #expect(coordinator.cursors?.syncEpoch != beforeEpoch)
        await transport.release()

        await #expect(throws: CancellationError.self) {
            _ = try await read.value
        }
    }
}
