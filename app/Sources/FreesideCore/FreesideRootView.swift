import FreesideAPI
import SwiftUI

public struct FreesideRootView: View {
    @Environment(\.dynamicTypeSize) private var systemDynamicTypeSize
    @Environment(\.scenePhase) private var scenePhase
    #if os(macOS)
        @Environment(\.openSettings) private var openSettings
        @Environment(\.openWindow) private var openWindow
        @State private var columnPlace = ColumnPlaceMemory()
    #else
        @State private var settingsModels = SettingsModelCache()
    #endif
    @State private var session: AppSession
    @State private var navigation: NavigationModel
    @State private var feedback: DecisionFeedbackModel
    @State private var flowPreferences: DecisionFlowPreferences
    @State private var listPreferences = ListSectionPreferences()
    @State private var workHoursModels = WorkHoursModelCache()
    private let notificationOpens: NotificationOpenLog
    @State private var technicalDetailsRequest: TechnicalDetailsRevealRequest?
    @State private var showsInboxClearResult: Bool
    @State private var connectionAddress = ""
    @State private var stopRecoveryPresented = false
    @State private var pageMemory = TaskPageMemory()
    @State private var rePairConfirmationPresented = false
    @State private var rePairFailure: String?
    @State private var splitVisibility = NavigationSplitViewVisibility.automatic
    private let launchColorScheme: ColorScheme?
    private let launchProjectID: String?
    private let launchDetailsExpanded: Bool
    private let launchDynamicTypeSize: DynamicTypeSize?
    private let environment: FreesideEnvironment

    @MainActor
    public init(
        session: AppSession,
        launchInputs: LaunchInputs = .standard(),
        navigation: NavigationModel? = nil,
        flowPreferences: DecisionFlowPreferences? = nil,
        notificationOpens: NotificationOpenLog? = nil,
        environment: FreesideEnvironment = .prod
    ) {
        FreesideFont.registration
        FreesideNavigationChrome.apply()
        _session = State(initialValue: session)
        _navigation = State(
            initialValue: navigation ?? NavigationModel(launchInputs: launchInputs))
        _feedback = State(initialValue: DecisionFeedbackModel())
        _flowPreferences = State(
            initialValue: flowPreferences ?? DecisionFlowPreferences())
        self.notificationOpens = notificationOpens ?? NotificationOpenLog()
        _technicalDetailsRequest = State(initialValue: nil)
        _showsInboxClearResult = State(initialValue: false)
        launchColorScheme = launchInputs.colorScheme
        launchProjectID = launchInputs.projectID
        launchDetailsExpanded = launchInputs.detailsExpanded
        launchDynamicTypeSize = launchInputs.dynamicTypeSize
        self.environment = environment
    }

    @MainActor
    init(session: AppSession, navigation: NavigationModel, showsInboxClearResult: Bool) {
        self.init(session: session, navigation: navigation)
        _showsInboxClearResult = State(initialValue: showsInboxClearResult)
    }

    @MainActor
    public init() {
        self.init(session: .fromEnvironment())
    }

    public var body: some View {
        Group {
            switch session.phase {
            case .needsConnection:
                DaemonConnectionView(address: $connectionAddress, refusal: session.connectionRefusal) { url in
                    connectionAddress = url.absoluteString
                    session.connect(serverURL: url)
                }
            case .needsPairing(let model):
                PairingView(
                    model: model,
                    address: session.serverURL,
                    onChangeServer: connectionAddress.isEmpty ? nil : { session.changeServer() },
                    onPaired: { credential in session.completePairing(credential) })
            case .ready(let coordinator):
                synced(coordinator)
            }
        }
        .environment(\.poolNavigation, navigation)
        .dynamicTypeSize(launchDynamicTypeSize ?? systemDynamicTypeSize)
        .textSelection(.enabled)
        .preferredColorScheme(launchColorScheme)
        .background(Color.ground)
        .tint(.accentText)
        .measuresSheetPresenter()
        #if os(macOS)
            .toolbarBackground(.hidden, for: .windowToolbar)
            .navigationSubtitle(windowSubtitle ?? "")
        #endif
    }

    private var windowSubtitle: String? {
        WindowSubtitle.text(
            environment: environment, serverURL: session.serverURL,
            readinessDirectory: session.readinessDirectory)
    }

    static func showsRevokedPane(
        freshness: InboxStore.Freshness, path: [NavigationModel.Destination]
    ) -> Bool {
        FreshnessBanner.showsRePairAction(for: freshness, hasHandler: true) && path.isEmpty
    }

    private func bannerRePair(_ freshness: InboxStore.Freshness) -> (() -> Void)? {
        #if os(macOS)
            if Self.showsRevokedPane(freshness: freshness, path: navigation.path) {
                return nil
            }
        #endif
        return { rePairConfirmationPresented = true }
    }

    private var standingNoticesDrawInDetailColumn: Bool {
        #if os(macOS)
            splitVisibility != .detailOnly
        #else
            false
        #endif
    }

