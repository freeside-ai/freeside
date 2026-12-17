#if os(macOS)
    import AppKit
    import FreesideAPI
    import FreesideTestSupport
    import HTTPTypes
    import OpenAPIRuntime
    import SwiftUI
    import Testing

    @testable import FreesideCore
    @testable import FreesideModel

    @Suite(.serialized, .needsWindowServerSession) @MainActor struct TranscriptExitTests {
        private static let runID = RunFixtures.activeRunID
        private static let running = "inv-\(RunFixtures.activeRunID)-2"
        private static let text = "Run the rig tests before you finish."

        @Test func aCleanTranscriptClosesAtOnceFromEscapeAndTheCloseButton() async throws {
            let stage = try await Stage()
            defer { stage.window.close() }
            let sheet = try await stage.open()
            escape(sheet)
            await settle { stage.window.attachedSheet == nil }
            #expect(stage.window.attachedSheet == nil)

            let reopened = try await stage.open()
            try await press(AgentTranscriptSheet.closeLabel, in: reopened)
            await settle { stage.window.attachedSheet == nil }
            #expect(stage.window.attachedSheet == nil)
        }

        @Test func aDraftSurvivesACanceledExitWithItsFocusAndGoesOnlyWhenDiscarded() async throws {
            let stage = try await Stage()
            defer { stage.window.close() }
            let sheet = try await stage.open()
            let editor = try await write(Self.text, in: sheet)

            escape(sheet)
            let warning = try await warning(over: sheet)
            #expect(labels(in: warning).contains("Discard this message?"))
            try await press("Keep Writing", in: warning)
            await settle { sheet.attachedSheet == nil }
            #expect(stage.window.attachedSheet === sheet)
            #expect(editor.string == Self.text)
            await settle { sheet.firstResponder === editor }
            #expect(sheet.firstResponder === editor)

            try await press("Raw", in: sheet)
            await settle { labels(in: sheet).contains("Conversation") }
            #expect(editor.string == Self.text)

            try await press(AgentTranscriptSheet.closeLabel, in: sheet)
            let second = try await self.warning(over: sheet)
            try await press("Discard Draft", in: second)
            await settle { stage.window.attachedSheet == nil }
            #expect(stage.window.attachedSheet == nil)
            #expect(await stage.held().isEmpty)
        }

        @Test func anExitDuringASendWaitsAndClosesOnceTheDaemonConfirms() async throws {
            let stage = try await Stage()
            defer { stage.window.close() }
            let gate = AsyncGate()
            await stage.server.setBeforeRespond { if $0 == "submitCommand" { await gate.wait() } }
            let sheet = try await stage.open()
            _ = try await write(Self.text, in: sheet)
            try await press(WriterMessageComposer.sendLabel, in: sheet)
            await settle { labels(in: sheet).contains("Sending…") }

            escape(sheet)
            escape(sheet)
            await settle { labels(in: sheet).contains { $0.hasPrefix("Sending… The transcript closes") } }
            #expect(stage.window.attachedSheet === sheet && sheet.attachedSheet == nil)

            await gate.open()
            await settle { stage.window.attachedSheet == nil }
            #expect(stage.window.attachedSheet == nil)
            #expect(await stage.held().map(\.text) == [Self.text])
        }

        @Test func anExitDuringAnUnansweredSendWarnsAndRetryKeepsTheOneCommand() async throws {
            let stage = try await Stage()
            defer { stage.window.close() }
            let gate = AsyncGate()
            let lost = InjectedFailures(times: 1)
            await stage.server.setBeforeRespond { if $0 == "submitCommand" { await gate.wait() } }
            await stage.server.setAfterRespond { operation in
                if operation == "submitCommand" { try await lost.consume() }
                if operation == "getInvocationTranscript" { throw InjectedFailure() }
            }
            let sheet = try await stage.open()
            let editor = try await write(Self.text, in: sheet)
            try await press(WriterMessageComposer.sendLabel, in: sheet)
            await settle { labels(in: sheet).contains("Sending…") }
            escape(sheet)
            await gate.open()

            let warning = try await warning(over: sheet)
            #expect(labels(in: warning).contains("Close before confirmation?"))
            try await press("Keep Open", in: warning)
            await settle { sheet.attachedSheet == nil }
            #expect(editor.string == Self.text)

            try await press(WriterMessageComposer.retryLabel, in: sheet)
            await settle { editor.string.isEmpty && sheet.firstResponder === editor }
            #expect(editor.string.isEmpty && sheet.firstResponder === editor)
            #expect(await stage.held().map(\.text) == [Self.text])
            #expect(stage.window.attachedSheet === sheet)
            escape(sheet)
            await settle { stage.window.attachedSheet == nil }
            #expect(stage.window.attachedSheet == nil)
        }

        @Test func anInvocationEndingKeepsTheUnsentTextReadableWithoutAComposer() async throws {
            let stage = try await Stage()
            defer { stage.window.close() }
            let sheet = try await stage.open()
            _ = try await write(Self.text, in: sheet)

            stage.launcher.endedOutcome = .finished
            await settle { labels(in: sheet).contains("Copy message") }
            let shown = labels(in: sheet)
            #expect(shown.contains(Self.text))
            #expect(shown.contains("The agent stopped before this message was sent."))
            #expect(!shown.contains(WriterMessageComposer.sendLabel))

            escape(sheet)
            let warning = try await warning(over: sheet)
            #expect(labels(in: warning).contains("Keep Open"))
            try await press("Discard Draft", in: warning)
            await settle { stage.window.attachedSheet == nil }
            #expect(stage.window.attachedSheet == nil)
        }

        @Test func aLostConnectionKeepsTheDraftAndDisablesSend() async throws {
            let stage = try await Stage()
            defer { stage.window.close() }
            let sheet = try await stage.open()
            let editor = try await write(Self.text, in: sheet)
            stage.coordinator.store.publish(.unreachable)
            await settle { labels(in: sheet).contains { $0.hasPrefix("Offline.") } }
            #expect(labels(in: sheet).contains { $0.hasPrefix("Offline.") })
            #expect(editor.string == Self.text)
            #expect(isEnabled(WriterMessageComposer.sendLabel, in: sheet) == false)
        }

        @Test func aRunThatStopsTakingMessagesForAWhileKeepsTheDraftAndDisablesSend() async throws {
            let stage = try await Stage()
            defer { stage.window.close() }
            let sheet = try await stage.open()
            let editor = try await write(Self.text, in: sheet)

            await stage.admissions.hide(true)
            await stage.coordinator.refreshTimeline(for: Self.runID)
            let notice = "The agent isn’t taking messages right now."
            await settle { labels(in: sheet).contains(notice) }
            #expect(labels(in: sheet).contains(notice))
            #expect(editor.string == Self.text)
            #expect(isEnabled(WriterMessageComposer.sendLabel, in: sheet) == false)

            await stage.admissions.hide(false)
            await stage.coordinator.refreshTimeline(for: Self.runID)
            await settle { isEnabled(WriterMessageComposer.sendLabel, in: sheet) == true }
            #expect(isEnabled(WriterMessageComposer.sendLabel, in: sheet) == true)
            #expect(editor.string == Self.text)
        }

        @Test func theFieldGrowsWithItsTextUpToACap() async throws {
            let stage = try await Stage()
            defer { stage.window.close() }
            let sheet = try await stage.open()
            let editor = try await write("One line", in: sheet)
            let scroll = try #require(editor.enclosingScrollView)
            let single = scroll.frame.height
            #expect(editor.frame.height <= single + 1)
            editor.insertNewline(nil)
            editor.insertText("Two", replacementRange: editor.selectedRange())
            await settle { scroll.frame.height > single + 10 }
            #expect(scroll.frame.height > single + 10)
            #expect(stage.window.attachedSheet === sheet)
            #expect(await stage.held().isEmpty)
            for index in 0..<30 {
                editor.insertNewline(nil)
                editor.insertText("Line \(index)", replacementRange: editor.selectedRange())
            }
            await settle { editor.frame.height > scroll.frame.height + 100 }
            #expect(scroll.frame.height <= 150)
            #expect(editor.frame.height > scroll.frame.height + 100)
        }

        @Test func theSheetOpensAtItsIdealWidthAndReturnsFocusToItsLauncher() async throws {
            let stage = try await Stage()
            defer { stage.window.close() }
            await settle { stage.launcher.isFocused }
            let launcher = try #require(stage.window.firstResponder)
            let sheet = try await stage.open()
            #expect(sheet.frame.width == 780)
            #expect(sheet.styleMask.contains(.resizable))
            #expect(sheet.preventsApplicationTerminationWhenModal)
            _ = try await write(Self.text, in: sheet)
            stage.window.performClose(nil)
            #expect(stage.window.isVisible && stage.window.attachedSheet === sheet)

            escape(sheet)
            try await press("Discard Draft", in: try await warning(over: sheet))
            await settle { stage.window.attachedSheet == nil }
            #expect(stage.launcher.isFocused)
            #expect(stage.window.firstResponder === launcher)
        }

        private func escape(_ window: NSWindow) {
            guard
                let event = NSEvent.keyEvent(
                    with: .keyDown, location: .zero, modifierFlags: [], timestamp: 0,
                    windowNumber: window.windowNumber, context: nil, characters: "\u{1B}",
                    charactersIgnoringModifiers: "\u{1B}", isARepeat: false, keyCode: 53)
            else { return }
            window.makeKey()
            NSApplication.shared.sendEvent(event)
        }

        private func write(_ text: String, in sheet: NSWindow) async throws -> NSTextView {
            await settle { textView(in: sheet) != nil }
            let editor = try #require(textView(in: sheet))
            sheet.makeFirstResponder(editor)
            editor.insertText(text, replacementRange: NSRange(location: 0, length: 0))
            await settle { isEnabled(WriterMessageComposer.sendLabel, in: sheet) == true }
            return editor
        }

        private func warning(over sheet: NSWindow) async throws -> NSWindow {
            await settle { sheet.attachedSheet != nil }
            return try #require(sheet.attachedSheet)
        }

        private func textView(in window: NSWindow) -> NSTextView? {
            func find(_ view: NSView) -> NSTextView? {
                if let text = view as? NSTextView, text.isEditable { return text }
                return view.subviews.lazy.compactMap(find).first
            }
            return window.contentView.flatMap(find)
        }

        private func value(_ attribute: NSAccessibility.Attribute, of element: NSObject) -> Any? {
            let read = NSSelectorFromString("_accessibilityValueForAttribute:clientError:")
            guard element.responds(to: read), let implementation = element.method(for: read) else { return nil }
            typealias ClientRead =
                @convention(c) (AnyObject, Selector, NSString, UnsafeMutablePointer<Int32>?) -> Unmanaged<AnyObject>?
            var clientError: Int32 = 0
            return unsafeBitCast(implementation, to: ClientRead.self)(
                element, read, attribute.rawValue as NSString, &clientError)?.takeUnretainedValue()
        }

        private func turnOnAssistiveClientThatOtherSuitesTurnOff() {
            for name in ["AXEnhancedUserInterface", "AXManualAccessibility"] {
                NSApplication.shared.accessibilitySetValue(
                    true, forAttribute: NSAccessibility.Attribute(rawValue: name))
            }
        }

        private func elements(in window: NSWindow) -> [NSObject] {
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

        private func labels(of element: NSObject) -> [String] {
            [NSAccessibility.Attribute.description, .title, .value]
                .compactMap { value($0, of: element) as? String }
        }

        private func labels(in window: NSWindow) -> [String] {
            elements(in: window).flatMap(labels(of:))
        }

        private func button(_ label: String, in window: NSWindow) -> NSObject? {
            elements(in: window).first {
                value(.role, of: $0) as? String == NSAccessibility.Role.button.rawValue
                    && labels(of: $0).contains(label)
            }
        }

        private func isEnabled(_ label: String, in window: NSWindow) -> Bool? {
            button(label, in: window).flatMap { value(.enabled, of: $0) as? Bool }
        }

        private func press(_ label: String, in window: NSWindow) async throws {
            await settle { button(label, in: window) != nil }
            let button = try #require(button(label, in: window), "\(label) in \(labels(in: window))")
            let action = NSSelectorFromString("accessibilityPerformPress")
            typealias Press = @convention(c) (AnyObject, Selector) -> Bool
            _ = unsafeBitCast(button.method(for: action), to: Press.self)(button, action)
        }

        private func settle(until condition: () -> Bool) async {
            for _ in 0..<100 where !condition() { try? await Task.sleep(for: .milliseconds(30)) }
        }

        @MainActor private final class Stage {
            let server = MockServer()
            let admissions: AdmissionsTransport
            let coordinator: SyncCoordinator
            let launcher = Launcher()
            let window = NSWindow(
                contentRect: CGRect(x: 0, y: 0, width: 900, height: 800), styleMask: [.titled, .closable],
                backing: .buffered, defer: false)

            init() async throws {
                _ = FreesideFont.registration
                admissions = AdmissionsTransport(base: MockServerTransport(server: server))
                // swift-format-ignore: NeverForceUnwrap
                let client = Client(
                    serverURL: URL(string: "https://freeside.invalid")!,
                    configuration: APIClientFactory.configuration, transport: admissions)
                coordinator = SyncCoordinator(
                    client: client, device: DeviceIdentity(deviceID: "device-mock"),
                    cache: InMemoryCacheStore(), submissionDaemonID: "mock")
                await coordinator.refresh()
                await coordinator.refreshTimeline(for: runID)
                window.isReleasedWhenClosed = false
                window.contentView = NSHostingView(rootView: Presenter(coordinator: coordinator, launcher: launcher))
                window.makeKeyAndOrderFront(nil)
            }

            func open() async throws -> NSWindow {
                launcher.isOpen = true
                for _ in 0..<100 where window.attachedSheet == nil { try? await Task.sleep(for: .milliseconds(30)) }
                let sheet = try #require(window.attachedSheet)
                try? await Task.sleep(for: .milliseconds(300))
                return sheet
            }

            func held() async -> [Components.Schemas.OperatorMessage] {
                await server.operatorMessages(runID: runID, invocationID: running)
            }
        }

        private actor AdmissionsTransport: ClientTransport {
            private let base: MockServerTransport
            private var isHidden = false

            init(base: MockServerTransport) { self.base = base }

            func hide(_ isHidden: Bool) { self.isHidden = isHidden }

            func send(
                _ request: HTTPRequest, body: HTTPBody?, baseURL: URL, operationID: String
            ) async throws -> (HTTPResponse, HTTPBody?) {
                let (response, body) = try await base.send(
                    request, body: body, baseURL: baseURL, operationID: operationID)
                guard isHidden, operationID == "getRunTimeline", let body else { return (response, body) }
                let data = try await Data(collecting: body, upTo: 1 << 20)
                var timeline = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
                timeline["admissions"] = [Any]()
                return (response, HTTPBody(try JSONSerialization.data(withJSONObject: timeline)))
            }
        }

        @Observable final class Launcher {
            var isOpen = false
            var isFocused = false
            var endedOutcome: AgentTranscriptSheet.Outcome?
        }

        private struct Presenter: View {
            let coordinator: SyncCoordinator
            @Bindable var launcher: Launcher
            @FocusState private var isFocused: Bool

            var body: some View {
                Button("Open") {}
                    .focusable()
                    .focused($isFocused)
                    .onAppear { isFocused = true }
                    .onChange(of: isFocused, initial: true) { launcher.isFocused = isFocused }
                    .frame(width: 900, height: 800)
                    .sheet(isPresented: $launcher.isOpen) {
                        RunningTranscriptSheet(
                            coordinator: coordinator, runID: runID, invocationID: running,
                            title: "Implementation · Attempt 2", startedAt: nil,
                            endedOutcome: launcher.endedOutcome, workingTime: 60)
                    }
            }
        }
    }
#endif
