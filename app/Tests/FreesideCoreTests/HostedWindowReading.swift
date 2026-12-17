#if os(macOS)
    import AppKit
    import Testing

    @testable import FreesideCore

    @MainActor protocol HostedWindowReading {}

    extension HostedWindowReading {
        func escape(_ window: NSWindow, sourceLocation: SourceLocation = #_sourceLocation) throws {
            window.makeKey()
            for type in [NSEvent.EventType.keyDown, .keyUp] {
                let event = try #require(
                    NSEvent.keyEvent(
                        with: type, location: .zero, modifierFlags: [],
                        timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber,
                        context: nil, characters: "\u{1B}", charactersIgnoringModifiers: "\u{1B}", isARepeat: false,
                        keyCode: 53),
                    sourceLocation: sourceLocation)
                window.sendEvent(event)
            }
        }

        func write(_ text: String, in sheet: NSWindow) async throws -> NSTextView {
            await settle { textView(in: sheet) != nil }
            let editor = try #require(textView(in: sheet))
            sheet.makeFirstResponder(editor)
            editor.insertText(text, replacementRange: NSRange(location: 0, length: 0))
            await settle { isEnabled(WriterMessageComposer.sendLabel, in: sheet) == true }
            return editor
        }

        func warning(
            over sheet: NSWindow, sourceLocation: SourceLocation = #_sourceLocation
        ) async throws -> NSWindow {
            await settle { sheet.attachedSheet != nil }
            let warning = sheet.attachedSheet
            return try #require(warning, "no warning over the sheet", sourceLocation: sourceLocation)
        }

        func textView(in window: NSWindow) -> NSTextView? {
            func find(_ view: NSView) -> NSTextView? {
                if let text = view as? NSTextView, text.isEditable { return text }
                return view.subviews.lazy.compactMap(find).first
            }
            return window.contentView.flatMap(find)
        }

        func value(_ attribute: NSAccessibility.Attribute, of element: NSObject) -> Any? {
            let read = NSSelectorFromString("_accessibilityValueForAttribute:clientError:")
            guard element.responds(to: read), let implementation = element.method(for: read) else { return nil }
            typealias ClientRead =
                @convention(c) (AnyObject, Selector, NSString, UnsafeMutablePointer<Int32>?) -> Unmanaged<AnyObject>?
            var clientError: Int32 = 0
            return unsafeBitCast(implementation, to: ClientRead.self)(
                element, read, attribute.rawValue as NSString, &clientError)?.takeUnretainedValue()
        }

        func turnOnAssistiveClientThatOtherSuitesTurnOff() {
            for name in ["AXEnhancedUserInterface", "AXManualAccessibility"] {
                NSApplication.shared.accessibilitySetValue(
                    true, forAttribute: NSAccessibility.Attribute(rawValue: name))
            }
        }

        func elements(in window: NSWindow) -> [NSObject] {
            turnOnAssistiveClientThatOtherSuitesTurnOff()
            var seen = Set<ObjectIdentifier>()
            func visit(_ object: AnyObject) -> [NSObject] {
                guard seen.insert(ObjectIdentifier(object)).inserted, seen.count < 5_000,
                    let element = object as? NSObject
                else { return [] }
                return [element] + (value(.children, of: element) as? [AnyObject] ?? []).flatMap(visit)
            }
            return window.contentView.map(visit) ?? []
        }

        func labels(of element: NSObject) -> [String] {
            [NSAccessibility.Attribute.description, .title, .value]
                .compactMap { value($0, of: element) as? String }
        }

        func labels(in window: NSWindow) -> [String] {
            elements(in: window).flatMap(labels(of:))
        }

        func button(_ label: String, in window: NSWindow) -> NSObject? {
            elements(in: window).first {
                value(.role, of: $0) as? String == NSAccessibility.Role.button.rawValue
                    && labels(of: $0).contains(label)
            }
        }

        func isEnabled(_ label: String, in window: NSWindow) -> Bool? {
            button(label, in: window).flatMap { value(.enabled, of: $0) as? Bool }
        }

        func press(_ label: String, in window: NSWindow) async throws {
            await settle { button(label, in: window) != nil }
            let button = try #require(button(label, in: window), "\(label) in \(labels(in: window))")
            let action = NSSelectorFromString("accessibilityPerformPress")
            typealias Press = @convention(c) (AnyObject, Selector) -> Bool
            _ = unsafeBitCast(button.method(for: action), to: Press.self)(button, action)
        }

        func settle(until condition: () -> Bool) async {
            for _ in 0..<100 where !condition() { try? await Task.sleep(for: .milliseconds(30)) }
        }
    }
#endif
