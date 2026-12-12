import Foundation
import FreesideAPI
import FreesideModel
import FreesideTestSupport
import OpenAPIRuntime
import XCTest

final class FreesideModelPerformanceTests: XCTestCase {
    private static let fixtureCount = 200
    private static var metrics: [any XCTMetric] {
        [
            XCTClockMetric(),
            XCTCPUMetric(),
            XCTMemoryMetric(),
        ]
    }

    override func setUpWithError() throws {
        try super.setUpWithError()
        try XCTSkipUnless(
            ProcessInfo.processInfo.environment["FREESIDE_APP_PERF_TESTS"] == "1",
            "Set FREESIDE_APP_PERF_TESTS=1 to run performance measurements."
        )
    }

    func testSyncBootstrap() {
        let fixtures = Self.seededFixtures()
        let server = MockServer(runs: fixtures.runs, tasks: fixtures.tasks)
        let client = APIClientFactory.mock(server: server)

        measure(metrics: Self.metrics) {
            let done = expectation(description: "bootstrap")
            Task { @MainActor in
                let coordinator = SyncCoordinator(client: client, cache: InMemoryCacheStore())
                await coordinator.bootstrap()
                XCTAssertEqual(coordinator.tasks.count, Self.fixtureCount)
                XCTAssertEqual(coordinator.runs.count, Self.fixtureCount)
                done.fulfill()
            }
            wait(for: [done], timeout: 30)
        }
    }

    func testBootstrapDecode() throws {
        let fixtures = Self.seededFixtures()
        let server = MockServer(runs: fixtures.runs, tasks: fixtures.tasks)
        let client = APIClientFactory.mock(server: server)
        let payload = try fetchEncodedBootstrap(client: client)
        let decoder = Self.makeAPIDecoder()

        measure(metrics: Self.metrics) {
            do {
                let decoded = try decoder.decode(Components.Schemas.BootstrapSnapshot.self, from: payload)
                XCTAssertEqual(decoded.tasks.count, Self.fixtureCount)
                XCTAssertEqual(decoded.runs.count, Self.fixtureCount)
            } catch {
                XCTFail("Bootstrap decode failed: \(error)")
            }
        }
    }

    func testUnifiedListConstruction() {
        let fixtures = Self.seededFixtures()
        let inbox = AttentionFixtures.defaultInbox()
        let open = inbox.filter { $0.item.status == .open }
        let closed = inbox.filter { $0.item.status != .open }
        let projects = Array(Set(fixtures.tasks.map(\.task.project_id))).sorted()

        measure(metrics: Self.metrics) {
            var totalRows = 0
            for _ in 0..<10 {
                let list = UnifiedList(
                    open: open,
                    closed: closed,
                    tasks: fixtures.tasks,
                    runs: fixtures.runs,
                    configuredProjects: projects,
                    projectFilter: nil,
                    narrowing: nil,
                    keeping: nil
                )
                totalRows = list.needsYou.count + list.working.count + list.finished.count
            }
            XCTAssertGreaterThanOrEqual(totalRows, Self.fixtureCount)
        }
    }

