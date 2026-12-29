import Foundation
import FreesideAPI

package enum UnifiedSelection: Hashable, Sendable {
    case automation(AutomationNotice)
    case task(String)
    case item(String)
}

package struct UnifiedRow: Identifiable {
    package enum Content {
        case automation(AutomationNotice)
        case task(
            Components.Schemas.TaskSnapshot, openItems: [Components.Schemas.AttentionItemSnapshot])
        case item(Components.Schemas.AttentionItemSnapshot)
    }

    package let content: Content
    package let time: RowTime?

    package var id: UnifiedSelection {
        switch content {
        case .task(let snapshot, _): .task(snapshot.task.id)
        case .item(let snapshot): .item(snapshot.item.id)
        case .automation(let notice): .automation(notice)
        }
    }

    package var openItems: [Components.Schemas.AttentionItemSnapshot] {
        switch content {
        case .task(_, let openItems): openItems
        case .item(let snapshot): [snapshot]
        case .automation: []
        }
    }

    package var destination: NavigationModel.Destination {
        switch content {
        case .task(let snapshot, let openItems):
            openItems.first.map { .attentionItem($0.item.id) } ?? .task(snapshot.task.id)
        case .item(let snapshot):
            .attentionItem(snapshot.item.id)
        case .automation(let notice): .automation(notice)
        }
    }

    package var otherOpenDecisionCount: Int {
        switch content {
        case .task(_, let openItems): openItems.dropFirst().filter { $0.item.status == .open }.count
        case .item, .automation: 0
        }
    }

    package var soonestDeadlineItem: Components.Schemas.AttentionItem? {
        openItems.map(\.item).filter { $0.status == .open && $0.expires_when != nil }
            .min { ($0.expires_when ?? .distantFuture) < ($1.expires_when ?? .distantFuture) }
    }

    package static func moreDecisionsSpoken(_ count: Int) -> String {
        count == 1 ? "1 more decision" : "\(count) more decisions"
    }

    package var taskSnapshot: Components.Schemas.TaskSnapshot? {
        if case .task(let snapshot, _) = content { snapshot } else { nil }
    }

    fileprivate func endedLater(than other: UnifiedRow) -> Bool {
        let (lhs, rhs) = (finishedOrder, other.finishedOrder)
        return (lhs.ended, lhs.created, rhs.id) > (rhs.ended, rhs.created, lhs.id)
    }

    private var finishedOrder: (ended: Date, created: Date, id: String) {
        let ended = time?.since ?? .distantPast
        return switch content {
        case .task(let snapshot, _): (ended, snapshot.task.created_at, snapshot.task.id)
        case .item(let snapshot): (ended, snapshot.item.created_at ?? .distantPast, snapshot.item.id)
        case .automation: (ended, .distantPast, "")
        }
    }

    fileprivate func nextOpenItemID(excluding itemID: String) -> String? {
        openItems.first { $0.item.id != itemID && $0.item.status == .open }?.item.id
    }
}

package struct FinishedPage {
    package static let initialLimit = 10
    package static let step = 25

    package let rows: ArraySlice<UnifiedRow>
    package let hiddenCount: Int

    package init(_ finished: [UnifiedRow], limit: Int, holding selected: UnifiedSelection? = nil) {
        let held = selected.flatMap { id in finished.firstIndex { $0.id == id } }.map { $0 + 1 } ?? 0
        rows = finished.prefix(max(0, limit, held))
        hiddenCount = finished.count - rows.count
    }

    package var nextStep: Int { min(Self.step, hiddenCount) }
}

