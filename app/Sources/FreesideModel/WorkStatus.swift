import FreesideAPI

package struct WorkStatus {
    package enum Position: Hashable, Sendable {
        case waitingOnYou
        case held(Components.Schemas.RunHoldReason)
        case stage(String)
        case notStarted

        package var label: String {
            switch self {
            case .waitingOnYou: "Waiting on you"
            case .held(let reason): RunDisplay.label(reason)
            case .stage(let name): RunDisplay.stageLabel(name)
            case .notStarted: "Not started"
            }
        }
    }

    package struct Group: Identifiable, Equatable {
        package let position: Position
        package let taskIDs: [String]

        package var id: Position { position }
        package var label: String { position.label }
        package var count: Int { taskIDs.count }
    }

    package let groups: [Group]

    package init(
        open: [Components.Schemas.AttentionItemSnapshot],
        closed: [Components.Schemas.AttentionItemSnapshot] = [],
        tasks: [Components.Schemas.TaskSnapshot],
        runs: [Components.Schemas.RunSnapshot] = [],
        taskTimelines: [String: Components.Schemas.TaskTimeline] = [:],
        projectFilter: String?
    ) {
        let list = UnifiedList(
            open: open, closed: closed, tasks: tasks, runs: runs, taskTimelines: taskTimelines,
            projectFilter: projectFilter)
        var taskIDsByPosition: [Position: [String]] = [:]
        for row in list.needsYou {
            if let snapshot = row.taskSnapshot {
                taskIDsByPosition[.waitingOnYou, default: []].append(snapshot.task.id)
            }
        }
        for row in list.working {
            if let snapshot = row.taskSnapshot, let position = Self.position(ofQuiet: snapshot.task) {
                taskIDsByPosition[position, default: []].append(snapshot.task.id)
            }
        }
        groups = Self.order(Array(taskIDsByPosition.keys)).compactMap { position in
            taskIDsByPosition[position].map { Group(position: position, taskIDs: $0) }
        }
    }

    package var largestCount: Int {
        groups.map(\.count).max() ?? 0
    }

    package static func barFraction(_ count: Int, largest: Int) -> Double {
        largest > 0 ? Double(count) / Double(largest) : 0
    }

    package static func position(ofQuiet task: Components.Schemas.Task) -> Position? {
        guard TaskDisplay.isActive(task) else { return nil }
        guard let current = task.current_position?.value1 else { return .notStarted }
        if let reason = current.hold_reason?.value1 {
            return .held(reason == .identity_parallelism ? .usage_pool_exhausted : reason)
        }
        return current.stage.map { .stage(RunDisplay.canonicalStageName($0)) } ?? .notStarted
    }

    private static func order(_ positions: [Position]) -> [Position] {
        let pipeline = RunDisplay.pipelineStages.map(\.rawValue)
        let holds = Components.Schemas.RunHoldReason.allCases
        func rank(_ position: Position) -> (Int, Int, String) {
            switch position {
            case .waitingOnYou: (0, 0, "")
            case .stage(let name): pipeline.firstIndex(of: name).map { (1, $0, "") } ?? (2, 0, name)
            case .notStarted: (3, 0, "")
            case .held(let reason): (4, holds.firstIndex(of: reason) ?? holds.count, "")
            }
        }
        return positions.sorted { rank($0) < rank($1) }
    }
}
