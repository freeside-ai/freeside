import Foundation
import Observation

@MainActor
@Observable
public final class NavigationModel {
    package enum ConclusionAdvanceResult: Equatable {
        case advanced
        case returnedToList
        case inboxClear
        case cancelled
    }

    public struct LaunchComposerRequest: Equatable {
        public let itemID: String
        public let composer: LaunchInputs.Composer
    }

    public enum Destination: Hashable {
        case automation(AutomationNotice)
        case attentionItem(String)
        case task(String)
        case run(taskID: String, runID: String)
        case workStatus
    }

    package enum DetailSurface: Equatable {
        case automation(AutomationNotice)
        case taskPage(taskID: String, leadingItemID: String?)
        case card(itemID: String)
        case run(taskID: String, runID: String)
        case workStatus
    }

    public private(set) var path: [Destination] {
        didSet {
            if path.last != linkedItemID.map(Destination.attentionItem) { linkedItemID = nil }
            if path.last != .workStatus, pageUnderWorkStatus != nil {
                pageUnderWorkStatus = nil
                abandonedPages += 1
            }
            if path.last != .workStatus { scopedTasksPushed = false }
        }
    }
    private var pageUnderWorkStatus: Page?
    package private(set) var abandonedPages = 0

    private struct Page {
        let path: [Destination]
        let linkedItemID: String?
        let listHasHeldLinkedItemTask: Bool
    }

    public private(set) var linkedItemID: String? {
        didSet {
            if linkedItemID != oldValue { listHasHeldLinkedItemTask = false }
        }
    }
    @ObservationIgnored private var listHasHeldLinkedItemTask = false
    public private(set) var linkOpenings = 0
    public var newTaskComposerPresented = false
    public var submissionRecoveryPresented = false
    public enum SettingsPage: String, CaseIterable, Hashable, Sendable {
        case general
        case agents
        case workflow
        case devices
        case notifications
        case daemon
        case systemHealth

        public var title: String {
            switch self {
            case .general: "General"
            case .agents: "Agents"
            case .workflow: "Workflow"
            case .devices: "Devices"
            case .notifications: "Notifications"
            case .daemon: "Daemon"
            case .systemHealth: "System Health"
            }
        }
    }

    public enum SettingsRoute: Hashable, Sendable {
        case list
        case pane(SettingsPage)
        case finding(String)

        var page: SettingsPage? {
            if case .pane(let page) = self { page } else { nil }
        }
    }

    public enum PhoneRoute: Hashable {
        case destination(Destination)
        case scopedTasks
        case usage
        case settings(SettingsRoute)
    }

    public private(set) var settingsPane: SettingsPage = .general
    public private(set) var settingsRoute: [SettingsRoute] = []
    public private(set) var settingsWindowRequested = false
    public private(set) var scopedTasksPushed = false
    public private(set) var usagePushed = false
    public private(set) var usageWindowRequested = false
    public private(set) var launchComposer: LaunchComposerRequest?
    public private(set) var slotWaitersRequest: String?
    public private(set) var operatorNavigationRevision = 0

    package struct LinkArrival {
        fileprivate let revision: Int
        fileprivate let order: Int
    }

    private struct HeldLink {
        let arrival: LinkArrival
        let show: () -> Void
    }

    @ObservationIgnored private var unsentWorkChecks: [UUID: () -> Bool] = [:]
    @ObservationIgnored private var linkArrivals = 0
    private var heldLink: HeldLink?

    public init(launchInputs: LaunchInputs) {
        path = []
        if case .attentionItem(let itemID)? = launchInputs.selection {
            launchComposer = launchInputs.composer.map {
                LaunchComposerRequest(itemID: itemID, composer: $0)
            }
            route(toLinkedItem: itemID)
        } else if let selection = launchInputs.selection {
            route(to: selection)
        }
        let launchPane: SettingsPage? =
            if launchInputs.devicesPresented {
                .devices
            } else if launchInputs.routingPresented {
                .agents
            } else if launchInputs.systemHealthPresented, !launchInputs.usagePresented {
                .systemHealth
            } else {
                nil
            }
        if let launchPane {
            settingsPane = launchPane
            settingsRoute = [.list, .pane(launchPane)]
            settingsWindowRequested = true
        } else if launchInputs.usagePresented {
            usagePushed = true
            usageWindowRequested = true
        }
    }

    package var showsWorkStatus: Bool { path.last == .workStatus }

    package var pagePath: [Destination] { pageUnderWorkStatus?.path ?? path }

    public var attentionSelection: String? {
        if case .attentionItem(let itemID)? = path.first { itemID } else { nil }
    }

