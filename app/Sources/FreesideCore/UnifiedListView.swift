import Foundation
import FreesideAPI
import FreesideModel
import SwiftUI

struct UnifiedListView: View {
    enum FirstLoadState: Equatable {
        case connecting
        case failing(title: String, lastAttemptAt: Date?)
    }

    static func firstLoadState(
        freshness: InboxStore.Freshness, lastAttemptAt: Date?
    ) -> FirstLoadState {
        if let title = freshness.firstLoadFailureTitle {
            return .failing(title: title, lastAttemptAt: lastAttemptAt)
        }
        return .connecting
    }

    static func firstLoadAttemptDescription(
        lastAttemptAt: Date?, now: Date, locale: Locale = .autoupdatingCurrent,
        timeZone: TimeZone = .autoupdatingCurrent
    ) -> String? {
        guard let lastAttemptAt else { return nil }
        return "Last tried \(FreesideFormat.shortTime(lastAttemptAt, now: now, locale: locale, timeZone: timeZone))"
    }

    static func needsYouCount(in list: UnifiedList, store: InboxStore) -> Int? {
        store.loadState == .loaded ? list.needsYou.count : nil
    }

    static func emptyNeedsYou(projectID: String?) -> (title: String, description: String) {
        (
            projectID == nil ? "Nothing needs you." : "Nothing in this project needs you.",
            "Decisions you make will show up here."
        )
    }

    static func filterState(projectID: String?) -> String {
        switch projectID {
        case nil: "All Projects"
        case UnifiedList.noProject: "No project"
        case let projectID?: projectID
        }
    }

    static func filterIsActive(projectID: String?, isPresented: Bool) -> Bool {
        projectID != nil || isPresented
    }

    #if os(macOS)
        @FocusedValue(\.decisionCommandActions) private var decisionCommandActions
    #endif
    let store: InboxStore
    let tasks: [Components.Schemas.TaskSnapshot]
    var runs: [Components.Schemas.RunSnapshot] = []
    var configuredProjects: [String] = []
    var taskTimelines: [String: Components.Schemas.TaskTimeline] = [:]
    var runTimelines: [String: Components.Schemas.RunTimeline] = [:]
    var cursors: SyncCursors?
    var cacheDiscardGeneration = 0
    var taskTimelineRetries: [String: Int] = [:]
    var onLoadTimeline: @MainActor (String) async -> Void = { _ in }
    let navigation: NavigationModel
    let preferences: ListSectionPreferences
    var launchProjectID: String?
    var newTaskBlockedReason: String?
    var draftStore: NewTaskDraftStore?
    var lastUpdatedAt: Date?
    var lastAttemptAt: Date?
    var onRefresh: @MainActor () async -> Void = {}
    var onRevealTechnicalDetails: (String) -> Void = { _ in }
    @Environment(\.locale) private var locale
    @Environment(\.timeZone) private var timeZone
    @Environment(\.pinnedNow) private var pinnedNow
    @Environment(\.hostDaemonStatus) private var hostDaemonStatus
    @State private var projectFilterPresented = false
    @State private var finishedLimit = FinishedPage.initialLimit
    #if os(macOS)
        @FocusState private var listFocused: Bool
    #endif

    var list: UnifiedList {
        UnifiedList(
            open: store.openSnapshots, closed: store.closedSnapshots, tasks: tasks, runs: runs,
            taskTimelines: taskTimelines, configuredProjects: configuredProjects,
            projectFilter: store.projectID, narrowing: store.narrowing, keeping: store.keptSelection)
    }

    private func selection(in list: UnifiedList) -> UnifiedSelection? {
        list.selection(
            attentionItemID: navigation.attentionSelection, taskID: navigation.taskSelection)
    }

    var body: some View {
        let list = list
        Group {
            switch store.loadState {
            case .idle, .loading:
                firstLoadView
            case .failed(let message):
                UnavailableStateView(glyph: .inbox, title: "Couldn't load the list", description: message)
            case .loaded:
                VStack(spacing: 0) {
                    tools(list)
                    rows(list)
                    #if os(iOS)
                        LastUpdatedLabel(lastUpdatedAt: lastUpdatedAt)
                            .padding(.horizontal)
                            .padding(.vertical, 6)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    #endif
                }
            }
        }
        .navigationTitle("Freeside")
        #if os(iOS)
            .navigationBarTitleDisplayMode(.inline)
        #endif
        .task {
            if let launchProjectID { store.applyLaunchProjectFilter(launchProjectID) }
        }
        .onAppear {
            revealSelection()
            navigation.noteLinkedItem(in: list)
        }
        .onChange(of: navigation.path) {
            revealSelection()
            navigation.noteLinkedItem(in: list)
            finishedLimit = max(finishedLimit, finishedPage(list).rows.count)
        }
        .onChange(of: navigation.linkOpenings) { navigation.noteLinkedItem(in: list) }
        .onChange(of: store.projectID) { repairSelection() }
        .onChange(of: store.narrowing) { repairSelection() }
        .onChange(of: preferences.finishedExpanded) { _, expanded in
            if !expanded { finishedLimit = FinishedPage.initialLimit }
        }
        .onChange(of: store.projects) {
            if store.freshness == .fresh {
                store.finishLaunchProjectRepair()
            } else {
                store.repairProjectFilter()
            }
            repairSelection()
        }
        .onChange(of: store.freshness) {
            if store.freshness == .fresh {
                store.finishLaunchProjectRepair()
            }
        }
        .onChange(of: store.openSnapshots.map(\.item.id)) { previous, _ in
            repairSelection(previouslyOpen: Set(previous))
        }
        .onChange(of: list.rows.map(\.id)) {
            revealSelection()
            repairSelection()
        }
        #if os(iOS)
            .refreshable { await onRefresh() }
        #endif
    }