    private var windowNoticeGround: Color {
        #if os(iOS)
            navigation.phoneRoute.isEmpty ? .sidebarGround : .ground
        #else
            .ground
        #endif
    }

    private var drawsPlaceholderInDetailColumn: Bool {
        #if os(macOS)
            navigation.path.isEmpty
        #else
            false
        #endif
    }

    private func standingNotices(
        _ coordinator: SyncCoordinator, placement: StandingNoticePlacement
    ) -> StandingNotices {
        StandingNotices(
            saveWarning: coordinator.promptHistory.saveWarning,
            onDismissSaveWarning: { coordinator.promptHistory.saveWarning = nil },
            freshness: coordinator.store.freshness,
            lastUpdatedAt: coordinator.lastUpdatedAt,
            onRefresh: coordinator.refresh,
            onRePair: bannerRePair(coordinator.store.freshness),
            operation: coordinator.unattendedOperation,
            updateDrainProgress: coordinator.updateDrainProgress,
            reason: { coordinator.store.openItemReason($0) },
            diagnosticCode: { coordinator.store.openItemDiagnosticCode($0) },
            onOpenSystemHealth: openSystemHealth,
            placement: placement)
    }

    private func openSystemHealth(_ itemID: String?) {
        navigation.openSystemHealth(finding: itemID)
        #if os(macOS)
            openSettings()
        #endif
    }

    private func synced(_ coordinator: SyncCoordinator) -> some View {
        @Bindable var navigation = navigation
        let pendingUnderOldPairing = Self.unsentActionCount(coordinator)
        return VStack(spacing: 0) {
            if case .incompatible(let incompatibility) = coordinator.store.freshness {
                CompatibilityRefusalView(incompatibility: incompatibility, checkAgain: coordinator.refresh)
            } else {
                if !standingNoticesDrawInDetailColumn {
                    standingNotices(coordinator, placement: .window)
                        .background(windowNoticeGround)
                }
                platformNavigation(coordinator)
                    .executionHosts(coordinator.executionHosts)
            }
        }
        .task {
            #if os(iOS)
                coordinator.startReachabilityMonitoring()
                defer { coordinator.stopReachabilityMonitoring() }
                await coordinator.heartbeatLoop(every: SyncCoordinator.heartbeatInterval)
            #endif
        }
        .onAppear { coordinator.automations.visible = true }
        .onDisappear { coordinator.automations.visible = false }
        .task(id: coordinator.automations.currentSource) { await coordinator.automations.refresh() }
        .onChange(of: scenePhase) {
            guard scenePhase == .active else { return }
            Task { await coordinator.automaticRefresh() }
        }
        .onChange(of: Self.routedTaskID(navigation.pagePath, in: coordinator.unifiedList), initial: true) {
            pageMemory.reset(forRoutedTaskID: $1)
        }
        .onChange(of: navigation.abandonedPages) { pageMemory.forgetPlace() }
        .opensLinkedCards(from: navigation, in: pageMemory)
        #if os(macOS)
            .onChange(of: navigation.pagePath) { columnPlace.forget() }
        #endif
        .onChange(of: navigation.attentionSelection) {
            technicalDetailsRequest = technicalDetailsRequest?.retained(
                for: navigation.attentionSelection)
        }
        .onChange(of: navigation.slotWaitersRequest, initial: true) { _, pool in
            guard let pool else { return }
            navigation.consumeSlotWaitersRequest()
            chooseNarrowing(.waitingForSlot(pool: pool), coordinator: coordinator)
        }
        .onChange(of: coordinator.store.openSnapshots.map(\.item.id)) {
            if coordinator.hasNeedsYouRows {
                showsInboxClearResult = false
            }
        }
        .onChange(of: FreshnessBanner.showsRePairAction(for: coordinator.store.freshness, hasHandler: true)) {
            if !FreshnessBanner.showsRePairAction(for: coordinator.store.freshness, hasHandler: true) {
                rePairConfirmationPresented = false
            }
        }
        #if os(macOS)
            .task(id: navigation.settingsWindowRequested) {
                guard navigation.settingsWindowRequested else { return }
                navigation.consumeSettingsWindowRequest()
                openSettings()
            }
            .task(id: navigation.usageWindowRequested) {
                guard navigation.usageWindowRequested else { return }
                navigation.consumeUsageWindowRequest()
                openWindow(id: UsageWindow.id)
            }
        #endif
        .confirmationDialog(
            "Pair this device again?",
            isPresented: $rePairConfirmationPresented,
            titleVisibility: .visible
        ) {
            Button("Pair Again", role: .destructive) {
                performRePair(for: coordinator.store.freshness)
            }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text(Self.rePairConfirmationMessage(pendingUnderOldPairing: pendingUnderOldPairing))
        }
        .alert(
            "Couldn't pair again",
            isPresented: Binding(
                get: { rePairFailure != nil },
                set: { if !$0 { rePairFailure = nil } })
        ) {
            Button("OK", role: .cancel) { rePairFailure = nil }
        } message: {
            Text(rePairFailure ?? "")
        }
    }

