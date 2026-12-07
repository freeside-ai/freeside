import Foundation

package enum WindowSubtitle {
    package static func text(
        environment: FreesideEnvironment, serverURL: URL?, readinessDirectory: URL?
    ) -> String? {
        switch environment {
        case .prod:
            guard let port = serverURL?.port,
                port != FreesideEnvironment.prod.supervisedAPIURL?.port
            else { return nil }
            return "Real-work run on :\(port)"
        case .dev:
            return nil
        case .ephemeral:
            if let worktree = readinessDirectory.flatMap(devInstanceWorktreeName) {
                return "Ephemeral · \(worktree)"
            }
            if let port = serverURL?.port {
                return ":\(port)"
            }
            return "Ephemeral"
        }
    }

    private static func devInstanceWorktreeName(_ readinessDirectory: URL) -> String? {
        let instance = readinessDirectory.deletingLastPathComponent()
        guard instance.lastPathComponent.hasPrefix(".dev-instance.") else { return nil }
        let worktree = instance.deletingLastPathComponent().lastPathComponent
        return worktree.isEmpty || worktree == "/" ? nil : worktree
    }
}
