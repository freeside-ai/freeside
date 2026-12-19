#if os(macOS)
    import AppKit
    import FreesideAPI
    import SwiftUI
    import Testing

    @testable import FreesideCore
    @testable import FreesideModel

    @Suite(.serialized, .needsWindowServerSession) @MainActor struct WritingSheetHostedTests {
        private static let longText = (1...60).map { "Line \($0) of a long pasted report." }.joined(separator: "\n")

        @Test(arguments: [(CGFloat(1_120), CGFloat(720)), (760, 720), (610, 570)])
        func writingSheetsOpenAtTheirIdealWidthAndStayInsideTheWindow(window: CGFloat, expected: CGFloat) async throws {
            for hosted in try await [
                newTask(CGSize(width: window, height: 640)), conversation(CGSize(width: window, height: 640)),
            ] {
                #expect(hosted.sheet.frame.width == expected)
                #expect(hosted.sheet.firstResponder is PromptTextView)
                hosted.close()
            }
        }

        @Test func aWritingSheetNarrowsWithItsWindow() async throws {
            let hosted = try await conversation(CGSize(width: 1_000, height: 640))
            defer { hosted.close() }
            #expect(hosted.sheet.frame.width == 720)
            hosted.window.setContentSize(NSSize(width: 600, height: 640))
            await settle { hosted.sheet.frame.width == 560 }
            #expect(hosted.sheet.frame.width == 560)
        }

        @Test(arguments: [CGFloat(640), 400])
        func longTextScrollsInsideItsFieldAndKeepsTheCaretAndActionsVisible(height: CGFloat) async throws {
            for hosted in try await [
                newTask(CGSize(width: 960, height: height)), conversation(CGSize(width: 960, height: height)),
            ] {
                let opened = hosted.sheet.frame.height
                let editor = try #require(hosted.sheet.firstResponder as? PromptTextView)
                editor.insertText(Self.longText, replacementRange: editor.selectedRange())
                try await Task.sleep(for: .milliseconds(500))
                #expect(hosted.sheet.frame.height >= opened)
                #expect(hosted.sheet.frame.height <= height - 40)

                let content = try #require(hosted.sheet.contentView)
                let caret = hosted.sheet.convertFromScreen(
                    editor.firstRect(forCharacterRange: editor.selectedRange(), actualRange: nil))
                #expect(editor.visibleRect.contains(editor.convert(caret, from: nil).insetBy(dx: 0, dy: 2)))
                #expect(caret.minY > 50)
                #expect(caret.maxY < content.bounds.height)
                hosted.close()
            }
        }

        @Test func returnSubmitsANewTaskAndShiftReturnStartsALine() async throws {
            let draftStore = NewTaskDraftStore(deploymentID: "deployment", deviceID: "device")
            let submitted = Box<String?>(nil)
            let hosted = try await newTask(CGSize(width: 960, height: 640), draftStore: draftStore) {
                submitted.value = $0
            }
            defer { hosted.close() }
            let editor = try #require(hosted.sheet.firstResponder as? PromptTextView)
            editor.insertText("Add a health endpoint", replacementRange: editor.selectedRange())
            try hosted.press(36, "\r", modifiers: .shift)
            #expect(editor.string.hasPrefix("Add a health endpoint"))
            #expect(editor.string.count == "Add a health endpoint".count + 1)
            #expect(submitted.value == nil)
            try hosted.press(36, "\r")
            await settle { submitted.value != nil }
            #expect(submitted.value != nil)
            #expect(draftStore.draft.isEmpty)
        }

        @Test func escapeClosesANewTaskAndKeepsItsDraft() async throws {
            let draftStore = NewTaskDraftStore(deploymentID: "deployment", deviceID: "device")
            let hosted = try await newTask(CGSize(width: 960, height: 640), draftStore: draftStore)
            defer { hosted.close() }
            let editor = try #require(hosted.sheet.firstResponder as? PromptTextView)
            editor.insertText("Keep this", replacementRange: editor.selectedRange())
            try hosted.press(53, "\u{1B}")
            await settle { hosted.window.attachedSheet == nil }
            #expect(hosted.window.attachedSheet == nil)
            #expect(draftStore.draft.source == "Keep this")
        }

        @Test func discardingADraftAsksFirst() async throws {
            let draftStore = NewTaskDraftStore(deploymentID: "deployment", deviceID: "device")
            draftStore.draft.source = "Keep this"
            let hosted = try await newTask(CGSize(width: 960, height: 640), draftStore: draftStore)
            defer { hosted.close() }

            try await hosted.sheet.pressButton("Discard Draft")
            await settle { hosted.sheet.attachedSheet != nil }
            let kept = try #require(hosted.sheet.attachedSheet)
            #expect(draftStore.draft.source == "Keep this")
            try await kept.pressButton("Keep Draft")
            await settle { hosted.sheet.attachedSheet == nil }
            #expect(draftStore.draft.source == "Keep this")
            #expect(hosted.window.attachedSheet != nil)

            try await hosted.sheet.pressButton("Discard Draft")
            await settle { hosted.sheet.attachedSheet != nil }
            try await #require(hosted.sheet.attachedSheet).pressButton("Discard Draft")
            await settle { hosted.window.attachedSheet == nil }
            #expect(hosted.window.attachedSheet == nil)
            #expect(draftStore.draft.isEmpty)
        }

        @Test func anUnsentReplyKeepsItsTextAndReturnAddsALine() async throws {
            let sends = Box<[String]>([])
            let accepts = Box(false)
            let hosted = try await conversation(CGSize(width: 960, height: 640)) { message in
                sends.value.append(message)
                return accepts.value
            }
            defer { hosted.close() }
            let editor = try #require(hosted.sheet.firstResponder as? PromptTextView)
            editor.insertText("Keep the old table", replacementRange: editor.selectedRange())
            try hosted.press(36, "\r")
            #expect(editor.string == "Keep the old table\n")
            #expect(sends.value.isEmpty)

            try await Task.sleep(for: .milliseconds(200))
            let height = hosted.sheet.frame.height
            try await hosted.sheet.pressButton("Send")
            await settle { !sends.value.isEmpty }
            try await Task.sleep(for: .milliseconds(200))
            #expect(sends.value == ["Keep the old table"])
            #expect(hosted.window.attachedSheet != nil)
            #expect(hosted.sheet.frame.height > height)
            #expect(editor.string == "Keep the old table\n")

            accepts.value = true
            try await hosted.sheet.pressButton("Send")
            await settle { hosted.window.attachedSheet == nil }
            #expect(hosted.window.attachedSheet == nil)
        }

        @Test func aClosureRevisionNeedsAChangeAndAnUnsentOneStaysOpen() async throws {
            let facts = try #require(
                AttentionFixtures.effectProposalFacts(for: AttentionFixtures.fixture(type: .effect_proposal)))
            let original = try #require(facts.source_issue_closure?.value1.resolves)
            let sends = Box<[Bool]>([])
            let accepts = Box(false)
            let submit: (Components.Schemas.EffectProposalRevisionInput) async -> Bool = {
                sends.value.append($0.source_issue_closure.resolves)
                return accepts.value
            }
            let unchanged = try await HostedSheet(size: CGSize(width: 960, height: 640)) {
                EffectProposalRevisionSheet(facts: facts, submit: submit)
            }
            try unchanged.press(36, "\r")
            try await Task.sleep(for: .milliseconds(200))
            #expect(sends.value.isEmpty)
            #expect(unchanged.window.attachedSheet != nil)
            unchanged.close()

            let changed = try await HostedSheet(size: CGSize(width: 960, height: 640)) {
                EffectProposalRevisionSheet(facts: facts, resolves: !original, submit: submit)
            }
            defer { changed.close() }
            try await changed.sheet.pressButton("Approve")
            await settle { !sends.value.isEmpty }
            try await Task.sleep(for: .milliseconds(200))
            #expect(sends.value == [!original])
            #expect(changed.window.attachedSheet != nil)

            accepts.value = true
            try await changed.sheet.pressButton("Approve")
            await settle { changed.window.attachedSheet == nil }
            #expect(changed.window.attachedSheet == nil)
            #expect(sends.value == [!original, !original])
        }

        @Test func aLongHostLossConfirmationStaysInsideAShortWindow() async throws {
            var item = ExecutionHostFixtures.unreachableNotice().item
            item.host_loss_binding?.value1.launches = (1...30).map {
                .init(invocation_id: "inv-run-freeside-\($0)", auth_identity_id: "anthropic-a")
            }
            let long = item
            let outcomes = Box<[String]>([])
            let hosted = try await HostedSheet(size: CGSize(width: 900, height: 420)) {
                ConsequenceSheet(
                    action: .declare_host_lost, item: long, submit: { outcomes.value.append("declared") },
                    cancel: { outcomes.value.append("cancelled") })
            }
            defer { hosted.close() }
            #expect(hosted.sheet.frame.width == 480)
            #expect(hosted.sheet.frame.height <= 380)
            try hosted.press(53, "\u{1B}")
            #expect(outcomes.value == ["cancelled"])
            try await hosted.sheet.pressButton("Declare Host Lost")
            #expect(outcomes.value == ["cancelled", "declared"])
        }

        @Test func anAttachmentOpenedFromTheComposerFollowsTheComposer() async throws {
            let digest = "sha256:" + String(repeating: "c", count: 64)
            let server = MockServer(attachments: [digest: try Self.png()])
            let loader = AttachmentLoader(client: APIClientFactory.mock(server: server))
            await loader.load(digest)
            let hosted = try await HostedSheet(size: CGSize(width: 1_120, height: 640)) {
                MessageComposerSheet(
                    ask: "Reply", consequence: "The item stays open while the agent replies.", submitLabel: "Send",
                    thread: .init(
                        snapshot: AttentionFixtures.longConversation(), attachments: loader, loadsAttachments: false)
                ) { _, _ in true }
            }
            defer { hosted.close() }
            try await hosted.sheet.pressButton("Open Attachment 1 attachment image")
            await settle { hosted.sheet.attachedSheet?.frame.width == 680 }
            let document = try #require(hosted.sheet.attachedSheet)
            #expect(hosted.sheet.frame.width == 720)
            #expect(document.frame.width == 680)

            hosted.window.setContentSize(NSSize(width: 600, height: 640))
            await settle { document.frame.width == 520 }
            #expect(hosted.sheet.frame.width == 560)
            #expect(document.frame.width == 520)
        }

        private static func png() throws -> Data {
            let image = NSImage(size: NSSize(width: 40, height: 30), flipped: false) { bounds in
                NSColor.gray.setFill()
                bounds.fill()
                return true
            }
            let bitmap = try #require(image.tiffRepresentation.flatMap(NSBitmapImageRep.init(data:)))
            return try #require(bitmap.representation(using: .png, properties: [:]))
        }

        private func newTask(
            _ size: CGSize,
            draftStore: NewTaskDraftStore = NewTaskDraftStore(deploymentID: "deployment", deviceID: "device"),
            onSubmitted: @escaping (String) -> Void = { _ in }
        ) async throws -> HostedSheet {
            let coordinator = SyncCoordinator(
                client: APIClientFactory.mock(server: MockServer()), cache: InMemoryCacheStore())
            await coordinator.refresh()
            coordinator.store.freshness = .fresh
            let model = TaskSubmissionModel(coordinator: coordinator)
            let projects = TaskDisplay.knownProjects(in: TaskFixtures.defaultTasks())
            return try await HostedSheet(size: size) {
                NewTaskSheet(projects: projects, model: model, draftStore: draftStore, onSubmitted: onSubmitted)
            }
        }

        private func conversation(
            _ size: CGSize, submit: @escaping (String) async -> Bool = { _ in true }
        ) async throws -> HostedSheet {
            let snapshot = AttentionFixtures.defaultConversations()[0]
            let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
            return try await HostedSheet(size: size) {
                MessageComposerSheet(
                    ask: DecisionDetailView.discussAsk(snapshot),
                    consequence: "The item stays open while the agent replies.",
                    submitLabel: "Send",
                    thread: .init(snapshot: snapshot, attachments: store.attachments, loadsAttachments: false)
                ) { message, _ in await submit(message) }
            }
        }

        private func settle(until condition: () -> Bool) async {
            for _ in 0..<100 where !condition() { try? await Task.sleep(for: .milliseconds(30)) }
        }
    }

    @Suite struct ReaderSheetLayoutTests {
        @Test func aSheetTakesItsPreferredWidthUntilItsWindowIsNarrower() {
            #expect(ReaderSheetScale.width(720, presenterWidth: nil) == 720)
            #expect(ReaderSheetScale.width(720, presenterWidth: 1_200) == 720)
            #expect(ReaderSheetScale.width(720, presenterWidth: 610) == 570)
            #expect(ReaderSheetScale.width(720, presenterWidth: 300) == 380)
        }

        @Test func actionsHugTheirLabelsWhenWideAndShareTheRowWhenNarrow() {
            #expect(TrailingActionsLayout.widths(ideal: [80, 120], available: 680, spacing: 10) == [80, 120])
            #expect(TrailingActionsLayout.widths(ideal: [80, 120], available: 350, spacing: 10) == [170, 170])
            #expect(TrailingActionsLayout.widths(ideal: [80, 240], available: 350, spacing: 10) == [80, 260])
        }

        @Test func aFieldLeavesRoomForTheRestOfItsSheet() {
            #expect(WritingFieldScale.cap(available: nil) == 360)
            #expect(WritingFieldScale.cap(available: 900) == 360)
            #expect(WritingFieldScale.cap(available: 400) == 180)
            #expect(WritingFieldScale.cap(available: 200) == 88)
        }
    }

    @MainActor private final class Box<Value> {
        var value: Value
        init(_ value: Value) { self.value = value }
    }

    @MainActor private func setAssistiveClientAttributes(_ on: Bool) {
        for name in ["AXEnhancedUserInterface", "AXManualAccessibility"] {
            NSApplication.shared.accessibilitySetValue(
                on, forAttribute: NSAccessibility.Attribute(rawValue: name))
        }
    }

    @MainActor private final class HostedSheet {
        let window: NSWindow
        let sheet: NSWindow

        init(size: CGSize, @ViewBuilder content: @escaping () -> some View) async throws {
            _ = FreesideFont.registration
            setAssistiveClientAttributes(true)
            window = NSWindow(
                contentRect: CGRect(origin: .zero, size: size), styleMask: [.titled, .resizable],
                backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            window.contentView = NSHostingView(rootView: Presenter(content: content))
            window.orderBack(nil)
            for _ in 0..<100 where window.attachedSheet == nil { try await Task.sleep(for: .milliseconds(30)) }
            sheet = try #require(window.attachedSheet)
            try await Task.sleep(for: .milliseconds(400))
        }

        func press(_ keyCode: UInt16, _ characters: String, modifiers: NSEvent.ModifierFlags = []) throws {
            sheet.sendEvent(
                try #require(
                    NSEvent.keyEvent(
                        with: .keyDown, location: .zero, modifierFlags: modifiers, timestamp: 0,
                        windowNumber: sheet.windowNumber, context: nil, characters: characters,
                        charactersIgnoringModifiers: characters, isARepeat: false, keyCode: keyCode)))
        }

        func close() {
            setAssistiveClientAttributes(false)
            window.close()
        }
    }

    private struct Presenter<Sheet: View>: View {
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

    extension NSWindow {
        fileprivate func pressButton(_ label: String) async throws {
            var found = contentView.flatMap { Self.button(labeled: label, in: $0) }
            for _ in 0..<100 where found == nil {
                setAssistiveClientAttributes(true)
                try await Task.sleep(for: .milliseconds(30))
                found = contentView.flatMap { Self.button(labeled: label, in: $0) }
            }
            let button = try #require(found)
            typealias Press = @convention(c) (AnyObject, Selector) -> Bool
            let press = NSSelectorFromString("accessibilityPerformPress")
            #expect(unsafeBitCast(button.method(for: press), to: Press.self)(button, press))
        }

        private static func button(labeled label: String, in root: NSView) -> NSObject? {
            let read = NSSelectorFromString("_accessibilityValueForAttribute:clientError:")
            typealias ClientRead =
                @convention(c) (AnyObject, Selector, NSString, UnsafeMutablePointer<Int32>?) -> Unmanaged<AnyObject>?
            var seen = Set<ObjectIdentifier>()
            func find(_ object: AnyObject) -> NSObject? {
                guard seen.insert(ObjectIdentifier(object)).inserted, seen.count < 5_000,
                    let element = object as? NSObject, element.responds(to: read),
                    let implementation = element.method(for: read)
                else { return nil }
                let clientRead = unsafeBitCast(implementation, to: ClientRead.self)
                func value(_ attribute: NSAccessibility.Attribute) -> Any? {
                    var clientError: Int32 = 0
                    return clientRead(element, read, attribute.rawValue as NSString, &clientError)?
                        .takeUnretainedValue()
                }
                let labels = [value(.description), value(.title)].compactMap { $0 as? String }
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
    }
#endif
