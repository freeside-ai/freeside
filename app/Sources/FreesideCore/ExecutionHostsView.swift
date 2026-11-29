import FreesideAPI
import SwiftUI

extension EnvironmentValues {
    /// What a run, a hold, or a card names an execution host by. Each window
    /// root sets it; empty elsewhere, so a host shows its id.
    @Entry var executionHostNames = ExecutionHostNames()
}

extension View {
    /// Gives a window's surfaces the execution hosts' names, and keeps the
    /// list loaded while the window is on screen: when it appears, and again
    /// when sync observes a newer revision.
    func executionHosts(_ model: ExecutionHostsModel) -> some View {
        environment(\.executionHostNames, model.names)
            .task(id: model.loadKey) { await model.loadIfStale() }
    }
}

/// The Daemon pane's Execution Hosts section: each host the daemon places
/// cordoned work on, the account its runs execute as, and what closes it
/// since when.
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

    /// The host and its account, its state as a chip, and one line for each
    /// condition. The conditions sit under the row rather than beside the
    /// chip, so a long one keeps the row's whole width.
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
                    // By position: two conditions this app doesn't know read
                    // as the same value.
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
