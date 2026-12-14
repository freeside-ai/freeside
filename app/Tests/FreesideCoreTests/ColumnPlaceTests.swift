#if os(macOS)
    import AppKit
    import SwiftUI
    import Testing

    @testable import FreesideCore

    @Suite(.serialized, .needsWindowServerSession) @MainActor struct ColumnPlaceTests {
        @MainActor @Observable final class Column {
            var showsPage = true
        }

        struct ColumnView: View {
            let column: Column
            let memory: ColumnPlaceMemory

            var body: some View {
                NavigationSplitView {
                    Color.clear
                } detail: {
                    if column.showsPage {
                        ScrollView { Color.clear.frame(height: 2_000) }
                            .keepsColumnPlace(
                                on: ColumnPage(surface: .card(itemID: "item"), abandonedPages: 0), in: memory)
                    } else {
                        Color.clear
                    }
                }
                .toolbar { Button("Refresh") {} }
            }
        }

        @Test func aPageUnderTheToolbarReturnsToTheSamePlaceEveryTime() async throws {
            let column = Column()
            let host = NSHostingView(rootView: ColumnView(column: column, memory: ColumnPlaceMemory()))
            host.sceneBridgingOptions = [.all]
            let window = NSWindow(
                contentRect: CGRect(x: 0, y: 0, width: 900, height: 400),
                styleMask: [.titled, .resizable, .fullSizeContentView], backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            defer { window.close() }
            window.contentView = host
            window.orderBack(nil)

            let page = try #require(await settledPage(in: host) { $0.contentInsets.top > 0 })
            page.contentView.scroll(to: CGPoint(x: 0, y: 300))
            page.reflectScrolledClipView(page.contentView)
            try await Task.sleep(for: .milliseconds(200))

            for _ in 0..<2 {
                column.showsPage = false
                try await Task.sleep(for: .milliseconds(200))
                column.showsPage = true
                let returned = await settledPage(in: host) { $0.contentView.bounds.origin.y == 300 }
                #expect(returned != nil)
            }
        }

        private func settledPage(
            in host: NSView, _ settled: (NSScrollView) -> Bool
        ) async -> NSScrollView? {
            for _ in 0..<40 {
                try? await Task.sleep(for: .milliseconds(50))
                if let page = scrollViews(in: host).first(where: { ($0.documentView?.frame.height ?? 0) >= 2_000 }),
                    settled(page)
                {
                    try? await Task.sleep(for: .milliseconds(200))
                    if settled(page) { return page }
                }
            }
            return nil
        }

        private func scrollViews(in view: NSView) -> [NSScrollView] {
            ((view as? NSScrollView).map { [$0] } ?? []) + view.subviews.flatMap(scrollViews)
        }
    }
#endif
