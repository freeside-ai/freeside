#if os(macOS)
    import AppKit
    import FreesideAPI
    import SwiftUI
    import Testing

    @testable import FreesideCore

    @Suite(.serialized, .needsWindowServerSession) @MainActor struct ReaderDocumentSheetHostedTests {
        @Test(arguments: [(CGFloat(1_120), CGFloat(720)), (760, 720), (610, 570), (480, 440)])
        func theSheetOpensAtTheReaderWidthTheParentAllowsAndFollowsAResize(
            parent: CGFloat, expected: CGFloat
        ) async throws {
            let hosted = try await HostedReaderSheet(size: CGSize(width: parent, height: 640)) {
                TaskDocumentReaderSheet(
                    request: TaskDocumentRequest(digest: "sha256:abc", document: .prompt),
                    attachments: AttachmentLoader(client: APIClientFactory.mock(server: MockServer())),
                    content: .loaded(Data("Add a health endpoint.".utf8)))
            }
            defer { hosted.close() }
            #expect(hosted.sheet.frame.width == expected)

            hosted.window.setContentSize(NSSize(width: 600, height: 640))
            try await hosted.settle { $0 == 560 }
            #expect(hosted.sheet.frame.width == 560)
        }

        @Test func aHeaderTallerThanItsShareScrollsWhileThePreviewAndDoneStayInTheSheet() throws {
            let name =
                "app-store-verification-notes-release-candidate-2026-12-17-macos-and-iphone-shipping-final-approval-log.txt"
            Self.setAssistiveClient(true)
            defer { Self.setAssistiveClient(false) }
            _ = FreesideFont.registration
            let bounds = CGRect(x: 0, y: 0, width: 720, height: 420)
            let window = NSWindow(contentRect: bounds, styleMask: [.titled], backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            defer { window.close() }
            let host = FreesideFont.$screenshotDynamicTypeSize.withValue(.accessibility5) {
                let host = NSHostingView(
                    rootView: DecisionDetailView.NonImageAttachmentSheet(
                        label: name, preview: .init(bytes: Data("verify: 3 checks passed\nbuild: ok\n".utf8))
                    )
                    .frame(width: bounds.width, height: bounds.height))
                window.contentView = host
                host.layoutSubtreeIfNeeded()
                return host
            }
            window.orderBack(nil)
            let content = window.convertToScreen(host.frame)
            let title = try #require(AccessibleFrame.of(name, in: host), "the full name isn't in the sheet")
            let preview = try #require(AccessibleFrame.of("verify: 3 checks passed", in: host))
            let done = try #require(AccessibleFrame.of("Done", in: host))
            #expect(content.contains(done), "Done at \(done) is outside \(content)")
            #expect(
                preview.minY >= done.maxY && preview.maxY <= content.maxY,
                "the preview at \(preview) is under Done at \(done) or outside \(content)")
            #expect(content.intersects(title), "the name at \(title) is outside \(content)")
        }

        private static func setAssistiveClient(_ on: Bool) {
            for name in ["AXEnhancedUserInterface", "AXManualAccessibility"] {
                NSApplication.shared.accessibilitySetValue(
                    on, forAttribute: NSAccessibility.Attribute(rawValue: name))
            }
        }
    }

    @MainActor private final class HostedReaderSheet {
        let window: NSWindow
        let sheet: NSWindow

        init(size: CGSize, @ViewBuilder content: @escaping () -> some View) async throws {
            _ = FreesideFont.registration
            window = NSWindow(
                contentRect: CGRect(origin: .zero, size: size), styleMask: [.titled, .resizable],
                backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            window.contentView = NSHostingView(rootView: ReaderSheetPresenter(content: content))
            window.orderBack(nil)
            for _ in 0..<100 where window.attachedSheet == nil { try await Task.sleep(for: .milliseconds(30)) }
            sheet = try #require(window.attachedSheet)
            let preferred = ReaderSheetScale.width(
                ReaderSheetScale.writingWidth, presenterWidth: size.width)
            try await settle { $0 == preferred }
        }

        func settle(until isSettled: (CGFloat) -> Bool) async throws {
            for _ in 0..<60 where !isSettled(sheet.frame.width) { try await Task.sleep(for: .milliseconds(30)) }
            try await Task.sleep(for: .milliseconds(100))
        }

        func close() { window.close() }
    }

    private struct ReaderSheetPresenter<Sheet: View>: View {
        @State private var isPresented = false
        @ViewBuilder let content: () -> Sheet

        var body: some View {
            Color.ground
                .task {
                    try? await Task.sleep(for: .milliseconds(50))
                    isPresented = true
                }
                .sheet(isPresented: $isPresented, content: content)
                .measuresSheetPresenter()
        }
    }

    @MainActor private enum AccessibleFrame {
        static func of(_ label: String, in root: NSView) -> CGRect? {
            var seen = Set<ObjectIdentifier>()
            func visit(_ object: AnyObject) -> CGRect? {
                guard seen.insert(ObjectIdentifier(object)).inserted, seen.count < 5_000,
                    let element = object as? NSObject
                else { return nil }
                let labels = [NSAccessibility.Attribute.description, .title, .value]
                    .compactMap { value($0, of: element) as? String }
                if labels.contains(where: { $0.hasPrefix(label) }),
                    element.responds(to: NSSelectorFromString("accessibilityFrame"))
                {
                    return (element.value(forKey: "accessibilityFrame") as? NSValue)?.rectValue
                }
                for child in value(.children, of: element) as? [AnyObject] ?? [] {
                    if let found = visit(child) { return found }
                }
                return nil
            }
            return visit(root)
        }

        private static func value(_ attribute: NSAccessibility.Attribute, of element: NSObject) -> Any? {
            let read = NSSelectorFromString("_accessibilityValueForAttribute:clientError:")
            guard element.responds(to: read), let implementation = element.method(for: read) else { return nil }
            typealias ClientRead =
                @convention(c) (AnyObject, Selector, NSString, UnsafeMutablePointer<Int32>?) -> Unmanaged<AnyObject>?
            var clientError: Int32 = 0
            return unsafeBitCast(implementation, to: ClientRead.self)(
                element, read, attribute.rawValue as NSString, &clientError)?.takeUnretainedValue()
        }
    }
#endif