    public var taskSelection: String? {
        if case .task(let taskID)? = path.first { taskID } else { nil }
    }

    public var runSelection: String? {
        if case .run(_, let runID)? = path.last { runID } else { nil }
    }

    public var earlierCardSelection: String? {
        guard path.count > 1, case .attentionItem(let itemID)? = path.last else { return nil }
        return itemID
    }

    package static func surface(for destination: Destination, in list: UnifiedList) -> DetailSurface {
        switch destination {
        case .automation(let notice): .automation(notice)
        case .attentionItem(let itemID):
            list.taskID(ofItem: itemID).map { .taskPage(taskID: $0, leadingItemID: itemID) }
                ?? .card(itemID: itemID)
        case .task(let taskID):
            .taskPage(taskID: taskID, leadingItemID: nil)
        case .run(let taskID, let runID):
            .run(taskID: taskID, runID: runID)
        case .workStatus:
            .workStatus
        }
    }

    package func detailSurface(in list: UnifiedList) -> DetailSurface? {
        path.last.map { Self.surface(for: $0, in: list) }
    }

    public var phoneRoute: [PhoneRoute] {
        path.map(PhoneRoute.destination) + (scopedTasksPushed ? [.scopedTasks] : []) + (usagePushed ? [.usage] : [])
            + settingsRoute.map(PhoneRoute.settings)
    }

    public func setPhoneRoute(_ route: [PhoneRoute]) {
        let destinations = route.prefix { if case .destination = $0 { true } else { false } }
        setPath(destinations.compactMap { if case .destination(let d) = $0 { d } else { nil } })
        var pages = route.dropFirst(destinations.count)
        let scoped = pages.first == .scopedTasks
        if scoped { pages = pages.dropFirst() }
        setScopedTasksPushed(scoped && showsWorkStatus)
        setUsagePushed(pages.first == .usage)
        setSettingsRoute(pages.compactMap { if case .settings(let step) = $0 { step } else { nil } })
    }

    public func showScopedTasks() {
        guard showsWorkStatus else { return }
        setScopedTasksPushed(true)
    }

    public func closeScopedTasks() {
        setScopedTasksPushed(false)
    }

    private func setScopedTasksPushed(_ pushed: Bool) {
        guard scopedTasksPushed != pushed else { return }
        operatorNavigationRevision += 1
        scopedTasksPushed = pushed
    }

    public func openUsage() {
        setSettingsRoute([])
        setUsagePushed(true)
    }

    private func setUsagePushed(_ pushed: Bool) {
        guard usagePushed != pushed else { return }
        operatorNavigationRevision += 1
        usagePushed = pushed
    }

    public func consumeUsageWindowRequest() {
        usageWindowRequested = false
    }

    package private(set) var targetPool: String?
    package private(set) var poolScrollRequest = 0

    package func clearTargetPool() {
        targetPool = nil
    }

    package func openPoolLimits(_ pool: String) {
        guard !pool.isEmpty else { return }
        pushSettingsPane(.agents)
        settingsPane = .agents
        targetPool = pool
        poolScrollRequest += 1
        settingsWindowRequested = true
    }

    public func openSettings() {
        targetPool = nil
        setSettingsRoute([.list])
    }

    public func selectSettingsPane(_ page: SettingsPage) {
        targetPool = nil
        settingsPane = page
        if case .finding? = settingsRoute.last { settingsRoute.removeLast() }
    }

    public func pushSettingsPane(_ page: SettingsPage) {
        setSettingsRoute([.list, .pane(page)])
    }

    public func setSettingsRoute(_ route: [SettingsRoute]) {
        guard settingsRoute != route else { return }
        targetPool = nil
        operatorNavigationRevision += 1
        settingsRoute = route
        if let page = route.reversed().lazy.compactMap(\.page).first { settingsPane = page }
    }

    public func openFinding(_ itemID: String) {
        openSystemHealth(finding: itemID)
    }

    public func openSystemHealth(finding itemID: String? = nil) {
        setSettingsRoute([.list, .pane(.systemHealth)] + (itemID.map { [.finding($0)] } ?? []))
        settingsPane = .systemHealth
    }

    public func closeFinding() {
        guard case .finding? = settingsRoute.last else { return }
        setSettingsRoute(Array(settingsRoute.dropLast()))
    }

    public var settingsFinding: String? {
        if case .finding(let itemID)? = settingsRoute.last { itemID } else { nil }
    }

    public func returnToList() {
        setSettingsRoute([])
        setUsagePushed(false)
    }

