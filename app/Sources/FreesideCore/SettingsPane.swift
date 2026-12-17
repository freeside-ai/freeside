import FreesideAPI
import SwiftUI

enum SettingsClient {
    case mac
    case iPhone
    case iPad

    @MainActor static var current: SettingsClient {
        #if os(macOS)
            .mac
        #else
            UIDevice.current.userInterfaceIdiom == .pad ? .iPad : .iPhone
        #endif
    }

    var name: String {
        switch self {
        case .mac: "This Mac"
        case .iPhone: "This iPhone"
        case .iPad: "This iPad"
        }
    }
}

@MainActor
struct SettingsSync {
    let devices: DevicesModel
    let routing: RoutingPolicyModel
    let workflow: WorkflowPolicyModel
    let executionHosts: ExecutionHostsModel
    let freshness: InboxStore.Freshness
    let lastUpdatedAt: Date?
    let revision: Int64?
    let projects: [String]
    let deviceID: String
    let unresolvedActionCount: Int
    let store: InboxStore
    let unattendedOperation: Components.Schemas.UnattendedOperationSnapshot?
    let updateDrainProgress: UpdateDrainProgress?

    var findings: SystemHealthFindings {
        SystemHealthFindings(open: store.openSnapshots, closed: store.closedSnapshots)
    }

    var deviceNames: [String: String] {
        let rows = [devices.currentDevice].compactMap(\.self) + devices.otherDevices + devices.revokedDevices
        return Dictionary(rows.map { ($0.id, $0.name) }, uniquingKeysWith: { first, _ in first })
    }
}

@MainActor
enum SettingsSummary {
    static func general(_ preferences: DecisionFlowPreferences) -> String {
        preferences.advancesToNextItem ? "Advance on" : "Advance off"
    }

    static func agents(_ routing: RoutingPolicyModel) -> String {
        if let pending = routing.pending, pending.receipt == nil { return "Unconfirmed" }
        if let pending = routing.poolLimits.pending, pending.receipt == nil,
            case .set_pool_limit = pending.command.payload
        {
            return "Unconfirmed"
        }
        guard let policy = routing.policy else { return "No policy" }
        var seen = Set<String>()
        let names = policy.roles.flatMap { $0.enrollments ?? $0.agents ?? [] }.filter { seen.insert($0).inserted }
        return names.isEmpty ? "Lineup order" : names.joined(separator: " · ")
    }

    static func workflow(_ workflow: WorkflowPolicyModel) -> String {
        if let pending = workflow.pending, pending.receipt == nil { return "Unconfirmed" }
        guard workflow.policy != nil else { return "Not synced" }
        let asking = Set(
            workflow.sections.flatMap { workflow.settings(in: $0) }
                .filter { WorkflowPolicyView.isGate($0.key) && $0.value == "true" }
                .map(\.key))
        switch asking.count {
        case 0: return "No gate asks first"
        case 1: return "1 gate asks first"
        case let count: return "\(count) gates ask first"
        }
    }

    static func devices(_ devices: DevicesModel, client: SettingsClient) -> String {
        switch devices.loadState {
        case .loading:
            return "Loading…"
        case .failed:
            return "Unavailable"
        case .loaded:
            let others = devices.otherDevices.count
            let revoked = devices.revokedDevices.count
            return [
                devices.currentDevice.map { _ in client.name },
                others == 0 ? nil : others == 1 ? "1 other" : "\(others) others",
                revoked == 0 ? nil : "\(revoked) revoked",
            ]
            .compactMap(\.self)
            .joined(separator: " · ")
        }
    }

    static func notifications(_ devices: DevicesModel) -> String {
        switch devices.loadState {
        case .loading: "Loading…"
        case .failed: "Unavailable"
        case .loaded: devices.currentDeviceNotificationsEnabled ? "On" : "Off"
        }
    }

    static func systemHealth(_ findings: SystemHealthFindings) -> String {
        switch (findings.openCount, findings.blockingCount) {
        case (0, _): "Nothing open"
        case (let open, 0): "\(open) open"
        case (let open, let blocking): "\(open) open · \(blocking) blocking"
        }
    }

    static func systemHealthCount(_ findings: SystemHealthFindings) -> String? {
        findings.openCount == 0 ? nil : "\(findings.openCount)"
    }

    static func daemon(_ freshness: InboxStore.Freshness) -> String {
        switch freshness {
        case .unvalidated: "Checking"
        case .fresh: "Connected"
        case .unreachable: "Unreachable"
        case .syncFailing: "Sync failing"
        case .incompatible: "Update needed"
        case .unauthenticated: "Revoked"
        }
    }
}