    private func repairSelection(previouslyOpen: Set<String> = []) {
        guard store.loadState == .loaded else { return }
        FreesideSignposts.view.interval("list.repairSelection") {
            navigation.repairSelection(in: list, previouslyOpen: previouslyOpen)
        }
    }

    @ViewBuilder
    private var firstLoadView: some View {
        switch Self.firstLoadState(freshness: store.freshness, lastAttemptAt: lastAttemptAt) {
        case .connecting:
            VStack(spacing: 10) {
                ProgressView()
                Text("Connecting to the daemon…")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            }
            .multilineTextAlignment(.center)
            .padding(.horizontal, 24)
            .padding(.vertical, 40)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        case .failing(let title, let attemptedAt):
            let now = pinnedNow ?? .now
            let description = Self.firstLoadAttemptDescription(
                lastAttemptAt: attemptedAt, now: now, locale: locale, timeZone: timeZone)
            if let hostStatus = hostDaemonStatus {
                VStack(spacing: 14) {
                    EmptyStateBlock(glyph: .inbox, title: title, description: description)
                    Text(hostStatus.headline)
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.inkDim)
                        .multilineTextAlignment(.center)
                    if let failure = hostStatus.failure {
                        startFailureDetails(failure, now: now)
                    }
                }
                .emptyStateSeat(.pane)
            } else {
                UnavailableStateView(glyph: .inbox, title: title, description: description)
            }
        }
    }

    private func startFailureDetails(_ failure: DaemonStartFailure, now: Date) -> some View {
        let logged = FreesideFormat.shortTime(
            failure.loggedAt, now: now, locale: locale, timeZone: timeZone)
        return VStack(alignment: .leading, spacing: 6) {
            Text(failure.message)
                .font(FreesideFont.monoValue)
                .foregroundStyle(Color.ink)
            Text("Logged \(logged)")
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
                .exactInstant(failure.loggedAt)
            Text(failure.logURL.path)
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
        }
        .multilineTextAlignment(.leading)
        .textSelection(.enabled)
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(12)
        .background(Color.ground2, in: RoundedRectangle(cornerRadius: 8))
        .overlay(
            RoundedRectangle(cornerRadius: 8)
                .strokeBorder(Color.itemBorder, lineWidth: 1))
    }

    private func finishedPage(_ list: UnifiedList) -> FinishedPage {
        FinishedPage(list.finished, limit: finishedLimit, holding: selection(in: list))
    }

    private func revealSelection() {
        store.applyListFilters(
            UnifiedList.filters(
                .init(projectID: store.projectID, narrowing: store.narrowing, keptSelection: store.keptSelection),
                showing: selection(in: list), open: store.openSnapshots, closed: store.closedSnapshots,
                tasks: tasks, runs: runs, taskTimelines: taskTimelines))
    }

    private func tools(_ list: UnifiedList) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            if let newTaskBlockedReason {
                Text(newTaskBlockedReason)
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            }
            ViewThatFits(in: .horizontal) {
                HStack(spacing: 8) {
                    filterStateText
                    Spacer(minLength: 8)
                    toolButtons(list)
                }
                VStack(alignment: .leading, spacing: 8) {
                    filterStateText
                    HStack(spacing: 8) {
                        Spacer(minLength: 0)
                        toolButtons(list)
                    }
                }
            }
            if let narrowing = store.narrowing {
                narrowingLine(narrowing)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal)
        .padding(.bottom, 10)
    }

    private var filterStateText: some View {
        Text(Self.filterState(projectID: store.projectID))
            .font(FreesideFont.trailingSummary)
            .foregroundStyle(store.projectID == nil ? Color.inkDim : Color.ink)
            .lineLimit(1)
            .truncationMode(.middle)
            .accessibilityHidden(true)
    }

    @ViewBuilder
    private func toolButtons(_ list: UnifiedList) -> some View {
        Button {
            projectFilterPresented = true
        } label: {
            ToolsRowGlyphFace(
                title: "Filter by project", symbol: "line.3.horizontal.decrease", glyphSize: 14,
                isActive: Self.filterIsActive(
                    projectID: store.projectID, isPresented: projectFilterPresented))
        }
        .buttonStyle(.plain)
        .accessibilityLabel("Filter by project")
        .accessibilityValue(Self.filterState(projectID: store.projectID))
        #if os(macOS)
            .help("Filter by project")
        #endif
        .popover(isPresented: $projectFilterPresented) {
            ProjectFilterPopover(
                projects: list.knownProjects, offersNoProject: list.offersNoProject,
                selection: store.projectID,
                onSelect: { projectID in
                    projectFilterPresented = false
                    guard store.projectID != projectID else { return }
                    navigation.recordOperatorNavigation()
                    store.selectProjectFilter(projectID)
                    if let selected = selection(in: list), !list.holds(selected) { navigation.select(nil) }
                }
            )
            .presentationCompactAdaptation(.popover)
        }
        #if os(macOS)
            Button {
                navigation.newTaskComposerPresented = true
            } label: {
                ToolsRowGlyphFace(title: "New Task", symbol: "plus.square", glyphSize: 15)
            }
            .buttonStyle(.plain)
            .help(newTaskBlockedReason ?? "New Task")
            .disabled(newTaskBlockedReason != nil)
        #endif
    }

    private func narrowingLine(_ narrowing: UnifiedList.Narrowing) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Text(narrowing.label)
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.ink)
                .accessibilityLabel("Showing \(narrowing.label)")
            Spacer(minLength: 8)
            Button {
                navigation.recordOperatorNavigation()
                store.selectNarrowing(nil)
            } label: {
                Text("Clear")
                    .font(FreesideFont.noticeAction)
                    .foregroundStyle(Color.accentText)
            }
            .buttonStyle(.plain)
            .freesideFocusRing(cornerRadius: 4)
            .accessibilityLabel("Clear \(narrowing.label) filter")
        }
    }

    @ViewBuilder
    private func rows(_ list: UnifiedList) -> some View {
        let names = TaskDisplay.ambiguousTaskIDs(list.rows.compactMap(\.taskSnapshot))
        let selection = selection(in: list)
        #if os(iOS)
            List {
                needsYouLines(list, ambiguousTaskIDs: names, selection: selection)
                sectionLines(list, ambiguousTaskIDs: names, selection: selection)
            }
            .listStyle(.plain)
            .scrollContentBackground(.hidden)
        #else
            GeometryReader { geometry in
                ScrollViewReader { proxy in
                    ScrollView {
                        VStack(spacing: 0) {
                            LazyVStack(spacing: 0) {
                                needsYouLines(list, ambiguousTaskIDs: names, selection: selection)
                            }
                            Spacer(minLength: 0)
                            LazyVStack(spacing: 0) {
                                sectionLines(list, ambiguousTaskIDs: names, selection: selection)
                            }
                        }
                        .padding(.vertical, 4)
                        .frame(minHeight: geometry.size.height, alignment: .top)
                        .focusEffectDisabled(false)
                    }
                    .focusable()
                    .focusEffectDisabled()
                    .focused($listFocused)
                    .onKeyPress(keys: [.upArrow, .downArrow], phases: [.down, .repeat]) { press in
                        guard press.modifiers.isDisjoint(with: [.command, .option, .control, .shift])
                        else { return .ignored }
                        navigation.moveSelection(
                            by: press.key == .downArrow ? 1 : -1, along: drawnRows(list), list: list)
                        return .handled
                    }
                    .onKeyPress(characters: CharacterSet(charactersIn: "jk"), phases: .down) { press in
                        guard press.modifiers.isEmpty else { return .ignored }
                        navigation.moveAttentionSelection(by: press.characters == "j" ? 1 : -1, list: list)
                        return .handled
                    }
                    .onKeyPress(.return, phases: .down) { press in
                        guard press.modifiers.isEmpty,
                            decisionCommandActions?.canTakeRecommendation == true
                        else { return .ignored }
                        decisionCommandActions?.takeRecommendation()
                        return .handled
                    }
                    .onChange(of: selection) { _, selected in
                        guard let selected else { return }
                        withAnimation(.easeOut(duration: 0.15)) { proxy.scrollTo(selected) }
                    }
                }
            }
        #endif
    }

    #if os(macOS)
        private func drawnRows(_ list: UnifiedList) -> [UnifiedRow] {
            list.needsYou + (preferences.workingExpanded ? list.working : [])
                + (preferences.finishedExpanded
                    ? Array(finishedPage(list).rows) : [])
        }

        private func select(_ row: UnifiedRow) {
            navigation.select(row.destination)
            listFocused = true
        }
    #endif

    @ViewBuilder
    private func needsYouLines(
        _ list: UnifiedList, ambiguousTaskIDs: Set<String>, selection: UnifiedSelection?
    ) -> some View {
        if let draftStore {
            DraftListRow(draftStore: draftStore, navigation: navigation)
        }
        listRows(list.needsYou, ambiguousTaskIDs: ambiguousTaskIDs, selection: selection)
    }

    @ViewBuilder
    private func sectionLines(
        _ list: UnifiedList, ambiguousTaskIDs: Set<String>, selection: UnifiedSelection?
    ) -> some View {
        @Bindable var preferences = preferences
        if !list.working.isEmpty {
            ListSectionHead(
                title: "Working", count: list.working.count, isExpanded: $preferences.workingExpanded
            )
            .unifiedListLine()
            if preferences.workingExpanded {
                listRows(list.working, ambiguousTaskIDs: ambiguousTaskIDs, selection: selection)
            }
        }
        if !list.finished.isEmpty {
            ListSectionHead(
                title: "Finished", count: list.finished.count, isExpanded: $preferences.finishedExpanded
            )
            .unifiedListLine()
            if preferences.finishedExpanded {
                let page = finishedPage(list)
                listRows(
                    Array(page.rows), ambiguousTaskIDs: ambiguousTaskIDs, selection: selection, compact: true)
                if page.hiddenCount > 0 {
                    ShowMoreLine(count: page.nextStep) { finishedLimit += FinishedPage.step }
                        .unifiedListLine()
                }
            }
        }
    }

    private func listRows(
        _ rows: [UnifiedRow], ambiguousTaskIDs: Set<String>, selection: UnifiedSelection?,
        compact: Bool = false
    ) -> some View {
        ForEach(rows) { row in
            let drawn = rowView(
                row, ambiguousTaskIDs: ambiguousTaskIDs, selection: selection, compact: compact)
            let insets = Self.rowInsets(
                isFirst: row.id == rows.first?.id, isLast: row.id == rows.last?.id, compact: compact)
            #if os(iOS)
                loadingTimeline(
                    of: compact ? nil : row,
                    NavigationLink(value: NavigationModel.PhoneRoute.destination(row.destination)) { drawn }
                        .tag(row.id)
                )
                .listRowInsets(
                    EdgeInsets(top: insets.top, leading: 12, bottom: insets.bottom, trailing: 12)
                )
                .listRowSeparator(.hidden)
                .listRowBackground(Color.clear)
            #else
                loadingTimeline(
                    of: compact ? nil : row,
                    drawn
                        .contentShape(Rectangle())
                        .onTapGesture { select(row) }
                        .accessibilityElement(children: .contain)
                        .accessibilityAddTraits(selection == row.id ? .isSelected : [])
                        .accessibilityAction { select(row) }
                )
                .id(row.id)
                .padding(.horizontal, 12 + UnifiedListView.sideMargin)
                .padding(.top, insets.top)
                .padding(.bottom, insets.bottom)
            #endif
        }
    }

    static let rowGap: CGFloat = 6

    static func rowInsets(isFirst: Bool, isLast: Bool, compact: Bool) -> (top: CGFloat, bottom: CGFloat) {
        if compact { return (1, 1) }
        let sectionEdge: CGFloat = 4
        return (isFirst ? sectionEdge : rowGap / 2, isLast ? sectionEdge : rowGap / 2)
    }

    private func loadingTimeline(of row: UnifiedRow?, _ content: some View) -> some View {
        content.task(id: row.flatMap(timelineKey)) {
            if let taskID = row?.taskSnapshot?.task.id {
                await loadTimeline(for: taskID)
            }
        }
    }

    private func loadTimeline(for taskID: String) async {
        await FreesideSignposts.view.asyncInterval("list.loadTimeline") {
            await onLoadTimeline(taskID)
        }
    }

    private func timelineKey(_ row: UnifiedRow) -> TaskPageView.TimelineRequestKey? {
        row.taskSnapshot.map {
            TaskPageView.TimelineRequestKey(
                snapshot: $0, cursors: cursors, discardGeneration: cacheDiscardGeneration,
                retry: taskTimelineRetries[$0.task.id])
        }
    }

    @ViewBuilder
    private func rowView(
        _ row: UnifiedRow, ambiguousTaskIDs: Set<String>, selection: UnifiedSelection?,
        compact: Bool = false, now: Date? = nil
    ) -> some View {
        let isSelected = selection == row.id
        if compact {
            switch row.content {
            case .item(let snapshot):
                FinishedRowView(
                    subject: .item(snapshot.item), time: row.time, isSelected: isSelected, now: now,
                    onRevealTechnicalDetails: { onRevealTechnicalDetails(snapshot.item.id) })
            case .task(let snapshot, _):
                FinishedRowView(
                    subject: .task(
                        snapshot.task,
                        status: TaskDisplay.finishedRow(snapshot.task, position: taskPosition(snapshot).position)
                            .keyword,
                        pullRequest: TaskTimelinePresentation.completion(snapshot.task, runs: runs)?.pr_number,
                        showsIdentifier: ambiguousTaskIDs.contains(snapshot.task.id)),
                    time: row.time, isSelected: isSelected, now: now)
            }
        } else {
            fullRowView(row, ambiguousTaskIDs: ambiguousTaskIDs, isSelected: isSelected, now: now)
        }
    }

    @ViewBuilder
    private func fullRowView(
        _ row: UnifiedRow, ambiguousTaskIDs: Set<String>, isSelected: Bool, now: Date?
    ) -> some View {
        switch row.content {
        case .item(let snapshot):
            itemRow(snapshot.item, task: nil, in: row, isSelected: isSelected, now: now)
        case .task(let snapshot, let openItems):
            let task = snapshot.task
            let (position, stage) = taskPosition(snapshot)
            let identifier = ambiguousTaskIDs.contains(task.id)
            let pullRequest = TaskTimelinePresentation.pullRequestNumber(
                task, timeline: taskTimelines[task.id], runs: runs, openItems: openItems.map(\.item))
            if let leading = openItems.first {
                let context = TaskDisplay.rowContext(task, position: position, pullRequest: pullRequest)
                itemRow(
                    leading.item,
                    task: .init(
                        task: task,
                        context: identifier
                            ? context.followed(
                                by: TaskDisplay.lookAlikeMarker(
                                    task, now: now ?? .now, locale: locale, timeZone: timeZone))
                            : context,
                        otherDecisions: row.otherOpenDecisionCount),
                    in: row, isSelected: isSelected, now: now)
            } else {
                TaskRowView(
                    task: task, position: position, time: row.time, isSelected: isSelected, now: now,
                    showsIdentifier: identifier,
                    sectionRow: TaskDisplay.sectionRow(
                        task, in: row.time?.section, position: position, stage: stage, pullRequest: pullRequest))
            }
        }
    }

    private func itemRow(
        _ item: Components.Schemas.AttentionItem, task: InboxRowView.TaskHeading?, in row: UnifiedRow,
        isSelected: Bool, now: Date?
    ) -> some View {
        InboxRowView(
            item: item, task: task, time: row.time, deadlineItem: row.soonestDeadlineItem,
            isSelected: isSelected, now: now,
            onRevealTechnicalDetails: { onRevealTechnicalDetails(item.id) })
    }

    private func taskPosition(
        _ snapshot: Components.Schemas.TaskSnapshot
    ) -> (position: TaskDisplay.Position?, stage: TaskDisplay.CurrentStage?) {
        let history = taskTimelines[snapshot.task.id]
        let stage = TaskDisplay.currentStage(
            snapshot.task, runs: runs, history: history,
            reviewRounds: history.map { TaskTimelinePresentation.reviewRounds($0, runTimelines: runTimelines) } ?? [:])
        return (TaskDisplay.position(snapshot.task, runs: runs, history: history, stage: stage), stage)
    }

    func screenshotContent(
        now: Date, rowLimit: Int = 4, sidebarHeight: CGFloat? = nil,
        finishedLimit: Int = FinishedPage.initialLimit
    ) -> some View {
        let list = list
        let names = TaskDisplay.ambiguousTaskIDs(list.rows.compactMap(\.taskSnapshot))
        let selection = selection(in: list)
        let screenshotRows = { (rows: [UnifiedRow], compact: Bool) in
            ForEach(Array(rows.prefix(rowLimit))) { row in
                rowView(row, ambiguousTaskIDs: names, selection: selection, compact: compact, now: now)
            }
        }
        let spacedRows = { (rows: [UnifiedRow]) in
            Group {
                if !rows.isEmpty {
                    VStack(spacing: Self.rowGap) { screenshotRows(rows, false) }
                }
            }
        }
        let page = FinishedPage(list.finished, limit: finishedLimit)
        return VStack(alignment: .leading, spacing: 8) {
            tools(list)
                .padding(.horizontal, -16)
            if let row = draftStore?.draft.row {
                DraftRowView(row: row)
                    .padding(.bottom, DraftRowView.gapBelow)
            }
            spacedRows(list.needsYou)
            if sidebarHeight != nil {
                Spacer(minLength: 0)
            }
            if !list.working.isEmpty {
                ListSectionHead(
                    title: "Working", count: list.working.count,
                    isExpanded: .constant(preferences.workingExpanded))
                if preferences.workingExpanded {
                    spacedRows(list.working)
                }
            }
            if !list.finished.isEmpty {
                ListSectionHead(
                    title: "Finished", count: list.finished.count,
                    isExpanded: .constant(preferences.finishedExpanded))
                if preferences.finishedExpanded {
                    screenshotRows(Array(page.rows), true)
                    if page.hiddenCount > 0 {
                        ShowMoreLine(count: page.nextStep) {}
                    }
                }
            }
        }
        .padding()
        .frame(height: sidebarHeight, alignment: .top)
        .background(Color.sidebarGround)
    }
}

