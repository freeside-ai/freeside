#if os(macOS)
    import AppKit
    import SwiftUI
    import Testing

    @testable import FreesideCore

    @Suite(.serialized, .needsWindowServerSession) @MainActor struct TranscriptSheetFocusTests {
        @Test func aRunningTranscriptOpensWithTheComposerUnfocused() async throws {
            _ = FreesideFont.registration
            let window = NSWindow(
                contentRect: CGRect(x: 0, y: 0, width: 900, height: 900), styleMask: [.titled],
                backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            defer { window.close() }
            window.contentView = NSHostingView(rootView: Presenter())
            window.makeKeyAndOrderFront(nil)
            await settle { window.attachedSheet != nil }
            let sheet = try #require(window.attachedSheet)
            try? await Task.sleep(for: .milliseconds(300))

            #expect(!(sheet.firstResponder is NSTextView))
        }

        @Test func scrollingKeysMoveByALineOrAPageWithinTheTranscript() {
            let geometry = TranscriptKeyScroll.Geometry(offset: 900, viewport: 400, content: 1_400)
            func target(_ key: KeyEquivalent, shift: Bool = false) -> CGFloat? {
                TranscriptKeyScroll.target(for: key, shift: shift, in: geometry)
            }
            #expect(target(.space) == 1_000)
            #expect(target(.space, shift: true) == 540)
            #expect(target(.pageUp) == 540)
            #expect(target(.downArrow) == 940)
            #expect(target(.home) == 0)
            #expect(target(.end) == 1_000)
            #expect(target(.return) == nil)
        }

        private func settle(until condition: () -> Bool) async {
            for _ in 0..<100 where !condition() { try? await Task.sleep(for: .milliseconds(30)) }
        }

        private struct Presenter: View {
            var body: some View {
                Color.clear
                    .frame(width: 900, height: 900)
                    .sheet(isPresented: .constant(true)) {
                        AgentTranscriptSheet(
                            digest: AgentTranscriptScreenshots.digest, bytes: [], mediaType: "application/jsonl",
                            title: "Implementation · Attempt 1", outcome: .running,
                            running: AgentTranscriptSheet.Running(
                                presentation: AgentTranscriptPresentation(
                                    bytes: Array(AgentTranscriptScreenshots.transcript(.running).utf8),
                                    streamEnded: false)),
                            composer: WriterMessageComposer(
                                draft: .constant(""), canSend: false, showsRetry: false, canRetry: false,
                                sending: false, notice: nil, send: {}, retry: {}))
                    }
            }
        }
    }
#endif
