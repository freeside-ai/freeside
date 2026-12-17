#if os(macOS)
    import AppKit
    import FreesideAPI
    import FreesideModel
    import SwiftUI
    import Testing

    @testable import FreesideCore

    @Suite(.serialized, .needsWindowServerSession) @MainActor struct QuestionFormHostedTests {
        private static let editFirst = "Edit answer to question 1"
        private static let copyPicked = "Picked answer: Copy to a new table, then switch readers"
        private static let rewritePicked = "Picked answer: Rewrite rows in place"

        @Test func arrowKeysWorkInAReopenedAnswerAndTheWholeGroupIsSentOnce() async throws {
            let form = try await HostedForm(height: 1_400)
            defer { form.close() }
            try await form.press("Option 2, Copy to a new table")
            try await form.expect(Self.copyPicked)
            #expect(!form.shows("Option 1, Rewrite rows in place"))
            try await form.press(Self.editFirst)
            try await form.expect("Option 2, Copy to a new table", selected: true)

            await form.settle { form.hasKeyboardFocus }
            try form.pressDownArrow()
            try await form.expect("Option 1, Rewrite rows in place", selected: true)
            #expect(!form.shows(Self.rewritePicked))

            try await form.press("Option 1, Rewrite rows in place")
            try await form.expect(Self.rewritePicked)
            try form.pressDownArrow()
            try await form.expect("Option 2, Translate for one release", selected: true)
            #expect(form.shows(Self.rewritePicked))

            #expect(form.model.appliedRecord == nil)
            try await form.press("Answer and Retry")
            try await form.press("Answer and Retry with 2 Answers", inSheet: true)
            await form.settle { form.model.appliedRecord != nil }
            let sent = form.model.appliedRecord?.question_answers
            #expect(
                sent == [
                    .init(decision_index: 0, option_label: "Rewrite rows in place"),
                    .init(decision_index: 1, option_label: "Translate for one release"),
                ])
        }

        @Test func aCanceledNoteStaysWithTheWholeFormWhileAnAnswerIsChanged() async throws {
            let form = try await HostedForm(height: 1_400)
            defer { form.close() }
            try await form.press("Option 2, Copy to a new table")
            try await form.expect(Self.copyPicked)
            try await form.press("Option 2, Translate for one release")
            try await form.expect("Option 2, Translate for one release", selected: true)

            try await form.press("Answer and Retry")
            await form.settle { form.noteField != nil }
            let field = try #require(form.noteField)
            field.insertText("Keep the old table.", replacementRange: NSRange(location: 0, length: 0))
            try await form.press("Cancel", inSheet: true)
            try await form.expect("Note: Keep the old table.")
            try await form.expect("One note goes with both answers.")

            try await form.press(Self.editFirst)
            try await form.press("Option 1, Rewrite rows in place")
            try await form.expect("Option 1, Rewrite rows in place", selected: true)
            await form.settle { form.window.attachedSheet == nil }
            try await form.press("Answer and Retry")
            await form.settle { form.noteField != nil }
            let kept = form.noteField?.string
            #expect(kept == "Keep the old table.")
        }

        @Test func movingOnFromALongScrolledListKeepsTheNextQuestionOnScreen() async throws {
            let form = try await HostedForm(width: 390, height: 500)
            defer { form.close() }
            try await form.scroll(by: 450)
            try await form.press("Option 1, Rewrite rows in place")
            try await form.expect(Self.rewritePicked)
            await form.settle { form.isOnScreen("Question 2 of 2") }
            #expect(form.isOnScreen("Question 2 of 2"))
        }

        @Test func aDisputeSendsOneRoutePerFindingOnlyOnceBothArePicked() async throws {
            let dispute = AttentionFixtures.routedReviewDispute()
            let form = try await HostedForm(dispute, height: 1_400, ready: "Finding 2 of 2: P2, ")
            defer { form.close() }
            #expect(!form.isEnabled("Apply Finding Routes"))
            try await form.press("Option 1, Fix in This Pull Request", within: "Route for A retry can apply")
            try await form.expect("Option 1, Fix in This Pull Request", selected: true)
            #expect(!form.isEnabled("Apply 1 of 2 Routes"))
            try await form.press("Option 1, ", within: "Route for Document how operators")
            try await form.expect("Apply 2 Routes")
            #expect(form.model.appliedRecord == nil)

            try await form.press("Apply 2 Routes")
            await form.settle { form.model.appliedRecord != nil }
            let recorded = await form.server.snapshot(itemID: dispute.item.id)?.item.conclusion?.value1.decision?.value1
            #expect(
                recorded?.finding_routes == [
                    .init(finding_id: "finding-1", route: .remediate),
                    .init(finding_id: "finding-2", route: .decline),
                ])
            try await form.expect("Both findings have a decision.")
            #expect(!form.shows("More decision actions"))
        }

        @Test func anApprovedSpecificationKeepsItsRequestAndLosesItsActions() async throws {
            var approval = AttentionFixtures.fixture(type: .spec_approval)
            approval.item.conversation_id = nil
            let form = try await HostedForm(approval, height: 1_400, ready: "Read specification")
            defer { form.close() }
            await form.settle { form.model.actionSurface != nil && form.model.actionsEnabled }
            #expect(form.offersButton("Approve"))
            try await form.press("Approve", exact: true)
            await form.settle { form.model.appliedRecord != nil }
            #expect(form.model.appliedRecord?.action == .approve)
            try await form.expect("Specification version 1 approved.")
            try await form.expect("Original Request")
            #expect(!form.offersButton("Approve"))
            #expect(!form.shows("Request Changes"))
            #expect(!form.shows("More decision actions"))
        }
    }

    @MainActor private final class HostedForm {
        let window: NSWindow
        let model: DecisionModel
        let server: MockServer
        private let host: NSView

        init(
            _ snapshot: Components.Schemas.AttentionItemSnapshot = AttentionFixtures.longQuestion(),
            width: CGFloat = 900, height: CGFloat, ready: String = "Option 2, Copy to a new table"
        ) async throws {
            _ = FreesideFont.registration
            server = MockServer(items: [snapshot])
            let store = InboxStore(client: APIClientFactory.mock(server: server))
            store.replaceAll(with: [snapshot])
            model = DecisionModel(store: store, itemID: snapshot.item.id)
            await model.validate()
            window = NSWindow(
                contentRect: CGRect(x: 0, y: 0, width: width, height: height), styleMask: [.titled],
                backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            host = NSHostingView(
                rootView: DecisionDetailView(
                    store: store, itemID: snapshot.item.id, loadsAttachments: false,
                    showsValidationProgress: false, now: AttentionFixtures.createdInstant,
                    servesQuestionOptionAnswers: true, model: model
                )
                .frame(width: width, height: height))
            window.contentView = host
            window.makeKeyAndOrderFront(nil)
            Self.setAssistiveClient(true)
            await settle { self.shows(ready) }
        }

        func close() {
            Self.setAssistiveClient(false)
            if let sheet = window.attachedSheet { window.endSheet(sheet) }
            window.close()
        }

        func settle(until condition: () -> Bool) async {
            for _ in 0..<100 {
                if condition() { return }
                try? await Task.sleep(for: .milliseconds(30))
            }
        }

        func shows(_ label: String) -> Bool { Self.find(label, in: host) != nil }

        func isEnabled(_ label: String) -> Bool {
            Self.find(label, in: host).map { Self.value(.enabled, of: $0) as? Bool == true } ?? false
        }

        func offersButton(_ label: String) -> Bool {
            Self.find(label, in: host, exact: true, role: .button) != nil
        }

        func expect(_ label: String, selected: Bool = false) async throws {
            func holds() -> Bool {
                guard let element = Self.find(label, in: host) else { return false }
                return !selected || Self.value(.selected, of: element) as? Bool == true
            }
            await settle(until: holds)
            try #require(holds(), "\(label)\(selected ? " is not selected" : " is not shown")")
        }

        func frame(_ label: String) -> CGRect? {
            guard let element = Self.find(label, in: host),
                element.responds(to: NSSelectorFromString("accessibilityFrame"))
            else { return nil }
            return (element.value(forKey: "accessibilityFrame") as? NSValue)?.rectValue
        }

        func isOnScreen(_ label: String) -> Bool {
            frame(label).map { window.frame.contains($0) } == true
        }

        func scroll(by distance: CGFloat) async throws {
            func find(_ view: NSView) -> NSScrollView? {
                (view as? NSScrollView) ?? view.subviews.lazy.compactMap(find).first
            }
            host.layoutSubtreeIfNeeded()
            await settle { find(host) != nil }
            let scroll = try #require(find(host))
            scroll.contentView.scroll(to: NSPoint(x: 0, y: scroll.contentView.bounds.minY + distance))
            scroll.reflectScrolledClipView(scroll.contentView)
        }

        var hasKeyboardFocus: Bool { window.firstResponder !== window }

        var noteField: NSTextView? {
            func find(_ view: NSView) -> NSTextView? {
                (view as? NSTextView) ?? view.subviews.lazy.compactMap(find).first
            }
            return window.attachedSheet?.contentView.flatMap(find)
        }

        func press(
            _ label: String, within container: String? = nil, exact: Bool = false, inSheet: Bool = false
        ) async throws {
            let action = NSSelectorFromString("accessibilityPerformPress")
            typealias Press = @convention(c) (AnyObject, Selector) -> Bool
            var pressed = false
            await settle {
                guard let root = inSheet ? window.attachedSheet?.contentView : host,
                    let scope = container.map({ Self.find($0, in: root) }) ?? root,
                    let element = Self.find(label, in: scope, exact: exact), element.responds(to: action)
                else { return false }
                pressed = unsafeBitCast(element.method(for: action), to: Press.self)(element, action)
                return pressed
            }
            try #require(pressed, "\(label) could not be pressed")
        }

        func pressDownArrow() throws {
            let character = String(UnicodeScalar(NSDownArrowFunctionKey)!)
            let event = try #require(
                NSEvent.keyEvent(
                    with: .keyDown, location: .zero, modifierFlags: [.function, .numericPad], timestamp: 0,
                    windowNumber: window.windowNumber, context: nil, characters: character,
                    charactersIgnoringModifiers: character, isARepeat: false, keyCode: 125))
            window.sendEvent(event)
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

        private static func find(
            _ label: String, in root: NSObject, exact: Bool = false, role: NSAccessibility.Role? = nil
        ) -> NSObject? {
            var seen = Set<ObjectIdentifier>()
            func visit(_ object: AnyObject) -> NSObject? {
                guard seen.insert(ObjectIdentifier(object)).inserted, seen.count < 5_000,
                    let element = object as? NSObject
                else { return nil }
                let labels = [NSAccessibility.Attribute.description, .title, .value]
                    .compactMap { value($0, of: element) as? String }
                if role == nil || value(.role, of: element) as? String == role?.rawValue,
                    labels.contains(where: { exact ? $0 == label : $0.hasPrefix(label) })
                {
                    return element
                }
                for child in value(.children, of: element) as? [AnyObject] ?? [] {
                    if let found = visit(child) { return found }
                }
                return nil
            }
            return visit(root)
        }

        private static func setAssistiveClient(_ on: Bool) {
            for name in ["AXEnhancedUserInterface", "AXManualAccessibility"] {
                NSApplication.shared.accessibilitySetValue(
                    on, forAttribute: NSAccessibility.Attribute(rawValue: name))
            }
        }
    }
#endif
