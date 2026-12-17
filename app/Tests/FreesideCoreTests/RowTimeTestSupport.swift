import FreesideAPI

@testable import FreesideModel

extension RowTime {
    static func listed(
        _ item: Components.Schemas.AttentionItem, task: Components.Schemas.Task? = nil
    ) -> RowTime? {
        UnifiedList(
            open: [.init(as_of_revision: 1, entity_version: 1, item: item)], closed: [],
            tasks: task.map { [snapshot($0)] } ?? [], projectFilter: nil
        ).rows.first?.time
    }

    static func listed(
        _ task: Components.Schemas.Task, runs: [Components.Schemas.RunSnapshot] = [],
        history: Components.Schemas.TaskTimeline? = nil
    ) -> RowTime? {
        UnifiedList(
            open: [], closed: [], tasks: [snapshot(task)], runs: runs,
            taskTimelines: history.map { [task.id: $0] } ?? [:], projectFilter: nil
        ).rows.first?.time
    }

    private static func snapshot(_ task: Components.Schemas.Task) -> Components.Schemas.TaskSnapshot {
        .init(as_of_revision: 1, entity_version: 1, task: task)
    }
}
