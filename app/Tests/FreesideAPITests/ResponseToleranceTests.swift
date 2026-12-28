import Foundation
import FreesideAPI
import HTTPTypes
import OpenAPIRuntime
import Testing

private struct NewerDaemonTransport: ClientTransport {
    static let addedField = "added_by_a_newer_daemon"
    let server: MockServer

    func send(
        _ request: HTTPRequest,
        body: HTTPBody?,
        baseURL: URL,
        operationID: String
    ) async throws -> (HTTPResponse, HTTPBody?) {
        let (response, body) = try await MockServerTransport(server: server)
            .send(request, body: body, baseURL: baseURL, operationID: operationID)
        guard let body else { return (response, nil) }
        let data = try await Data(collecting: body, upTo: 16 << 20)
        let widened = Self.widen(try JSONSerialization.jsonObject(with: data, options: .fragmentsAllowed))
        return (response, HTTPBody(try JSONSerialization.data(withJSONObject: widened, options: .fragmentsAllowed)))
    }

    static func widen(_ value: Any) -> Any {
        switch value {
        case let object as [String: Any]:
            var widened = object.mapValues(widen)
            widened[addedField] = ["nested": [1, "two"]]
            return widened
        case let array as [Any]:
            return array.map(widen)
        default:
            return value
        }
    }
}

@Suite struct ResponseToleranceTests {
    // swift-format-ignore: NeverForceUnwrap
    private let serverURL = URL(string: "https://freeside.invalid")!

    @Test func bootstrapDecodesUnchangedWhenEveryObjectGainsAField() async throws {
        let server = MockServer()
        let plain = try await Client(serverURL: serverURL, transport: MockServerTransport(server: server))
            .getSyncBootstrap().ok.body.json
        let widened = try await Client(serverURL: serverURL, transport: NewerDaemonTransport(server: server))
            .getSyncBootstrap().ok.body.json
        #expect(widened == plain)
        #expect(!plain.attention_items.isEmpty && !plain.tasks.isEmpty)
    }

    @Test func rejectionArmOrderKeepsLineChangeFromReadingAsStaleStop() throws {
        let task = try #require(TaskFixtures.defaultTasks().first)
        let lineChange = Components.Schemas.TaskLineChangeRejection(
            message: "an attempt of the role is running", reason: .role_running,
            replacement_task: task, sync_epoch: "epoch-1")
        let staleTask = Components.Schemas.StaleTaskRejection(
            message: "stale", replacement_task: task, sync_epoch: "epoch-1")

        let decodedLineChange = try JSONDecoder().decode(
            Components.Schemas.CommandRejection.self, from: JSONEncoder().encode(lineChange))
        #expect(decodedLineChange == .TaskLineChangeRejection(lineChange))
        let decodedStaleTask = try JSONDecoder().decode(
            Components.Schemas.CommandRejection.self, from: JSONEncoder().encode(staleTask))
        #expect(decodedStaleTask == .StaleTaskRejection(staleTask))
    }

    @Test func contractValidationRejectsDuplicateConversationRows() {
        let conversation = AttentionFixtures.defaultConversations()[0]

        #expect(throws: ConversationContractValidation.InvalidConversation.self) {
            try ConversationContractValidation.validate([conversation, conversation])
        }
    }

    @Test func automationStatusToleratesNewValuesAndKeepsItsOwnConflictArm() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        var status = try await client.listAutomations().ok.body.json
        #expect(!status.roles.isEmpty && status.roles.allSatisfy { $0.available_controls.isEmpty })
        status.roles[0].guidance.pending = .init(
            source_id: "source", commit: "commit", version: "2", version_digest: "version", digest: "bytes")
        status.roles[0].guidance.pending_status = .incompatible
        status.roles[0].guidance.source_hold = .held
        status.roles[0].guidance.rollback = .rolled_back
        status.roles[0].guidance.freshness = .stale
        let rejection = Components.Schemas.AutomationRejection(message: "stale", current_automations: status)
        let data = try JSONEncoder().encode(rejection)
        let future = String(decoding: data, as: UTF8.self).replacingOccurrences(of: "merge-cleanup", with: "future")
        let decoded = try JSONDecoder().decode(Components.Schemas.CommandRejection.self, from: Data(future.utf8))
        guard case .AutomationRejection(let replacement) = decoded else {
            Issue.record("Automation conflict decoded as another command")
            return
        }
        #expect(replacement.current_automations.roles.contains { $0.role == .unknown })
        #expect(replacement.current_automations.roles[0].guidance == status.roles[0].guidance)
        await server.setHealthFeatures(nil)
        #expect(try await client.getHealth().ok.body.json.features == nil)
    }

    @Test func aWorkflowRefusalDecodesAsItsOwnArm() throws {
        let rejection = Components.Schemas.WorkflowPolicyRejection(
            message: "the workflow policy changed",
            current_workflow_policy: WorkflowPolicyFixtures.defaultLayers().snapshot(
                projects: [WorkflowPolicyFixtures.projectID], asOfRevision: 9))
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .iso8601
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        let decoded = try decoder.decode(
            Components.Schemas.CommandRejection.self, from: encoder.encode(rejection))
        #expect(decoded == .WorkflowPolicyRejection(rejection))
    }

    @Test func reviewDiminishingFactsDecodeFromNullOrAbsent() throws {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .iso8601
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        var wire = try #require(
            JSONSerialization.jsonObject(
                with: encoder.encode(AttentionFixtures.reviewDiminishing(cause: .fixed_recurrence).item))
                as? [String: Any])
        let facts = try #require(wire["review_diminishing"] as? [String: Any])
        #expect(facts["cause"] as? String == "fixed_recurrence")

        for value in [NSNull() as Any?, nil] {
            wire["review_diminishing"] = value
            let decoded = try decoder.decode(
                Components.Schemas.AttentionItem.self,
                from: JSONSerialization.data(withJSONObject: wire))
            #expect(decoded.review_diminishing == nil)
        }
    }

    @Test func reviewEvidenceJSONPreservesInvalidUTF8() throws {
        let round = RunFixtures.reviewRound(.completed, availability: .available)
        var evidence = RunFixtures.reviewEvidence(runID: RunFixtures.activeRunID, round: round)
        let events: [UInt8] = [0x65, 0xff, 0x00, 0x0a]
        let result: [UInt8] = [0x72, 0xfe, 0xc0]
        evidence.events = .init(events)
        evidence.result = .init(result)
        evidence.collection_evidence = .init(value1: "sha256:" + String(repeating: "e", count: 64))
        let body = try JSONEncoder().encode(evidence)
        let decoded = try JSONDecoder().decode(Components.Schemas.ReviewEvidence.self, from: body)
        #expect(Array(try #require(decoded.events).data) == events)
        #expect(Array(try #require(decoded.result).data) == result)
        #expect(decoded.collection_evidence == evidence.collection_evidence)
    }
}
