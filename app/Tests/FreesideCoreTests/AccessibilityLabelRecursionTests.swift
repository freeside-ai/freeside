#if os(macOS)
    import AppKit
    import FreesideAPI
    import ObjectiveC
    import SwiftUI
    import Testing

    @testable import FreesideCore

    @Suite(.serialized) @MainActor struct AccessibilityLabelRecursionTests {
        nonisolated private static let cardFixtures: [Components.Schemas.AttentionItemSnapshot] =
            AttentionFixtures.defaultInbox() + [
                AttentionFixtures.readyWithReviewGuide(),
                AttentionFixtures.degradedReady(),
                AttentionFixtures.staleReady(),
                AttentionFixtures.scopeKeptReady(),
                AttentionFixtures.readyWithElapsedChecksDeadline(),
                AttentionFixtures.publishedTaskReady(),
            ]

        @Test func theProbeCatchesALabelOnAWrappedSelectableText() throws {
            let recursing = try AccessibilityInsertionProbe.recursingElements(
                in: Text("shown").padding(8).accessibilityLabel("spoken"))
            #expect(!recursing.isEmpty, "the probe no longer reproduces the #2993 recursion")
        }

        @Test func aLabelledElementDoesNotRecurse() throws {
            let recursing = try AccessibilityInsertionProbe.recursingElements(
                in: Text("shown").padding(8)
                    .accessibilityElement(children: .ignore)
                    .accessibilityAddTraits(.isStaticText)
                    .accessibilityLabel("spoken"))
            #expect(recursing.isEmpty)
        }

        @Test func aStateChipDoesNotRecurse() throws {
            let recursing = try AccessibilityInsertionProbe.recursingElements(
                in: VStack {
                    StateChip(label: "Pending", color: .inkDim)
                    StateChip(label: "Running", color: .accentText, glyph: "●")
                })
            #expect(recursing.isEmpty, "recursing: \(recursing)")
        }

        @Test func aTaskNameDoesNotRecurse() throws {
            let recursing = try AccessibilityInsertionProbe.recursingElements(
                in: VStack {
                    TaskNameLabel(name: .init(text: "Summarize review rounds", source: .agent))
                    TaskNameLabel(name: .init(text: "task-0123", source: .identifier), lineLimit: nil)
                })
            #expect(recursing.isEmpty, "recursing: \(recursing)")
        }

        @Test(arguments: cardFixtures)
        func insertingADecisionCardDoesNotRecurse(
            _ snapshot: Components.Schemas.AttentionItemSnapshot
        ) throws {
            let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
            store.replaceAll(with: [snapshot])
            let recursing = try AccessibilityInsertionProbe.recursingElements(
                in: DecisionDetailView(store: store, itemID: snapshot.item.id),
                settling: 0.2)
            #expect(recursing.isEmpty, "\(snapshot.item.id) recursing: \(recursing)")
        }
    }

    @MainActor enum AccessibilityInsertionProbe {
        static func recursingElements(
            in view: some View, width: CGFloat = 560, settling: TimeInterval = 0.05
        ) throws -> [String] {
            _ = FreesideFont.registration
            let detector = try #require(
                LabelReentryDetector.install(),
                "SwiftUI's accessibility node class or its label method moved")
            setAssistiveClientAttributes(true)
            let insertion = Insertion()
            let window = NSWindow(
                contentRect: CGRect(x: 0, y: 0, width: width, height: 900),
                styleMask: [.titled], backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            defer {
                window.close()
                setAssistiveClientAttributes(false)
                detector.remove()
            }
            window.contentView = NSHostingView(
                rootView: InsertedLater(insertion: insertion, width: width) { view })
            let root = try #require(window.contentView)
            func settle() {
                root.layoutSubtreeIfNeeded()
                RunLoop.main.run(until: Date().addingTimeInterval(settling))
                root.layoutSubtreeIfNeeded()
            }

            settle()
            var activation = Walk(detector: detector)
            activation.visit(root, depth: 0)
            insertion.inserted = true
            settle()
            var walk = Walk(detector: detector)
            walk.visit(root, depth: 0)
            try #require(
                walk.seen.count > activation.seen.count,
                "the walk after insertion read no more than the walk before it")
            try #require(!walk.truncated, "the accessibility tree outran the walk's bounds")
            return walk.recursing
        }

        private static func setAssistiveClientAttributes(_ on: Bool) {
            for name in ["AXEnhancedUserInterface", "AXManualAccessibility"] {
                NSApplication.shared.accessibilitySetValue(
                    on, forAttribute: NSAccessibility.Attribute(rawValue: name))
            }
        }

        @MainActor @Observable fileprivate final class Insertion {
            var inserted = false
        }

        private struct InsertedLater<Content: View>: View {
            let insertion: Insertion
            let width: CGFloat
            @ViewBuilder let content: () -> Content

            var body: some View {
                VStack {
                    Text("Anchor")
                    if insertion.inserted { content() }
                }
                .frame(width: width, height: 900, alignment: .topLeading)
                .textSelection(.enabled)
            }
        }

        @MainActor private struct Walk {
            let detector: LabelReentryDetector
            var seen = Set<ObjectIdentifier>()
            var recursing: [String] = []
            var truncated = false

            mutating func visit(_ object: AnyObject, depth: Int) {
                guard depth <= 64, seen.count < 5_000 else {
                    truncated = true
                    return
                }
                guard seen.insert(ObjectIdentifier(object)).inserted,
                    let element = object as? NSObject
                else { return }
                let read = NSSelectorFromString("_accessibilityValueForAttribute:clientError:")
                guard element.responds(to: read), let implementation = element.method(for: read)
                else { return }
                typealias ClientRead =
                    @convention(c) (
                        AnyObject, Selector, NSString, UnsafeMutablePointer<Int32>?
                    ) -> Unmanaged<AnyObject>?
                let clientRead = unsafeBitCast(implementation, to: ClientRead.self)
                func value(_ attribute: NSAccessibility.Attribute) -> Any? {
                    var clientError: Int32 = 0
                    return clientRead(element, read, attribute.rawValue as NSString, &clientError)?
                        .takeUnretainedValue()
                }

                let before = detector.reentries
                _ = value(.description)
                _ = value(.title)
                if detector.reentries > before {
                    recursing.append(value(.value) as? String ?? String(describing: type(of: element)))
                }
                for child in value(.children) as? [AnyObject] ?? [] {
                    visit(child, depth: depth + 1)
                }
            }
        }
    }

    @MainActor final class LabelReentryDetector {
        private(set) var reentries = 0
        private var answering = Set<ObjectIdentifier>()
        private let method: Method
        private let original: IMP

        private init(method: Method, original: IMP) {
            self.method = method
            self.original = original
        }

        static func install() -> LabelReentryDetector? {
            let selector = NSSelectorFromString("accessibilityLabel")
            guard let nodeClass = NSClassFromString("SwiftUI.AccessibilityNode"),
                let method = class_getInstanceMethod(nodeClass, selector),
                method != class_getInstanceMethod(class_getSuperclass(nodeClass), selector)
            else { return nil }
            let original = method_getImplementation(method)
            let detector = LabelReentryDetector(method: method, original: original)
            typealias Label = @convention(c) (AnyObject, Selector) -> Unmanaged<NSString>?
            let label = unsafeBitCast(original, to: Label.self)
            let block: @convention(block) (AnyObject) -> NSString? = { node in
                let answer: String? = MainActor.assumeIsolated {
                    let id = ObjectIdentifier(node)
                    guard detector.answering.insert(id).inserted else {
                        detector.reentries += 1
                        return nil
                    }
                    defer { detector.answering.remove(id) }
                    return label(node, selector)?.takeUnretainedValue() as String?
                }
                return answer as NSString?
            }
            method_setImplementation(method, imp_implementationWithBlock(block))
            return detector
        }

        func remove() {
            method_setImplementation(method, original)
        }
    }
#endif
