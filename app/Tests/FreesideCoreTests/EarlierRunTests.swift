import Foundation
import FreesideAPI
import Testing

@testable import FreesideCore

#if os(macOS)
    import AppKit
    import FreesideModel
    import FreesideTestSupport
    import SwiftUI
#endif

@Suite struct EarlierRunTests {
    @Test func aDayStartsWhereTheReadersCalendarTurnsAndAnUndatedRowKeepsTheDay() throws {
        let newYork = try #require(TimeZone(identifier: "America/New_York"))
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = newYork
        func at(_ day: Int, _ hour: Int) throws -> Date {
            var utc = Calendar(identifier: .gregorian)
            utc.timeZone = .gmt
            return try #require(utc.date(from: DateComponents(year: 2026, month: 8, day: day, hour: hour)))
        }
        func row(_ recordedAt: Date?) -> TimelineRail.Row {
            .init(kind: .event, label: "Run started", recordedAt: recordedAt)
        }
        let rows = [row(try at(14, 3)), row(nil), row(try at(13, 20)), row(try at(13, 3))]

        #expect(
            TimelineRail.dayStarts(rows, calendar: calendar) == [rows[0].recordedAt, nil, nil, rows[3].recordedAt])
        calendar.timeZone = .gmt
        #expect(
            TimelineRail.dayStarts(rows, calendar: calendar) == [
                rows[0].recordedAt, nil, rows[2].recordedAt, nil,
            ])
        #expect(
            TimelineRail.spokenLabel(
                rows[1], showsExplanation: true, now: try at(14, 4), locale: Locale(identifier: "en_US"),
                timeZone: newYork) == "Run started, Date not recorded")
    }

    @Test func aRunsFactsNameItsSuccessorAndSayWhatWasNotRecorded() throws {
        let history = TaskFixtures.taskStrip().history
        var run = try #require(
            history.sections.flatMap(\.runs).first { $0.run_id == RunFixtures.taskStripFirstRunID })
        let start = RunFixtures.taskStripInstant(minute: 31)
        let last = RunFixtures.taskStripInstant(minute: 140)
        run.clocks = nil
        let finished = TaskTimelinePresentation.runFacts(
            run, in: history, outcome: "Failed", span: DateInterval(start: start, end: last), finished: true)
        #expect(
            finished == [
                .init(label: "Outcome", value: .text("Failed")),
                .init(label: "Started", value: .instant(start)),
                .init(label: "Last Recorded", value: .instant(last)),
                .init(
                    label: "Superseded By",
                    value: .run(id: RunFixtures.taskStripRetryRunID, title: "Implementation · Attempt 2")),
            ])

        run.superseded_by = "run-not-in-this-history"
        let unrecorded = TaskTimelinePresentation.runFacts(
            run, in: history, outcome: nil, span: nil, finished: false)
        #expect(
            unrecorded == [
                .init(label: "Outcome", value: .text("Not recorded")),
                .init(label: "Started", value: .text("Not recorded")),
                .init(label: "Ended", value: .text("Not recorded")),
                .init(
                    label: "Superseded By", value: .text(ShortIdentifier.short("run-not-in-this-history"))),
            ])
    }
}

