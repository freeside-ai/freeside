import Foundation

public enum RunWorkSpan {
    public static func startsWork(_ kind: Components.Schemas.RunMilestoneKind) -> Bool {
        kind == .invocation_started || kind == .verification_started
    }

    public static func ending(
        of index: Int, in milestones: [Components.Schemas.RunMilestone]
    ) -> Components.Schemas.RunMilestone? {
        ownEnding(of: index, in: milestones)
            ?? milestones[(index + 1)...].first { startsWork($0.kind) }
    }

    public static func ownEnding(
        of index: Int, in milestones: [Components.Schemas.RunMilestone]
    ) -> Components.Schemas.RunMilestone? {
        let endings: Set<Components.Schemas.RunMilestoneKind> =
            milestones[index].kind == .verification_started
            ? [.verification_passed, .verification_failed]
            : [.execution_export_recorded, .execution_outcome_recorded, .terminal_recorded]
        return milestones[index].invocation_id.flatMap { invocation in
            milestones[(index + 1)...].first { $0.invocation_id == invocation && endings.contains($0.kind) }
        }
    }
}