    private func performRePair(for freshness: InboxStore.Freshness) {
        guard FreshnessBanner.showsRePairAction(for: freshness, hasHandler: true) else { return }
        do {
            try session.rePair()
        } catch {
            rePairFailure = Self.rePairFailureMessage
        }
    }

    static let rePairFailureMessage =
        "This device's stored credential couldn't be removed, so removal isn't confirmed and it may still be paired. Try again."

    static func unsentActionCount(_ coordinator: SyncCoordinator) -> Int {
        unsentActionCount(
            pendingCommands: coordinator.store.pendingCommandsByItemID.count + coordinator.automationCommands.count,
            pendingTaskSubmissions: coordinator.pendingTaskSubmissions.count,
            taskStops: coordinator.pendingTaskStops.values,
            taskCompletions: coordinator.pendingTaskCompletions.values,
            taskDeletions: coordinator.pendingTaskDeletions.values)
    }

    static func unsentActionCount(
        pendingCommands: Int,
        pendingTaskSubmissions: Int,
        taskStops: some Sequence<PendingTaskStop>,
        taskCompletions: some Sequence<PendingTaskCompletion>,
        taskDeletions: some Sequence<PendingTaskDeletion>
    ) -> Int {
        pendingCommands + pendingTaskSubmissions
            + taskStops.filter { $0.receipt == nil }.count
            + taskCompletions.filter { $0.receipt == nil }.count
            + taskDeletions.filter { $0.receipt == nil }.count
    }

    private var phoneNotificationSubscription: DeviceNtfySubscription? {
        #if os(iOS)
            session.ntfySubscription
        #else
            nil
        #endif
    }

    static func rePairConfirmationMessage(pendingUnderOldPairing: Int) -> String {
        let base =
            "This removes this device's stored credential and returns to pairing for the same daemon. Cached items are kept and become readable again after pairing."
        guard pendingUnderOldPairing > 0 else { return base }
        let actions =
            pendingUnderOldPairing == 1
            ? "1 unresolved action" : "\(pendingUnderOldPairing) unresolved actions"
        return
            "\(base) \(actions) made under the old pairing won't be retried."
    }

    @ViewBuilder
    private func platformNavigation(_ coordinator: SyncCoordinator) -> some View {
        #if os(iOS)
            listStack(coordinator)
        #else
            NavigationSplitView(columnVisibility: $splitVisibility) {
                unifiedList(coordinator)
                    .safeAreaInset(edge: .bottom, spacing: 0) {
                        SidebarFooter(
                            freshness: coordinator.store.freshness,
                            lastUpdatedAt: coordinator.lastUpdatedAt,
                            showsWorkStatus: navigation.showsWorkStatus,
                            listLoaded: coordinator.store.loadState == .loaded,
                            onOpenSettings: { openSettings() },
                            onOpenWorkStatus: { navigation.route(to: .workStatus) },
                            onOpenUsage: { openWindow(id: UsageWindow.id) },
                            onLeaveWorkStatus: { navigation.leaveWorkStatus(in: coordinator) })
                    }
                    .background(Color.sidebarGround)
                    .navigationSplitViewColumnWidth(min: 280, ideal: 320)
            } detail: {
                VStack(spacing: 0) {
                    DecisionFeedbackBanner(
                        feedback: feedback,
                        onView: viewConcludedItem,
                        placement: .detailColumn)
                    StandingDetailColumn(
                        notices: standingNoticesDrawInDetailColumn
                            ? standingNotices(coordinator, placement: .detailColumn) : nil
                    ) { topMargin in
                        Group {
                            if Self.showsRevokedPane(
                                freshness: coordinator.store.freshness, path: navigation.path)
                            {
                                RevokedPane { rePairConfirmationPresented = true }
                            } else {
                                macDetail(coordinator, topMargin: topMargin)
                            }
                        }
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                    }
                    .background(Color.ground)
                }
            }
            .toolbar {
                ToolbarItemGroup {
                    submissionRecoveryButton(coordinator)
                }
                RefreshToolbarItem { Task { await coordinator.refresh() } }
            }
            .sheet(isPresented: Bindable(navigation).newTaskComposerPresented) {
                NewTaskSheet(
                    projects: coordinator.composerProjects,
                    projectRepositories: coordinator.composerProjectRepositories,
                    model: TaskSubmissionModel(coordinator: coordinator),
                    draftStore: coordinator.newTaskDraft,
                    onSubmitted: { routeToSubmittedTask($0, coordinator: coordinator) }
                )
                .dynamicTypeSize(launchDynamicTypeSize ?? systemDynamicTypeSize)
            }
            .sheet(isPresented: Bindable(navigation).submissionRecoveryPresented) {
                submissionRecoverySheet(coordinator)
            }
        #endif
    }

