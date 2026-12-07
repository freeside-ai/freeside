import SwiftUI

struct NotificationsPane: View {
    let model: DevicesModel
    let openedAt: Date?
    var client: SettingsClient = .current
    var rendersInteractiveControls = true

    var body: some View {
        VStack(alignment: .leading, spacing: SettingsPaneInsets.sectionSpacing(client)) {
            SettingsPaneHead(
                title: "Notifications", line: "Delivered by ntfy. The daemon publishes; each iPhone subscribes.")
            if let failure = model.notificationsFailure {
                Notice(tone: .wax, keyword: "Failed", sentence: failure)
                    .accessibilityElement(children: .combine)
            }
            switch model.loadState {
            case .loading:
                Text("Loading…")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            case .failed(let reason):
                Notice(tone: .wax, keyword: "Failed", sentence: reason)
                    .accessibilityElement(children: .combine)
            case .loaded:
                if let device = model.currentDevice {
                    SettingsGroup([device]) { row in
                        SettingsRow(label: client.name, line: line(row)) {
                            DeviceNotificationsSwitch(
                                model: model, row: row, rendersInteractiveControls: rendersInteractiveControls)
                        }
                    }
                    if client != .mac, device.notificationsEnabled, let subscription = model.notificationSubscription {
                        PhoneNotificationSetup(
                            subscription: subscription, openedAt: openedAt, showsHeading: false,
                            testNotificationServed: model.testNotificationServed,
                            testNotificationState: model.testNotificationState,
                            onSendTestNotification: { Task { await model.sendTestNotification() } })
                    }
                }
            }
        }
    }

    private func line(_ row: DevicesModel.Row) -> String {
        switch client {
        case .mac: "Nothing on this Mac listens for notifications yet."
        case .iPhone, .iPad: row.notificationsEnabled ? "On" : "Off"
        }
    }
}
