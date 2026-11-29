#if os(macOS)
    import AppKit
    import FreesideAPI
    import FreesideModel
    import SwiftUI
    import Testing

    @testable import FreesideCore

    /// The confirmation sheet over a real window (#2168): it binds the item
    /// version the operator read, so a rewritten item takes it down.
    @Suite(.serialized, .needsWindowServerSession) @MainActor struct ConsequenceSheetHostedTests {
        @Test func aRewrittenNoticeClosesTheSheet() async throws {
            _ = FreesideFont.registration
            let server = await MockServer.severalHosts()
            let notice = try #require(
                await server.snapshot(itemID: ExecutionHostFixtures.unreachableNotice().item.id))
            let store = InboxStore(client: APIClientFactory.mock(server: server))
            store.replaceAll(with: [notice])
            let model = DecisionModel(store: store, itemID: notice.item.id)
            await model.validate()

            let window = NSWindow(
                contentRect: CGRect(x: 0, y: 0, width: 900, height: 1_200), styleMask: [.titled],
                backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            defer { window.close() }
            let host = NSHostingView(
                rootView: DecisionDetailView(
                    store: store, itemID: notice.item.id, loadsAttachments: false,
                    showsValidationProgress: false, now: AttentionFixtures.createdInstant, model: model))
            window.contentView = host
            window.orderBack(nil)
            setAssistiveClientAttributes(true)
            defer { setAssistiveClientAttributes(false) }
            await settle { element(labeled: "Declare Host Lost", in: host) != nil }

            let button = try #require(element(labeled: "Declare Host Lost", in: host))
            let press = NSSelectorFromString("accessibilityPerformPress")
            try #require(button.responds(to: press))
            typealias Press = @convention(c) (AnyObject, Selector) -> Bool
            #expect(unsafeBitCast(button.method(for: press), to: Press.self)(button, press))
            await settle { window.attachedSheet != nil }
            #expect(window.attachedSheet != nil)

            await server.advance(itemID: notice.item.id)
            let rewritten = try #require(await server.snapshot(itemID: notice.item.id))
            #expect(rewritten.item.item_version > notice.item.item_version)
            #expect(store.apply(rewritten))
            await settle { window.attachedSheet == nil }
            #expect(window.attachedSheet == nil)
        }

        /// Runs the window until `condition` holds, for a few seconds at most.
        private func settle(until condition: () -> Bool) async {
            for _ in 0..<100 where !condition() { try? await Task.sleep(for: .milliseconds(30)) }
        }

        private func element(labeled label: String, in root: NSView) -> NSObject? {
            var seen = Set<ObjectIdentifier>()
            func find(_ object: AnyObject) -> NSObject? {
                guard seen.insert(ObjectIdentifier(object)).inserted, seen.count < 5_000,
                    let element = object as? NSObject
                else { return nil }
                // SwiftUI's elements answer through the client entry point in
                // a test host (CardActionPlacementTests).
                let read = NSSelectorFromString("_accessibilityValueForAttribute:clientError:")
                guard element.responds(to: read), let implementation = element.method(for: read) else { return nil }
                typealias ClientRead =
                    @convention(c) (AnyObject, Selector, NSString, UnsafeMutablePointer<Int32>?) -> Unmanaged<
                        AnyObject
                    >?
                let clientRead = unsafeBitCast(implementation, to: ClientRead.self)
                func value(_ attribute: NSAccessibility.Attribute) -> Any? {
                    var clientError: Int32 = 0
                    return clientRead(element, read, attribute.rawValue as NSString, &clientError)?
                        .takeUnretainedValue()
                }
                let labels = [value(.description), value(.title), value(.value)].compactMap { $0 as? String }
                if value(.role) as? String == NSAccessibility.Role.button.rawValue, labels.contains(label) {
                    return element
                }
                for child in value(.children) as? [AnyObject] ?? [] {
                    if let found = find(child) { return found }
                }
                return nil
            }
            return find(root)
        }

        private func setAssistiveClientAttributes(_ on: Bool) {
            for name in ["AXEnhancedUserInterface", "AXManualAccessibility"] {
                NSApplication.shared.accessibilitySetValue(
                    on, forAttribute: NSAccessibility.Attribute(rawValue: name))
            }
        }
    }
#endif