    public func consumeSettingsWindowRequest() {
        settingsWindowRequested = false
    }

    public func showSlotWaiters(pool: String) {
        returnToList()
        slotWaitersRequest = pool
    }

    public func consumeSlotWaitersRequest() {
        slotWaitersRequest = nil
    }

    public func launchComposer(for itemID: String) -> LaunchInputs.Composer? {
        launchComposer?.itemID == itemID ? launchComposer?.composer : nil
    }

    public func consumeLaunchComposer() {
        launchComposer = nil
    }

    public func route(to destination: Destination) {
        operatorNavigationRevision += 1
        if destination == .workStatus, !showsWorkStatus {
            pageUnderWorkStatus = Page(
                path: path, linkedItemID: linkedItemID, listHasHeldLinkedItemTask: listHasHeldLinkedItemTask)
        }
        path = Self.route(to: destination)
        scopedTasksPushed = false
        usagePushed = false
        settingsRoute = []
    }

    private static func route(to destination: Destination) -> [Destination] {
        if case .run(let taskID, _) = destination {
            return [.task(taskID), destination]
        }
        return [destination]
    }

    package func leaveWorkStatus(in coordinator: SyncCoordinator) {
        guard showsWorkStatus else { return }
        guard let page = pageUnderWorkStatus,
            let filters = Self.filtersKeeping(page.path, in: coordinator)
        else {
            setPath([])
            return
        }
        coordinator.store.applyListFilters(filters)
        pageUnderWorkStatus = nil
        setPath(page.path)
        linkedItemID = page.linkedItemID
        listHasHeldLinkedItemTask = page.listHasHeldLinkedItemTask
        guard coordinator.store.loadState == .loaded else { return }
        repairSelection(in: coordinator.unifiedList)
    }

    private static func filtersKeeping(
        _ path: [Destination], in coordinator: SyncCoordinator
    ) -> UnifiedList.Filters? {
        let store = coordinator.store
        let selection: UnifiedSelection? =
            switch path.first {
            case .attentionItem(let itemID):
                coordinator.unifiedList.selection(attentionItemID: itemID, taskID: nil)
            case .task(let taskID): .task(taskID)
            case .run, .workStatus, .automation, nil: nil
            }
        let current = UnifiedList.Filters(
            projectID: store.projectID, narrowing: store.narrowing, keptSelection: selection)
        let shown = UnifiedList.filters(
            current, showing: selection, open: store.openSnapshots, closed: store.closedSnapshots,
            tasks: coordinator.tasks, runs: coordinator.runs, taskTimelines: coordinator.taskTimelinesByTaskID)
        guard shown.projectID == current.projectID, shown.narrowing == current.narrowing else { return nil }
        return shown
    }

    public func openRun(taskID: String, runID: String) {
        setPath(Array(path.prefix(1)) + [.run(taskID: taskID, runID: runID)])
    }

    public func openEarlierCard(itemID: String) {
        setPath(Array(path.prefix(1)) + [.attentionItem(itemID)])
    }

    public func closeEarlierCard() {
        guard earlierCardSelection != nil else { return }
        setPath(Array(path.dropLast()))
    }

    public func route(toLinkedItem itemID: String) {
        route(to: .attentionItem(itemID))
        linkedItemID = itemID
        linkOpenings += 1
    }

    public func setPath(_ path: [Destination]) {
        guard self.path != path else { return }
        operatorNavigationRevision += 1
        self.path = path
    }

    public func select(_ destination: Destination?) {
        guard path.first != destination else { return }
        setPath(destination.map(Self.route(to:)) ?? [])
    }

    package func holdsCard(in list: UnifiedList) -> Bool {
        let held = [path.first, earlierCardSelection.map(Destination.attentionItem)].compactMap { $0 }
        return held.contains { destination in
            switch Self.surface(for: destination, in: list) {
            case .card: true
            case .taskPage(_, let leadingItemID): leadingItemID != nil
            case .run, .workStatus, .automation: false
            }
        }
    }

    public func closeRun() {
        guard runSelection != nil else { return }
        setPath(Array(path.dropLast()))
    }

    package func recordOperatorNavigation() {
        operatorNavigationRevision += 1
    }

    package var holdsLink: Bool { heldLink?.arrival.revision == operatorNavigationRevision }

    package func linkArrived() -> LinkArrival {
        linkArrivals += 1
        return LinkArrival(revision: operatorNavigationRevision, order: linkArrivals)
    }

    package func holdLinks(for sheet: UUID, whileUnsent hasUnsentWork: @escaping () -> Bool) {
        unsentWorkChecks[sheet] = hasUnsentWork
    }

