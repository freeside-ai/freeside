#if os(macOS)
    import AppKit
    import FreesideAPI
    import FreesideModel
    import FreesideTestSupport
    import SwiftUI
    import Testing

    @testable import FreesideCore

    @Suite(.serialized, .needsWindowServerSession) @MainActor struct PoolLimitEditorHostedTests {
        @Test func anEditorWhosePoolDisappearsKeepsItsDraftAndAWayOut() async throws {
            _ = FreesideFont.registration
            let snapshot = try #require(UsageFixtures.defaultUsagePools().first)
            let pool = snapshot.pool
            let server = MockServer(usagePools: [snapshot])
            let sync = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
            await sync.refresh()
            let model = AccountUsageModel(coordinator: sync)

            let window = NSWindow(
                contentRect: CGRect(x: 0, y: 0, width: 700, height: 900), styleMask: [.titled],
                backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            defer { window.close() }
            let host = NSHostingView(
                rootView: PoolLimitsView(model: model, target: nil, rendersInteractiveControls: true)
                    .readerTreatment())
            window.contentView = host
            window.orderBack(nil)
            setAssistiveClientAttributes(true)
            defer { setAssistiveClientAttributes(false) }

            await settle { button(labeled: "Edit limits for \(pool.id)", in: host) != nil }
            try press(try #require(button(labeled: "Edit limits for \(pool.id)", in: host)))
            await settle { window.attachedSheet.flatMap(\.contentView).map(textFields)?.isEmpty == false }
            let sheet = try #require(window.attachedSheet?.contentView)
            let field = try #require(textFields(in: sheet).last)
            #expect(sheet.window?.makeFirstResponder(field) == true)
            field.currentEditor()?.insertText("7")

            await server.rotateEpoch()
            await server.setBeforeRespond { if $0 == "getSyncBootstrap" { throw InjectedFailure() } }
            await sync.heartbeat()
            #expect(model.pools.isEmpty)
            await settle { button(labeled: "Close", in: sheet) != nil }
            #expect(window.attachedSheet != nil)
            #expect(button(labeled: "Close", in: sheet) != nil)
            #expect(button(labeled: "Save Limits", in: sheet) == nil)

            await server.setBeforeRespond(nil)
            await sync.refresh()
            await settle { textFields(in: sheet).contains { $0.stringValue == "7" } }
            #expect(textFields(in: sheet).contains { $0.stringValue == "7" })
            #expect(model.pending == nil)

            await server.rotateEpoch()
            await server.setBeforeRespond { if $0 == "getSyncBootstrap" { throw InjectedFailure() } }
            await sync.heartbeat()
            await settle { button(labeled: "Close", in: sheet) != nil }
            try press(try #require(button(labeled: "Close", in: sheet)))
            await settle { window.attachedSheet == nil }
            #expect(window.attachedSheet == nil)
            #expect(model.pending == nil)
        }

        private func settle(until condition: () -> Bool) async {
            for _ in 0..<100 where !condition() { try? await Task.sleep(for: .milliseconds(30)) }
        }

        private func textFields(in view: NSView) -> [NSTextField] {
            view.subviews.flatMap { subview in
                (subview as? NSTextField).map { $0.isEditable ? [$0] : [] } ?? textFields(in: subview)
            }
        }

        private func press(_ button: NSObject) throws {
            let press = NSSelectorFromString("accessibilityPerformPress")
            try #require(button.responds(to: press))
            typealias Press = @convention(c) (AnyObject, Selector) -> Bool
            #expect(unsafeBitCast(button.method(for: press), to: Press.self)(button, press))
        }

        private func button(labeled label: String, in root: NSView) -> NSObject? {
            var seen = Set<ObjectIdentifier>()
            func find(_ object: AnyObject) -> NSObject? {
                guard seen.insert(ObjectIdentifier(object)).inserted, seen.count < 5_000,
                    let element = object as? NSObject
                else { return nil }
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
