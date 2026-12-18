import SwiftUI

struct DaemonPane: View {
    #if os(macOS)
        struct MacDaemon {
            let state: DaemonMenuState
            let actionError: String?
            let start: () -> Void
            let stop: () -> Void
            let openApprovalSettings: () -> Void
            var pairDevice: (() -> Void)? = nil
        }
    #endif

    private enum SyncRow: CaseIterable {
        case state
        case projects
    }

    struct Sync {
        let freshness: InboxStore.Freshness
        let lastUpdatedAt: Date?
        let revision: Int64?
        let projects: [String]
        let hosts: ExecutionHostsModel
    }

    let host: String?
    let sync: Sync?
    var client: SettingsClient = .current
    #if os(macOS)
        var mac: MacDaemon? = nil
    #endif

    @Environment(\.locale) private var locale
    @Environment(\.timeZone) private var timeZone
    @Environment(\.pinnedNow) private var pinnedNow
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @State private var confirmsStop = false

    var body: some View {
        VStack(alignment: .leading, spacing: SettingsPaneInsets.sectionSpacing(client)) {
            SettingsPaneHead(title: "Daemon", line: "The service this device syncs with.")
            hostRow
            if let sync {
                syncSection(sync)
                if sync.hosts.served {
                    ExecutionHostsSection(model: sync.hosts)
                        .readerTreatment(false)
                }
            } else {
                Text("Pair with this daemon to see sync.")
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
            }
            #if os(macOS)
                if let mac, mac.state != .unsupervised {
                    Button(action: mac.openApprovalSettings) {
                        ReaderLink(title: Text("Open Login Items"))
                            .readerTapTarget()
                    }
                    .buttonStyle(.plain)
                    .freesideFocusRing(cornerRadius: 4)
                    .accessibilityLabel("Open Login Items")
                }
            #endif
        }
    }

    @ViewBuilder private var hostRow: some View {
        #if os(macOS)
            if let mac {
                macHostRow(mac)
            } else {
                plainHostRow
            }
        #else
            plainHostRow
        #endif
    }

    private var plainHostRow: some View {
        SettingsGroup(["host"]) { _ in
            SettingsRow(label: host ?? "No daemon address")
        }
    }

    #if os(macOS)
        private func macHostRow(_ mac: MacDaemon) -> some View {
            VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
                let layout =
                    dynamicTypeSize.isAccessibilitySize
                    ? AnyLayout(VStackLayout(alignment: .leading, spacing: 10))
                    : AnyLayout(HStackLayout(alignment: .center, spacing: 16))
                layout {
                    VStack(alignment: .leading, spacing: 4) {
                        HStack(alignment: .firstTextBaseline, spacing: 10) {
                            Text(host ?? "No daemon address")
                                .font(FreesideFont.monoValue)
                                .foregroundStyle(Color.ink)
                            DaemonStateWord(state: mac.state)
                        }
                        if case .running(let health, _) = mac.state {
                            Text(
                                "freesided \(health.version) · started "
                                    + FreesideFormat.shortTime(
                                        health.startedAt, now: pinnedNow ?? .now, locale: locale,
                                        timeZone: timeZone)
                            )
                            .font(FreesideFont.readerContext)
                            .foregroundStyle(Color.inkDim)
                            .exactInstant(health.startedAt)
                        } else if let explanation = mac.state.explanation {
                            Text(explanation)
                                .font(FreesideFont.readerContext)
                                .foregroundStyle(Color.inkDim)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                    if !dynamicTypeSize.isAccessibilitySize {
                        Spacer(minLength: 0)
                    }
                    lifecycleButton(mac)
                }
                .padding(ReaderScale.blockPadding)
                .readerBlock()
                if let actionError = mac.actionError {
                    Notice(tone: .wax, keyword: "Failed", sentence: actionError)
                        .accessibilityElement(children: .combine)
                }
                if case .running(let health, _) = mac.state, let incompatibility = health.incompatibility {
                    Notice(
                        tone: .accent, keyword: "Update Needed",
                        sentence: CompatibilityWords(incompatibility: incompatibility, platform: .mac).notice
                    )
                    .accessibilityElement(children: .combine)
                }
            }
            .confirmationDialog(
                DaemonStopConfirmation.title, isPresented: $confirmsStop, titleVisibility: .visible
            ) {
                Button(DaemonStopConfirmation.confirm, role: .destructive, action: mac.stop)
                Button("Cancel", role: .cancel) {}
            } message: {
                Text(DaemonStopConfirmation.message)
            }
        }

        @ViewBuilder
        private func lifecycleButton(_ mac: MacDaemon) -> some View {
            switch mac.state.lifecycleControl {
            case .start:
                Button("Start Daemon", action: mac.start)
                    .buttonStyle(FreesideActionButtonStyle(tone: .primary, compact: true, expands: false))
            case .stop:
                Button(DaemonStopConfirmation.request) { confirmsStop = true }
                    .buttonStyle(FreesideActionButtonStyle(tone: .secondary, compact: true, expands: false))
            case nil:
                EmptyView()
            }
        }
    #endif

    private func syncSection(_ sync: Sync) -> some View {
        SettingsSection(keyword: "Sync") {
            SettingsGroup(SyncRow.allCases) { row in
                switch row {
                case .state:
                    SettingsRow(label: "State", line: stateLine(sync)) {
                        freshnessWord(sync.freshness)
                    }
                    .modifier(LastChangeInstant(date: sync.lastUpdatedAt))
                case .projects:
                    SettingsRow(
                        label: "Projects",
                        line: sync.projects.isEmpty ? "None known" : sync.projects.joined(separator: " · ")
                    ) {
                        if !sync.projects.isEmpty {
                            Text("\(sync.projects.count) known")
                                .font(FreesideFont.readerContext)
                                .foregroundStyle(Color.inkDim)
                        }
                    }
                }
            }
        }
    }

    private func stateLine(_ sync: Sync) -> String {
        let parts = [
            sync.lastUpdatedAt.map {
                "Last change "
                    + FreesideFormat.shortTime($0, now: pinnedNow ?? .now, locale: locale, timeZone: timeZone)
            },
            sync.revision.map { "revision \($0.formatted(.number.locale(locale)))" },
        ]
        .compactMap(\.self)
        return parts.isEmpty ? "Not synced yet" : parts.joined(separator: " · ")
    }

    private func freshnessWord(_ freshness: InboxStore.Freshness) -> some View {
        let color: Color =
            switch freshness {
            case .fresh: .waterText
            case .unvalidated: .inkDim
            case .incompatible: .accentText
            case .unreachable, .syncFailing, .unauthenticated: .waxText
            }
        return Text(SettingsSummary.daemon(freshness))
            .font(FreesideFont.readerHeading)
            .foregroundStyle(color)
    }
}

private struct LastChangeInstant: ViewModifier {
    let date: Date?

    func body(content: Content) -> some View {
        if let date {
            content.exactInstant(date)
        } else {
            content
        }
    }
}
