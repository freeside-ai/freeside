import Foundation
import FreesideAPI

public struct DeviceIdentity: Sendable {
    public let deviceID: String

    public init(deviceID: String) {
        self.deviceID = deviceID
    }

    public static let mock = DeviceIdentity(deviceID: DeviceFixtures.currentDeviceID)
}