package struct UnifiedList {
    package static let noProject = ""

    package let needsYou: [UnifiedRow]
    package let working: [UnifiedRow]
    package let finished: [UnifiedRow]
    package let knownProjects: [String]
    package let offersNoProject: Bool
    private let openItemIDs: Set<String>
    private let findingIDs: Set<String>
    private let taskIDsByItemID: [String: String]
    private let rowIDs: Set<UnifiedSelection>

    package enum Narrowing: Hashable, Sendable {
        case position(WorkStatus.Position)
        case waitingForSlot(pool: String)

        package var label: String {
            switch self {
            case .position(let position): position.label
            case .waitingForSlot(let pool): "Waiting for a slot on \(pool)"
            }
        }

        package var position: WorkStatus.Position? {
            if case .position(let position) = self { position } else { nil }
        }
    }

    package init(
        open allOpen: [Components.Schemas.AttentionItemSnapshot],
        closed allClosed: [Components.Schemas.AttentionItemSnapshot],
        tasks: [Components.Schemas.TaskSnapshot],
        runs: [Components.Schemas.RunSnapshot] = [],
        taskTimelines: [String: Components.Schemas.TaskTimeline] = [:],
        configuredProjects: [String] = [],
        notices: [AutomationNotice] = [],
        projectFilter: String?,
        narrowing: Narrowing? = nil,
        keeping keptSelection: UnifiedSelection? = nil
    ) {
        let open = allOpen.filter { $0.item._type != .system_health }
        let tasksByID = Dictionary(tasks.map { ($0.task.id, $0) }, uniquingKeysWith: { first, _ in first })
        let heldTaskID = { (item: Components.Schemas.AttentionItem) in
            Self.taskID(of: item).flatMap { tasksByID[$0] == nil ? nil : $0 }
        }
        let closed = allClosed.filter {
            $0.item._type != .system_health
                && !(Self.isSupersededEffectProposal($0.item) && heldTaskID($0.item) == nil)
        }
        let keepsTask = { (task: Components.Schemas.Task) in
            projectFilter == nil || task.project_id == projectFilter
        }
        let slotWaiterTaskIDs: Set<String> =
            if case .waitingForSlot(let pool) = narrowing {
                Set(runs.filter { $0.run.hold_usage_pool == pool }.map(\.run.task_id))
            } else {
                []
            }
        let passesNarrowing = { (task: Components.Schemas.Task, position: WorkStatus.Position?) in
            guard let narrowing, keptSelection != .task(task.id) else { return true }
            guard let position else { return false }
            return switch narrowing {
            case .position(let filter): position == filter
            case .waitingForSlot: slotWaiterTaskIDs.contains(task.id)
            }
        }

        let drawsScopedItem = { (item: Components.Schemas.AttentionItem) in
            (narrowing == nil || keptSelection == .item(item.id)) && Self.keeps(item, projectFilter: projectFilter)
        }

        let evidence = RowTimeEvidence(
            items: (allOpen + allClosed).map(\.item), runs: runs, timelines: taskTimelines)
        var itemsByTaskID: [String: [Components.Schemas.AttentionItemSnapshot]] = [:]
        var needsYouOrder: [(id: UnifiedSelection, asked: Date?)] = notices.map { (.automation($0), nil) }
        var standaloneItems: [String: Components.Schemas.AttentionItemSnapshot] = [:]
        for snapshot in open {
            if let taskID = heldTaskID(snapshot.item) {
                if itemsByTaskID[taskID] == nil {
                    needsYouOrder.append((.task(taskID), snapshot.item.created_at))
                }
                itemsByTaskID[taskID, default: []].append(snapshot)
            } else {
                needsYouOrder.append((.item(snapshot.item.id), snapshot.item.created_at))
                standaloneItems[snapshot.item.id] = snapshot
            }
        }
        var agentChangeDates: [String: Date] = [:]
        for task in tasks.map(\.task) where itemsByTaskID[task.id] == nil {
            guard let asked = evidence.requiredAgentChange(task)?.first_observed_at else { continue }
            agentChangeDates[task.id] = asked
            let place = needsYouOrder.firstIndex { $0.asked.map { $0 < asked } == true }
            needsYouOrder.insert((.task(task.id), asked), at: place ?? needsYouOrder.endIndex)
        }
        needsYou = needsYouOrder.compactMap { entry in
            switch entry.id {
            case .automation(let notice):
                guard narrowing == nil, projectFilter == nil || projectFilter == notice.scope.project else {
                    return nil
                }
                return UnifiedRow(content: .automation(notice), time: nil)
            case .task(let taskID):
                guard let task = tasksByID[taskID], keepsTask(task.task), passesNarrowing(task.task, .waitingOnYou)
                else { return nil }
                if let asked = agentChangeDates[taskID] {
                    return UnifiedRow(
                        content: .task(task, openItems: []), time: RowTime(.needsYou, since: asked))
                }
                let presented = itemsByTaskID[taskID] ?? []
                let live = presented.filter { $0.item.status == .open }
                return UnifiedRow(
                    content: .task(task, openItems: live.isEmpty ? presented : live),
                    time: live.isEmpty ? evidence.quiet(task.task) : RowTimeEvidence.needsYou(live))
            case .item(let itemID):
                guard let snapshot = standaloneItems[itemID], drawsScopedItem(snapshot.item) else { return nil }
                return UnifiedRow(
                    content: .item(snapshot),
                    time: snapshot.item.status == .open
                        ? RowTimeEvidence.needsYou([snapshot]) : RowTimeEvidence.closed(snapshot.item))
            }
        }

        let quietTasks = tasks.filter {
            itemsByTaskID[$0.task.id] == nil && agentChangeDates[$0.task.id] == nil && keepsTask($0.task)
        }
        let quietRow = { (snapshot: Components.Schemas.TaskSnapshot) in
            UnifiedRow(content: .task(snapshot, openItems: []), time: evidence.quiet(snapshot.task))
        }
        working = TaskDisplay.sortedTasks(
            quietTasks.filter {
                TaskDisplay.isActive($0.task) && passesNarrowing($0.task, WorkStatus.position(ofQuiet: $0.task))
            }
        ).map(quietRow)

        let finishedTasks = quietTasks.filter { !TaskDisplay.isActive($0.task) && passesNarrowing($0.task, nil) }
            .map(quietRow)
        let closedScoped = closed.filter { heldTaskID($0.item) == nil && drawsScopedItem($0.item) }
            .map { UnifiedRow(content: .item($0), time: RowTimeEvidence.closed($0.item)) }
        finished = (finishedTasks + closedScoped).sorted { $0.endedLater(than: $1) }

        let items = (open + closed).map(\.item)
        knownProjects = Set(configuredProjects + tasks.map(\.task.project_id) + items.map(\.project_id))
            .subtracting([Self.noProject]).sorted()
        offersNoProject = items.contains { $0.project_id == Self.noProject && heldTaskID($0) == nil }
        openItemIDs = Set(open.map(\.item.id))
        findingIDs = Set((allOpen + allClosed).filter { $0.item._type == .system_health }.map(\.item.id))
        taskIDsByItemID = Dictionary(
            items.compactMap { item in heldTaskID(item).map { (item.id, $0) } },
            uniquingKeysWith: { first, _ in first })
        rowIDs = Set((needsYou + working + finished).map(\.id))
    }

    package func isFinding(itemID: String) -> Bool {
        findingIDs.contains(itemID)
    }

    private static func isSupersededEffectProposal(_ item: Components.Schemas.AttentionItem) -> Bool {
        item._type == .effect_proposal && item.status == .superseded
    }

    static func taskID(of item: Components.Schemas.AttentionItem) -> String? {
        switch item.subject {
        case .run(let subject), .proposal_batch(let subject): subject.task_id
        case .task(let subject): subject.task_id
        case .project, .system: nil
        }
    }

    package static func keeps(_ item: Components.Schemas.AttentionItem, projectFilter: String?) -> Bool {
        guard let projectFilter else { return true }
        if case .system = item.subject { return true }
        return item.project_id == projectFilter
    }

    package struct Filters: Equatable, Sendable {
        package var projectID: String?
        package var narrowing: Narrowing?
        package var keptSelection: UnifiedSelection?

        package init(projectID: String?, narrowing: Narrowing?, keptSelection: UnifiedSelection? = nil) {
            self.projectID = projectID
            self.narrowing = narrowing
            self.keptSelection = keptSelection
        }
    }

    package static func filters(
        _ current: Filters, showing selection: UnifiedSelection?,
        open: [Components.Schemas.AttentionItemSnapshot],
        closed: [Components.Schemas.AttentionItemSnapshot],
        tasks: [Components.Schemas.TaskSnapshot],
        runs: [Components.Schemas.RunSnapshot] = [],
        taskTimelines: [String: Components.Schemas.TaskTimeline] = [:]
    ) -> Filters {
        let list = { (projectID: String?, narrowing: Narrowing?, kept: UnifiedSelection?) in
            UnifiedList(
                open: open, closed: closed, tasks: tasks, runs: runs, taskTimelines: taskTimelines,
                projectFilter: projectID, narrowing: narrowing, keeping: kept)
        }
        guard let selection else {
            return Filters(projectID: current.projectID, narrowing: current.narrowing)
        }
        if list(current.projectID, current.narrowing, current.keptSelection).holds(selection) {
            return Filters(
                projectID: current.projectID, narrowing: current.narrowing,
                keptSelection: current.narrowing == nil ? nil : selection)
        }
        if current.narrowing != nil, list(current.projectID, nil, nil).holds(selection) {
            return Filters(projectID: current.projectID, narrowing: nil)
        }
        if list(nil, nil, nil).holds(selection) {
            return Filters(projectID: nil, narrowing: nil)
        }
        return current
    }

    package func selection(attentionItemID: String?, taskID: String?) -> UnifiedSelection? {
        guard let attentionItemID else { return taskID.map(UnifiedSelection.task) }
        return taskIDsByItemID[attentionItemID].map(UnifiedSelection.task) ?? .item(attentionItemID)
    }

    package func taskID(ofItem itemID: String) -> String? {
        taskIDsByItemID[itemID]
    }

    package var rows: [UnifiedRow] {
        needsYou + working + finished
    }

    package func holds(_ selection: UnifiedSelection) -> Bool {
        rowIDs.contains(selection)
    }

    package func isOpen(itemID: String) -> Bool {
        openItemIDs.contains(itemID)
    }

    package func nextOpenItemID(excluding itemID: String) -> String? {
        needsYou.lazy.compactMap { $0.nextOpenItemID(excluding: itemID) }.first
    }

    package func openItems(inTask taskID: String) -> [Components.Schemas.AttentionItemSnapshot] {
        needsYou.first { $0.id == .task(taskID) }?.openItems.filter { $0.item.status == .open } ?? []
    }

    package func destination(forTask taskID: String) -> NavigationModel.Destination {
        rows.first { $0.id == .task(taskID) }?.destination ?? .task(taskID)
    }

    package func nextOpenItemID(inTask taskID: String, excluding itemID: String) -> String? {
        needsYou.first { $0.id == .task(taskID) }?.nextOpenItemID(excluding: itemID)
    }
}

