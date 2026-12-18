#if os(macOS)
    import AppKit
    import SwiftUI
    import Testing

    @testable import FreesideCore
    @testable import FreesideModel

    @Suite(.serialized, .needsWindowServerSession) @MainActor struct TranscriptShortHeightTests: HostedWindowReading {
        struct Space: CustomTestStringConvertible {
            let name: String
            let width: CGFloat
            let height: CGFloat
            let size: DynamicTypeSize
            var testDescription: String { name }
        }

        enum Message: CaseIterable {
            case short, long, overLimit, retry, refusedRetry

            var text: String {
                switch self {
                case .short, .retry, .refusedRetry: "Check the fixture.\nThen run the tests."
                case .long:
                    Array(repeating: "Check the fixture before you run the tests.", count: 12).joined(separator: " ")
                case .overLimit: String(repeating: "Check the fixture again. ", count: 340)
                }
            }

            var notice: String? {
                switch self {
                case .retry: "The daemon didn’t answer. Retry sends the same message again."
                case .refusedRetry:
                    "The daemon no longer knows this run’s writer. The first send may still have arrived."
                case .short, .long, .overLimit: nil
                }
            }

            var showsRetry: Bool { self == .retry || self == .refusedRetry }
        }

        nonisolated static let spaces = [
            Space(name: "phone over its keyboard at ax1", width: 375, height: 387, size: .accessibility1),
            Space(name: "phone over its keyboard at ax5", width: 375, height: 387, size: .accessibility5),
            Space(name: "phone at ax5", width: 375, height: 647, size: .accessibility5),
            Space(name: "narrow phone at ax5", width: 320, height: 290, size: .accessibility5),
            Space(name: "phone over its keyboard", width: 375, height: 387, size: .large),
        ]

        @Test(arguments: spaces, Message.allCases)
        func everyControlAndTheAttributionStayInsideTheSheet(_ space: Space, _ message: Message) throws {
            let shown = host(space, message)
            defer { shown.window.close() }
            let action = message.showsRetry ? WriterMessageComposer.retryLabel : WriterMessageComposer.sendLabel
            for label in [AgentTranscriptSheet.closeLabel, "Raw", action, "Agent Transcript (unverified)"] {
                let frame = try #require(frame(of: label, in: shown.window), "\(label) in \(labels(in: shown.window))")
                #expect(shown.bounds.insetBy(dx: -0.5, dy: -0.5).contains(frame), "\(label) \(frame)")
            }
            let editor = try #require(textView(in: shown.window))
            let field = editor.convert(editor.visibleRect, to: nil)
            #expect(shown.bounds.insetBy(dx: -0.5, dy: -0.5).contains(field), "field \(field)")
            let line = FreesideFont.$screenshotDynamicTypeSize.withValue(space.size) {
                screenshotMetricBase(17, relativeTo: .body)
            }
            #expect(field.height >= line, "field \(field)")
        }

        @Test func anOrdinaryPhoneKeepsTheTitleAndTheWholeMessageOverItsKeyboard() throws {
            let space = try #require(Self.spaces.last)
            let shown = host(space, .retry)
            defer { shown.window.close() }
            let title = try #require(frame(of: "Implementation · Round 2", in: shown.window))
            let close = try #require(frame(of: AgentTranscriptSheet.closeLabel, in: shown.window))
            #expect(abs(title.midY - close.midY) < 12)
            let editor = try #require(textView(in: shown.window))
            #expect(editor.visibleRect.height >= editor.frame.height - 1)
        }

        private func host(_ space: Space, _ message: Message) -> (window: NSWindow, bounds: CGRect) {
            _ = FreesideFont.registration
            let bounds = CGRect(x: 0, y: 0, width: space.width, height: space.height)
            let window = NSWindow(contentRect: bounds, styleMask: [.borderless], backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            FreesideFont.$screenshotDynamicTypeSize.withValue(space.size) {
                let host = NSHostingView(
                    rootView: AgentTranscriptSheet(
                        digest: "", bytes: [], mediaType: "application/jsonl", title: "Implementation · Round 2",
                        outcome: .running,
                        running: .init(
                            presentation: AgentTranscriptPresentation(
                                bytes: Array(#"{"type":"system","subtype":"init","session_id":"s"}"#.utf8),
                                streamEnded: false)),
                        composer: WriterMessageComposer(
                            draft: .constant(message.text), canSend: message != .overLimit,
                            showsRetry: message.showsRetry, canRetry: true, sending: false, notice: message.notice,
                            send: {}, retry: {}),
                        close: {}
                    )
                    .environment(\.horizontalSizeClass, .compact)
                    .environment(\.dynamicTypeSize, space.size))
                host.sizingOptions = []
                window.contentView = host
                window.setContentSize(bounds.size)
                window.orderFront(nil)
                for _ in 0..<12 {
                    host.needsLayout = true
                    host.layoutSubtreeIfNeeded()
                }
            }
            return (window, bounds)
        }

        private func frame(of label: String, in window: NSWindow) -> CGRect? {
            let element = elements(in: window).first { labels(of: $0).contains(label) }
            guard let element, let origin = value(.position, of: element) as? NSValue,
                let size = value(.size, of: element) as? NSValue
            else { return nil }
            return window.convertFromScreen(CGRect(origin: origin.pointValue, size: size.sizeValue))
        }
    }
#endif
