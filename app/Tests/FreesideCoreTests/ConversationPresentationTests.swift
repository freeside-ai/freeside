import Foundation
import FreesideAPI
import SwiftUI
import Testing

@testable import FreesideCore

/// Bounded conversation messages (visual audit D04): a body is bounded
/// exactly when six lines would cut it, the bound never shortens the text,
/// and the expanded state belongs to one message id.
@MainActor
@Suite struct ConversationPresentationTests {
    private typealias Presentation = ConversationPresentation

    @Test func togglingChangesOnlyThePressedMessage() {
        let plain = AttentionFixtures.longPlainMessageID
        let code = AttentionFixtures.longCodeMessageID
        #expect(Presentation.toggling(plain, in: []) == [plain])
        #expect(Presentation.toggling(code, in: [plain]) == [plain, code])
        #expect(Presentation.toggling(plain, in: [plain, code]) == [code])
    }

    #if os(macOS)

        @Test func expansionStaysWithItsMessageWhenTheSnapshotIsReplaced() throws {
            let plain = AttentionFixtures.longPlainMessageID
            let state = ConversationProbeState(snapshot: AttentionFixtures.longConversation())
            let host = NSHostingView(rootView: ConversationProbe(state: state, expanded: [plain]))
            host.setFrameSize(NSSize(width: 560, height: 4_000))
            host.layoutSubtreeIfNeeded()
            let before = host.fittingSize.height
            #expect(abs(before - height(state.snapshot, expanded: [plain], width: 560)) < 1)

            // A reply lands and an earlier message is inserted ahead of the
            // expanded one, moving its position without changing its id.
            var replaced = state.snapshot
            replaced.entity_version += 1
            replaced.conversation.messages.insert(
                .init(
                    id: "msg-daemon-earlier", conversation_id: replaced.conversation.id, sequence: 0,
                    author: .daemon, body: "Conversation opened.", attachments: [],
                    created_at: AttentionFixtures.createdInstant),
                at: 0)
            replaced.conversation.messages.append(
                .init(
                    id: "msg-agent-later", conversation_id: replaced.conversation.id, sequence: 9,
                    author: .agent, body: lines(9),
                    attachments: [], created_at: AttentionFixtures.createdInstant.addingTimeInterval(900)))
            state.snapshot = replaced
            let expected = height(replaced, expanded: [plain], width: 560)
            #expect(expected != height(replaced, expanded: [], width: 560))
            #expect(expected != height(replaced, expanded: ["msg-agent-later"], width: 560))
            try #require(
                pumpUntil {
                    host.layoutSubtreeIfNeeded()
                    return abs(host.fittingSize.height - expected) < 1
                })
            #expect(host.fittingSize.height > before)
            withExtendedLifetime(host) {}
        }

        private func lines(_ count: Int) -> String {
            Array(repeating: "line", count: count).joined(separator: "\n")
        }

        private func thread(_ body: String) -> Components.Schemas.ConversationSnapshot {
            var snapshot = AttentionFixtures.longConversation()
            snapshot.conversation.messages = [
                .init(
                    id: "msg-probe", conversation_id: snapshot.conversation.id, sequence: 1, author: .agent,
                    body: body, attachments: [], created_at: AttentionFixtures.createdInstant)
            ]
            return snapshot
        }

        private func height(
            _ snapshot: Components.Schemas.ConversationSnapshot, expanded: Set<String>, width: CGFloat
        ) -> CGFloat {
            let host = NSHostingView(
                rootView: ConversationProbe(
                    state: ConversationProbeState(snapshot: snapshot), expanded: expanded, width: width))
            host.setFrameSize(NSSize(width: width, height: 4_000))
            host.layoutSubtreeIfNeeded()
            return host.fittingSize.height
        }

        private func pumpUntil(_ condition: () -> Bool) -> Bool {
            let deadline = Date().addingTimeInterval(2)
            while !condition(), Date() < deadline {
                RunLoop.main.run(until: Date().addingTimeInterval(0.01))
            }
            return condition()
        }
    #endif
}

#if os(macOS)
    @MainActor @Observable private final class ConversationProbeState {
        var snapshot: Components.Schemas.ConversationSnapshot

        init(snapshot: Components.Schemas.ConversationSnapshot) {
            self.snapshot = snapshot
        }
    }

    private struct ConversationProbe: View {
        let state: ConversationProbeState
        let expanded: Set<String>
        var width: CGFloat = 560
        @State private var attachments = AttachmentLoader(client: APIClientFactory.mock(server: MockServer()))

        var body: some View {
            ConversationView(
                snapshot: state.snapshot,
                attachments: attachments,
                loadsAttachments: false,
                now: AttentionFixtures.createdInstant.addingTimeInterval(3_600),
                initiallyExpandedMessageIDs: expanded
            )
            .environment(\.dynamicTypeSize, .large)
            .frame(width: width, alignment: .topLeading)
            .fixedSize(horizontal: false, vertical: true)
        }
    }
#endif
