#if os(macOS)
    import AppKit
    import FreesideAPI
    import SwiftUI
    import Testing

    @testable import FreesideCore

    @Suite(.serialized) @MainActor struct ReadyCardAccessibilityTests {
        nonisolated private static let readyFixtures: [Components.Schemas.AttentionItemSnapshot] = [
            AttentionFixtures.fixture(type: .ready_for_final_review),
            AttentionFixtures.readyWithReviewGuide(),
            AttentionFixtures.degradedReady(),
            AttentionFixtures.staleReady(),
            AttentionFixtures.scopeKeptReady(),
            AttentionFixtures.readyWithElapsedChecksDeadline(),
            AttentionFixtures.publishedTaskReady(),
        ]

        nonisolated private static let maxDepth = 64
        nonisolated private static let maxElements = 5_000

        @Test(arguments: readyFixtures)
        func walkingTheWholeTreeCompletes(
            _ snapshot: Components.Schemas.AttentionItemSnapshot
        ) throws {
            let window = host(snapshot)
            defer {
                window.close()
                setAssistiveClientAttributes(false)
            }
            let root = try #require(window.contentView)

            var walk = Walk()
            try walk.visit(root, depth: 0)

            #expect(walk.labels > 0, "the walk read no labels on \(snapshot.item.id)")
        }

        @Test func walkingTheOutcomeListCompletes() throws {
            let snapshot = AttentionFixtures.publishedTaskReady()
            let timeline = try #require(
                RunFixtures.defaultTimelines().first { $0.run_id == RunFixtures.readyRunID })
            var loads: [String] = []
            let window = host(
                snapshot, expandedDisclosures: [.reviewHistory],
                runTimelines: .init(
                    timelines: [RunFixtures.readyRunID: timeline], runs: RunFixtures.defaultRuns(),
                    load: { loads.append($0) }))
            defer {
                window.close()
                setAssistiveClientAttributes(false)
            }
            let root = try #require(window.contentView)

            var walk = Walk()
            try walk.visit(root, depth: 0)

            #expect(
                walk.descriptions.contains {
                    $0.hasPrefix("Review History") && $0.contains("outcomes")
                })
            #expect(loads == [RunFixtures.readyRunID])
        }

        @Test func aCardThatDrawsNoOutcomeListLoadsNothing() throws {
            var snapshot = AttentionFixtures.fixture(type: .execution_failure)
            snapshot.item.subject = AttentionFixtures.publishedTaskReady().item.subject
            var loads: [String] = []
            let window = host(
                snapshot,
                runTimelines: .init(runs: RunFixtures.defaultRuns(), load: { loads.append($0) }))
            defer {
                window.close()
                setAssistiveClientAttributes(false)
            }
            #expect(loads.isEmpty)
        }

        @Test func theFailureFoldsReadTheirClosedLineThenTheirRows() throws {
            let now = Date.now
            var snapshot = AttentionFixtures.quotaFailure()
            snapshot.item.alternate_agents = UsageFixtures.alternateAgentOffers()
            func read(_ expanded: Set<DecisionDisclosure>) throws -> [String] {
                let window = host(
                    snapshot, expandedDisclosures: expanded, now: now,
                    usagePools: UsageFixtures.alternatesUsagePools(now: now))
                defer {
                    window.close()
                    setAssistiveClientAttributes(false)
                }
                var walk = Walk()
                try walk.visit(try #require(window.contentView), depth: 0)
                return walk.descriptions + walk.texts
            }
            func reads(_ spoken: [String], _ text: String) -> Bool {
                spoken.contains { $0.contains(text) }
            }

            let closed = try read([])
            #expect(
                closed.contains {
                    $0.hasPrefix("Run Details")
                        && $0.contains("invocation · harness · model · effort · enrollment · 5 more")
                })
            #expect(
                closed.contains {
                    $0.hasPrefix("Other Agents") && $0.contains("3 enrollments · 1 with quota left")
                })
            #expect(!reads(closed, "Isolation Class"))
            #expect(!reads(closed, UsageFixtures.staleEnrollmentID))

            let open = try read([.runDetails, .otherAgents])
            #expect(reads(open, "Isolation Class"))
            #expect(reads(open, UsageFixtures.staleEnrollmentID))
        }

        @Test(arguments: [
            (Components.Schemas.AttentionType.spec_approval, "Full Report"),
            (.review_dispute, "Source"),
        ])
        func aClosedQuoteFoldReadsWhatItHolds(
            _ type: Components.Schemas.AttentionType, label: String
        ) throws {
            let window = host(AttentionFixtures.fixture(type: type))
            defer {
                window.close()
                setAssistiveClientAttributes(false)
            }
            var walk = Walk()
            try walk.visit(try #require(window.contentView), depth: 0)

            #expect(walk.descriptions.contains { $0 == label || $0.hasPrefix("\(label), ") })
            for retired in ["Source and Original Report", "Source and Supporting Details"] {
                #expect(!(walk.descriptions + walk.texts).contains { $0.contains(retired) })
            }
        }

        nonisolated private static let closedFixtures: [Components.Schemas.AttentionItemSnapshot] = [
            AttentionFixtures.decidedReviewDispute(),
            AttentionFixtures.staleReady(),
            AttentionFixtures.closedByDaemon(
                AttentionFixtures.fixture(type: .spec_approval), id: "closed-spec_approval", cause: .superseded,
                after: 60, reason: "Superseded by version 2 of the specification."),
            AttentionFixtures.closedByDaemon(
                AttentionFixtures.fixture(type: .execution_failure), id: "closed-execution_failure", cause: .expired,
                after: 60, reason: "Expired when the task closed."),
        ]

        @Test(arguments: closedFixtures)
        func aClosedCardKeepsItsRequestAndOffersNoAction(
            _ snapshot: Components.Schemas.AttentionItemSnapshot
        ) throws {
            let window = host(snapshot, expandedDisclosures: [.originalRequest])
            defer {
                window.close()
                setAssistiveClientAttributes(false)
            }
            var walk = Walk()
            try walk.visit(try #require(window.contentView), depth: 0)
            let spoken = walk.descriptions + walk.texts

            #expect(spoken.contains { $0.contains(DecisionHeadline.originalRequest(snapshot.item)) })
            #expect(walk.buttons.contains { $0.hasPrefix("Original Request") })
            #expect(!spoken.contains { $0.hasPrefix("More decision actions") })
            for action in snapshot.item.requested_decision {
                #expect(!walk.buttons.contains(AttentionDisplay.label(action)))
            }
        }

        @Test func aFindingThatOpensWithAListIsStillRead() throws {
            var snapshot = AttentionFixtures.findingAdjudicationMarkdownMessages()
            let message = "- The retry drops the lock\n- The lock is never reacquired"
            var binding = try #require(snapshot.item.finding_adjudication?.value1)
            binding.proposals = Array(binding.proposals.prefix(1))
            binding.proposals[0].finding_message = message
            snapshot.item.finding_adjudication = .init(value1: binding)
            #expect(FindingPresentation(message: message).title == nil)
            let window = host(snapshot)
            defer {
                window.close()
                setAssistiveClientAttributes(false)
            }
            var walk = Walk()
            try walk.visit(try #require(window.contentView), depth: 0)

            #expect(walk.descriptions.contains { $0.contains(message) })
        }

        @Test func eachDisputedFindingSpeaksItsNumberOnce() throws {
            let dispute = AttentionFixtures.routedReviewDispute()
            let findings = try #require(dispute.item.review_dispute?.value1.findings)
            let several = try walk(dispute)
            #expect(
                several.headings.map(\.label).filter { $0.contains("P1, ") || $0.contains("P2, ") } == [
                    "Finding 1 of 2: P1, \(findings[0].message)", "Finding 2 of 2: P2, \(findings[1].message)",
                ])
            #expect(several.descriptions.count { $0.hasPrefix("Finding 1 of 2") } == 1)

            var single = dispute
            single.item.review_dispute?.value1.findings?.removeLast()
            #expect(try walk(single).headings.contains { $0.label == "P1, \(findings[0].message)" })
        }

        @Test(arguments: [
            ("A retry can apply the same update twice.", DynamicTypeSize.accessibility3),
            ("A retry can apply the same update twice.", .accessibility5),
            ("- The retry drops the lock\n- The lock is never reacquired", .large),
            ("- The retry drops the lock\n- The lock is never reacquired", .accessibility5),
        ])
        func aPriorityNeverPushesAFindingsTextOffTheFirstLine(message: String, size: DynamicTypeSize) throws {
            var dispute = AttentionFixtures.routedReviewDispute()
            dispute.item.review_dispute?.value1.findings?[0].message = message
            var adjudication = AttentionFixtures.findingAdjudicationMarkdownMessages()
            adjudication.item.finding_adjudication?.value1.proposals[0].finding_message = message

            let withPriority = try #require(
                try walk(dispute, dynamicTypeSize: size).headings.first { $0.label.hasSuffix(message) })
            let withoutPriority = try #require(
                try walk(adjudication, dynamicTypeSize: size).headings.first { $0.label.hasSuffix(message) })
            #expect(withoutPriority.height > 0)
            #expect(abs(withPriority.height - withoutPriority.height) < 1)
        }

        private func walk(
            _ snapshot: Components.Schemas.AttentionItemSnapshot, dynamicTypeSize: DynamicTypeSize = .large
        ) throws -> Walk {
            let window = host(snapshot, dynamicTypeSize: dynamicTypeSize)
            defer {
                window.close()
                setAssistiveClientAttributes(false)
            }
            var walk = Walk()
            try walk.visit(try #require(window.contentView), depth: 0)
            return walk
        }

        private func host(
            _ snapshot: Components.Schemas.AttentionItemSnapshot,
            expandedDisclosures: Set<DecisionDisclosure> = [],
            now: Date = .now,
            usagePools: [Components.Schemas.UsagePoolSnapshot] = [],
            runTimelines: DecisionDetailView.RunTimelines = .init(),
            dynamicTypeSize: DynamicTypeSize = .large
        ) -> NSWindow {
            _ = FreesideFont.registration
            setAssistiveClientAttributes(true)
            let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
            store.replaceAll(with: [snapshot])
            let detail = DecisionDetailView(
                store: store, itemID: snapshot.item.id, expandedDisclosures: expandedDisclosures,
                now: now, usagePools: usagePools, runTimelines: runTimelines
            )
            .frame(width: 560, height: 900)
            .textSelection(.enabled)
            .dynamicTypeSize(dynamicTypeSize)

            let window = NSWindow(
                contentRect: CGRect(x: 0, y: 0, width: 560, height: 900),
                styleMask: [.titled], backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            window.contentView = NSHostingView(rootView: detail)
            window.contentView?.layoutSubtreeIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.2))
            window.contentView?.layoutSubtreeIfNeeded()
            return window
        }

        private func setAssistiveClientAttributes(_ on: Bool) {
            for name in ["AXEnhancedUserInterface", "AXManualAccessibility"] {
                NSApplication.shared.accessibilitySetValue(
                    on, forAttribute: NSAccessibility.Attribute(rawValue: name))
            }
        }

        private struct Walk {
            var seen = Set<ObjectIdentifier>()
            var labels = 0
            var descriptions: [String] = []
            var texts: [String] = []
            var buttons: [String] = []
            var headings: [(label: String, height: CGFloat)] = []

            mutating func visit(_ object: AnyObject, depth: Int) throws {
                guard seen.insert(ObjectIdentifier(object)).inserted else { return }
                try #require(depth <= maxDepth, "the accessibility tree is deeper than \(maxDepth)")
                try #require(
                    seen.count <= maxElements, "the accessibility tree has over \(maxElements) elements")
                guard let element = object as? NSObject else { return }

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

                if let label = value(.description) as? String, !label.isEmpty {
                    labels += 1
                    descriptions.append(label)
                    if value(.role) as? String == NSAccessibility.Role.button.rawValue { buttons.append(label) }
                    if value(.role) as? String == "AXHeading",
                        let frame = value(NSAccessibility.Attribute(rawValue: "AXFrame")) as? NSRect
                    {
                        headings.append((label, frame.height))
                    }
                }
                for attribute: NSAccessibility.Attribute in [.title, .value, .help, .role] {
                    if let text = value(attribute) as? String, attribute == .title || attribute == .value,
                        !text.isEmpty
                    {
                        texts.append(text)
                    }
                }
                for child in value(.children) as? [AnyObject] ?? [] {
                    try visit(child, depth: depth + 1)
                }
            }
        }
    }
#endif
