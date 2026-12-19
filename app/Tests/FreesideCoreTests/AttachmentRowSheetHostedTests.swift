#if os(macOS)
    import AppKit
    import FreesideAPI
    import FreesideTestSupport
    import SwiftUI
    import Testing

    @testable import FreesideCore

    @Suite(.serialized, .needsWindowServerSession) @MainActor
    struct AttachmentRowSheetHostedTests: HostedWindowReading {
        enum Opening: CaseIterable { case accessibilityPress, mouseClick }

        @Test(arguments: Opening.allCases, Document.allCases)
        func everyOpenShowsThePreloadedContentsAndDone(opening: Opening, document: Document) async throws {
            let stage = await Stage(showing: document)
            defer { stage.window.close() }
            await stage.attachments.load(document.digest)
            for _ in 1...2 {
                try await open(stage, by: opening)
                try await expectSheet(of: document, on: stage)
                try await dismiss(stage)
            }
        }

        @Test func aDeferredOpenShowsTheContentsOnceTheyLoad() async throws {
            let stage = await Stage(showing: .text, deferred: true)
            defer { stage.window.close() }
            for document in Document.allCases {
                await show(document, on: stage)
                try await open(stage, by: .accessibilityPress)
                try await expectSheet(of: document, on: stage)
                try await dismiss(stage)
            }
        }

        @Test func aLateLoadDoesNotOpenTheAttachmentTheRowLeft() async throws {
            let stage = await Stage(showing: .text, deferred: true)
            defer { stage.window.close() }
            let reached = AsyncGate()
            let release = AsyncGate()
            await stage.server.setBeforeRespond {
                if $0 == "getAttachment" {
                    await reached.open()
                    await release.wait()
                }
            }
            try await open(stage, by: .accessibilityPress)
            await reached.wait()
            await show(.binary, on: stage)
            await release.open()
            #expect(await stage.attachments.nonImageBytes(for: Document.text.digest) == Document.text.bytes)
            try await Task.sleep(for: .milliseconds(300))
            #expect(stage.window.attachedSheet == nil)

            try await open(stage, by: .accessibilityPress)
            try await expectSheet(of: .binary, on: stage)
        }

        @Test func changingTheAttachmentClosesItsSheet() async throws {
            let stage = await Stage(showing: .text)
            defer { stage.window.close() }
            for document in Document.allCases { await stage.attachments.load(document.digest) }
            try await open(stage, by: .accessibilityPress)
            try await expectSheet(of: .text, on: stage)

            await show(.binary, on: stage)
            await settle { stage.window.attachedSheet == nil }
            #expect(stage.window.attachedSheet == nil)

            try await open(stage, by: .accessibilityPress)
            try await expectSheet(of: .binary, on: stage)
        }

        private func show(_ document: Document, on stage: Stage) async {
            stage.selection.document = document
            await settle { labels(in: stage.window).contains("Digest \(document.digest)") }
        }

        private func open(_ stage: Stage, by opening: Opening) async throws {
            let label = "Open attachment"
            switch opening {
            case .accessibilityPress:
                try await press(label, in: stage.window)
            case .mouseClick:
                await settle { button(label, in: stage.window) != nil }
                let button = try #require(button(label, in: stage.window))
                try click(button, in: stage.window)
            }
        }

        private func click(_ button: NSObject, in window: NSWindow) throws {
            let frame = try #require((button.value(forKey: "accessibilityFrame") as? NSValue)?.rectValue)
            let point = window.convertPoint(fromScreen: CGPoint(x: frame.midX, y: frame.midY))
            for type in [NSEvent.EventType.leftMouseDown, .leftMouseUp] {
                let event = try #require(
                    NSEvent.mouseEvent(
                        with: type, location: point, modifierFlags: [],
                        timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber,
                        context: nil, eventNumber: 0, clickCount: 1, pressure: type == .leftMouseDown ? 1 : 0))
                window.sendEvent(event)
            }
        }

        private func expectSheet(
            of document: Document, on stage: Stage, sourceLocation: SourceLocation = #_sourceLocation
        ) async throws {
            await settle { stage.window.attachedSheet != nil }
            let sheet = try #require(stage.window.attachedSheet, "no sheet opened", sourceLocation: sourceLocation)
            let expected = [stage.label, document.context, document.content, "Done"]
            await settle {
                let shown = labels(in: sheet)
                return expected.allSatisfy { label in shown.contains { $0.hasPrefix(label) } }
            }
            let shown = labels(in: sheet)
            for label in expected {
                #expect(
                    shown.contains { $0.hasPrefix(label) }, "\(label) isn't in the \(sheet.frame.size) sheet: \(shown)",
                    sourceLocation: sourceLocation)
            }
            for other in Document.allCases where other != document {
                #expect(!shown.contains { $0.hasPrefix(other.content) }, sourceLocation: sourceLocation)
            }
        }

        private func dismiss(_ stage: Stage) async throws {
            let sheet = try #require(stage.window.attachedSheet)
            try await press("Done", in: sheet)
            await settle { stage.window.attachedSheet == nil }
            #expect(stage.window.attachedSheet == nil)
        }

        enum Document: CaseIterable {
            case text, binary

            var digest: String { "sha256:hosted-\(self)" }

            var bytes: Data {
                switch self {
                case .text: Data("verify: 3 checks passed".utf8)
                case .binary: Data([0xFF, 0xFE, 0x82, 0x00, 0x01])
                }
            }

            var context: String {
                let size = ByteCountFormatter.string(fromByteCount: Int64(bytes.count), countStyle: .file)
                return "\(self == .text ? "Plain text" : "Attachment") · \(size)"
            }

            var content: String {
                self == .text ? "verify: 3 checks passed" : "Preview unavailable"
            }
        }

        @MainActor @Observable final class Selection {
            var document: Document

            init(_ document: Document) { self.document = document }
        }

        @MainActor private final class Stage {
            let label = "verify_log"
            let server: MockServer
            let attachments: AttachmentLoader
            let selection: Selection
            let window = NSWindow(
                contentRect: CGRect(x: 0, y: 0, width: 900, height: 700), styleMask: [.titled, .closable],
                backing: .buffered, defer: false)

            init(showing document: Document, deferred: Bool = false) async {
                _ = FreesideFont.registration
                server = MockServer(
                    attachments: Dictionary(uniqueKeysWithValues: Document.allCases.map { ($0.digest, $0.bytes) }))
                attachments = AttachmentLoader(client: APIClientFactory.mock(server: server))
                selection = Selection(document)
                window.isReleasedWhenClosed = false
                window.contentView = NSHostingView(
                    rootView: Presenter(
                        label: label, selection: selection, attachments: attachments, isDeferred: deferred))
                window.makeKeyAndOrderFront(nil)
            }
        }

        private struct Presenter: View {
            let label: String
            let selection: Selection
            let attachments: AttachmentLoader
            let isDeferred: Bool

            var body: some View {
                let document = selection.document
                DecisionDetailView.AttachmentRow(
                    label: label, digest: document.digest,
                    reference: isDeferred
                        ? AttachmentReference(
                            mediaType: document == .text ? "text/plain" : "application/octet-stream",
                            sizeBytes: document.bytes.count, availability: .available)
                        : nil,
                    attachments: attachments, loadsAttachments: true
                )
                .padding()
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .background(Color.ground)
            }
        }
    }
#endif
