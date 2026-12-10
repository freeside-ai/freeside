import Foundation
import OpenAPIRuntime

public enum DeviceFixtures {
    public static let currentDeviceID = "device-mock"
    public static let otherDeviceID = "device-mock-phone"
    public static let revokedDeviceID = "device-mock-retired"

    static let referenceInstant = AttentionFixtures.createdInstant
    private static let day: TimeInterval = 86_400

    public static func defaultDevices() -> [Components.Schemas.DeviceListEntry] {
        [
            .init(
                as_of_revision: 1,
                entity_version: 1,
                device: active(
                    id: currentDeviceID, name: "Studio Mac",
                    pairedAt: referenceInstant.addingTimeInterval(-21 * day)),
                last_seen_at: referenceInstant.addingTimeInterval(-120),
                notifications_enabled: false),
            .init(
                as_of_revision: 1,
                entity_version: 1,
                device: active(
                    id: otherDeviceID, name: "Ben's iPhone",
                    pairedAt: referenceInstant.addingTimeInterval(-9 * day)),
                last_seen_at: referenceInstant.addingTimeInterval(-5 * 3600),
                notifications_enabled: true),
            .init(
                as_of_revision: 1,
                entity_version: 2,
                device: .revoked(
                    .init(
                        id: revokedDeviceID,
                        display_name: "Old iPad",
                        status: .revoked,
                        paired_at: referenceInstant.addingTimeInterval(-120 * day),
                        revoked_at: referenceInstant.addingTimeInterval(-45 * day),
                        scope: ._operator)),
                last_seen_at: nil,
                notifications_enabled: false),
        ]
    }

    private static func active(id: String, name: String, pairedAt: Date) -> Components.Schemas.Device {
        .active(
            .init(
                id: id, display_name: name, status: .active, paired_at: pairedAt,
                revoked_at: OpenAPIValueContainer(nilLiteral: ()), scope: ._operator))
    }
}
