import FreesideAPI
import SwiftUI

struct DevicesView: View {
    @Environment(\.locale) private var locale
    @Environment(\.timeZone) private var timeZone
    @Environment(\.pinnedNow) private var pinnedNow
    let model: DevicesModel
    let host: String?
    @State private var confirming: DevicesModel.Row?
    let unresolvedActionCount: Int
    var onPairDevice: (() -> Void)? = nil
    var client: SettingsClient = .current
    var rendersInteractiveControls = true

    var body: some View {
        content
            .confirmationDialog(
                confirming.map { Self.confirmationTitle(for: $0, client: client) } ?? "",
                isPresented: Binding(
                    get: { confirming != nil },
                    set: { if !$0 { confirming = nil } }),
                titleVisibility: .visible,
                presenting: confirming
            ) { row in
                Button(Self.confirmationAction(for: row), role: .destructive) {
                    Task { await model.revoke(row.id) }
                }
                Button("Cancel", role: .cancel) {}
            } message: { row in
                Text(
                    Self.confirmationMessage(
                        for: row, client: client, unresolvedActionCount: unresolvedActionCount))
            }
    }

    private var content: some View {
        VStack(alignment: .leading, spacing: SettingsPaneInsets.sectionSpacing(client)) {
            SettingsPaneHead(title: "Devices", line: "Paired with \(host ?? "this daemon").")
            if let failure = model.revokeFailure {
                Notice(tone: .wax, keyword: "Failed", sentence: failure)
                    .accessibilityElement(children: .combine)
            }
            if let failure = model.notificationsFailure {
                Notice(tone: .wax, keyword: "Failed", sentence: failure)
                    .accessibilityElement(children: .combine)
            }
            switch model.loadState {
            case .loading:
                Text("Loading devices…")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            case .failed(let reason):
                Notice(tone: .wax, keyword: "Couldn't Load Devices", sentence: reason)
                    .accessibilityElement(children: .combine)
            case .loaded:
                if let current = model.currentDevice {
                    SettingsSection(keyword: "This Device") {
                        SettingsGroup([current]) { row in
                            activeRow(row)
                        }
                    }
                }
                SettingsSection(keyword: "Other Devices") {
                    if model.otherDevices.isEmpty {
                        Text("No other device is paired with this daemon.")
                            .font(FreesideFont.cardBody)
                            .foregroundStyle(Color.inkDim)
                    } else {
                        SettingsGroup(model.otherDevices) { row in
                            activeRow(row)
                        }
                    }
                }
                if !model.revokedDevices.isEmpty {
                    SettingsSection(keyword: "Revoked") {
                        SettingsGroup(model.revokedDevices) { row in
                            SettingsRow(label: row.name, line: revokedLine(row))
                                .foregroundStyle(Color.inkDim)
                                .exactInstants(revokedInstants(row))
                        }
                    }
                }
            }
            HStack(spacing: 10) {
                Spacer(minLength: 0)
                if let onPairDevice {
                    Button("Pair a Device…", action: onPairDevice)
                        .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
                }
                Button("Refresh") {
                    Task { await model.load() }
                }
                .buttonStyle(FreesideActionButtonStyle(tone: .tertiary, expands: false))
            }
        }
        .readerTreatment()
    }

    private func activeRow(_ row: DevicesModel.Row) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            activeHead(row)
            HStack(spacing: 16) {
                Text("Notifications")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                    .accessibilityHidden(true)
                Spacer(minLength: 0)
                DeviceNotificationsSwitch(
                    model: model, row: row, rendersInteractiveControls: rendersInteractiveControls)
            }
            .padding(.horizontal, 14)
            .padding(.bottom, 10)
        }
    }

    private func activeHead(_ row: DevicesModel.Row) -> some View {
        SettingsRow(label: row.name, line: activeLine(row)) {
            Button(model.revokingID == row.id ? "Revoking…" : "Revoke Access…") {
                confirming = row
            }
            .font(FreesideFont.noticeAction)
            .foregroundStyle(Color.waxText)
            .buttonStyle(.plain)
            .readerTapTarget()
            .freesideFocusRing(cornerRadius: 4)
            .disabled(model.revokingID != nil)
            .accessibilityLabel("Revoke access for \(row.name)")
        }
        .exactInstants(activeInstants(row))
    }

    private func short(_ date: Date) -> String {
        FreesideFormat.shortTime(date, now: pinnedNow ?? .now, locale: locale, timeZone: timeZone)
    }

    private func activeLine(_ row: DevicesModel.Row) -> String {
        "Paired \(short(row.pairedAt)) · last seen \(row.lastSeenAt.map(short) ?? "never")"
    }

    private func activeInstants(_ row: DevicesModel.Row) -> [(label: String, date: Date)] {
        [("Paired", row.pairedAt)] + (row.lastSeenAt.map { [("Last seen", $0)] } ?? [])
    }

    private func revokedLine(_ row: DevicesModel.Row) -> String? {
        row.revokedAt.map { "Revoked \(short($0))" }
    }

    private func revokedInstants(_ row: DevicesModel.Row) -> [(label: String, date: Date)] {
        [("Paired", row.pairedAt)] + (row.revokedAt.map { [("Revoked", $0)] } ?? [])
    }

    static func confirmationTitle(for row: DevicesModel.Row, client: SettingsClient) -> String {
        row.isCurrent ? "Revoke access for \(row.name), \(Self.lowercased(client))?" : "Revoke access for \(row.name)?"
    }

    private static func lowercased(_ client: SettingsClient) -> String {
        switch client {
        case .mac: "this Mac"
        case .iPhone: "this iPhone"
        case .iPad: "this iPad"
        }
    }

    static func confirmationAction(for row: DevicesModel.Row) -> String {
        row.isCurrent ? "Revoke and Sign Out" : "Revoke Access"
    }

    static func confirmationMessage(
        for row: DevicesModel.Row, client: SettingsClient, unresolvedActionCount: Int
    ) -> String {
        guard row.isCurrent else {
            return
                "\(row.name) stops reading from and acting on this daemon right away. \(client.name) stays connected. "
                + "Pairing \(row.name) again takes a new code."
        }
        let base =
            "This app signs out and returns to pairing once the daemon confirms. Other devices keep their access. "
            + "Connecting again takes a new pairing code from the daemon's host."
        guard unresolvedActionCount > 0 else { return base }
        let actions =
            unresolvedActionCount == 1 ? "1 unresolved action" : "\(unresolvedActionCount) unresolved actions"
        return "\(base) \(actions) made under this pairing won't be retried."
    }
}

struct DeviceNotificationsSwitch: View {
    let model: DevicesModel
    let row: DevicesModel.Row
    var rendersInteractiveControls = true

    private var isOn: Bool {
        model.notificationsChangingID == row.id ? !row.notificationsEnabled : row.notificationsEnabled
    }

    var body: some View {
        if rendersInteractiveControls {
            Toggle(
                "Notifications",
                isOn: Binding(
                    get: { isOn },
                    set: { enabled in Task { await model.setNotifications(row.id, enabled: enabled) } })
            )
            .labelsHidden()
            .toggleStyle(.switch)
            .disabled(model.notificationsChangingID != nil)
            .accessibilityLabel("Notifications for \(row.name)")
        } else {
            SettingsToggleStandIn(isOn: isOn)
        }
    }
}