struct ShowMoreLine: View {
    let count: Int
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            Text("Show \(count) More")
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
                .frame(maxWidth: .infinity, minHeight: 22, alignment: .leading)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 4)
        .accessibilityLabel("Show \(count) more finished")
    }
}

private struct DraftListRow: View {
    let draftStore: NewTaskDraftStore
    let navigation: NavigationModel

    var body: some View {
        if let row = draftStore.draft.row {
            Button {
                navigation.newTaskComposerPresented = true
            } label: {
                DraftRowView(row: row)
            }
            .buttonStyle(.plain)
            .accessibilityHint("Opens New Task with this draft")
            .contextMenu {
                Button("Discard Draft", role: .destructive) { draftStore.clear() }
            }
            #if os(iOS)
                .swipeActions(edge: .trailing) {
                    Button("Discard", role: .destructive) { draftStore.clear() }
                }
            #endif
            .unifiedListLine(bottomInset: 4 + DraftRowView.gapBelow)
        }
    }
}

extension UnifiedListView {
    fileprivate static let sideMargin: CGFloat = {
        #if os(macOS)
            8
        #else
            0
        #endif
    }()
}

extension View {
    fileprivate func unifiedListLine(bottomInset: CGFloat = 4) -> some View {
        #if os(iOS)
            selectionDisabled()
                .listRowInsets(EdgeInsets(top: 4, leading: 16, bottom: bottomInset, trailing: 16))
                .listRowSeparator(.hidden)
                .listRowBackground(Color.clear)
        #else
            padding(
                EdgeInsets(
                    top: 4, leading: 16 + UnifiedListView.sideMargin, bottom: bottomInset,
                    trailing: 16 + UnifiedListView.sideMargin))
        #endif
    }
}