    package func stopHoldingLinks(for sheet: UUID) {
        unsentWorkChecks[sheet] = nil
    }

    package func showHeldLink() {
        guard let link = heldLink else { return }
        heldLink = nil
        showLink(link.arrival, link.show)
    }

    package func showLink(_ arrival: LinkArrival, _ show: @escaping () -> Void) {
        guard operatorNavigationRevision == arrival.revision else { return }
        if let heldLink, heldLink.arrival.order > arrival.order { return }
        if unsentWorkChecks.values.contains(where: { $0() }) {
            heldLink = HeldLink(arrival: arrival, show: show)
        } else {
            heldLink = nil
            show()
        }
    }

    package func advanceAfterConclusion(
        itemID: String,
        expectedOperatorNavigationRevision: Int,
        advancesToNextItem: Bool,
        list: UnifiedList
    ) -> ConclusionAdvanceResult {
        let taskID = list.taskID(ofItem: itemID)
        let selected = list.selection(attentionItemID: attentionSelection, taskID: taskSelection)
        guard operatorNavigationRevision == expectedOperatorNavigationRevision,
            path.isEmpty || path == [.attentionItem(itemID)]
                || taskID.map({ selected == .task($0) }) == true
        else {
            return .cancelled
        }
        let nextItemID = list.nextOpenItemID(excluding: itemID)
        if advancesToNextItem, let nextItemID {
            route(to: .attentionItem(nextItemID))
            return .advanced
        }
        if let taskID, list.holds(.task(taskID)) {
            let sibling = list.nextOpenItemID(inTask: taskID, excluding: itemID)
            path = [sibling.map(Destination.attentionItem) ?? .task(taskID)]
            return .returnedToList
        }
        if list.holds(.item(itemID)) {
            path = [.attentionItem(itemID)]
            return .returnedToList
        }
        path = []
        return nextItemID == nil
            && !list.needsYou.contains(where: { if case .automation = $0.id { true } else { false } })
            ? .inboxClear : .returnedToList
    }

    package func moveAttentionSelection(by offset: Int, list: UnifiedList) {
        if let row = step(by: offset, along: list.needsYou, list: list) {
            route(to: row.destination)
        }
    }

    package func moveSelection(by offset: Int, along rows: [UnifiedRow], list: UnifiedList) {
        if let row = step(by: offset, along: rows, list: list) {
            select(row.destination)
        }
    }

    package func selection(in list: UnifiedList) -> UnifiedSelection? {
        if case .automation(let notice) = path.first { return .automation(notice) }
        return list.selection(attentionItemID: attentionSelection, taskID: taskSelection)
    }

    private func step(by offset: Int, along rows: [UnifiedRow], list: UnifiedList) -> UnifiedRow? {
        guard !rows.isEmpty else { return nil }
        let selected = selection(in: list)
        guard let currentIndex = rows.firstIndex(where: { $0.id == selected }) else {
            return offset < 0 ? rows.last : rows.first
        }
        return rows[min(max(currentIndex + offset, 0), rows.count - 1)]
    }

    public func moveAttentionSelection(by offset: Int, coordinator: SyncCoordinator) {
        moveAttentionSelection(by: offset, list: coordinator.unifiedList)
    }

    package func noteLinkedItem(in list: UnifiedList) {
        guard let linkedItemID, list.taskID(ofItem: linkedItemID) != nil else { return }
        listHasHeldLinkedItemTask = true
    }

    package func repairSelection(in list: UnifiedList, previouslyOpen: Set<String> = []) {
        noteLinkedItem(in: list)
        switch path.first {
        case .attentionItem(let itemID):
            guard !list.isFinding(itemID: itemID) else { return }
            if itemID == linkedItemID {
                if listHasHeldLinkedItemTask, list.taskID(ofItem: itemID) == nil { path = [] }
                return
            }
            guard let row = list.selection(attentionItemID: itemID, taskID: nil), list.holds(row) else {
                path = []
                return
            }
            if case .task(let taskID) = row, !list.isOpen(itemID: itemID), previouslyOpen.contains(itemID) {
                let sibling = list.nextOpenItemID(inTask: taskID, excluding: itemID)
                path = [sibling.map(Destination.attentionItem) ?? .task(taskID)] + path.dropFirst()
            }
        case .task(let taskID):
            guard list.holds(.task(taskID)) else {
                path = []
                return
            }
        case .automation(let notice):
            if !list.holds(.automation(notice)) { path = [] }
        case .run, .workStatus, nil:
            break
        }
    }
}
