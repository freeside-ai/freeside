import Foundation
import FreesideAPI

package enum UnifiedSelection: Hashable, Sendable {
    case task(String)
    case item(String)
}

package struct UnifiedRow: Identifiable {
    package enum Content {
        case task(
            Components.Schemas.TaskSnapshot, openItems: [Components.Schemas.AttentionItemSnapshot])
        case item(Components.Schemas.AttentionItemSnapshot)
    }

    package let content: Content

    package var id: UnifiedSelection {
        switch content {
        case .task(let snapshot, _): .task(snapshot.task.id)
        case .item(let snapshot): .item(snapshot.item.id)
        }
    }

    package var openItems: [Components.Schemas.AttentionItemSnapshot] {
        switch content {
        case .task(_, let openItems): openItems
        case .item(let snapshot): [snapshot]
        }
    }

    package var destination: NavigationModel.Destination {
        switch content {
        case .task(let snapshot, let openItems):
            openItems.first.map { .attentionItem($0.item.id) } ?? .task(snapshot.task.id)
        case .item(let snapshot):
            .attentionItem(snapshot.item.id)
        }
    }

    package var otherOpenDecisionCount: Int {
        switch content {
        case .task(_, let openItems): openItems.dropFirst().filter { $0.item.status == .open }.count
        case .item: 0
        }
    }

    package static func moreDecisionsSpoken(_ count: Int) -> String {
        count == 1 ? "1 more decision" : "\(count) more decisions"
    }

    package var taskSnapshot: Components.Schemas.TaskSnapshot? {
        if case .task(let snapshot, _) = content { snapshot } else { nil }
    }

    fileprivate func nextOpenItemID(excluding itemID: String) -> String? {
        let items: [Components.Schemas.AttentionItemSnapshot] =
            switch content {
            case .task(_, let openItems): openItems
            case .item(let snapshot): [snapshot]
            }
        return items.first { $0.item.id != itemID && $0.item.status == .open }?.item.id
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
        configuredProjects: [String] = [],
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

        var itemsByTaskID: [String: [Components.Schemas.AttentionItemSnapshot]] = [:]
        var needsYouOrder: [UnifiedRow.Content] = []
        for snapshot in open {
            if let taskID = heldTaskID(snapshot.item), let task = tasksByID[taskID] {
                if itemsByTaskID[taskID] == nil {
                    needsYouOrder.append(.task(task, openItems: []))
                }
                itemsByTaskID[taskID, default: []].append(snapshot)
            } else {
                needsYouOrder.append(.item(snapshot))
            }
        }
        needsYou = needsYouOrder.compactMap { content in
            switch content {
            case .task(let task, _):
                keepsTask(task.task) && passesNarrowing(task.task, .waitingOnYou)
                    ? UnifiedRow(content: .task(task, openItems: itemsByTaskID[task.task.id] ?? [])) : nil
            case .item(let snapshot):
                drawsScopedItem(snapshot.item) ? UnifiedRow(content: content) : nil
            }
        }

        let quietTasks = TaskDisplay.sortedTasks(tasks).filter {
            itemsByTaskID[$0.task.id] == nil && keepsTask($0.task)
        }
        working = quietTasks.filter {
            TaskDisplay.isActive($0.task) && passesNarrowing($0.task, WorkStatus.position(ofQuiet: $0.task))
        }
        .map { UnifiedRow(content: .task($0, openItems: [])) }

        let finishedTasks = quietTasks.filter { !TaskDisplay.isActive($0.task) && passesNarrowing($0.task, nil) }
            .map { (instant: $0.task.last_activity_at, row: UnifiedRow(content: .task($0, openItems: []))) }
        let closedScoped = closed.filter {
            heldTaskID($0.item) == nil && drawsScopedItem($0.item)
        }.map {
            (
                instant: $0.item.decided_at ?? $0.item.created_at ?? .distantPast,
                row: UnifiedRow(content: .item($0))
            )
        }
        finished = (finishedTasks + closedScoped).enumerated().sorted { lhs, rhs in
            lhs.element.instant != rhs.element.instant
                ? lhs.element.instant > rhs.element.instant : lhs.offset < rhs.offset
        }.map(\.element.row)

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

    private static func taskID(of item: Components.Schemas.AttentionItem) -> String? {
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
        runs: [Components.Schemas.RunSnapshot] = []
    ) -> Filters {
        let list = { (projectID: String?, narrowing: Narrowing?, kept: UnifiedSelection?) in
            UnifiedList(
                open: open, closed: closed, tasks: tasks, runs: runs, projectFilter: projectID,
                narrowing: narrowing, keeping: kept)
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
    let snapshotListVersion: Int
    let listInputsVersion: Int
    let projectID: String?
    let narrowing: UnifiedList.Narrowing?
    let keptSelection: UnifiedSelection?
}

extension SyncCoordinator {
    package var unifiedList: UnifiedList {
        let key = UnifiedListKey(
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
            configuredProjects: configuredProjects?.map(\.project_id) ?? [],
            projectFilter: key.projectID, narrowing: key.narrowing, keeping: key.keptSelection)
        unifiedListCache = (key, list)
        return list
    }

    package var workStatus: WorkStatus {
        WorkStatus(open: store.openSnapshots, tasks: tasks, projectFilter: store.projectID)
    }

    public var hasNeedsYouRows: Bool {
        !unifiedList.needsYou.isEmpty
    }
}