    private func decisionCard(
        _ itemID: String, coordinator: SyncCoordinator, topMargin: CGFloat? = nil,
        seat: DecisionDetailView.PageSeat? = nil
    ) -> DecisionDetailView {
        DecisionDetailView(
            store: coordinator.store,
            itemID: itemID,
            detailsExpanded: launchDetailsExpanded,
            detailsRevealRequest: technicalDetailsRequest,
            onConsumeDetailsRevealRequest: consumeTechnicalDetailsRequest,
            launchComposer: navigation.launchComposer(for: itemID),
            onConsumeLaunchComposer: navigation.consumeLaunchComposer,
            findingReasonPreferences: .shared,
            topMargin: topMargin,
            seat: seat,
            onSelectItem: openItem,
            tasks: coordinator.tasks,
            onSelectTask: { navigation.route(to: coordinator.unifiedList.destination(forTask: $0)) },
            usagePools: coordinator.usagePools,
            runTimelines: .init(
                timelines: coordinator.timelinesByRunID, runs: coordinator.runs,
                cursors: coordinator.cursors, cacheDiscardGeneration: coordinator.cacheDiscardGeneration,
                runTimelineRetries: coordinator.runTimelineRetries,
                load: coordinator.refreshTimeline),
            servesQuestionOptionAnswers: coordinator.daemonFeatures.contains(.question_option_answers),
            onConclusion: { conclusion in
                handleConclusion(conclusion, coordinator: coordinator)
            })
    }

    private func taskPage(
        _ task: Components.Schemas.TaskSnapshot, leadingItemID: String?, coordinator: SyncCoordinator,
        topMargin: CGFloat? = nil
    ) -> TaskPageHost {
        TaskPageHost(
            coordinator: coordinator, snapshot: task, leadingItemID: leadingItemID, topMargin: topMargin,
            memory: pageMemory,
            onOpenRun: { pageMemory.openRun($0, taskID: task.task.id, in: navigation) },
            onOpenItem: openItem,
            onOpenTimelineItem: { pageMemory.openTimelineItem($0, in: navigation) },
            onReturnToTask: earlierCardReturn,
            identifiersOpenAtLaunch: launchDetailsExpanded,
            card: { itemID, seat in decisionCard(itemID, coordinator: coordinator, seat: seat) })
    }

    private func unifiedList(_ coordinator: SyncCoordinator) -> some View {
        UnifiedListView(
            store: coordinator.store,
            tasks: coordinator.tasks,
            runs: coordinator.runs,
            configuredProjects: (coordinator.configuredProjects?.map(\.project_id) ?? [])
                + coordinator.automations.projects,
            notices: coordinator.automations.notices,
            taskTimelines: coordinator.taskTimelinesByTaskID,
            runTimelines: coordinator.timelinesByRunID,
            cursors: coordinator.cursors,
            cacheDiscardGeneration: coordinator.cacheDiscardGeneration,
            taskTimelineRetries: coordinator.taskTimelineRetries,
            onLoadTimeline: coordinator.refreshTaskTimeline,
            navigation: navigation,
            preferences: listPreferences,
            launchProjectID: launchProjectID,
            newTaskBlockedReason: TaskSubmissionModel.composeBlockedReason(
                freshness: coordinator.store.freshness),
            drawsFilteredEmpty: !drawsPlaceholderInDetailColumn,
            draftStore: coordinator.newTaskDraft,
            lastUpdatedAt: coordinator.lastUpdatedAt,
            lastAttemptAt: coordinator.lastAttemptAt,
            onRefresh: coordinator.refresh,
            onRevealTechnicalDetails: revealTechnicalDetails)
    }

    static func settingsBadge(openFindings: Int?) -> String? {
        guard let openFindings, openFindings > 0 else { return nil }
        return "\(openFindings)"
    }

    #if os(iOS)
        private func phoneSettingsButton(_ coordinator: SyncCoordinator) -> some View {
            let badge = Self.settingsBadge(openFindings: coordinator.openFindingCount)
            return Button {
                navigation.openSettings()
            } label: {
                SettingsGearLabel(badge: badge)
            }
            .accessibilityLabel("Settings")
            .accessibilityValue(badge.map { "\($0) open in System Health" } ?? "")
            .accessibilityShowsLargeContentViewer {
                Label("Settings", systemImage: "gearshape")
            }
            .accessibilityIdentifier("settings-gear")
        }

        private func phoneWorkStatusButton(_ coordinator: SyncCoordinator) -> some View {
            Button {
                navigation.route(to: .workStatus)
            } label: {
                Image(systemName: "chart.bar.xaxis")
            }
            .accessibilityLabel("Work Status")
            .accessibilityShowsLargeContentViewer {
                Label("Work Status", systemImage: "chart.bar.xaxis")
            }
            .disabled(coordinator.store.loadState != .loaded)
        }

        private var phoneUsageButton: some View {
            Button {
                navigation.openUsage()
            } label: {
                Image(systemName: "gauge.with.needle")
            }
            .accessibilityLabel("Usage")
            .accessibilityShowsLargeContentViewer {
                Label("Usage", systemImage: "gauge.with.needle")
            }
            .accessibilityIdentifier("usage-button")
        }
    #endif