#if os(macOS)
    @Suite(.serialized, .needsWindowServerSession) @MainActor struct EarlierRunNavigationTests {
        private static let runID = RunFixtures.taskStripFirstRunID
        private static let currentRunID = RunFixtures.taskStripRetryRunID

        @Test func anEarlierRunOpensItsOwnTranscriptAndReturnsToItsOpenRow() async throws {
            let app = try await HostedApp()
            defer { app.close() }
            let row = "Implementation · Attempt 1"
            let history = "Open detailed run history for Implementation · Attempt 1"
            try await app.expect(row)
            #expect(!app.shows(history))

            try await app.press(row)
            try await app.expect(history)
            try await app.scrollToTop(history)
            let place = try #require(app.placeInPage(history))
            try await app.press(history)
            #expect(app.detail == .run(taskID: app.taskID, runID: Self.runID))

            try await app.press("Open Transcript")
            await app.settle { app.labels(inSheet: true).contains("Implementation · Round 2") }
            #expect(app.labels(inSheet: true).contains("Implementation · Round 2"))
            if let sheet = app.window.attachedSheet { app.window.endSheet(sheet) }
            #expect(app.detail == .run(taskID: app.taskID, runID: Self.runID))

            try await app.press("Back to Task")
            #expect(app.detail == .taskPage(taskID: app.taskID, leadingItemID: nil))
            try await app.expect(history)
            let returns = { app.placeInPage(history).map { abs($0.minY - place.minY) < app.rowHeight } == true }
            await app.settle(until: returns)
            #expect(returns(), "left at \(place), returned to \(String(describing: app.placeInPage(history)))")
        }

        @MainActor private final class HostedApp {
            let taskID: String
            let rowHeight: CGFloat = 60
            let window: NSWindow
            private let host: NSHostingView<FreesideRootView>
            private let navigation = NavigationModel(launchInputs: .standard())
            private let coordinator: SyncCoordinator

            init() async throws {
                let strip = TaskFixtures.taskStrip()
                taskID = strip.task.task.id
                let timelines = RunFixtures.taskStripTimelines().map { timeline in
                    var timeline = timeline
                    guard let run = strip.runs.first(where: { $0.run.id == timeline.run_id })?.run else {
                        return timeline
                    }
                    let isCurrent = run.id == currentRunID
                    timeline.invocations = run.stages.flatMap(\.attempts).map { attempt in
                        .init(
                            invocation_id: attempt.invocation_id, run_id: run.id,
                            status: isCurrent ? .running : .failed, live: isCurrent, observed_at: timeline.as_of)
                    }
                    return timeline
                }
                let server = MockServer(
                    items: [], conversations: [], runs: strip.runs, tasks: [strip.task], schedules: [],
                    timelines: timelines, taskTimelines: [strip.history])
                let credentials = InMemoryCredentialStore()
                try credentials.save(
                    try #require(
                        DeviceCredential(
                            deviceID: "device-1", token: testDeviceToken(for: "device-1"), ntfySubscription: .mock)))
                let session = AppSession(
                    client: APIClientFactory.mock(server: server), credentials: credentials,
                    cache: InMemoryCacheStore(), cacheRoot: nil)
                guard case .ready(let coordinator) = session.phase else {
                    preconditionFailure("A paired session opens ready")
                }
                self.coordinator = coordinator
                navigation.route(to: .task(taskID))
                host = NSHostingView(rootView: FreesideRootView(session: session, navigation: navigation))
                window = NSWindow(
                    contentRect: CGRect(x: 0, y: 0, width: 1_440, height: 420), styleMask: [.titled],
                    backing: .buffered, defer: false)
                window.isReleasedWhenClosed = false
                window.contentView = host
                window.makeKeyAndOrderFront(nil)
                Self.setAssistiveClient(true)
                await coordinator.bootstrap()
                let runIDs = [runID, currentRunID]
                await settle { runIDs.allSatisfy { coordinator.timelineLoadStates[$0] == .loaded } }
                try #require(runIDs.allSatisfy { coordinator.timelineLoadStates[$0] == .loaded })
            }

            var detail: NavigationModel.DetailSurface? {
                navigation.detailSurface(in: coordinator.unifiedList)
            }

            func close() {
                TaskTimelineDisclosurePreferences.shared.setExpanded(false, .runRow(runID), taskID: taskID)
                Self.setAssistiveClient(false)
                if let sheet = window.attachedSheet { window.endSheet(sheet) }
                window.close()
            }

            func settle(until condition: () -> Bool) async {
                for _ in 0..<200 {
                    if condition() { return }
                    try? await Task.sleep(for: .milliseconds(30))
                }
            }

            func shows(_ label: String) -> Bool { find(label) != nil }

            func expect(_ label: String) async throws {
                await settle { shows(label) }
                try #require(shows(label), "\(label) is not shown; the page shows \(labels())")
            }

            func press(_ label: String) async throws {
                let action = NSSelectorFromString("accessibilityPerformPress")
                typealias Press = @convention(c) (AnyObject, Selector) -> Bool
                var pressed = false
                await settle {
                    guard let element = find(label), element.responds(to: action) else { return false }
                    pressed = unsafeBitCast(element.method(for: action), to: Press.self)(element, action)
                    return pressed
                }
                try #require(pressed, "\(label) could not be pressed; the page shows \(labels())")
            }

            func labels(inSheet: Bool = false) -> [String] {
                elements(inSheet: inSheet).flatMap(\.labels)
            }

            func frame(_ label: String) -> CGRect? {
                guard let element = find(label), element.responds(to: NSSelectorFromString("accessibilityFrame"))
                else { return nil }
                return (element.value(forKey: "accessibilityFrame") as? NSValue)?.rectValue
            }

            func placeInPage(_ label: String) -> CGRect? {
                guard let clip = page?.contentView, let frame = frame(label), !frame.isEmpty else { return nil }
                let viewport = window.convertToScreen(clip.convert(clip.bounds, to: nil))
                guard viewport.contains(frame) else { return nil }
                return frame.offsetBy(dx: -viewport.minX, dy: -viewport.maxY)
            }

            private var page: NSScrollView? {
                func all(_ view: NSView) -> [NSScrollView] {
                    ((view as? NSScrollView).map { [$0] } ?? []) + view.subviews.flatMap(all)
                }
                return all(host).max { $0.contentView.bounds.width < $1.contentView.bounds.width }
            }

            func scrollToTop(_ label: String) async throws {
                let page = try #require(page)
                let start = try #require(frame(label))
                let distance = window.frame.maxY - 150 - start.maxY
                page.contentView.scroll(to: NSPoint(x: 0, y: page.contentView.bounds.minY + distance))
                page.reflectScrolledClipView(page.contentView)
                await settle { frame(label).map { abs($0.minY - start.minY - distance) < 2 } == true }
            }

            private func find(_ label: String) -> NSObject? {
                elements().first { $0.labels.contains(label) }?.element
            }

            private func elements(inSheet: Bool = false) -> [(element: NSObject, labels: [String])] {
                var seen = Set<ObjectIdentifier>()
                var found: [(NSObject, [String])] = []
                func visit(_ object: AnyObject) {
                    guard seen.insert(ObjectIdentifier(object)).inserted, seen.count < 5_000,
                        let element = object as? NSObject
                    else { return }
                    found.append(
                        (
                            element,
                            [NSAccessibility.Attribute.description, .title, .value]
                                .compactMap { Self.value($0, of: element) as? String }
                        ))
                    (Self.value(.children, of: element) as? [AnyObject] ?? []).forEach(visit)
                }
                if let root = inSheet ? window.attachedSheet?.contentView : host { visit(root) }
                return found
            }

            private static func value(_ attribute: NSAccessibility.Attribute, of element: NSObject) -> Any? {
                let read = NSSelectorFromString("_accessibilityValueForAttribute:clientError:")
                guard element.responds(to: read), let implementation = element.method(for: read) else { return nil }
                typealias ClientRead =
                    @convention(c) (AnyObject, Selector, NSString, UnsafeMutablePointer<Int32>?)
                    -> Unmanaged<AnyObject>?
                var clientError: Int32 = 0
                return unsafeBitCast(implementation, to: ClientRead.self)(
                    element, read, attribute.rawValue as NSString, &clientError)?.takeUnretainedValue()
            }

            private static func setAssistiveClient(_ on: Bool) {
                for name in ["AXEnhancedUserInterface", "AXManualAccessibility"] {
                    NSApplication.shared.accessibilitySetValue(
                        on, forAttribute: NSAccessibility.Attribute(rawValue: name))
                }
            }
        }
    }
#endif
