import FreesideAPI

public enum DaemonIncompatibility: Equatable, Sendable {
    case appBelowFloor(floor: Int, daemonVersion: String)
    case daemonBelowLevel(reportedLevel: Int?, daemonVersion: String)

    public static func verdict(
        daemonLevel: Int?, daemonFloor: Int?, daemonVersion: String,
        appLevel: Int = APIContract.compatibilityLevel
    ) -> DaemonIncompatibility? {
        let floor = daemonFloor ?? 0
        if floor > appLevel { return .appBelowFloor(floor: floor, daemonVersion: daemonVersion) }
        if (daemonLevel ?? 0) < appLevel {
            return .daemonBelowLevel(reportedLevel: daemonLevel, daemonVersion: daemonVersion)
        }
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