    @ViewBuilder
    private func submissionRecoveryButton(_ coordinator: SyncCoordinator) -> some View {
        if !coordinator.pendingTaskStops.isEmpty {
            Button("Pending Stops (\(coordinator.pendingTaskStops.count))") { stopRecoveryPresented = true }
                .sheet(isPresented: $stopRecoveryPresented) { TaskStopRecoveryView(coordinator: coordinator) }
        }
        if !coordinator.pendingTaskSubmissions.isEmpty {
            Button {
                navigation.submissionRecoveryPresented = true
            } label: {
                Text("Unconfirmed (\(coordinator.pendingTaskSubmissions.count))")
            }
            .accessibilityLabel("Unconfirmed submissions (\(coordinator.pendingTaskSubmissions.count))")
            .help("Unconfirmed submissions")
        }
    }

    private func submissionRecoverySheet(_ coordinator: SyncCoordinator) -> some View {
        TaskSubmissionRecoverySheet(
            model: TaskSubmissionModel(coordinator: coordinator),
            onRecovered: { routeToSubmittedTask($0, coordinator: coordinator) }
        )
        .dynamicTypeSize(launchDynamicTypeSize ?? systemDynamicTypeSize)
    }

    #if os(iOS)
        private func listStack(_ coordinator: SyncCoordinator) -> some View {
            VStack(spacing: 0) {
                DecisionFeedbackBanner(feedback: feedback, onView: viewConcludedItem)
                    .background(windowNoticeGround)
                NavigationStack(path: phoneRoute) {
                    unifiedList(coordinator)
                        .safeAreaInset(edge: .top, spacing: 0) { recoveryRow(coordinator) }
                        .toolbar {
                            ToolbarItemGroup(placement: .bottomBar) {
                                phoneSettingsButton(coordinator)
                                phoneWorkStatusButton(coordinator)
                                phoneUsageButton
                                Spacer()
                                if case .loaded = coordinator.store.loadState {
                                    newTaskButton(coordinator)
                                }
                            }
                        }
                        .toolbar(.hidden, for: .navigationBar)
                        .sheet(isPresented: Bindable(navigation).newTaskComposerPresented) {
                            NewTaskSheet(
                                projects: coordinator.composerProjects,
                                projectRepositories: coordinator.composerProjectRepositories,
                                model: TaskSubmissionModel(coordinator: coordinator),
                                draftStore: coordinator.newTaskDraft,
                                onSubmitted: { routeToSubmittedTask($0, coordinator: coordinator) }
                            )
                            .dynamicTypeSize(launchDynamicTypeSize ?? systemDynamicTypeSize)
                        }
                        .sheet(isPresented: Bindable(navigation).submissionRecoveryPresented) {
                            submissionRecoverySheet(coordinator)
                        }
                        .navigationDestination(for: NavigationModel.PhoneRoute.self) { route in
                            switch route {
                            case .destination(let destination):
                                phoneDetail(destination, coordinator: coordinator)
                            case .scopedTasks:
                                scopedTasks(coordinator)
                            case .usage:
                                let model = AccountUsageModel(coordinator: coordinator)
                                ScrollView {
                                    UsagePage(
                                        model: model,
                                        openSlotWaiters: navigation.showSlotWaiters(pool:))
                                }
                                .task { await model.refreshOnOpen() }
                                .background(Color.ground)
                            case .settings(.list):
                                SettingsList(
                                    navigation: navigation, sync: settingsSync(coordinator),
                                    flowPreferences: flowPreferences,
                                    host: SettingsHost.line(session.serverURL))
                            case .settings(.pane(let page)):
                                let sync = settingsSync(coordinator)
                                ScrollViewReader { proxy in
                                    ScrollView {
                                        SettingsPaneView(
                                            page: page, sync: sync, flowPreferences: flowPreferences,
                                            host: SettingsHost.line(session.serverURL),
                                            openFinding: navigation.openFinding, targetPool: navigation.targetPool)
                                    }.onChange(of: navigation.poolScrollRequest, initial: true) {
                                        if let pool = navigation.targetPool { proxy.scrollTo(pool, anchor: .top) }
                                    }
                                }
                                .background(Color.ground)
                                .task(id: sync.devices.observedRevision) {
                                    await sync.devices.loadIfStale()
                                }
                            case .settings(.finding(let itemID)):
                                DecisionDetailView(
                                    store: coordinator.store, itemID: itemID,
                                    findingReasonPreferences: .shared,
                                    onSelectItem: navigation.openFinding,
                                    tasks: coordinator.tasks,
                                    onSelectTask: { navigation.route(to: .task($0)) })
                            }
                        }
                }
            }
        }

        private var phoneRoute: Binding<[NavigationModel.PhoneRoute]> {
            Binding(get: { navigation.phoneRoute }, set: { navigation.setPhoneRoute($0) })
        }

