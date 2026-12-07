import FreesideAPI

public enum DaemonIncompatibility: Equatable, Sendable {
    case appBelowFloor(floor: Int, daemonVersion: String)
    case daemonBelowLevel(level: Int, daemonVersion: String)

    public static func verdict(
        daemonLevel: Int?, daemonFloor: Int?, daemonVersion: String,
        appLevel: Int = APIContract.compatibilityLevel
    ) -> DaemonIncompatibility? {
        let floor = daemonFloor ?? 0
        let level = daemonLevel ?? 0
        if floor > appLevel { return .appBelowFloor(floor: floor, daemonVersion: daemonVersion) }
        if level < appLevel { return .daemonBelowLevel(level: level, daemonVersion: daemonVersion) }
        return nil
    }

    public static func verdict(
        for health: Components.Schemas.HealthStatus, appLevel: Int = APIContract.compatibilityLevel
    ) -> DaemonIncompatibility? {
        verdict(
            daemonLevel: health.compatibility_level, daemonFloor: health.compatibility_floor,
            daemonVersion: health.version, appLevel: appLevel)
    }

    public var daemonVersion: String {
        switch self {
        case .appBelowFloor(_, let version), .daemonBelowLevel(_, let version): version
        }
    }
}
