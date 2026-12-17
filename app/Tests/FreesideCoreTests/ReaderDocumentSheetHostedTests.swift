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
            let preferred = ReaderDocumentScale.width(parentWidth: size.width)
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
        }
    }
#endif
