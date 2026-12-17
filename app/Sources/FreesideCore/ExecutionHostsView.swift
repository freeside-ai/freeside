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
        SettingsSection(keyword: "Execution Hosts") {
            switch model.loadState {
            case .loading:
                Text("Loading execution hosts…")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            case .failed(let reason):
                Notice(tone: .wax, keyword: "Couldn't Load Execution Hosts", sentence: reason)
                    .accessibilityElement(children: .combine)
                HStack {
                    Spacer(minLength: 0)
                    Button("Try Again") { Task { await model.reload() } }
                        .buttonStyle(FreesideActionButtonStyle(tone: .tertiary, expands: false))
                }
            case .loaded:
                if model.hosts.isEmpty {
                    Text(Self.emptyLine)
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.inkDim)
                        .fixedSize(horizontal: false, vertical: true)
                } else {
                    SettingsGroup(elements: model.hosts, id: \.id) { host in
                        row(host)
                    }
                }
            }
        }
        .readerTreatment()
    }

    static let emptyLine = "The daemon reported no execution hosts."
    static let openLine = "No condition is closing it to launches."

    private func row(_ host: Components.Schemas.ExecutionHost) -> some View {
        let state = ExecutionHostDisplay.state(host.conditions.map(\.condition))
        return VStack(alignment: .leading, spacing: 4) {
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: 10) {
                    hostName(host)
                    chip(state)
                }
                VStack(alignment: .leading, spacing: 4) {
                    hostName(host)
                    chip(state)
                }
            }
            .accessibilityElement(children: .combine)
            if host.conditions.isEmpty {
                Text(Self.openLine)
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.ink)
                    .fixedSize(horizontal: false, vertical: true)
            } else {
                ForEach(Array(host.conditions.enumerated()), id: \.offset) { _, observed in
                    Text(conditionLine(observed))
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.ink)
                        .fixedSize(horizontal: false, vertical: true)
                        .exactInstant(observed.since)
                }
            }
            Text(ExecutionHostDisplay.runAccount(host.run_account))
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 10)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func hostName(_ host: Components.Schemas.ExecutionHost) -> some View {
        Text(ExecutionHostDisplay.name(of: host))
            .font(FreesideFont.factLabel)
            .foregroundStyle(Color.ink)
            .fixedSize(horizontal: false, vertical: true)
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