struct DraftRowView: View {
    let row: NewTaskDraft.Row

    static let gapBelow: CGFloat = 12

    var body: some View {
        SidebarRow(keyword: .init(text: "Draft", color: .inkDim), isDraft: true) {
            EmptyView()
        } title: {
            Text(row.title)
                .font(FreesideFont.rowTitle)
                .foregroundStyle(Color.ink)
                .lineLimit(1)
        } context: {
            SidebarRowContext(text: row.project)
        } closing: {
            EmptyView()
        }
        .contentShape(Rectangle())
    }
}

private struct ToolsRowGlyphFace: View {
    let title: String
    let symbol: String
    let isActive: Bool

    @Environment(\.isEnabled) private var isEnabled
    @ScaledMetric private var glyphSize: CGFloat

    init(title: String, symbol: String, glyphSize: CGFloat, isActive: Bool = false) {
        self.title = title
        self.symbol = symbol
        self.isActive = isActive
        _glyphSize = ScaledMetric(
            wrappedValue: screenshotMetricBase(glyphSize, relativeTo: .subheadline), relativeTo: .subheadline)
    }

    private var glyphColor: Color {
        guard isEnabled else { return .inkFaint }
        return isActive ? .ground2 : .inkDim
    }

    var body: some View {
        Label(title, systemImage: symbol)
            .labelStyle(.iconOnly)
            .font(.system(size: glyphSize, weight: .medium))
            .foregroundStyle(glyphColor)
            .padding(4)
            .frame(minWidth: 30, minHeight: 26)
            .background(isActive ? Color.accentText : Color.ground2, in: RoundedRectangle(cornerRadius: 6))
            .overlay {
                if !isActive {
                    RoundedRectangle(cornerRadius: 6).strokeBorder(Color.secondaryBorder, lineWidth: 1)
                }
            }
            .frame(minHeight: 28)
            .contentShape(Rectangle())
    }
}

