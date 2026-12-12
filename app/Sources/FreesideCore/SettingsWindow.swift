#if os(macOS)
    import FreesideAPI
    import SwiftUI

    public struct SettingsWindow: View {
        private let session: AppSession
        private let navigation: NavigationModel
        private let daemon: DaemonMenuModel?
        private let flowPreferences: DecisionFlowPreferences
        private let launchColorScheme: ColorScheme?
        private let launchDynamicTypeSize: DynamicTypeSize?
        private let openTask: (String) -> Void
        private let openSlotWaiters: (String) -> Void
        private let pairDevice: (() -> Void)?
        @Environment(\.dynamicTypeSize) private var systemDynamicTypeSize

        public init(
            session: AppSession, navigation: NavigationModel, daemon: DaemonMenuModel?,
            flowPreferences: DecisionFlowPreferences, launchInputs: LaunchInputs,
            openTask: @escaping (String) -> Void, openSlotWaiters: @escaping (String) -> Void,
            pairDevice: (() -> Void)? = nil
        ) {
            FreesideFont.registration
            self.session = session
            self.navigation = navigation
            self.daemon = daemon
            self.flowPreferences = flowPreferences
            self.openTask = openTask
            self.openSlotWaiters = openSlotWaiters
            self.pairDevice = pairDevice
            launchColorScheme = launchInputs.colorScheme
            launchDynamicTypeSize = launchInputs.dynamicTypeSize
        }

        public var body: some View {
            Group {
                if case .ready(let coordinator) = session.phase {
                    SyncedSettingsWindow(
                        session: session, coordinator: coordinator, navigation: navigation,
                        flowPreferences: flowPreferences, daemon: macDaemon, openTask: openTask,
                        openSlotWaiters: openSlotWaiters
                    )
                    .id(ObjectIdentifier(coordinator))
                } else {
                    SettingsWindowContent(
                        navigation: navigation, sync: nil, flowPreferences: flowPreferences,
                        host: SettingsHost.line(session.serverURL), daemon: macDaemon)
                }
            }
            .dynamicTypeSize(launchDynamicTypeSize ?? systemDynamicTypeSize)
            .preferredColorScheme(launchColorScheme)
            .textSelection(.enabled)
            .background(Color.ground)
            .tint(.accentText)
        }

        private var macDaemon: DaemonPane.MacDaemon? {
            guard let daemon else { return nil }
            return DaemonPane.MacDaemon(
                state: daemon.state, actionError: daemon.actionError,
                start: { Task { await daemon.start() } },
                stop: { Task { await daemon.stop() } },
                openApprovalSettings: { daemon.openApprovalSettings() },
                pairDevice: pairDevice)
        }
    }

    private struct SyncedSettingsWindow: View {
        let session: AppSession
        let coordinator: SyncCoordinator
        let navigation: NavigationModel
        let flowPreferences: DecisionFlowPreferences
        let daemon: DaemonPane.MacDaemon?
        let openTask: (String) -> Void
        let openSlotWaiters: (String) -> Void
        @State private var devices: DevicesModel
        @State private var routing: RoutingPolicyModel
        @State private var workflow: WorkflowPolicyModel
        @State private var usage: AccountUsageModel

        init(
            session: AppSession, coordinator: SyncCoordinator, navigation: NavigationModel,
            flowPreferences: DecisionFlowPreferences, daemon: DaemonPane.MacDaemon?,
            openTask: @escaping (String) -> Void, openSlotWaiters: @escaping (String) -> Void
        ) {
            self.session = session
            self.coordinator = coordinator
            self.navigation = navigation
            self.flowPreferences = flowPreferences
            self.daemon = daemon
            self.openTask = openTask
            self.openSlotWaiters = openSlotWaiters
            _devices = State(
                initialValue: DevicesModel(
                    coordinator: coordinator,
                    signOut: { try session.rePair(endingPairingOf: coordinator) }))
            _routing = State(initialValue: RoutingPolicyModel(coordinator: coordinator))
            _workflow = State(initialValue: WorkflowPolicyModel(coordinator: coordinator))
            _usage = State(initialValue: AccountUsageModel(coordinator: coordinator))
        }

        var body: some View {
            if case .incompatible(let incompatibility) = coordinator.store.freshness {
                CompatibilityRefusalView(incompatibility: incompatibility)
                    .frame(width: SettingsWindowContent.width)
                    .frame(minHeight: 520)
            } else {
                SettingsWindowContent(
                    navigation: navigation,
                    sync: SettingsSync(
                        devices: devices, routing: routing, workflow: workflow, usage: usage,
                        executionHosts: coordinator.executionHosts,
                        freshness: coordinator.store.freshness, lastUpdatedAt: coordinator.lastUpdatedAt,
                        revision: coordinator.cursors?.highestObservedServerRevision,
                        projects: coordinator.unifiedList.knownProjects,
                        deviceID: coordinator.store.device.deviceID,
                        unresolvedActionCount: FreesideRootView.unsentActionCount(
                            pendingCommands: coordinator.store.pendingCommandsByItemID.count,
                            pendingTaskSubmissions: coordinator.pendingTaskSubmissions.count,
                            taskStops: coordinator.pendingTaskStops.values,
                            taskCompletions: coordinator.pendingTaskCompletions.values,
                            taskDeletions: coordinator.pendingTaskDeletions.values),
                        store: coordinator.store, unattendedOperation: coordinator.unattendedOperation),
                    flowPreferences: flowPreferences,
                    host: SettingsHost.line(session.serverURL),
                    daemon: daemon,
                    tasks: coordinator.tasks,
                    openTask: openTask,
                    openSlotWaiters: openSlotWaiters
                )
                .task(id: devices.observedRevision) {
                    await devices.loadIfStale()
                }
                .executionHosts(coordinator.executionHosts)
            }
        }
    }

    struct SettingsWindowContent: View {
        static let width: CGFloat = 760
        static let sourceListWidth: CGFloat = 180
        static var paneWidth: CGFloat { width - sourceListWidth }

        let navigation: NavigationModel
        let sync: SettingsSync?
        let flowPreferences: DecisionFlowPreferences
        let host: String?
        let daemon: DaemonPane.MacDaemon?
        var tasks: [Components.Schemas.TaskSnapshot] = []
        var openTask: (String) -> Void = { _ in }
        var openSlotWaiters: (String) -> Void = { _ in }
        var listDefaults: UserDefaults = .standard
        var rendersInteractiveControls = true

        var body: some View {
            HStack(alignment: .top, spacing: 0) {
                sourceList
                Group {
                    if navigation.settingsPane == .systemHealth, let itemID = navigation.settingsFinding,
                        let sync
                    {
                        SystemHealthCardSeat(
                            itemID: itemID, store: sync.store, onBack: navigation.closeFinding,
                            onSelectItem: navigation.openFinding, tasks: tasks, onSelectTask: openTask,
                            rendersInteractiveControls: rendersInteractiveControls)
                    } else if rendersInteractiveControls {
                        ScrollView { pane }
                    } else {
                        pane
                    }
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            }
            .frame(width: Self.width)
            .frame(minHeight: 520)
            .background(Color.ground)
        }

        private var pane: some View {
            SettingsPaneView(
                page: navigation.settingsPane, sync: sync, flowPreferences: flowPreferences, host: host,
                client: .mac, mac: daemon, openFinding: navigation.openFinding,
                openSlotWaiters: openSlotWaiters, listDefaults: listDefaults,
                rendersInteractiveControls: rendersInteractiveControls)
        }

        private var sourceList: some View {
            VStack(alignment: .leading, spacing: 2) {
                ForEach(NavigationModel.SettingsPage.allCases, id: \.self) { page in
                    sourceItem(page)
                }
                Spacer(minLength: 16)
                VStack(alignment: .leading, spacing: 2) {
                    if let host {
                        Text(host)
                            .font(FreesideFont.trailingSummary)
                            .foregroundStyle(Color.inkDim)
                    }
                    if case .running(let health, _)? = daemon?.state {
                        Text("freesided \(health.version)")
                            .font(FreesideFont.trailingSummary)
                            .foregroundStyle(Color.inkFaint)
                    }
                }
                .padding(.horizontal, 10)
                .padding(.vertical, 6)
            }
            .padding(.horizontal, 8)
            .padding(.vertical, 12)
            .frame(width: Self.sourceListWidth, alignment: .leading)
            .frame(maxHeight: .infinity, alignment: .top)
            .background(Color.sidebarGround)
            .overlay(alignment: .trailing) {
                Rectangle().fill(Color.rule).frame(width: 1)
            }
        }

        private func sourceItem(_ page: NavigationModel.SettingsPage) -> some View {
            let selected = navigation.settingsPane == page
            return Button {
                navigation.selectSettingsPane(page)
            } label: {
                HStack(spacing: 8) {
                    Text(page.title)
                        .font(FreesideFont.factLabel)
                        .foregroundStyle(selected ? Color.ink : Color.inkDim)
                    Spacer(minLength: 0)
                    if let summary = summary(page) {
                        Text(summary)
                            .font(FreesideFont.trailingSummary)
                            .foregroundStyle(Color.inkDim)
                    }
                }
                .padding(.horizontal, 10)
                .padding(.vertical, 5)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(RoundedRectangle(cornerRadius: 6).fill(selected ? Color.accentWash : .clear))
                .contentShape(RoundedRectangle(cornerRadius: 6))
            }
            .buttonStyle(.plain)
            .accessibilityAddTraits(selected ? .isSelected : [])
        }

        private func summary(_ page: NavigationModel.SettingsPage) -> String? {
            guard page == .systemHealth, let sync else { return nil }
            return SettingsSummary.systemHealthCount(sync.findings)
        }
    }
#endif
