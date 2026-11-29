import Foundation
import FreesideAPI

/// What the list selects: a task, or an item with no task to stand under.
package enum UnifiedSelection: Hashable, Sendable {
    case task(String)
    case item(String)
}

/// One row of the unified list.
package struct UnifiedRow: Identifiable {
    package enum Content {
        /// `openItems` is newest first, so its first item leads the row. It is
        /// empty in Working and Finished.
        case task(
            Components.Schemas.TaskSnapshot, openItems: [Components.Schemas.AttentionItemSnapshot])
        /// A project- or system-scoped item, or one naming a task this client
        /// doesn't hold.
        case item(Components.Schemas.AttentionItemSnapshot)
    }

    package let content: Content

    package var id: UnifiedSelection {
        switch content {
        case .task(let snapshot, _): .task(snapshot.task.id)
        case .item(let snapshot): .item(snapshot.item.id)
        }
    }

    /// The open items a Needs you row stands for, newest first.
    package var openItems: [Components.Schemas.AttentionItemSnapshot] {
        switch content {
        case .task(_, let openItems): openItems
        case .item(let snapshot): [snapshot]
        }
    }

    /// What selecting the row opens: a task that needs you opens its page
    /// with its newest open item leading, any other task its page, an item
    /// its card.
    package var destination: NavigationModel.Destination {
        switch content {
        case .task(let snapshot, let openItems):
            openItems.first.map { .attentionItem($0.item.id) } ?? .task(snapshot.task.id)
        case .item(let snapshot):
            .attentionItem(snapshot.item.id)
        }
    }

    /// The task's open decisions other than the one the row shows (#3670):
    /// the items held under it past the first, by their live status, the
    /// filter `UnifiedList.openItems(inTask:)` gives the task page's count.
    /// A scoped item's row stands for nothing else, so it reads 0.
    package var otherOpenDecisionCount: Int {
        switch content {
        case .task(_, let openItems): openItems.dropFirst().filter { $0.item.status == .open }.count
        case .item: 0
        }
    }

    /// The words VoiceOver reads for the row's `+N` mark, such as
    /// `2 more decisions`.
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

/// The part of an expanded Finished the list draws: its newest rows up to
/// `limit`, so years of finished work never climb over Needs you, and how
/// many a Show More line would add next. Finished is newest first, so a
/// page is always the most recent work.
package struct FinishedPage {
    package static let initialLimit = 10
    package static let step = 25

    package let rows: ArraySlice<UnifiedRow>
    /// The rows past `limit`; a Show More line is drawn while any remain.
    package let hiddenCount: Int

    /// A `selected` row past `limit` grows the page to hold it, so a route
    /// to older finished work draws the row it opens.
    package init(_ finished: [UnifiedRow], limit: Int, holding selected: UnifiedSelection? = nil) {
        let held = selected.flatMap { id in finished.firstIndex { $0.id == id } }.map { $0 + 1 } ?? 0
        rows = finished.prefix(max(0, limit, held))
        hiddenCount = finished.count - rows.count
    }

    /// How many rows the next Show More reveals.
    package var nextStep: Int { min(Self.step, hiddenCount) }
}

/// The list both clients draw, as a pure projection of the items and tasks
/// the client already holds, joined by task id. Each task has exactly one
/// row: one with an open item is in Needs you whatever its lifecycle.
package struct UnifiedList {
    /// The project filter's value for scoped items that name no project.
    package static let noProject = ""

    package let needsYou: [UnifiedRow]
    package let working: [UnifiedRow]
    package let finished: [UnifiedRow]
    /// The daemon's known projects, whatever the filter: what the project
    /// filter offers.
    package let knownProjects: [String]
    /// Whether the filter offers `No project`: a held scoped item names none.
    package let offersNoProject: Bool
    private let openItemIDs: Set<String>
    /// The findings the list leaves out, open or closed, whose cards open
    /// from Settings and the stopped notice, not from a row.
    private let findingIDs: Set<String>
    /// The held task of every held item that has one.
    private let taskIDsByItemID: [String: String]
    private let rowIDs: Set<UnifiedSelection>

    /// What the list's one narrowing slot holds: a work status count
    /// (`WorkStatus`), or the tasks waiting for a slot on a usage pool, which
    /// the Usage pane's row opens. One slot holds either, so choosing one
    /// replaces the other.
    package enum Narrowing: Hashable, Sendable {
        case position(WorkStatus.Position)
        /// The tasks with a run whose `hold_usage_pool` names `pool`: the
        /// pool is at its limit of parallel runs. It names the pool, not a
        /// task set, so each build reads the synced runs again and a task
        /// leaves once its last such hold clears.
        case waitingForSlot(pool: String)

        /// The filter line's words.
        package var label: String {
            switch self {
            case .position(let position): position.label
            case .waitingForSlot(let pool): "Waiting for a slot on \(pool)"
            }
        }

        /// The count Work Status draws as selected, if the slot holds one.
        package var position: WorkStatus.Position? {
            if case .position(let position) = self { position } else { nil }
        }
    }

    /// `open` is newest first (`InboxStore.openSnapshots`), which orders Needs
    /// you; `open` and `closed` are unfiltered, so a filtered-out task keeps
    /// its items from reading as scoped rows. System health findings never
    /// reach the list, open or closed: the inbox holds decisions about work,
    /// and findings about the daemon have Settings' System Health pane
    /// (`SystemHealthFindings`). A `narrowing` keeps only the task rows a
    /// work status count holds (`WorkStatus`), or those with a run in `runs`
    /// waiting for a slot on its pool, one row per task: no scoped item and
    /// no Finished row, except `keptTaskID`'s row, which it keeps wherever
    /// the task now sits (`Filters`). Only a slot narrowing reads `runs`.
    package init(
        open allOpen: [Components.Schemas.AttentionItemSnapshot],
        closed allClosed: [Components.Schemas.AttentionItemSnapshot],
        tasks: [Components.Schemas.TaskSnapshot],
        runs: [Components.Schemas.RunSnapshot] = [],
        configuredProjects: [String] = [],
        projectFilter: String?,
        narrowing: Narrowing? = nil,
        keeping keptTaskID: String? = nil
    ) {
        // Before the project filter's options are read, so a project whose
        // only items were findings isn't offered.
        let open = allOpen.filter { $0.item._type != .system_health }
        let closed = allClosed.filter { $0.item._type != .system_health }
        let tasksByID = Dictionary(tasks.map { ($0.task.id, $0) }, uniquingKeysWith: { first, _ in first })
        let heldTaskID = { (item: Components.Schemas.AttentionItem) in
            Self.taskID(of: item).flatMap { tasksByID[$0] == nil ? nil : $0 }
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
        // `position` is nil for a Finished row.
        let passesNarrowing = { (task: Components.Schemas.Task, position: WorkStatus.Position?) in
            guard let narrowing, task.id != keptTaskID else { return true }
            guard let position else { return false }
            return switch narrowing {
            case .position(let filter): position == filter
            case .waitingForSlot: slotWaiterTaskIDs.contains(task.id)
            }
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
                narrowing == nil && Self.keeps(snapshot.item, projectFilter: projectFilter)
                    ? UnifiedRow(content: content) : nil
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
            narrowing == nil && heldTaskID($0.item) == nil && Self.keeps($0.item, projectFilter: projectFilter)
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

    /// Whether `itemID` is a held system health finding, which no row holds.
    package func isFinding(itemID: String) -> Bool {
        findingIDs.contains(itemID)
    }

    /// The task id an item's subject names, whether or not the client holds
    /// that task.
    private static func taskID(of item: Components.Schemas.AttentionItem) -> String? {
        switch item.subject {
        case .run(let subject), .proposal_batch(let subject): subject.task_id
        case .task(let subject): subject.task_id
        case .project, .system: nil
        }
    }

    /// The filter's one rule for an item: system-scoped items concern every
    /// project, so they survive it, and anything else follows its project.
    package static func keeps(_ item: Components.Schemas.AttentionItem, projectFilter: String?) -> Bool {
        guard let projectFilter else { return true }
        if case .system = item.subject { return true }
        return item.project_id == projectFilter
    }

    /// The list's filters. `keptTaskID` is the selected task the narrowing
    /// showed, whose row stays while it's selected even after the task
    /// moves to another position or its hold clears, so a stage change or
    /// a new card never drops the filter or closes the page the operator is
    /// reading.
    package struct Filters: Equatable, Sendable {
        package var projectID: String?
        package var narrowing: Narrowing?
        package var keptTaskID: String?

        package init(projectID: String?, narrowing: Narrowing?, keptTaskID: String? = nil) {
            self.projectID = projectID
            self.narrowing = narrowing
            self.keptTaskID = keptTaskID
        }
    }

    /// The filters after the selection moves to `selection`. A row the list
    /// shows keeps them, and under a narrowing becomes the kept task. A
    /// route to a row they hide drops them so the operator sees what they
    /// opened: the narrowing alone when that shows the row, else both. A row
    /// no filter shows yet (a link ahead of its row) leaves them be.
    package static func filters(
        _ current: Filters, showing selection: UnifiedSelection?,
        open: [Components.Schemas.AttentionItemSnapshot],
        closed: [Components.Schemas.AttentionItemSnapshot],
        tasks: [Components.Schemas.TaskSnapshot],
        runs: [Components.Schemas.RunSnapshot] = []
    ) -> Filters {
        let list = { (projectID: String?, narrowing: Narrowing?, kept: String?) in
            UnifiedList(
                open: open, closed: closed, tasks: tasks, runs: runs, projectFilter: projectID,
                narrowing: narrowing, keeping: kept)
        }
        guard let selection else {
            return Filters(projectID: current.projectID, narrowing: current.narrowing)
        }
        if list(current.projectID, current.narrowing, current.keptTaskID).holds(selection) {
            var kept: String? = nil
            if current.narrowing != nil, case .task(let taskID) = selection { kept = taskID }
            return Filters(projectID: current.projectID, narrowing: current.narrowing, keptTaskID: kept)
        }
        if current.narrowing != nil, list(current.projectID, nil, nil).holds(selection) {
            return Filters(projectID: current.projectID, narrowing: nil)
        }
        if list(nil, nil, nil).holds(selection) {
            return Filters(projectID: nil, narrowing: nil)
        }
        return current
    }

    /// The row a selection draws on: an item with a held task selects that
    /// task's row, in whichever section it sits.
    package func selection(attentionItemID: String?, taskID: String?) -> UnifiedSelection? {
        guard let attentionItemID else { return taskID.map(UnifiedSelection.task) }
        return taskIDsByItemID[attentionItemID].map(UnifiedSelection.task) ?? .item(attentionItemID)
    }

    package func taskID(ofItem itemID: String) -> String? {
        taskIDsByItemID[itemID]
    }

    /// Every row in list order, collapsed sections included.
    package var rows: [UnifiedRow] {
        needsYou + working + finished
    }

    /// Whether the list draws this row, collapsed sections included.
    package func holds(_ selection: UnifiedSelection) -> Bool {
        rowIDs.contains(selection)
    }

    package func isOpen(itemID: String) -> Bool {
        openItemIDs.contains(itemID)
    }

    /// The first row's newest item, other than `itemID`, still open by its
    /// live status: the captured-status rule keeps a concluded item listed
    /// until the next full rebuild, and that item is no card to open.
    package func nextOpenItemID(excluding itemID: String) -> String? {
        needsYou.lazy.compactMap { $0.nextOpenItemID(excluding: itemID) }.first
    }

    /// A task's open items, newest first, by their live status. Empty for a
    /// task with no Needs you row.
    package func openItems(inTask taskID: String) -> [Components.Schemas.AttentionItemSnapshot] {
        needsYou.first { $0.id == .task(taskID) }?.openItems.filter { $0.item.status == .open } ?? []
    }

    /// What selecting a task's row opens: its newest open item when it
    /// needs you, else its page. A link to a task from a card goes where the
    /// row would, so it still seats the newest card.
    package func destination(forTask taskID: String) -> NavigationModel.Destination {
        rows.first { $0.id == .task(taskID) }?.destination ?? .task(taskID)
    }

    /// The same rule within one task's row.
    package func nextOpenItemID(inTask taskID: String, excluding itemID: String) -> String? {
        needsYou.first { $0.id == .task(taskID) }?.nextOpenItemID(excluding: itemID)
    }
}

extension SyncCoordinator {
    package var unifiedList: UnifiedList {
        UnifiedList(
            open: store.openSnapshots, closed: store.closedSnapshots, tasks: tasks, runs: runs,
            configuredProjects: configuredProjects?.map(\.project_id) ?? [],
            projectFilter: store.projectID, narrowing: store.narrowing, keeping: store.keptTaskID)
    }

    /// The work status counts under the project filter, whatever the
    /// narrowing.
    package var workStatus: WorkStatus {
        WorkStatus(open: store.openSnapshots, tasks: tasks, projectFilter: store.projectID)
    }

    /// Whether Next Item and Previous Item have anywhere to go.
    public var hasNeedsYouRows: Bool {
        !unifiedList.needsYou.isEmpty
    }
}