struct UnifiedListKey: Equatable {
    let notices: [AutomationNotice]
    let projects: [String]
    let snapshotListVersion: Int
    let listInputsVersion: Int
    let projectID: String?
    let narrowing: UnifiedList.Narrowing?
    let keptSelection: UnifiedSelection?
}

extension SyncCoordinator {
    package var unifiedList: UnifiedList {
        let key = UnifiedListKey(
            notices: automations.notices, projects: automations.projects,
            snapshotListVersion: store.snapshotListVersion,
            listInputsVersion: listInputsVersion,
            projectID: store.projectID,
            narrowing: store.narrowing,
            keptSelection: store.keptSelection)
        if let unifiedListCache, unifiedListCache.key == key {
            return unifiedListCache.list
        }
        let list = UnifiedList(
            open: store.openSnapshots, closed: store.closedSnapshots, tasks: tasks, runs: runs,
            taskTimelines: taskTimelinesByTaskID,
            configuredProjects: (configuredProjects?.map(\.project_id) ?? []) + key.projects, notices: key.notices,
            projectFilter: key.projectID, narrowing: key.narrowing, keeping: key.keptSelection)
        unifiedListCache = (key, list)
        return list
    }

    package var workStatus: WorkStatus {
        WorkStatus(
            open: store.openSnapshots, closed: store.closedSnapshots, tasks: tasks, runs: runs,
            taskTimelines: taskTimelinesByTaskID, projectFilter: store.projectID)
    }

    public var hasNeedsYouRows: Bool {
        !unifiedList.needsYou.isEmpty
    }
}