struct ListSectionHead: View {
    let title: String
    let count: Int
    var isExpanded: Binding<Bool>?

    var body: some View {
        if let isExpanded {
            Button {
                isExpanded.wrappedValue.toggle()
            } label: {
                head(isExpanded: isExpanded.wrappedValue)
            }
            .buttonStyle(.plain)
            .freesideFocusRing(cornerRadius: 4)
            .accessibilityValue(isExpanded.wrappedValue ? "Expanded" : "Collapsed")
            .accessibilityAddTraits(.isHeader)
        } else {
            head(isExpanded: nil)
                .accessibilityAddTraits(.isHeader)
        }
    }

    private func head(isExpanded: Bool?) -> some View {
        HStack(spacing: 6) {
            if let isExpanded {
                Image(systemName: "arrowtriangle.right.fill")
                    .font(FreesideFont.disclosureGlyph)
                    .foregroundStyle(Color.accentText)
                    .rotationEffect(.degrees(isExpanded ? 90 : 0))
            }
            KeywordLabel(text: title)
            Spacer(minLength: 8)
            Text("\(count)")
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
        }
        .frame(minHeight: 22)
        .contentShape(Rectangle())
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(title), \(count)")
    }
}

struct SidebarRowSurface: ViewModifier {
    let isSelected: Bool
    var isDraft = false
    var verticalPadding = Self.padding.height

