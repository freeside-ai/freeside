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
                in: DecisionDetailView(store: store, itemID: snapshot.item.id))
            #expect(recursing.isEmpty, "\(snapshot.item.id) recursing: \(recursing)")
        }
    }

    @MainActor enum AccessibilityInsertionProbe {
        struct Measurement {
            let recursing: [String]
            let spoken: [String]
            let nodes: Int
            let setup: Duration
            let activation: Duration
            let settle: Duration
            let walk: Duration
        }

        static func recursingElements(in view: some View, width: CGFloat = 560) throws -> [String] {
            try measuredInsertion(of: view, width: width).recursing
        }

        static func measuredInsertion(of view: some View, width: CGFloat = 560) throws -> Measurement {
            let clock = ContinuousClock()
            let started = clock.now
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
                RunLoop.main.run(until: .now)
                root.layoutSubtreeIfNeeded()
            }

            let setUp = clock.now
            settle()
            var activation = Walk(detector: detector)
            activation.visit(root, depth: 0)
            let activated = clock.now
            insertion.inserted = true
            settle()
            let settled = clock.now
            var walk = Walk(detector: detector)
            walk.visit(root, depth: 0)
            let walked = clock.now
            try #require(
                walk.seen.count > activation.seen.count,
                "the walk after insertion read no more than the walk before it")
            try #require(!walk.truncated, "the accessibility tree outran the walk's bounds")
            return Measurement(
                recursing: walk.recursing,
                spoken: walk.spoken.filter { $0 != anchor },
                nodes: walk.seen.count,
                setup: started.duration(to: setUp),
                activation: setUp.duration(to: activated),
                settle: activated.duration(to: settled),
                walk: settled.duration(to: walked))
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

        private static let anchor = "Anchor"

        private struct InsertedLater<Content: View>: View {
            let insertion: Insertion
            let width: CGFloat
            @ViewBuilder let content: () -> Content

            var body: some View {
                VStack {
                    Text(anchor)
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
            var spoken: [String] = []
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
                let label = value(.description) as? String
                _ = value(.title)
                if detector.reentries > before {
                    recursing.append(value(.value) as? String ?? String(describing: type(of: element)))
                }
                let children = value(.children) as? [AnyObject] ?? []
                if children.isEmpty {
                    let texts = [label, value(.value) as? String].compactMap { $0 }
                    spoken += texts.filter { !$0.isEmpty }.prefix(1)
                }
                for child in children {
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
