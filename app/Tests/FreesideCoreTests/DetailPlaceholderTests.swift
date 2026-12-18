#if os(macOS)
    import AppKit
    import FreesideAPI
    import FreesideTestSupport
    import SwiftUI
    import Testing

    @testable import FreesideCore
    @testable import FreesideModel

    @Suite(.serialized) @MainActor struct DetailPlaceholderTests {
        @Test func nothingRoutedAsksForATask() async throws {
            let lines = try await mountedLines(showsInboxClearResult: false) { $0.contains("Choose a task") }
            #expect(lines.contains("Choose a task"))
            #expect(lines.contains("Open a task in the sidebar to read its progress, decisions, and history."))
            #expect(!lines.contains("You're caught up"))
        }

        @Test func theInboxClearResultKeepsItsOwnLines() async throws {
            let lines = try await mountedLines(showsInboxClearResult: true, server: MockServer(items: [])) {
                $0.contains("No decisions waiting")
            }
            #expect(lines.contains("No decisions waiting"))
            #expect(!lines.contains("Choose a task"))
        }

        @Test func aBlockingFindingLeavesTheInboxClearResultStanding() async throws {
            let finding = AttentionFixtures.blockingSystemHealth()
            var synced = false
            let lines = try await mountedLines(
                showsInboxClearResult: true, server: MockServer(items: [finding]),
                afterMount: { session in
                    guard case .ready(let coordinator) = session.phase else { return }
                    await coordinator.bootstrap()
                    synced =
                        coordinator.store.snapshotsByID[finding.item.id] != nil
                        && coordinator.unattendedOperation?.admission == .stopped
                },
                until: { $0.contains("No decisions waiting") })
            #expect(synced)
            #expect(lines.contains("No decisions waiting"))
            #expect(!lines.contains("Choose a task"))
        }

        @Test func aNeedsYouRowArrivingClearsTheInboxClearResult() async throws {
            let question = AttentionFixtures.fixture(type: .agent_question)
            let lines = try await mountedLines(
                showsInboxClearResult: true, server: MockServer(items: [question]),
                afterMount: { session in
                    guard case .ready(let coordinator) = session.phase else { return }
                    await coordinator.bootstrap()
                },
                until: { $0.contains("Choose a task") })
            #expect(lines.contains("Choose a task"))
            #expect(!lines.contains("You're caught up"))
        }

        @Test func aDaemonFloorAboveTheAppReplacesTheInboxWithTheRefusalScreen() async throws {
            let level = APIContract.compatibilityLevel
            let server = MockServer()
            let incompatibility = DaemonIncompatibility.appBelowFloor(floor: level + 1, daemonVersion: "mock")
            let words = CompatibilityWords(incompatibility: incompatibility, platform: .mac, appLevel: level)
            var freshness: InboxStore.Freshness?
            let lines = try await mountedLines(
                showsInboxClearResult: false, server: server,
                afterMount: { session in
                    guard case .ready(let coordinator) = session.phase else { return }
                    await server.setHealthCompatibility(level: level + 2, floor: level + 1)
                    await coordinator.refresh()
                    freshness = coordinator.store.freshness
                },
                until: { $0.contains(words.command) })
            #expect(freshness == .incompatible(incompatibility))
            #expect(lines.contains(words.command))
            #expect(!lines.contains("Choose a task"))
        }

        @Test(.needsWindowServerSession)
        func anEmptyDetailAndItsStandingNoticesKeepAShortWindowItsSize() async throws {
            let (session, window, host) = try shortWindow()
            defer { window.close() }
            func expectTheSameSize(after state: String) {
                let minimum = host.fittingSize.height
                let height = window.frame.height
                #expect(minimum < 300, "minimum \(minimum) after \(state)")
                #expect(height < 600, "height \(height) after \(state)")
            }
            guard case .ready(let coordinator) = session.phase else {
                Issue.record("The session never became ready")
                return
            }

            var offlineTitle: NSView?
            func expectLines(_ expected: [String], absent: [String] = [], after state: String) async throws {
                func met(_ lines: [String]) -> Bool {
                    expected.allSatisfy(lines.contains) && !absent.contains(where: lines.contains)
                }
                let (lines, samples) = try await linesAwaitingTheMainActor(in: host, until: met)
                let seen =
                    "after \(state): \(samples) samples, window visible "
                    + "\(window.occlusionState.contains(.visible)), drawn \(Self.markers.filter(lines.contains))"
                    + (met(lines)
                        ? ""
                        : "; \(stalledLayers(in: window, host: host, coordinator: coordinator, offlineTitle: offlineTitle))")
                for line in expected { #expect(lines.contains(line), "\(line) missing \(seen)") }
                for line in absent { #expect(!lines.contains(line), "\(line) still drawn \(seen)") }
            }

            try await expectLines(["Choose a task", "Connecting to the daemon…"], after: "loading")
            expectTheSameSize(after: "loading")
            coordinator.store.publish(.unreachable)
            try await expectLines(
                ["Can't reach the daemon", "Choose a task", "Daemon Unreachable"], after: "failing to connect")
            offlineTitle = selectableView(carrying: "Daemon Unreachable", in: host)
            expectTheSameSize(after: "failing to connect")
            await coordinator.bootstrap()
            #expect(coordinator.store.freshness == .fresh)
            #expect(coordinator.unattendedOperation?.admission == .stopped)
            try await expectLines(
                ["All Projects", "Unattended Work Stopped"], absent: ["Daemon Unreachable"], after: "the first sync")
            expectTheSameSize(after: "the first sync")
        }

        @Test(.needsWindowServerSession)
        func anEmptyDetailTallerThanItsWindowScrolls() async throws {
            let (session, window, host) = try shortWindow()
            defer { window.close() }
            guard case .ready(let coordinator) = session.phase else {
                Issue.record("The session never became ready")
                return
            }
            let title = "This device is no longer paired"
            func scrollingDetail() -> NSScrollView? {
                scrollViews(in: host).first { $0.documentView.map { mountedText(in: $0).contains(title) } ?? false }
            }
            coordinator.store.publish(.unauthenticated)
            #expect(settledLines(in: host) { $0.contains(title) }.contains(title))
            #expect(scrollingDetail() == nil)

            window.setContentSize(CGSize(width: 1_440, height: 220))
            _ = settledLines(in: host) { _ in scrollingDetail() != nil }
            let scroll = try #require(scrollingDetail())
            let document = try #require(scroll.documentView)
            #expect(document.frame.height > scroll.contentView.bounds.height)
        }

        @Test func aDetailColumnMountedOnceRedrawsItsNoticesFromTheCoordinator() async throws {
            try await expectAMountedColumnFollowsItsCoordinator { $0 }
        }

        @Test func aDetailColumnHeldAtOneTickRedrawsItsNoticesFromTheCoordinator() async throws {
            let tick = Date()
            try await expectAMountedColumnFollowsItsCoordinator { $0.column(at: tick) }
        }

        @Test func aNoticeMovingToTheTopKeepsItsOwnTitleView() async throws {
            guard let (coordinator, window, host) = try liveColumn({ $0 }) else { return }
            defer { window.close() }
            coordinator.promptHistory.saveWarning = "The disk is full."
            let offlineLines = try await linesAwaitingTheMainActor(in: host) {
                $0.contains("Daemon Unreachable") && $0.contains("Prompt History Wasn't Saved")
            }
            #expect(offlineLines.lines.contains("Daemon Unreachable"))
            let offline = try #require(selectableView(carrying: "Daemon Unreachable", in: host))
            let heldHistory = try #require(selectableView(carrying: "Prompt History Wasn't Saved", in: host))
            coordinator.store.publish(.fresh)
            let recovered = try await linesAwaitingTheMainActor(in: host) { !$0.contains("Daemon Unreachable") }
            #expect(recovered.lines.contains("Prompt History Wasn't Saved"))
            #expect(!recovered.lines.contains("Daemon Unreachable"))
            let history = try #require(selectableView(carrying: "Prompt History Wasn't Saved", in: host))
            #expect(history !== offline, "the history notice took over the offline notice's title view")
            #expect(history === heldHistory, "the history notice lost its own title view when it moved to the top")
        }

        @Test func panesOutsideAScrollViewKeepAWindowShort() throws {
            func minimumHeight(_ view: some View) -> CGFloat {
                NSHostingController(rootView: view).sizeThatFits(in: .zero).height
            }
            for seat in [UnavailableStateView.Seat.pane, .detailColumn] {
                #expect(
                    minimumHeight(
                        UnavailableStateView(
                            glyph: .tasks, title: "Tasks", description: "Select a task to inspect its history.",
                            seat: seat)) < 200)
            }
        }

        private func mountedLines(
            showsInboxClearResult: Bool, server: MockServer = MockServer(),
            afterMount: (AppSession) async -> Void = { _ in }, until done: ([String]) -> Bool
        ) async throws -> [String] {
            let (session, root) = try mockedRoot(showsInboxClearResult: showsInboxClearResult, server: server)
            let host = NSHostingView(rootView: root)
            let window = NSWindow(
                contentRect: CGRect(x: 0, y: 0, width: 1_440, height: 900), styleMask: [.borderless],
                backing: .buffered, defer: false)
            window.contentView = host
            host.layoutSubtreeIfNeeded()
            await afterMount(session)
            return withExtendedLifetime(window) { settledLines(in: host, until: done) }
        }

        private func shortWindow() throws -> (AppSession, NSWindow, NSView) {
            let (session, root) = try mockedRoot(showsInboxClearResult: false, server: MockServer())
            let host = NSHostingView(rootView: root)
            let window = NSWindow(
                contentRect: CGRect(x: 0, y: 0, width: 1_440, height: 420), styleMask: [.titled, .resizable],
                backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            window.contentView = host
            window.orderFront(nil)
            return (session, window, host)
        }

        private func scrollViews(in view: NSView) -> [NSScrollView] {
            ((view as? NSScrollView).map { [$0] } ?? []) + view.subviews.flatMap(scrollViews)
        }

        private func expectAMountedColumnFollowsItsCoordinator<Mounted: View>(
            _ mount: (StandingDetailColumn<Text>) -> Mounted
        ) async throws {
            guard let (coordinator, window, host) = try liveColumn(mount) else { return }
            defer { window.close() }

            let offline = try await linesAwaitingTheMainActor(in: host) { $0.contains("Daemon Unreachable") }
            #expect(offline.lines.contains("Daemon Unreachable"), "drawn \(offline.lines)")
            await coordinator.bootstrap()
            #expect(coordinator.store.freshness == .fresh)
            #expect(coordinator.unattendedOperation?.admission == .stopped)
            let synced = try await linesAwaitingTheMainActor(in: host) {
                $0.contains("Unattended Work Stopped") && !$0.contains("Daemon Unreachable")
            }
            #expect(
                synced.lines.contains("Unattended Work Stopped"), "\(synced.samples) samples, drawn \(synced.lines)")
            #expect(!synced.lines.contains("Daemon Unreachable"), "\(synced.samples) samples, drawn \(synced.lines)")
            #expect(synced.lines.contains("Choose a task"))
        }

        private func liveColumn<Mounted: View>(
            _ mount: (StandingDetailColumn<Text>) -> Mounted
        ) throws -> (SyncCoordinator, NSWindow, NSView)? {
            let session = try mockedSession(server: MockServer())
            guard case .ready(let coordinator) = session.phase else {
                Issue.record("The session never became ready")
                return nil
            }
            coordinator.store.publish(.unreachable)
            let column = StandingDetailColumn(
                notices: StandingNotices(
                    saveWarning: coordinator.promptHistory.saveWarning,
                    freshness: coordinator.store.freshness, lastUpdatedAt: coordinator.lastUpdatedAt,
                    operation: coordinator.unattendedOperation,
                    reason: { coordinator.store.openItemReason($0) }, onOpenSystemHealth: { _ in },
                    placement: .detailColumn)
            ) { _ in Text("Choose a task") }
            let host = NSHostingView(rootView: mount(column).textSelection(.enabled))
            let window = NSWindow(
                contentRect: CGRect(x: 0, y: 0, width: 1_000, height: 600), styleMask: [.borderless],
                backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            window.contentView = host
            return (coordinator, window, host)
        }

        private func mockedRoot(
            showsInboxClearResult: Bool, server: MockServer
        ) throws -> (AppSession, FreesideRootView) {
            let session = try mockedSession(server: server)
            let root = FreesideRootView(
                session: session, navigation: NavigationModel(launchInputs: .standard()),
                showsInboxClearResult: showsInboxClearResult)
            return (session, root)
        }

        private func mockedSession(server: MockServer) throws -> AppSession {
            let credentials = InMemoryCredentialStore()
            try credentials.save(
                try #require(
                    DeviceCredential(
                        deviceID: "device-1", token: testDeviceToken(for: "device-1"),
                        ntfySubscription: .mock)))
            return AppSession(
                client: APIClientFactory.mock(server: server), credentials: credentials,
                cache: InMemoryCacheStore(), cacheRoot: nil)
        }

        private func settledLines(in host: NSView, until done: ([String]) -> Bool) -> [String] {
            var lines: [String] = []
            let deadline = Date().addingTimeInterval(5)
            repeat {
                RunLoop.main.run(until: Date().addingTimeInterval(0.01))
                host.layoutSubtreeIfNeeded()
                lines = mountedText(in: host)
            } while !done(lines) && Date() < deadline
            return lines
        }

        private func linesAwaitingTheMainActor(
            in host: NSView, until done: ([String]) -> Bool
        ) async throws -> (lines: [String], samples: Int) {
            var lines: [String] = []
            var samples = 0
            let deadline = ContinuousClock.now.advanced(by: .seconds(5))
            repeat {
                try await Task.sleep(for: .milliseconds(10))
                host.layoutSubtreeIfNeeded()
                host.window?.displayIfNeeded()
                lines = mountedText(in: host)
                samples += 1
            } while !done(lines) && ContinuousClock.now < deadline
            return (lines, samples)
        }

        private static let markers = [
            "Connecting to the daemon…", "Can't reach the daemon", "All Projects", "Choose a task",
            "Daemon Unreachable", "Unattended Work Stopped", "Open Finding",
        ]
        private static let titleMarkers = ["Daemon Unreachable", "Unattended Work Stopped"]

        private func stalledLayers(
            in window: NSWindow, host: NSView, coordinator: SyncCoordinator, offlineTitle: NSView?
        ) -> String {
            let backing = StandingNotices(
                freshness: coordinator.store.freshness, lastUpdatedAt: coordinator.lastUpdatedAt,
                operation: coordinator.unattendedOperation, reason: { coordinator.store.openItemReason($0) },
                onOpenSystemHealth: { _ in }, placement: .detailColumn
            ).entries(at: .now).map(entryName)
            let admission = coordinator.unattendedOperation?.admission.rawValue ?? "none"
            let panes = splitPanes(in: host).map { pane in
                let drawn = Self.markers.filter(mountedText(in: pane).contains).joined(separator: ", ")
                return "\(Int(pane.frame.width))x\(Int(pane.frame.height))\(pane.isHidden ? " hidden" : ""): \(drawn)"
            }.joined(separator: " | ")
            let heldTitle =
                offlineTitle.map { view in
                    let drawing = Self.titleMarkers.first { $0 == ownText(of: view) } ?? "neither title"
                    let drawnOffline =
                        selectableView(carrying: "Daemon Unreachable", in: host).map {
                            $0 === view ? "drawn by that view" : "drawn by another view"
                        } ?? "not drawn"
                    return "offline title view draws \(drawing), in a window \(view.window != nil), "
                        + "Daemon Unreachable \(drawnOffline)"
                } ?? "no offline title view held"
            func titles() -> [String] { Self.titleMarkers.filter(mountedText(in: host).contains) }
            _ = host.fittingSize
            for pane in splitPanes(in: host) { pane.layoutSubtreeIfNeeded() }
            host.layoutSubtreeIfNeeded()
            let afterLayout = titles()
            window.display()
            let afterDisplay = titles()
            turnTheMainRunLoopOnce()
            host.layoutSubtreeIfNeeded()
            let afterRunLoop = titles()
            return
                "window.isVisible \(window.isVisible), model \(freshnessName(coordinator.store.freshness)) \(admission), "
                + "backing \(backing), panes [\(panes)], \(heldTitle), titles after fitting and pane layout "
                + "\(afterLayout), after display \(afterDisplay), after a run loop pass \(afterRunLoop)"
        }

        private func entryName(_ entry: StandingNotices.Entry) -> String {
            switch entry {
            case .connection: "connection"
            case .outOfDate: "out of date"
            case .stopped: "stopped"
            case .historyNotSaved: "history not saved"
            }
        }

        private func freshnessName(_ freshness: InboxStore.Freshness) -> String {
            switch freshness {
            case .unvalidated: "unvalidated"
            case .fresh: "fresh"
            case .unreachable: "unreachable"
            case .syncFailing: "sync failing"
            case .incompatible: "incompatible"
            case .unauthenticated: "unauthenticated"
            }
        }

        private func splitPanes(in view: NSView) -> [NSView] {
            if let split = view as? NSSplitView { return split.arrangedSubviews }
            return view.subviews.lazy.map(splitPanes).first { !$0.isEmpty } ?? []
        }

        private func turnTheMainRunLoopOnce() {
            RunLoop.main.run(mode: .default, before: .distantPast)
        }

        private func mountedText(in view: NSView) -> [String] {
            (ownText(of: view).map { [$0] } ?? []) + view.subviews.flatMap { mountedText(in: $0) }
        }

        private func selectableView(carrying text: String, in view: NSView) -> NSView? {
            ownText(of: view) == text
                ? view : view.subviews.lazy.compactMap { selectableView(carrying: text, in: $0) }.first
        }

        private func ownText(of view: NSView) -> String? {
            if let field = view as? NSTextField { return field.stringValue }
            guard view.accessibilityRole() == .staticText else { return nil }
            return view.accessibilityValue() as? String
        }
    }
#endif
