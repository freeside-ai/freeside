#if os(macOS)
    import AppKit
    import Foundation
    import SwiftUI
    import Testing

    @testable import FreesideCore

    @Suite(.serialized) @MainActor struct PairDeviceWindowHeightTests {
        private let now = Date(timeIntervalSince1970: 1_794_872_116)

        private func submitOnlyAfterFailedThisMac() -> PairDeviceView {
            let code = MintedPairingCode(
                code: "7KQ4M2XP", expiresAt: now.addingTimeInterval(9 * 60),
                apiURL: URL(string: "http://127.0.0.1:7331")!)
            return PairDeviceView(
                state: .minted(code, .forwarded(URL(string: "http://100.101.102.103:7331")!), .submitOnly),
                scope: .submitOnly, thisMac: .failed("Synthetic pairing failure."), selectScope: { _ in },
                newCode: {}, pairThisMac: {}, now: now)
        }

        private func height(of view: PairDeviceView, proposedHeight: CGFloat) -> CGFloat {
            _ = FreesideFont.registration
            return NSHostingController(rootView: view).sizeThatFits(in: CGSize(width: 420, height: proposedHeight))
                .height
        }

        @Test func tallContentShrinksOnlyToTheFloorAndShortContentKeepsItsNaturalHeight() {
            let tall = submitOnlyAfterFailedThisMac()
            #expect(height(of: tall, proposedHeight: .greatestFiniteMagnitude) > 720)
            #expect(height(of: tall, proposedHeight: 0) == PairDeviceView.minimumHeight)

            let short = PairDeviceView(
                state: .minting, scope: .fullOperator, thisMac: nil, selectScope: { _ in }, newCode: {},
                pairThisMac: {})
            let shortNatural = height(of: short, proposedHeight: .greatestFiniteMagnitude)
            #expect(shortNatural < PairDeviceView.minimumHeight)
            #expect(height(of: short, proposedHeight: 0) == shortNatural)
        }

        @Test func aShortWindowScrollsFromTheTitleToTheLastResult() async throws {
            let view = submitOnlyAfterFailedThisMac()
            let natural = height(of: view, proposedHeight: .greatestFiniteMagnitude)
            let host = NSHostingView(rootView: view)
            host.frame = CGRect(x: 0, y: 0, width: 420, height: 600)
            let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            window.contentView = host
            window.orderFront(nil)
            defer { window.close() }
            try await settle(host)

            let scrolls = verticalScrolls(in: host)
            #expect(scrolls.count == 1)
            let scroll = try #require(scrolls.first)
            let document = try #require(scroll.documentView)
            #expect(scroll.frame.height == 600)
            #expect(abs(document.frame.height - natural) <= 1)
            #expect(scroll.documentVisibleRect.minY <= document.frame.minY)

            scroll.contentView.scroll(to: NSPoint(x: 0, y: document.frame.maxY - scroll.contentSize.height))
            scroll.reflectScrolledClipView(scroll.contentView)
            try await settle(host)
            #expect(scroll.documentVisibleRect.maxY >= document.frame.maxY - 1)
        }

        private func verticalScrolls(in view: NSView) -> [NSScrollView] {
            ((view as? NSScrollView).map { $0.hasVerticalScroller ? [$0] : [] } ?? [])
                + view.subviews.flatMap { verticalScrolls(in: $0) }
        }

        private func settle(_ host: NSView) async throws {
            for _ in 0..<5 {
                host.layoutSubtreeIfNeeded()
                try await Task.sleep(for: .milliseconds(10))
            }
        }
    }
#endif