    #if os(macOS)
        static let padding = CGSize(width: 12, height: 10)
        static let listRowVerticalPadding: CGFloat = 7
    #else
        static let padding = CGSize(width: 13, height: 11)
        static let listRowVerticalPadding: CGFloat = 8
    #endif
    static let lineGap: CGFloat = 5
    static let selectedInsetGiven: CGFloat = 2

    static func stacksHeader(at dynamicTypeSize: DynamicTypeSize) -> Bool {
        dynamicTypeSize >= .xxxLarge
    }

    func body(content: Content) -> some View {
        HStack(spacing: 0) {
            if isSelected {
                Rectangle()
                    .fill(Color.accentText)
                    .frame(width: 4)
                    .accessibilityHidden(true)
            }
            hoverable(
                content
                    .padding(.vertical, verticalPadding)
                    .padding(.leading, Self.padding.width - (isSelected ? Self.selectedInsetGiven : 0))
                    .padding(.trailing, Self.padding.width)
                    .frame(maxWidth: .infinity, alignment: .leading))
        }
        .background(
            RoundedRectangle(cornerRadius: 8).fill(isSelected ? Color.accentWash : isDraft ? .clear : .ground2)
        )
        .overlay(
            RoundedRectangle(cornerRadius: 8)
                .strokeBorder(
                    isSelected ? Color.clear : isDraft ? .ruleStrong : .itemBorder,
                    style: StrokeStyle(lineWidth: 1, dash: isDraft ? [4, 3] : []))
        )
        .clipShape(RoundedRectangle(cornerRadius: 8))
    }

    @ViewBuilder
    private func hoverable(_ row: some View) -> some View {
        #if os(macOS)
            if isSelected {
                row
            } else {
                row.freesideHover(cornerRadius: 8)
            }
        #else
            row
        #endif
    }
}

