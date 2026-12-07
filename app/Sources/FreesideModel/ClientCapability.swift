import FreesideAPI

public enum ClientCapability {
    public static var presentableActions: [Components.Schemas.Action] {
        Components.Schemas.Action.allCases.filter { ActionOutcome.of($0) != .pending }
    }

    public static func fingerprint(of actions: [Components.Schemas.Action]) -> String {
        actions.map(\.rawValue).sorted().joined(separator: ",")
    }
}