enum SettingsHost {
    static func line(_ url: URL?) -> String? {
        guard let host = url?.host() else { return nil }
        return url?.port.map { "\(host):\($0)" } ?? host
    }
}

struct SettingsPaneHead: View {
    var keyword: String? = nil
    let title: String
    var line: String? = nil
    @Environment(\.readerTreatment) private var readerTreatment

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            if let keyword {
                KeywordLabel(text: keyword)
            }
            VStack(alignment: .leading, spacing: readerTreatment ? 4 : 2) {
                Text(title)
                    .font(readerTreatment ? FreesideFont.readerTitle : FreesideFont.sheetAsk)
                    .foregroundStyle(Color.ink)
                    .accessibilityAddTraits(.isHeader)
                if let line {
                    Text(line)
                        .font(readerTreatment ? FreesideFont.readerContext : FreesideFont.cardBody)
                        .foregroundStyle(Color.inkDim)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
        .padding(.bottom, 4)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

struct SettingsSection<Content: View>: View {
    let keyword: String
    @ViewBuilder let content: Content
    @Environment(\.readerTreatment) private var readerTreatment

    var body: some View {
        VStack(alignment: .leading, spacing: readerTreatment ? 4 : 9) {
            if readerTreatment {
                SettingsSectionTitle(text: keyword)
            } else {
                KeywordLabel(text: keyword)
                    .accessibilityAddTraits(.isHeader)
            }
            content
        }
    }
}

struct SettingsNotice: View {
    let tone: Notice.Tone
    let title: String
    let sentence: String
    var action: Notice.Action? = nil
    var opensPlace = false

    var body: some View {
        StandingNotice(tone: tone, title: title, sentence: sentence, action: action, opensPlace: opensPlace)
            .background(tone.wash, in: RoundedRectangle(cornerRadius: ReaderScale.blockRadius))
    }
}

struct SettingsSectionTitle: View {
    let text: String

    var body: some View {
        Text(text)
            .font(FreesideFont.readerRowTitle)
            .foregroundStyle(Color.ink)
            .accessibilityAddTraits(.isHeader)
    }
}

struct SettingsGroup<Element, ID: Hashable, Row: View>: View {
    let elements: [Element]
    let id: KeyPath<Element, ID>
    @ViewBuilder let row: (Element) -> Row
    @Environment(\.readerTreatment) private var readerTreatment

    var body: some View {
        if readerTreatment {
            VStack(spacing: 0) {
                ForEach(elements, id: id) { element in
                    if element[keyPath: id] != elements.first?[keyPath: id] {
                        ReaderRule()
                    }
                    row(element)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        } else {
            VStack(spacing: 0) {
                ForEach(elements, id: id) { element in
                    if element[keyPath: id] != elements.first?[keyPath: id] {
                        Rectangle()
                            .fill(Color.rule)
                            .frame(height: 1)
                            .padding(.horizontal, 14)
                            .accessibilityHidden(true)
                    }
                    row(element)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Color.itemBorder, lineWidth: 1))
        }
    }
}

extension SettingsGroup where Element: Identifiable, ID == Element.ID {
    init(_ elements: [Element], @ViewBuilder row: @escaping (Element) -> Row) {
        self.init(elements: elements, id: \.id, row: row)
    }
}

extension SettingsGroup where Element: Hashable, ID == Element {
    init(_ elements: [Element], @ViewBuilder row: @escaping (Element) -> Row) {
        self.init(elements: elements, id: \.self, row: row)
    }
}

struct SettingsRow<Control: View>: View {
    let label: String
    var line: String? = nil
    var warning: String? = nil
    @ViewBuilder let control: Control
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Environment(\.readerTreatment) private var readerTreatment

    var body: some View {
        Group {
            if dynamicTypeSize.isAccessibilitySize {
                VStack(alignment: .leading, spacing: 8) {
                    labels
                    control
                }
            } else {
                HStack(spacing: 16) {
                    labels
                    Spacer(minLength: 0)
                    control
                }
            }
        }
        .padding(.horizontal, readerTreatment ? 0 : 14)
        .padding(.vertical, 10)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var labels: some View {
        VStack(alignment: .leading, spacing: readerTreatment ? 3 : 2) {
            Text(label)
                .font(readerTreatment ? FreesideFont.readerBody : FreesideFont.factLabel)
                .foregroundStyle(Color.ink)
            if let line {
                Text(line)
                    .font(readerTreatment ? FreesideFont.readerContext : FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if let warning {
                Text(warning)
                    .font(readerTreatment ? FreesideFont.readerContext : FreesideFont.cardBody)
                    .foregroundStyle(Color.waxText)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .accessibilityElement(children: .combine)
    }
}

extension SettingsRow where Control == EmptyView {
    init(label: String, line: String? = nil, warning: String? = nil) {
        self.init(label: label, line: line, warning: warning) { EmptyView() }
    }
}

struct SettingsPopupLabel: View {
    let text: String
    @Environment(\.isEnabled) private var isEnabled
    @Environment(\.readerTreatment) private var readerTreatment

    var body: some View {
        HStack(spacing: 8) {
            CappedWidth(maxWidth: 280) {
                Text(text)
                    .font(readerTreatment ? FreesideFont.readerAction : FreesideFont.actionLabel)
                    .foregroundStyle(isEnabled ? Color.ink : Color.inkFaint)
                    .fixedSize(horizontal: false, vertical: true)
            }
            Text("⌃⌄")
                .font(FreesideFont.disclosureGlyph)
                .foregroundStyle(Color.inkDim)
                .accessibilityHidden(true)
        }
        .padding(.vertical, 4)
        .padding(.leading, 10)
        .padding(.trailing, 8)
        .background(Color.ground2, in: RoundedRectangle(cornerRadius: 6))
        .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(Color.secondaryBorder, lineWidth: 1))
    }
}

enum SettingsPaneInsets {
    static func grammar(_ client: SettingsClient) -> EdgeInsets {
        switch client {
        case .mac: EdgeInsets(top: 18, leading: 22, bottom: 22, trailing: 22)
        case .iPhone, .iPad: EdgeInsets(top: 18, leading: 16, bottom: 16, trailing: 16)
        }
    }

    static func sectionSpacing(_ client: SettingsClient) -> CGFloat {
        client == .mac ? 18 : 20
    }
}

private struct CappedWidth: Layout {
    let maxWidth: CGFloat

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        subviews.first?.sizeThatFits(capped(proposal)) ?? .zero
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        subviews.first?.place(at: bounds.origin, proposal: ProposedViewSize(bounds.size))
    }

    private func capped(_ proposal: ProposedViewSize) -> ProposedViewSize {
        ProposedViewSize(width: min(proposal.width ?? .infinity, maxWidth), height: proposal.height)
    }
}

struct GeneralPane: View {
    let preferences: DecisionFlowPreferences
    var client: SettingsClient = .current
    var rendersInteractiveControls = true

    var body: some View {
        VStack(alignment: .leading, spacing: SettingsPaneInsets.sectionSpacing(client)) {
            SettingsPaneHead(title: "General", line: "Preferences for \(client.deviceName).")
            DecisionFlowSettingsView(
                preferences: preferences, rendersInteractiveControls: rendersInteractiveControls)
        }
    }
}

struct SettingsToggleStandIn: View {
    let isOn: Bool

    var body: some View {
        ZStack(alignment: isOn ? .trailing : .leading) {
            Capsule()
                .fill(isOn ? Color.accentText : Color.ground3)
                .overlay(Capsule().strokeBorder(isOn ? Color.clear : Color.secondaryBorder, lineWidth: 1))
            Circle()
                .fill(Color.ground2)
                .overlay(Circle().strokeBorder(isOn ? Color.clear : Color.secondaryBorder, lineWidth: 1))
                .frame(width: 16, height: 16)
                .padding(2)
        }
        .frame(width: 34, height: 20)
        .accessibilityElement()
        .accessibilityLabel(isOn ? "On" : "Off")
    }
}

struct SettingsPaneView: View {
    let page: NavigationModel.SettingsPage
    let sync: SettingsSync?
    let flowPreferences: DecisionFlowPreferences
    let host: String?
    var client: SettingsClient = .current
    #if os(macOS)
        var mac: DaemonPane.MacDaemon? = nil
    #endif
    var openFinding: (String) -> Void = { _ in }
    var listDefaults: UserDefaults = .standard
    var rendersInteractiveControls = true
    var targetPool: String?

    var body: some View {
        pane
            .readerTreatment(page.usesReaderTreatment)
            .frame(maxWidth: .infinity, alignment: .topLeading)
            .settingsNavigationTitle(page.title)
    }

    @ViewBuilder private var pane: some View {
        switch page {
        case .general:
            GeneralPane(
                preferences: flowPreferences, client: client,
                rendersInteractiveControls: rendersInteractiveControls
            )
            .padding(SettingsPaneInsets.grammar(client))
        case .agents:
            if let sync {
                VStack(alignment: .leading, spacing: SettingsPaneInsets.sectionSpacing(client)) {
                    RoutingPolicyView(
                        model: sync.routing, deviceNames: sync.deviceNames, client: client,
                        rendersInteractiveControls: rendersInteractiveControls
                    )
                    PoolLimitsView(
                        model: sync.routing.poolLimits, target: targetPool,
                        rendersInteractiveControls: rendersInteractiveControls)
                }
                .padding(SettingsPaneInsets.grammar(client))
            } else {
                unpaired
            }
        case .workflow:
            if let sync {
                WorkflowPolicyView(
                    model: sync.workflow, deviceNames: sync.deviceNames, client: client,
                    rendersInteractiveControls: rendersInteractiveControls
                )
                .padding(SettingsPaneInsets.grammar(client))
            } else {
                unpaired
            }
        case .devices:
            if let sync {
                DevicesView(
                    model: sync.devices, host: host, unresolvedActionCount: sync.unresolvedActionCount,
                    onPairDevice: pairDevice, client: client, rendersInteractiveControls: rendersInteractiveControls
                )
                .padding(SettingsPaneInsets.grammar(client))
            } else {
                unpaired
            }
        case .notifications:
            if let sync {
                NotificationsPane(
                    model: sync.devices,
                    openedAt: sync.devices.notificationOpens?.openedAt(deviceID: sync.deviceID),
                    client: client, rendersInteractiveControls: rendersInteractiveControls
                )
                .padding(SettingsPaneInsets.grammar(client))
            } else {
                unpaired
            }
        case .daemon:
            daemonPane
        case .systemHealth:
            if let sync {
                SystemHealthPane(
                    findings: sync.findings, operation: sync.unattendedOperation,
                    updateDrainProgress: sync.updateDrainProgress, freshness: sync.freshness,
                    lastUpdatedAt: sync.lastUpdatedAt, client: client, openFinding: openFinding,
                    preferences: ListSectionPreferences(defaults: listDefaults)
                )
                .padding(SettingsPaneInsets.grammar(client))
            } else {
                unpaired
            }
        }
    }

    private var pairDevice: (() -> Void)? {
        #if os(macOS)
            mac?.pairDevice
        #else
            nil
        #endif
    }

    @ViewBuilder private var daemonPane: some View {
        let daemonSync = sync.map {
            DaemonPane.Sync(
                freshness: $0.freshness, lastUpdatedAt: $0.lastUpdatedAt, revision: $0.revision,
                projects: $0.projects, hosts: $0.executionHosts)
        }
        #if os(macOS)
            if daemonSync != nil || mac != nil {
                DaemonPane(host: host, sync: daemonSync, client: client, mac: mac)
                    .padding(SettingsPaneInsets.grammar(client))
            } else {
                unpaired
            }
        #else
            if let daemonSync {
                DaemonPane(host: host, sync: daemonSync, client: client)
                    .padding(SettingsPaneInsets.grammar(client))
            } else {
                unpaired
            }
        #endif
    }

    private var unpaired: some View {
        UnpairedPane(title: page.title, client: client)
    }
}

extension NavigationModel.SettingsPage {
    var usesReaderTreatment: Bool {
        switch self {
        case .general, .daemon, .systemHealth: true
        case .agents, .workflow, .devices, .notifications: false
        }
    }
}

extension SettingsClient {
    var deviceName: String {
        switch self {
        case .mac: "this Mac"
        case .iPhone: "this iPhone"
        case .iPad: "this iPad"
        }
    }
}

extension View {
    func settingsNavigationTitle(_ title: String) -> some View {
        #if os(iOS)
            navigationTitle(title)
                .navigationBarTitleDisplayMode(.inline)
                .toolbar {
                    ToolbarItem(placement: .principal) {
                        Color.clear.frame(width: 1, height: 1).accessibilityHidden(true)
                    }
                }
        #else
            self
        #endif
    }
}

struct UnpairedPane: View {
    let title: String
    let client: SettingsClient

    var body: some View {
        VStack(alignment: .leading, spacing: SettingsPaneInsets.sectionSpacing(client)) {
            SettingsPaneHead(title: title)
            Text("Pair with a daemon to see this.")
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.inkDim)
        }
        .padding(SettingsPaneInsets.grammar(client))
    }
}