struct SidebarRow<Badges: View, Title: View, Context: View, Closing: View>: View {
    let keyword: SidebarRowKeyword
    var time: SidebarRowTime? = nil
    var isSelected = false
    var showsUnviewedDot = false
    var hasBadges = false
    var grouped = false
    var isDraft = false
    @ViewBuilder var badges: Badges
    @ViewBuilder var title: Title
    @ViewBuilder var context: Context
    @ViewBuilder var closing: Closing
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        if grouped {
            lines
                .padding(.horizontal, 14)
                .padding(.vertical, 10)
                .frame(maxWidth: .infinity, alignment: .leading)
        } else {
            lines.modifier(
                SidebarRowSurface(
                    isSelected: isSelected, isDraft: isDraft,
                    verticalPadding: SidebarRowSurface.listRowVerticalPadding))
        }
    }

    private var lines: some View {
        VStack(alignment: .leading, spacing: SidebarRowSurface.lineGap) {
            HStack(alignment: .firstTextBaseline, spacing: 10) {
                HStack(alignment: .firstTextBaseline, spacing: 7) {
                    if showsUnviewedDot {
                        UnviewedDot()
                    }
                    keywordLine
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                if hasBadges, !stacksBadges {
                    badges
                }
                if !dynamicTypeSize.isAccessibilitySize {
                    timeText
                        .fixedSize()
                }
            }
            if hasBadges, stacksBadges {
                badges
            }
            title
            context
            if dynamicTypeSize.isAccessibilitySize {
                timeText
            }
            closing
        }
        .textSelection(.disabled)
    }

    private var stacksBadges: Bool {
        SidebarRowSurface.stacksHeader(at: dynamicTypeSize)
    }

    private var keywordLine: some View {
        let word = KeywordLabel(text: keyword.text, color: keyword.color, isStrong: keyword.isStrong)
            .fixedSize(horizontal: false, vertical: true)
        return Group {
            if keyword.marksAgent || keyword.moreDecisions > 0 || keyword.effect != nil {
                ViewThatFits(in: .horizontal) {
                    HStack(alignment: .firstTextBaseline, spacing: 8) {
                        word
                        keywordMarks
                    }
                    VStack(alignment: .leading, spacing: 2) {
                        word
                        keywordMarks
                    }
                }
            } else {
                word
            }
        }
        .accessibilityHidden(!keyword.isSpoken)
    }

    @ViewBuilder private var keywordMarks: some View {
        if keyword.marksAgent || keyword.moreDecisions > 0 {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                if keyword.marksAgent {
                    KeywordLabel(text: "Agent")
                }
                if keyword.moreDecisions > 0 {
                    Text("+\(keyword.moreDecisions)")
                        .font(FreesideFont.chip)
                        .foregroundStyle(StateChipCut.attention.text)
                        .padding(.horizontal, 5)
                        .overlay(
                            RoundedRectangle(cornerRadius: 3).strokeBorder(StateChipCut.attention.border, lineWidth: 1)
                        )
                        .fixedSize()
                        .accessibilityLabel(UnifiedRow.moreDecisionsSpoken(keyword.moreDecisions))
                }
            }
        }
        if let effect = keyword.effect {
            Text(effect)
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    @ViewBuilder
    private var timeText: some View {
        if let time {
            let text = Text(time.text)
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
                .lineLimit(1)
                .accessibilityLabel(time.spoken ?? time.text)
                .accessibilityHidden(!time.isSpoken)
            #if os(macOS)
                if let exact = time.exact {
                    text.help(exact)
                } else {
                    text
                }
            #else
                text
            #endif
        }
    }
}

struct UnviewedDot: View {
    static let diameter: CGFloat = 8

    @ScaledMetric(relativeTo: .caption2) private var keywordCapHeight: CGFloat = screenshotMetricBase(
        FreesideFont.keywordCapHeight, relativeTo: .caption2)

    var body: some View {
        Circle()
            .fill(Color.accentText)
            .frame(width: Self.diameter, height: Self.diameter)
            .alignmentGuide(.firstTextBaseline) { [keywordCapHeight] dot in
                dot[VerticalAlignment.center] + keywordCapHeight / 2
            }
            .accessibilityLabel("Unviewed")
    }
}

struct SidebarRowKeyword {
    let text: String
    var color: Color = .inkDim
    var isStrong = false
    var marksAgent = false
    var moreDecisions = 0
    var effect: String? = nil
    var isSpoken = true
}

struct SidebarRowTime {
    let text: String
    var exact: String? = nil
    var spoken: String? = nil
    var isSpoken = true
}

extension SidebarRowTime {
    init(_ time: RowTime, at now: Date) {
        self.init(text: time.text(at: now), exact: time.exact, spoken: time.spoken(at: now))
    }
}

struct InboxRowView: View {
    struct TaskHeading {
        let task: Components.Schemas.Task
        let context: TaskDisplay.ContextLine
        var otherDecisions = 0
    }

    let item: Components.Schemas.AttentionItem
    var task: TaskHeading?
    let time: RowTime?
    var deadlineItem: Components.Schemas.AttentionItem?
    var isSelected = false
    var now: Date?
    var onRevealTechnicalDetails: () -> Void = {}
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        Group {
            if let now {
                row(at: now)
            } else {
                TimelineView(.periodic(from: .now, by: 60)) { context in
                    row(at: context.date)
                }
            }
        }
        .contextMenu { contextMenu }
    }

    private func row(at now: Date) -> some View {
        SidebarRow(
            keyword: .init(
                text: DecisionCardComposition.eyebrow(for: item).keyword,
                moreDecisions: task?.otherDecisions ?? 0),
            time: time.map { SidebarRowTime($0, at: now) }, isSelected: isSelected, showsUnviewedDot: isUnviewed,
            hasBadges: hasBadges
        ) {
            rowBadges
        } title: {
            if let task {
                taskTitle(task.task.display_names.task)
            } else {
                Text(AttentionDisplay.rowSummary(item))
                    .font(FreesideFont.rowTitle)
                    .foregroundStyle(Color.ink)
                    .lineLimit(dynamicTypeSize.isAccessibilitySize ? nil : 1)
            }
        } context: {
            if let task {
                SidebarRowContext(line: task.context)
            } else {
                projectLine
            }
        } closing: {
            if let deadlineItem { deadlineLine(deadlineItem, at: now) }
        }
    }

    @ViewBuilder
    private func deadlineLine(_ item: Components.Schemas.AttentionItem, at now: Date) -> some View {
        if let deadline = AttentionDisplay.relativeRowTime(item, now: now) {
            let line = Text("Decision \(deadline)")
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
            #if os(macOS)
                line.help(AttentionDisplay.exactRowTimestamp(item, now: now) ?? "")
            #else
                line
            #endif
        }
    }

    @ViewBuilder
    private func taskTitle(_ name: Components.Schemas.DisplayName) -> some View {
        if dynamicTypeSize.isAccessibilitySize {
            TaskNameLabel(
                name: name, font: FreesideFont.rowTitle, monoFont: FreesideFont.monoValue, lineLimit: nil)
        } else {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                TaskNameLabel(
                    name: name, font: FreesideFont.rowTitle, monoFont: FreesideFont.monoValue,
                    lineLimit: 1, truncation: .tail, drawsAgentMark: false)
                if name.source == .agent {
                    KeywordLabel(text: "Agent")
                        .fixedSize()
                        .accessibilityHidden(true)
                }
            }
        }
    }

    private var projectLine: some View {
        let project = AttentionDisplay.rowContext(item).project.value
        let line = Text(project)
            .font(FreesideFont.rowContext)
            .foregroundStyle(Color.inkDim)
            .lineLimit(1)
            .truncationMode(.middle)
            .spokenAs(AttentionDisplay.spokenRowContext(item))
        #if os(macOS)
            return line.help(project)
        #else
            return line
        #endif
    }

    private var rowBadges: some View {
        HStack(spacing: 5) {
            if AttentionDisplay.showsLifecycleBadge(item.status) {
                StatusBadge(status: item.status)
            }
            if AttentionDisplay.showsDegradedBadge(item) {
                StateChip(label: "Degraded", color: .waxText)
            }
        }
    }

    private var isUnviewed: Bool {
        AttentionDisplay.isUnviewed(item)
    }

    private var hasBadges: Bool {
        AttentionDisplay.showsLifecycleBadge(item.status)
            || AttentionDisplay.showsDegradedBadge(item)
    }

    static func stacksHeader(at dynamicTypeSize: DynamicTypeSize) -> Bool {
        SidebarRowSurface.stacksHeader(at: dynamicTypeSize)
    }

    private var contextMenu: some View {
        AttentionItemMenu(
            item: item, taskName: task?.task.display_names.task.text,
            onRevealTechnicalDetails: onRevealTechnicalDetails)
    }
}

