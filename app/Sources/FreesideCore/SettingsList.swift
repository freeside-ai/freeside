import SwiftUI

struct SettingsList: View {
    let navigation: NavigationModel
    let sync: SettingsSync
    let flowPreferences: DecisionFlowPreferences
    let host: String?
    var client: SettingsClient = .current
    var rendersInteractiveControls = true
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        Group {
            if rendersInteractiveControls {
                ScrollView { content }
            } else {
                content
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
        .background(Color.ground)
        .readerTreatment()
        .settingsNavigationTitle("Settings")
        .task(id: sync.devices.observedRevision) {
            guard rendersInteractiveControls else { return }
            await sync.devices.loadIfStale()
        }
    }

    private var content: some View {
        VStack(alignment: .leading, spacing: 16) {
            SettingsPaneHead(title: "Settings")
            SettingsGroup(NavigationModel.SettingsPage.allCases) { page in
                Button {
                    navigation.pushSettingsPane(page)
                } label: {
                    row(page.title, summary: summary(page))
                }
                .buttonStyle(.plain)
                .freesideFocusRing(cornerRadius: 4)
            }
            if let host {
                Text(host)
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(Color.inkDim)
            }
        }
        .padding(SettingsPaneInsets.grammar(client))
    }

    private func summary(_ page: NavigationModel.SettingsPage) -> String {
        switch page {
        case .general: SettingsSummary.general(flowPreferences)
        case .agents: SettingsSummary.agents(sync.routing)
        case .workflow: SettingsSummary.workflow(sync.workflow)
        case .devices: SettingsSummary.devices(sync.devices, client: client)
        case .notifications: SettingsSummary.notifications(sync.devices)
        case .daemon: SettingsSummary.daemon(sync.freshness)
        case .systemHealth: SettingsSummary.systemHealth(sync.findings)
        }
    }

    private func row(_ label: String, summary: String) -> some View {
        Group {
            if dynamicTypeSize.isAccessibilitySize {
                VStack(alignment: .leading, spacing: 3) {
                    rowLabel(label)
                    HStack(spacing: 8) {
                        rowSummary(summary)
                        Spacer(minLength: 0)
                        chevron
                    }
                }
            } else {
                HStack(spacing: 12) {
                    rowLabel(label)
                    Spacer(minLength: 0)
                    HStack(spacing: 8) {
                        rowSummary(summary)
                            .multilineTextAlignment(.trailing)
                        chevron
                    }
                }
            }
        }
        .padding(.vertical, 12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .contentShape(Rectangle())
        .accessibilityElement(children: .combine)
    }

    private func rowLabel(_ label: String) -> some View {
        Text(label)
            .font(FreesideFont.readerBody)
            .foregroundStyle(Color.ink)
    }

    private func rowSummary(_ summary: String) -> some View {
        Text(summary)
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.inkDim)
    }

    private var chevron: some View {
        Text("›")
            .font(FreesideFont.readerBody)
            .foregroundStyle(Color.inkDim)
            .accessibilityHidden(true)
    }
}