        private func settingsSync(_ coordinator: SyncCoordinator) -> SettingsSync {
            let models = settingsModels.models(for: coordinator) {
                SettingsModelCache.Models(
                    devices: DevicesModel(
                        coordinator: coordinator,
                        notificationSubscription: phoneNotificationSubscription,
                        notificationOpens: notificationOpens,
                        signOut: {
                            try session.rePair(endingPairingOf: coordinator)
                            if case .needsPairing = session.phase { navigation.returnToList() }
                        }),
                    routing: RoutingPolicyModel(coordinator: coordinator),
                    workflow: WorkflowPolicyModel(coordinator: coordinator))
            }
            return SettingsSync(
                devices: models.devices, routing: models.routing, workflow: models.workflow,
                executionHosts: coordinator.executionHosts,
                freshness: coordinator.store.freshness, lastUpdatedAt: coordinator.lastUpdatedAt,
                revision: coordinator.cursors?.highestObservedServerRevision,
                projects: coordinator.unifiedList.knownProjects,
                deviceID: coordinator.store.device.deviceID,
                unresolvedActionCount: Self.unsentActionCount(coordinator),
                store: coordinator.store, unattendedOperation: coordinator.unattendedOperation,
                updateDrainProgress: coordinator.updateDrainProgress)
        }

        @ViewBuilder
        private func phoneDetail(
            _ destination: NavigationModel.Destination, coordinator: SyncCoordinator
        ) -> some View {
            switch NavigationModel.surface(for: destination, in: coordinator.unifiedList) {
            case .card(let itemID):
                decisionCard(itemID, coordinator: coordinator)
            case .taskPage(let taskID, let leadingItemID):
                if let task = coordinator.tasks.first(where: { $0.task.id == taskID }) {
                    taskPage(task, leadingItemID: leadingItemID, coordinator: coordinator)
                        .id(destination == navigation.path.first ? AnyHashable(taskID) : AnyHashable(destination))
                } else {
                    unavailableDetail
                }
            case .run(_, let runID):
                if let run = coordinator.runs.first(where: { $0.run.id == runID }) {
                    RunTimelineView(coordinator: coordinator, snapshot: run)
                } else {
                    unavailableDetail
                }
            case .workStatus:
                workStatus(coordinator)
                    .readerPageTitle("Work Status")
            case .automation(let notice):
                automationDetail(coordinator, notice: notice)
                    .readerPageTitle(notice.scope.title)
            }
        }

        private func scopedTasks(_ coordinator: SyncCoordinator) -> some View {
            ScopedTasksView(
                title: coordinator.store.narrowing?.label ?? "All Tasks",
                rows: ScopedTasksView.rows(coordinator.unifiedList, runs: coordinator.runs),
                onOpenTask: { navigation.route(to: .task($0)) },
                onClear: {
                    coordinator.store.selectNarrowing(nil)
                    navigation.closeScopedTasks()
                })
        }

        private var unavailableDetail: some View {
            UnavailableStateView(
                glyph: .tasks, title: "Not available",
                description: "This task or run is no longer available.",
                seat: .detailColumn)
        }

        @ViewBuilder
        private func recoveryRow(_ coordinator: SyncCoordinator) -> some View {
            if !coordinator.pendingTaskStops.isEmpty || !coordinator.pendingTaskSubmissions.isEmpty {
                HStack(spacing: 16) {
                    Spacer()
                    submissionRecoveryButton(coordinator)
                }
                .padding(.horizontal)
                .padding(.bottom, 8)
            }
        }

        private func newTaskButton(_ coordinator: SyncCoordinator) -> some View {
            let blockedReason = TaskSubmissionModel.composeBlockedReason(
                freshness: coordinator.store.freshness)
            return Button {
                navigation.newTaskComposerPresented = true
            } label: {
                Label("New Task", systemImage: "plus")
            }
            .help(blockedReason ?? "New Task")
            .disabled(blockedReason != nil)
        }
    #else
        private func columnPage(_ surface: NavigationModel.DetailSurface) -> ColumnPage {
            ColumnPage(surface: surface, abandonedPages: navigation.abandonedPages)
        }

        @ViewBuilder
        private func macDetail(
            _ coordinator: SyncCoordinator,
            topMargin: CGFloat?
        ) -> some View {
            let surface = navigation.detailSurface(in: coordinator.unifiedList)
            if case .card(let itemID) = surface {
                decisionCard(itemID, coordinator: coordinator, topMargin: topMargin)
                    .keepsColumnPlace(on: columnPage(.card(itemID: itemID)), in: columnPlace)
                    .id(itemID)
            } else if case .run(let taskID, let runID) = surface {
                VStack(spacing: 0) {
                    runReturnRow(topMargin: topMargin)
                    if let run = coordinator.runs.first(where: { $0.run.id == runID }) {
                        RunTimelineView(coordinator: coordinator, snapshot: run, topMargin: 10)
                            .keepsColumnPlace(on: columnPage(.run(taskID: taskID, runID: runID)), in: columnPlace)
                    } else {
                        UnavailableStateView(
                            glyph: .tasks, title: "Run unavailable",
                            description: "This run is no longer available.",
                            seat: .detailColumn)
                    }
                }
                .id(runID)
            } else if case .taskPage(let taskID, let leadingItemID) = surface,
                let task = coordinator.tasks.first(where: { $0.task.id == taskID })
            {
                taskPage(task, leadingItemID: leadingItemID, coordinator: coordinator, topMargin: topMargin)
                    .id(TaskPageMount(taskID: taskID, earlierCardID: navigation.earlierCardSelection))
            } else if case .automation(let notice) = surface {
                automationDetail(coordinator, notice: notice, topMargin: topMargin)
            } else if surface == .workStatus {
                workStatus(coordinator, topMargin: topMargin)
            } else {
                detailPlaceholder(coordinator, at: .now)
            }
        }

