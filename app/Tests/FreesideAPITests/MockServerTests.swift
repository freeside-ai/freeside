import Foundation
import FreesideAPI
import Testing

@Suite struct MockServerTests {
    @Test func listReturnsTheSeededInbox() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let snapshots = try await client.listAttentionItems().ok.body.json
        let expected = AttentionFixtures.defaultInboxItemIDs().sorted()
        #expect(snapshots.map(\.item.id) == expected)
    }

    @Test func getReturnsCanonicalStateAndUnknownIsNotFound() async throws {
        let client = APIClientFactory.mock(server: MockServer())
        let snapshot =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        #expect(snapshot.item._type == .spec_approval)
        let missing = try await client.getAttentionItem(path: .init(item_id: "item-unknown"))
        _ = try missing.notFound
    }

    @Test func attachmentsServeSeededBytesAndUnknownDigestIsNotFound() async throws {
        let client = APIClientFactory.mock(server: MockServer())

        let image =
            try await client
            .getAttachment(path: .init(digest: "sha256:img-spec_approval")).ok.body.binary
        let imageBytes = try await Data(collecting: image, upTo: 1 << 20)
        #expect(imageBytes == AttentionFixtures.fixtureImagePNG)
        #expect(imageBytes.starts(with: [0x89, 0x50, 0x4E, 0x47]))

        let log =
            try await client
            .getAttachment(path: .init(digest: "sha256:log-spec_approval")).ok.body.binary
        let logBytes = try await Data(collecting: log, upTo: 1 << 20)
        #expect(String(data: logBytes, encoding: .utf8)?.contains("verify log") == true)

        let missing = try await client.getAttachment(path: .init(digest: "sha256:img-unseeded"))
        _ = try missing.notFound
    }

    @Test func freshCommandAppliesAndRecordsTheDecision() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json

        let result =
            try await client
            .submitCommand(body: .json(Self.command(id: "cmd-1", against: before)))
            .ok.body.json
        guard case .decision(let record) = result.record else {
            Issue.record("expected a decision record")
            return
        }
        #expect(record.action == .approve)
        #expect(record.item_id == "item-spec_approval")

        let after =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        #expect(after.item.status == .resolved)
        #expect(after.item.item_version == before.item.item_version + 1)
        #expect(after.entity_version == before.entity_version + 1)
        #expect(before.item.decided_at == nil)
        #expect(after.item.decided_at != nil)
        let conclusion = try #require(after.item.conclusion?.value1)
        #expect(conclusion.cause == .decision)
        #expect(conclusion.concluded_at == after.item.decided_at)
        #expect(conclusion.reason.isEmpty)
        #expect(conclusion.decision?.value1.command_id == "cmd-1")
        #expect(conclusion.decision?.value1.action == .approve)
        #expect(conclusion.decision?.value1.device_id == "device-mock")
        #expect(conclusion.decision?.value1.device_display_name == "Studio Mac")
    }

    @Test func staleCommandIsRejectedWithTheReplacementAndNoSideEffect() async throws {
        let server = MockServer()
        let client = APIClientFactory.mock(server: server)
        let before =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        await server.advance(itemID: "item-spec_approval")

        let output =
            try await client
            .submitCommand(body: .json(Self.command(id: "cmd-stale", against: before)))
        guard case .StaleVersionRejection(let rejection) = try output.conflict.body.json else {
            Issue.record("expected a stale version rejection")
            return
        }
        #expect(rejection.replacement_item.entity_version == before.entity_version + 1)
        #expect(rejection.replacement_item.item.item_version == before.item.item_version + 1)

        let current =
            try await client
            .getAttentionItem(path: .init(item_id: "item-spec_approval")).ok.body.json
        #expect(current.item.status == .open)
        #expect(current == rejection.replacement_item)
    }

    static func command(
        id: String,
        against snapshot: Components.Schemas.AttentionItemSnapshot
    ) -> Components.Schemas.ClientCommand {
        .init(
            command_id: id,
            device_id: "device-mock",
            expected_entity_version: snapshot.entity_version,
            expected_bindings: .init(additionalProperties: [:]),
            payload: .decision(
                .init(
                    kind: .decision,
                    item_id: snapshot.item.id,
                    action: snapshot.item.requested_decision[0],
                    item_version: snapshot.item.item_version,
                    pr_head_sha: snapshot.item.pr_head_sha,
                    artifact_digests: snapshot.item.artifact_digests
                ))
        )
    }
}