    func testCoalescingCacheStoreWrites() throws {
        let fixtures = Self.seededFixtures()
        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("freeside-perf-cache-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tempDir, withIntermediateDirectories: true)
        addTeardownBlock {
            try? FileManager.default.removeItem(at: tempDir)
        }

        let baseState = CachedState(
            cursors: SyncCursors(
                syncEpoch: "perf-epoch",
                lastFullSnapshotRevision: 1,
                highestObservedServerRevision: 1
            ),
            attentionItems: AttentionFixtures.defaultInbox(),
            conversations: AttentionFixtures.defaultConversations(),
            runs: fixtures.runs,
            schedules: RunFixtures.defaultSchedules(),
            tasks: fixtures.tasks
        )
        let burstCount: Int64 = 25

        measure(metrics: Self.metrics) {
            let store = CoalescingCacheStore(wrapping: DiskCacheStore(directory: tempDir))
            for rev in Int64(1)...burstCount {
                var next = baseState
                next.cursors = SyncCursors(
                    syncEpoch: "perf-epoch",
                    lastFullSnapshotRevision: rev,
                    highestObservedServerRevision: rev
                )
                store.saveSnapshot(next)
            }
            let done = expectation(description: "waitForPendingWrites")
            Task {
                await store.waitForPendingWrites()
                done.fulfill()
            }
            wait(for: [done], timeout: 30)
            let loaded = store.load()
            XCTAssertEqual(loaded?.cursors?.lastFullSnapshotRevision, burstCount)
            XCTAssertEqual(loaded?.tasks.count, Self.fixtureCount)
        }
    }

    func testLiveTranscriptIncrementalParse() {
        let chunks = Self.syntheticClaudeStreamChunks(turns: 120)
        let expectedBytes = chunks.reduce(0) { $0 + $1.records.data.count }

        measure(metrics: Self.metrics) {
            var buffer = LiveTranscriptBuffer()
            var presentation = buffer.presentation(format: .claude)
            for chunk in chunks {
                buffer.append(chunk)
                presentation = buffer.presentation(format: .claude)
            }
            XCTAssertEqual(buffer.bytes.count, expectedBytes)
            XCTAssertFalse(presentation.entries.isEmpty)
        }
    }

    private func fetchEncodedBootstrap(client: Client) throws -> Data {
        let encoder = Self.makeAPIEncoder()
        final class Box: @unchecked Sendable {
            var result: Result<Data, any Error>?
        }
        let box = Box()
        let done = expectation(description: "fetchBootstrap")
        Task {
            do {
                let output = try await client.getSyncBootstrap()
                guard case .ok(let ok) = output else {
                    throw NSError(domain: "FreesidePerformanceTests", code: 1)
                }
                let snapshot = try ok.body.json
                box.result = .success(try encoder.encode(snapshot))
            } catch {
                box.result = .failure(error)
            }
            done.fulfill()
        }
        wait(for: [done], timeout: 30)
        guard let result = box.result else {
            throw NSError(domain: "FreesidePerformanceTests", code: 2)
        }
        return try result.get()
    }

    private static func makeAPIEncoder() -> JSONEncoder {
        let encoder = JSONEncoder()
        let transcoder = APIClientFactory.configuration.dateTranscoder
        encoder.dateEncodingStrategy = .custom { date, encoder in
            var container = encoder.singleValueContainer()
            try container.encode(try transcoder.encode(date))
        }
        return encoder
    }

    private static func makeAPIDecoder() -> JSONDecoder {
        let decoder = JSONDecoder()
        let transcoder = APIClientFactory.configuration.dateTranscoder
        decoder.dateDecodingStrategy = .custom { decoder in
            let container = try decoder.singleValueContainer()
            let string = try container.decode(String.self)
            return try transcoder.decode(string)
        }
        return decoder
    }

    private static func seededFixtures() -> (
        tasks: [Components.Schemas.TaskSnapshot],
        runs: [Components.Schemas.RunSnapshot]
    ) {
        let baseTasks = TaskFixtures.defaultTasks()
        let baseRuns = RunFixtures.defaultRuns()
        var tasks: [Components.Schemas.TaskSnapshot] = []
        var runs: [Components.Schemas.RunSnapshot] = []
        tasks.reserveCapacity(fixtureCount)
        runs.reserveCapacity(fixtureCount)

        for index in 0..<fixtureCount {
            let taskID = String(format: "perf-task-%03d", index)
            let runID = String(format: "perf-run-%03d", index)
            let stamp = RunFixtures.screenshotInstant.addingTimeInterval(TimeInterval(-index * 60))

            var runSnapshot = baseRuns[index % baseRuns.count]
            runSnapshot.as_of_revision = Int64(index + 1)
            runSnapshot.run.id = runID
            runSnapshot.run.task_id = taskID
            runSnapshot.run.campaign_id = nil
            runSnapshot.run.attempt_number = nil
            runSnapshot.run.attempt_reason = nil
            runSnapshot.run.parent_run_id = nil
            runSnapshot.run.superseded_by = nil
            runSnapshot.run.created_at = stamp
            runSnapshot.run.last_activity_at = stamp
            runSnapshot.run.stages = runSnapshot.run.stages.enumerated().map { stageIndex, stage in
                var updated = stage
                let stageID = "stage-\(runID)-\(stageIndex)"
                updated.id = stageID
                updated.run_id = runID
                updated.attempts = stage.attempts.map { attempt in
                    var nextAttempt = attempt
                    nextAttempt.id = "attempt-\(runID)-\(attempt.number)"
                    nextAttempt.stage_id = stageID
                    nextAttempt.invocation_id = "inv-\(runID)-\(attempt.number)"
                    return nextAttempt
                }
                return updated
            }
            runs.append(runSnapshot)

            var taskSnapshot = baseTasks[index % baseTasks.count]
            taskSnapshot.as_of_revision = Int64(index + 1)
            taskSnapshot.task.id = taskID
            taskSnapshot.task.project_id = runSnapshot.run.project_id
            taskSnapshot.task.created_at = stamp
            taskSnapshot.task.last_activity_at = stamp
            taskSnapshot.task.campaign_ids = []
            taskSnapshot.task.run_ids = [runID]
            taskSnapshot.task.task_lines = []
            taskSnapshot.task.current_position = .init(
                value1: .init(
                    run_id: runID,
                    stage: runSnapshot.run.stages.last?.name,
                    hold_reason: runSnapshot.run.hold_reason.map { .init(value1: $0.value1) }
                )
            )
            taskSnapshot.task.lifecycle_facts = taskSnapshot.task.lifecycle_facts.map { fact in
                var nextFact = fact
                nextFact.run_id = runID
                nextFact.recorded_at = stamp
                return nextFact
            }
            tasks.append(taskSnapshot)
        }
        return (tasks, runs)
    }

    private static func syntheticClaudeStreamChunks(turns: Int) -> [Components.Schemas.LiveTranscript] {
        var chunks: [Components.Schemas.LiveTranscript] = []
        chunks.reserveCapacity(turns + 1)
        var offset: Int64 = 0

        func makeChunk(_ text: String) -> Components.Schemas.LiveTranscript {
            let bytes = Array(text.utf8)
            let start = offset
            offset += Int64(bytes.count)
            return .init(
                start: start,
                end: offset,
                records: .init(bytes),
                omitted_before: false,
                unreadable_records: 0
            )
        }

        let header = "{\"cwd\":\"/workspace\",\"model\":\"claude-opus-5-5\",\"subtype\":\"init\",\"type\":\"system\"}\n"
        chunks.append(makeChunk(header))

        for turn in 0..<turns {
            let toolID = "t\(turn)"
            let lines = [
                "{\"message\":{\"content\":[{\"text\":\"Checking batch \(turn) in rig/probe.go.\",\"type\":\"text\"}],\"role\":\"assistant\"},\"parent_tool_use_id\":null,\"type\":\"assistant\"}",
                "{\"message\":{\"content\":[{\"id\":\"\(toolID)\",\"input\":{\"file_path\":\"/workspace/rig/probe_\(turn).go\"},\"name\":\"Read\",\"type\":\"tool_use\"}],\"role\":\"assistant\"},\"parent_tool_use_id\":null,\"type\":\"assistant\"}",
                "{\"message\":{\"content\":[{\"content\":\"package rig\\nfunc Probe\(turn)() error { return nil }\",\"is_error\":false,\"tool_use_id\":\"\(toolID)\",\"type\":\"tool_result\"}],\"role\":\"user\"},\"parent_tool_use_id\":null,\"type\":\"user\"}",
                "",
            ].joined(separator: "\n")
            chunks.append(makeChunk(lines))
        }
        return chunks
    }
}