        private func detailPlaceholder(_ coordinator: SyncCoordinator, at now: Date) -> some View {
            let placeholder = ListPlaceholder.make(
                list: coordinator.unifiedList, isLoaded: coordinator.store.loadState == .loaded,
                filter: ListPlaceholder.filterName(
                    projectID: coordinator.store.projectID, narrowing: coordinator.store.narrowing),
                justCleared: showsInboxClearResult,
                isCurrent: UnattendedStoppedPresentation.isCurrent(
                    freshness: coordinator.store.freshness, lastUpdatedAt: coordinator.lastUpdatedAt, now: now),
                workIsStopped: coordinator.unattendedStoppedPresentation(at: now) != nil)
            let composeBlockedReason = TaskSubmissionModel.composeBlockedReason(
                freshness: coordinator.store.freshness)
            return ReaderEmptyState(
                placeholder, isEnabled: placeholder.action == .clearFilter || composeBlockedReason == nil
            ) { action in
                switch action {
                case .newTask: navigation.newTaskComposerPresented = true
                case .clearFilter:
                    navigation.recordOperatorNavigation()
                    coordinator.store.clearListFilters()
                }
            }
            .scrollingEmptyStateSeat(.detailColumn)
        }

        private struct TaskPageMount: Hashable {
            let taskID: String
            let earlierCardID: String?
        }

        private func runReturnRow(topMargin: CGFloat?) -> some View {
            HStack {
                BackToTaskLink { navigation.closeRun() }
                Spacer()
            }
            .frame(maxWidth: ReaderScale.columnCap)
            .padding(.horizontal, 24)
            .padding(.top, topMargin ?? 20)
            .frame(maxWidth: .infinity, alignment: .top)
        }
    #endif

    private func openItem(_ itemID: String) {
        pageMemory.openCard()
        navigation.route(to: .attentionItem(itemID))
    }

    private var earlierCardReturn: (() -> Void)? {
        #if os(macOS)
            guard navigation.earlierCardSelection != nil else { return nil }
            return { pageMemory.closeEarlierCard(in: navigation) }
        #else
            return nil
        #endif
    }

    static func routedTaskID(_ path: [NavigationModel.Destination], in list: UnifiedList) -> String? {
        switch path.first.map({ NavigationModel.surface(for: $0, in: list) }) {
        case .taskPage(let taskID, _), .run(let taskID, _): taskID
        case .card, .workStatus, .automation, nil: nil
        }
    }

    private func automationDetail(
        _ coordinator: SyncCoordinator, notice: AutomationNotice, topMargin: CGFloat? = nil
    ) -> some View {
        ScrollView {
            AutomationsView(model: coordinator.automations, project: notice.scope.project, notice: notice)
                .padding(16).padding(.top, topMargin ?? 0)
                .frame(maxWidth: ReaderScale.columnCap)
                .readerTreatment()
        }
        .background(Color.ground)
        .id(notice)
    }

    private func workStatus(_ coordinator: SyncCoordinator, topMargin: CGFloat? = nil) -> some View {
        let list = coordinator.unifiedList
        return WorkStatusView(
            status: coordinator.workStatus, projectID: coordinator.store.projectID,
            selected: coordinator.store.positionFilter,
            onSelect: { choosePosition($0, coordinator: coordinator) },
            hours: workHoursModels.model(for: coordinator),
            onOpenTask: { navigation.route(to: .task($0)) },
            scope: .init(
                projects: list.knownProjects, offersNoProject: list.offersNoProject,
                onSelect: { projectID in
                    guard coordinator.store.projectID != projectID else { return }
                    navigation.recordOperatorNavigation()
                    coordinator.store.selectProjectFilter(projectID)
                }),
            onShowAllTasks: {
                navigation.recordOperatorNavigation()
                coordinator.store.selectNarrowing(nil)
            },
            topMargin: topMargin, automations: coordinator.automations)
    }

    private func choosePosition(_ position: WorkStatus.Position, coordinator: SyncCoordinator) {
        #if os(iOS)
            coordinator.store.selectNarrowing(.position(position))
            navigation.showScopedTasks()
        #else
            chooseNarrowing(.position(position), coordinator: coordinator)
        #endif
    }

    private func chooseNarrowing(_ narrowing: UnifiedList.Narrowing, coordinator: SyncCoordinator) {
        coordinator.store.selectNarrowing(narrowing)
        if narrowing != .position(.waitingOnYou) { listPreferences.workingExpanded = true }
        #if os(iOS)
            navigation.setPath([])
        #else
            navigation.recordOperatorNavigation()
        #endif
    }

