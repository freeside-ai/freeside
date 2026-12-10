#if os(macOS)
    import AppKit
    import SwiftUI
    import Testing

    @testable import FreesideCore

    @Suite(.serialized, .needsWindowServerSession) @MainActor struct TranscriptSheetFocusTests {
        @Test func aRunningTranscriptOpensWithTheComposerUnfocusedAndLeavesItFocusedOnceChosen() async throws {
            _ = FreesideFont.registration
            let window = NSWindow(
                contentRect: CGRect(x: 0, y: 0, width: 900, height: 900), styleMask: [.titled],
                backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            defer { window.close() }
            let feed = Feed()
            window.contentView = NSHostingView(rootView: Presenter(feed: feed))
            window.makeKeyAndOrderFront(nil)
            await settle { window.attachedSheet != nil }
            let sheet = try #require(window.attachedSheet)
            try? await Task.sleep(for: .milliseconds(300))

            #expect(!(sheet.firstResponder is NSTextView))

            let commandL = try #require(
                NSEvent.keyEvent(
                    with: .keyDown, location: .zero, modifierFlags: .command, timestamp: 0,
                    windowNumber: sheet.windowNumber, context: nil, characters: "l",
                    charactersIgnoringModifiers: "l", isARepeat: false, keyCode: 37))
            #expect(sheet.performKeyEquivalent(with: commandL))
            await settle { sheet.firstResponder is NSTextView }
            #expect(sheet.firstResponder is NSTextView)

            feed.running.presentation = AgentTranscriptPresentation(
                bytes: Array(AgentTranscriptScreenshots.transcript(.running).utf8), streamEnded: false)
            try? await Task.sleep(for: .milliseconds(300))
            #expect(sheet.firstResponder is NSTextView)
        }

        @Test func aRunningTranscriptOpensAtItsLatestOutputAndFollowsOnlyWhileTheOperatorIsThere() async throws {
            _ = FreesideFont.registration
            let window = NSWindow(
                contentRect: CGRect(x: 0, y: 0, width: 900, height: 500), styleMask: [.titled],
                backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            defer { window.close() }
            let feed = Feed()
            window.contentView = NSHostingView(rootView: Presenter(feed: feed))
            window.makeKeyAndOrderFront(nil)
            await settle { window.attachedSheet != nil }
            let sheet = try #require(window.attachedSheet)

            var lines = AgentTranscriptScreenshots.transcript(.running)
            func deliver(_ more: Int) {
                for index in 0..<more {
                    lines += Self.say("Appended output \(index) while the turn runs.") + "\n"
                }
                feed.running.presentation = AgentTranscriptPresentation(bytes: Array(lines.utf8), streamEnded: false)
            }

            deliver(40)
            await settle { transcriptScroll(in: sheet).map(isOverflowing) == true }
            let scroll = try #require(transcriptScroll(in: sheet))
            try #require(isOverflowing(scroll))
            await settle { distanceFromBottom(scroll) <= 2 }
            #expect(distanceFromBottom(scroll) <= 2)

            let shorter = documentHeight(scroll)
            deliver(3)
            await settle { documentHeight(scroll) > shorter && distanceFromBottom(scroll) <= 2 }
            #expect(documentHeight(scroll) > shorter)
            #expect(distanceFromBottom(scroll) <= 2)

            for _ in 0..<12 {
                let origin = scroll.contentView.bounds.origin
                scroll.contentView.scroll(to: NSPoint(x: origin.x, y: origin.y - 15))
                scroll.reflectScrolledClipView(scroll.contentView)
                try? await Task.sleep(for: .milliseconds(30))
            }
            try? await Task.sleep(for: .milliseconds(300))
            let reading = scroll.contentView.bounds.origin
            try #require(distanceFromBottom(scroll) > 100)
            let before = documentHeight(scroll)
            deliver(3)
            await settle { documentHeight(scroll) > before }
            try? await Task.sleep(for: .milliseconds(300))
            #expect(documentHeight(scroll) > before)
            #expect(scroll.contentView.bounds.origin == reading)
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

        private func transcriptScroll(in sheet: NSWindow) -> NSScrollView? {
            func scrollViews(in view: NSView) -> [NSScrollView] {
                ((view as? NSScrollView).map { [$0] } ?? []) + view.subviews.flatMap(scrollViews)
            }
            return sheet.contentView.flatMap { scrollViews(in: $0) }?
                .first { !($0.documentView is NSTextView) }
        }

        private func isOverflowing(_ scroll: NSScrollView) -> Bool {
            documentHeight(scroll) > scroll.contentView.bounds.height + 100
        }

        private func documentHeight(_ scroll: NSScrollView) -> CGFloat {
            scroll.documentView?.frame.height ?? 0
        }

        private func distanceFromBottom(_ scroll: NSScrollView) -> CGFloat {
            guard let document = scroll.documentView else { return .infinity }
            let visible = scroll.contentView.bounds
            return document.isFlipped ? document.frame.maxY - visible.maxY : visible.minY - document.frame.minY
        }

        private static func say(_ text: String) -> String {
            let record: [String: Any] = [
                "type": "assistant", "parent_tool_use_id": NSNull(),
                "message": ["role": "assistant", "content": [["type": "text", "text": text]]],
            ]
            let data = (try? JSONSerialization.data(withJSONObject: record, options: [.sortedKeys])) ?? Data()
            return String(decoding: data, as: UTF8.self)
        }

        @Observable final class Feed {
            var running = AgentTranscriptSheet.Running()
        }

        private struct Presenter: View {
            let feed: Feed

            var body: some View {
                Color.clear
                    .frame(width: 900, height: 900)
                    .sheet(isPresented: .constant(true)) {
                        AgentTranscriptSheet(
                            digest: AgentTranscriptScreenshots.digest, bytes: [], mediaType: "application/jsonl",
                            title: "Implementation · Attempt 1", outcome: .running,
                            running: feed.running,
                            composer: WriterMessageComposer(
                                draft: .constant(""), canSend: false, showsRetry: false, canRetry: false,
                                sending: false, notice: nil, send: {}, retry: {}))
                    }
            }
        }
    }
#endif
