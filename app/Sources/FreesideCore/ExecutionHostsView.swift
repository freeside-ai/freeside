import FreesideAPI
import SwiftUI

extension EnvironmentValues {
    @Entry var executionHostNames = ExecutionHostNames()
}

extension View {
    func executionHosts(_ model: ExecutionHostsModel) -> some View {
        environment(\.executionHostNames, model.names)
            .task(id: model.loadKey) { await model.loadIfStale() }
    }
}

struct ExecutionHostsSection: View {
    let model: ExecutionHostsModel

    @Environment(\.locale) private var locale
    @Environment(\.timeZone) private var timeZone
    @Environment(\.pinnedNow) private var pinnedNow

    var body: some View {
        SettingsSection(keyword: "Execution hosts") {
            switch model.loadState {
            case .loading:
                Text("Loading execution hosts…")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            case .failed(let reason):
                Notice(tone: .wax, keyword: "Failed", sentence: reason)
                    .accessibilityElement(children: .combine)
                HStack {
                    Spacer(minLength: 0)
                    Button("Try Again") { Task { await model.reload() } }
                        .buttonStyle(FreesideActionButtonStyle(tone: .tertiary, expands: false))
                }
            case .loaded:
                SettingsGroup(elements: model.hosts, id: \.id) { host in
                    row(host)
                }
            }
        }
    }

    private func row(_ host: Components.Schemas.ExecutionHost) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            SettingsRow(
                label: ExecutionHostDisplay.name(of: host),
                line: ExecutionHostDisplay.runAccount(host.run_account)
            ) {
                chip(ExecutionHostDisplay.state(host.conditions.map(\.condition)))
            }
            if !host.conditions.isEmpty {
                VStack(alignment: .leading, spacing: 4) {
                    ForEach(Array(host.conditions.enumerated()), id: \.offset) { _, observed in
                        Text(conditionLine(observed))
                            .font(FreesideFont.cardBody)
                            .foregroundStyle(Color.ink)
                            .fixedSize(horizontal: false, vertical: true)
                            .exactInstant(observed.since)
                    }
                }
                .padding(.horizontal, 14)
                .padding(.bottom, 10)
            }
        }
    }

    private func conditionLine(_ observed: Components.Schemas.ExecutionHostObservedCondition) -> String {
        [
            ExecutionHostDisplay.label(observed.condition),
            ExecutionHostDisplay.reachLabel(observed.condition),
            "since "
                + FreesideFormat.shortTime(
                    observed.since, now: pinnedNow ?? .now, locale: locale, timeZone: timeZone),
        ]
        .compactMap(\.self)
        .joined(separator: " · ")
    }

    private func chip(_ state: ExecutionHostDisplay.State) -> StateChip {
        switch state {
        case .open: StateChip(label: state.label, cut: .ink)
        case .closed(.someLaunches), .unrecognized: StateChip(label: state.label, cut: .attention)
        case .closed(.everyLaunch): StateChip(label: state.label, color: .waxText)
        }
    }
}