    private func revealTechnicalDetails(_ itemID: String) {
        pageMemory.forgetPlace()
        navigation.route(to: .attentionItem(itemID))
        technicalDetailsRequest = .init(itemID: itemID, nonce: UUID())
    }

    private func handleConclusion(
        _ conclusion: DecisionConclusion,
        coordinator: SyncCoordinator
    ) {
        let operatorNavigationRevision = navigation.operatorNavigationRevision
        feedback.present(conclusion) {
            switch navigation.advanceAfterConclusion(
                itemID: conclusion.itemID,
                expectedOperatorNavigationRevision: operatorNavigationRevision,
                advancesToNextItem: flowPreferences.advancesToNextItem,
                list: coordinator.unifiedList)
            {
            case .advanced, .returnedToList:
                showsInboxClearResult = false
            case .inboxClear:
                showsInboxClearResult = true
            case .cancelled:
                break
            }
        }
    }

    private func viewConcludedItem(_ itemID: String) {
        feedback.dismiss()
        showsInboxClearResult = false
        pageMemory.forgetPlace()
        navigation.route(toLinkedItem: itemID)
    }

    private func showWorking() {
        navigation.select(nil)
        listPreferences.workingExpanded = true
    }

    private func consumeTechnicalDetailsRequest(_ nonce: UUID) {
        technicalDetailsRequest = technicalDetailsRequest?.consuming(nonce)
    }

    private func routeToSubmittedTask(_ taskID: String, coordinator: SyncCoordinator) {
        if coordinator.tasks.contains(where: { $0.task.id == taskID }) {
            listPreferences.workingExpanded = true
            navigation.route(to: .task(taskID))
        } else {
            coordinator.store.selectNarrowing(nil)
            showWorking()
        }
    }

}

struct RevokedPane: View {
    let onRePair: () -> Void

    var body: some View {
        ReaderEmptyState(
            title: "This device is no longer paired",
            description: "Pair again to act on items. Cached items stay readable."
        ) {
            Button("Pair Again", action: onRePair)
                .buttonStyle(FreesideActionButtonStyle(tone: .primary, expands: false))
        }
        .scrollingEmptyStateSeat(.detailColumn)
    }
}

#if os(iOS)
    @MainActor
    final class SettingsModelCache {
        struct Models {
            let devices: DevicesModel
            let routing: RoutingPolicyModel
            let workflow: WorkflowPolicyModel
        }

        private var coordinatorID: ObjectIdentifier?
        private var cached: Models?

        func models(for coordinator: SyncCoordinator, make: () -> Models) -> Models {
            if let cached, coordinatorID == ObjectIdentifier(coordinator) { return cached }
            let models = make()
            coordinatorID = ObjectIdentifier(coordinator)
            cached = models
            return models
        }
    }
#endif

@MainActor
final class WorkHoursModelCache {
    private var coordinatorID: ObjectIdentifier?
    private var cached: WorkHoursModel?

    func model(for coordinator: SyncCoordinator) -> WorkHoursModel {
        if let cached, coordinatorID == ObjectIdentifier(coordinator) { return cached }
        let model = WorkHoursModel(coordinator: coordinator)
        coordinatorID = ObjectIdentifier(coordinator)
        cached = model
        return model
    }
}

struct SettingsGearLabel: View {
    let badge: String?

    var body: some View {
        Image(systemName: "gearshape")
            .overlay(alignment: .topTrailing) {
                if let badge {
                    SettingsGearBadge(count: badge)
                        .offset(x: 10, y: -8)
                }
            }
    }
}

struct SettingsGearBadge: View {
    let count: String

    var body: some View {
        Text(count)
            .font(FreesideFont.chip)
            .monospacedDigit()
            .foregroundStyle(Color.accentText)
            .padding(.horizontal, 4)
            .padding(.vertical, 1)
            .frame(minWidth: 16)
            .background(Capsule().fill(Color.accentWash))
            .overlay(Capsule().strokeBorder(Color.accentBorder, lineWidth: 1))
            .fixedSize()
            .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
            .accessibilityHidden(true)
    }
}

#if os(macOS)
    struct RefreshToolbarItem: ToolbarContent {
        let action: () -> Void

        var body: some ToolbarContent {
            if #available(macOS 26, *) {
                ToolbarItem {
                    button(ink: Color.ink)
                        .buttonStyle(.glass)
                        .buttonBorderShape(.circle)
                        .tint(.clear)
                }
                .sharedBackgroundVisibility(.hidden)
            } else {
                ToolbarItem { button(ink: nil) }
            }
        }

        private func button(ink: Color?) -> some View {
            Button(action: action) {
                let label = Label("Refresh", systemImage: "arrow.clockwise").labelStyle(.iconOnly)
                if let ink {
                    label.foregroundStyle(ink)
                } else {
                    label
                }
            }
            .help("Refresh")
        }
    }
#endif