struct AttentionItemMenu: View {
    let item: Components.Schemas.AttentionItem
    var taskName: String?
    var onRevealTechnicalDetails: () -> Void

    var body: some View {
        let evidenceDigests = AttentionDisplay.uniqueEvidenceDigests(item)
        if let taskName {
            Button("Copy task name") { Clipboard.copy(taskName) }
        }
        Button("Copy summary") { Clipboard.copy(AttentionDisplay.rowSummary(item)) }
        Button("Copy item ID") { Clipboard.copy(item.id) }
        if let subject = AttentionDisplay.copyableSubjectReference(item) {
            Button(subject.label) { Clipboard.copy(subject.value) }
        }
        if evidenceDigests.count == 1, let digest = evidenceDigests.first {
            Button("Copy evidence digest") { Clipboard.copy(digest) }
        } else if evidenceDigests.count > 1 {
            Menu("Copy evidence digest") {
                ForEach(evidenceDigests, id: \.self) { digest in
                    Button(digest) { Clipboard.copy(digest) }
                }
            }
        }
        Divider()
        Button("Reveal in Identifiers") { onRevealTechnicalDetails() }
    }
}

struct StatusBadge: View {
    let status: Components.Schemas.ItemStatus

    var body: some View {
        StateChip(label: AttentionDisplay.label(status), cut: .faint)
            .fixedSize()
    }
}
