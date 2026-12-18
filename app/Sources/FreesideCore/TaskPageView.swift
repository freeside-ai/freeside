import FreesideAPI
import FreesideModel
import SwiftUI

struct TaskPageView: View {
    struct TimelineRequestKey: Hashable {
        let taskID: String
        let syncEpoch: String?
        let marker: TimelineMarker
        let discardGeneration: Int
        let retry: Int?

        init(
            snapshot: Components.Schemas.TaskSnapshot, cursors: SyncCursors?, discardGeneration: Int, retry: Int?
        ) {
            taskID = snapshot.task.id
            syncEpoch = cursors?.syncEpoch
            marker = TimelineMarker(snapshot)
            self.discardGeneration = discardGeneration
            self.retry = retry
        }
    }

    let coordinator: SyncCoordinator
    let snapshot: Components.Schemas.TaskSnapshot
    let onOpenRun: (String) -> Void
    var onOpenItem: ((String) -> Void)?
    var onOpenTimelineItem: ((String) -> Void)?
    var onReturnToTask: (() -> Void)?
    private let leadingItemID: String?
    private let leadingCard: AnyView?
    private let decisionIdentifiers: [AttentionDisplay.BindingRow]
    private let identifiersReveals: Int
    @State private var identifiersOpenAtLaunch: Bool
    private let scrollProxy: ScrollViewProxy?
    private let scrollBy: ((CGFloat) -> Void)?
    private let forgetCorrections: () -> Void
    private let glide: TaskPageGlide?
    private let probe: TaskPagePlaceProbe?
    var screenshotTimeline: Components.Schemas.TaskTimeline?
    private let topMargin: CGFloat?
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass
    @ScaledMetric(relativeTo: .callout) private var linkGlyphSize: CGFloat = screenshotMetricBase(
        FreesideFont.readerContextSize, relativeTo: .callout)
    @Environment(\.timeZone) private var timeZone
    @Environment(\.locale) private var locale
    @Environment(\.pinnedNow) private var pinnedNow
    @Environment(\.executionHostNames) private var hosts
    @State private var disclosures: TaskTimelineDisclosurePreferences
    @State private var stopConfirmation: TaskStopModel.Confirmation?
    @State private var completionConfirmation: TaskCompletionModel.Confirmation?
    @State private var deletionConfirmation: TaskDeletionModel.Confirmation?
    @State private var lineChangeRequest: TaskLineChangeRequest?
    @State private var showsStopExplanation = false
    @State private var documentRequest: TaskDocumentRequest?
    @State private var openedTranscript: CurrentRunTranscriptSheet.Opened?
    @State private var openAttachmentFolders: Set<String> = []
    private let memory: TaskPageMemory?
    @State private var place = PlaceTracker()

    @MainActor private final class PlaceTracker {
        var targetTops: [TaskPageAnchor: CGFloat] = [:]
        var rowTop: CGFloat = 0
        var anchor: TaskPageAnchor?
        var restored = false
        var pendingMove: PendingMove?
        var lead: String?
        var holdTops: [HoldPoint: CGFloat] = [:]
        var holdReporters: [HoldPoint: UUID] = [:]
        var pageTop: CGFloat = 0
        var held: HoldPoint?
        var heldTop: CGFloat = 0
        var settledTops: [HoldPoint: CGFloat] = [:]
        var settleScheduled = false
        var reselectScheduled = false
        var moveCount = 0
        var correctedPageTops: [CGFloat] = []
    }

    fileprivate enum HoldPoint: Hashable {
        case anchor(TaskPageAnchor)
        case marker(String)

        var probeKey: String {
            switch self {
            case .anchor(let target): "\(target)"
            case .marker(let key): key
            }
        }
    }

    private enum PendingMove {
        case toCard
        case toIdentifiers
    }

    private enum PageTop: Hashable { case top }

    fileprivate static let pageSpace = "TaskPageView.page"

    private enum IdentifiersFooter: Hashable { case top }

    init(
        coordinator: SyncCoordinator, snapshot: Components.Schemas.TaskSnapshot,
        onOpenRun: @escaping (String) -> Void, onOpenItem: ((String) -> Void)? = nil,
        onOpenTimelineItem: ((String) -> Void)? = nil, onReturnToTask: (() -> Void)? = nil,
        leadingItemID: String? = nil, leadingCard: AnyView? = nil, scrollProxy: ScrollViewProxy? = nil,
        scrollBy: ((CGFloat) -> Void)? = nil, forgetCorrections: @escaping () -> Void = {},
        glide: TaskPageGlide? = nil,
        probe: TaskPagePlaceProbe? = nil,
        decisionIdentifiers: [AttentionDisplay.BindingRow] = [], identifiersReveals: Int = 0,
        identifiersOpenAtLaunch: Bool = false,
        topMargin: CGFloat? = nil, memory: TaskPageMemory? = nil,
        screenshotTimeline: Components.Schemas.TaskTimeline? = nil,
        disclosures: TaskTimelineDisclosurePreferences? = nil
    ) {
        self.memory = memory
        self.coordinator = coordinator
        self.snapshot = snapshot
        self.onOpenRun = onOpenRun
        self.onOpenItem = onOpenItem
        self.onOpenTimelineItem = onOpenTimelineItem
        self.onReturnToTask = onReturnToTask
        self.leadingItemID = leadingItemID
        self.leadingCard = leadingCard
        self.decisionIdentifiers = decisionIdentifiers
        self.identifiersReveals = identifiersReveals
        _identifiersOpenAtLaunch = State(initialValue: identifiersOpenAtLaunch)
        self.scrollProxy = scrollProxy
        self.scrollBy = scrollBy
        self.forgetCorrections = forgetCorrections
        self.glide = glide
        self.probe = probe
        self.topMargin = topMargin
        self.screenshotTimeline = screenshotTimeline
        _disclosures = State(initialValue: disclosures ?? .shared)
    }

    private var now: Date { pinnedNow ?? Date() }

    private func fold(_ section: TaskTimelineDisclosurePreferences.Section) -> Binding<Bool> {
        disclosures.binding(section, taskID: snapshot.task.id)
    }

    private var timeline: Components.Schemas.TaskTimeline? {
        coordinator.taskTimelinesByTaskID[snapshot.task.id]
    }

    private var compact: Bool { horizontalSizeClass == .compact }

    private var list: UnifiedList { coordinator.unifiedList }

    private var openItems: [Components.Schemas.AttentionItemSnapshot] {
        list.openItems(inTask: snapshot.task.id)
    }

    private var taskItems: [Components.Schemas.AttentionItemSnapshot] {
        let list = list
        return coordinator.store.orderedSnapshots.filter { list.taskID(ofItem: $0.item.id) == snapshot.task.id }
    }

    private var earlierConversations: [TaskTimelinePresentation.EarlierConversation] {
        TaskTimelinePresentation.earlierConversations(taskItems.map(\.item), leadingItemID: leadingItemID) {
            coordinator.store.conversationsByID[$0]
        }
    }

    private static let headerGap: CGFloat = 16
    private static let contentGap: CGFloat = ReaderScale.sectionGap

    @ViewBuilder var body: some View {
        if let screenshotTimeline {
            VStack(alignment: .leading, spacing: 0) {
                header(screenshotTimeline)
                ReaderRule()
                    .padding(.top, Self.headerGap)
                sections(screenshotTimeline)
                    .padding(.top, Self.contentGap)
            }
            .pageColumn(compact: compact, topMargin: topMargin)
        } else {
            VStack(alignment: .leading, spacing: 0) {
                header(timeline)
                ReaderRule()
                    .padding(.top, Self.headerGap)
                    .onGeometryChange(for: CGFloat.self, of: { max(0, $0.frame(in: .scrollView).minY) }) {
                        top in
                        place.rowTop = top
                        probe?.rowTop = top
                        recordPlace()
                    }
                sections(timeline)
                    .padding(.top, Self.contentGap)
                    .sheet(item: $openedTranscript) { opened in
                        CurrentRunTranscriptSheet(coordinator: coordinator, opened: opened)
                            .dynamicTypeSize(dynamicTypeSize)
                    }
            }
            .pageColumn(compact: compact, topMargin: topMargin)
            .coordinateSpace(.named(Self.pageSpace))
            .onGeometryChange(for: CGFloat.self, of: { $0.frame(in: .scrollView).minY }) { top in
                place.pageTop = top
                probe?.pageTop = top
                if let landed = place.correctedPageTops.firstIndex(where: { abs(top - $0) < 0.5 }) {
                    place.correctedPageTops.removeFirst(landed + 1)
                } else {
                    place.correctedPageTops = []
                    scheduleReselect()
                }
            }
            .id(PageTop.top)
            .onAppear { place.lead = leadingItemID }
            .task { await restorePlace() }
            .onChange(of: memory?.cardOpenings) {
                if let lead = memory?.openedCardLead, lead != leadingItemID { return }
                moveToOpenedCard()
            }
            .onChange(of: leadingItemID) { previous, current in
                place.lead = current
                if Self.operatorChose(from: previous, to: current, open: openItemIDs),
                    place.pendingMove != .toCard
                {
                    moveToOpenedCard()
                }
            }
            .onChange(of: leadingCard != nil) { _, leads in
                guard !leads, place.anchor == .section(.decisions) else { return }
                forgetCorrections()
                place.correctedPageTops = []
                scrollProxy?.scrollTo(PageTop.top, anchor: .top)
                place.anchor = nil
                held?.anchor = nil
            }
            .onChange(of: identifiersReveals) { revealIdentifiers() }
            .onChange(of: openAttachmentFolders, initial: true) { reportStateFolds() }
            .onChange(of: showsStopExplanation, initial: true) { reportStateFolds() }
            .onAppear {
                probe?.openStateFold = { fold in
                    if fold == TaskPagePlaceProbe.whatHappened {
                        showsStopExplanation = true
                    } else {
                        openAttachmentFolders.insert(fold)
                    }
                }
            }
            .taskStopConfirmation(
                $stopConfirmation, model: coordinator.taskStop, dynamicTypeSize: dynamicTypeSize
            )
            .taskCompletionConfirmation(
                $completionConfirmation, model: coordinator.taskCompletion, dynamicTypeSize: dynamicTypeSize
            )
            .taskDeletionConfirmation(
                $deletionConfirmation, model: coordinator.taskDeletion, dynamicTypeSize: dynamicTypeSize
            )
            #if os(iOS)
                .taskLineChangePicker(
                    $lineChangeRequest, coordinator: coordinator, dynamicTypeSize: dynamicTypeSize)
            #endif
            .sheet(item: $documentRequest) { request in
                TaskDocumentReaderSheet(request: request, attachments: coordinator.store.attachments)
                    .dynamicTypeSize(dynamicTypeSize)
            }
            #if os(iOS)
                .toolbar {
                    ToolbarItem(placement: .topBarTrailing) {
                        if TaskActionsSlot(compact: compact) == .navigationBar {
                            taskActionsMenu(timeline)
                        }
                    }
                }
            #endif
        }
    }

    private func sections(_ timeline: Components.Schemas.TaskTimeline?) -> some View {
        VStack(alignment: .leading, spacing: Self.contentGap) {
            let earlier = earlierConversations
            if let leadingCard {
                VStack(alignment: .leading, spacing: 10) {
                    if let onReturnToTask {
                        BackToTaskLink(action: onReturnToTask)
                    }
                    leadingCard
                        .environment(\.taskPageHoldMarker, cardHoldMarker)
                        .readerTreatment(false)
                }
                .background(alignment: .top) { jumpTarget(.section(.decisions)) }
            }
            let others = openItems.filter { $0.item.id != leadingItemID }
            if !others.isEmpty {
                VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
                    if leadingCard != nil {
                        alsoWaitingHeading(count: others.count)
                    }
                    VStack(alignment: .leading, spacing: 0) {
                        ForEach(others, id: \.item.id) { other in
                            OneLineItemRow(
                                ask: DecisionHeadline.text(for: other.item),
                                type: AttentionDisplay.title(other.item._type)
                            ) {
                                onOpenItem?(other.item.id)
                            }
                            .overlay(alignment: .top) {
                                if other.item.id != others.first?.item.id {
                                    ReaderRule().padding(.horizontal, 6)
                                }
                            }
                            .onAppear { probe?.oneLineItemIDs.insert(other.item.id) }
                            .onDisappear { probe?.oneLineItemIDs.remove(other.item.id) }
                        }
                    }
                    .readerBlock()
                }
                .background(alignment: .top) { bodyMarker("one-line-rows") }
            }
            VStack(alignment: .leading, spacing: 22) {
                stopStates
                    .background(alignment: .top) { bodyMarker("stop") }
                completionStates
                    .background(alignment: .top) { bodyMarker("completion") }
                deletionStates
                    .background(alignment: .top) { bodyMarker("deletion") }
                lineChangeStates
                    .background(alignment: .top) { bodyMarker("line-change") }
                if let timeline, let current = currentRun(timeline) {
                    if leadingCard != nil || !others.isEmpty || drawsTaskStates {
                        ReaderRule()
                    }
                    currentRunSection(current, in: timeline)
                        .background(alignment: .top) { jumpTarget(.run(current.run.run_id)) }
                }
                timelineSection(timeline)
                    .background(alignment: .top) { jumpTarget(.section(.timeline)) }
                if !earlier.isEmpty {
                    earlierConversationsSection(earlier)
                        .background(alignment: .top) { jumpTarget(.section(.conversation)) }
                }
                if hasIdentifiersFooter(timeline) {
                    identifiers(timeline)
                        .background(alignment: .top) { bodyMarker("identifiers") }
                }
            }
            .foregroundStyle(Color.ink)
            .frame(maxWidth: .infinity, alignment: .topLeading)
        }
        .readerTreatment()
    }

    private func alsoWaitingHeading(count: Int) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Text("Also Waiting")
                .font(FreesideFont.readerHeading)
            Text(count.formatted())
                .font(FreesideFont.readerContext)
        }
        .foregroundStyle(Color.inkDim)
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(.isHeader)
    }

    func screenshotContent(
        _ timeline: Components.Schemas.TaskTimeline, disclosures: TaskTimelineDisclosurePreferences? = nil,
        leadingItemID: String? = nil, leadingCard: AnyView? = nil,
        decisionIdentifiers: [AttentionDisplay.BindingRow] = [], returnsToTask: Bool = false
    ) -> some View {
        TaskPageView(
            coordinator: coordinator, snapshot: snapshot, onOpenRun: onOpenRun,
            onOpenItem: onOpenItem, onReturnToTask: returnsToTask ? {} : nil,
            leadingItemID: leadingItemID, leadingCard: leadingCard,
            decisionIdentifiers: decisionIdentifiers,
            screenshotTimeline: timeline,
            disclosures: disclosures ?? TaskTimelineDisclosurePreferences(defaults: nil))
    }

    private func jumpTarget(_ target: TaskPageAnchor) -> some View {
        Color.clear
            .frame(height: 0)
            .onGeometryChange(for: CGFloat.self, of: { $0.frame(in: .scrollView).minY }) { top in
                place.targetTops[target] = top
                recordPlace()
            }
            .holdsPlace(scrollBy == nil ? nil : .anchor(target), report: reportHoldTop)
            .onDisappear { place.targetTops[target] = nil }
            .id(target)
            .accessibilityHidden(true)
    }

    private func holdMarker(_ key: String) -> AnyView {
        guard scrollBy != nil else { return AnyView(EmptyView()) }
        return AnyView(
            Color.clear
                .frame(height: 0)
                .holdsPlace(.marker(key), report: reportHoldTop)
                .id(key)
                .accessibilityHidden(true))
    }

    private func bodyMarker(_ key: String) -> AnyView { holdMarker("page:" + key) }

    private var cardHoldMarker: (@MainActor (String) -> AnyView)? {
        guard scrollBy != nil else { return nil }
        return { key in holdMarker("card:" + key) }
    }

    private func beginMove(_ move: PendingMove, _ scroll: @escaping () -> Void) {
        place.pendingMove = move
        place.moveCount += 1
        let count = place.moveCount
        Task { @MainActor [place] in
            try? await Task.sleep(for: .milliseconds(120))
            guard place.moveCount == count else { return }
            place.anchor = nil
            land(move, count: count, scroll)
        }
    }

    private func land(_ move: PendingMove, count: Int, _ scroll: @escaping () -> Void) {
        place.correctedPageTops = []
        forgetCorrections()
        withAnimation(.default, completionCriteria: .logicallyComplete) {
            scroll()
        } completion: {
            Task { @MainActor in
                guard place.moveCount == count else { return }
                guard let glide, drawsTarget(of: move) else { return finishMove() }
                glide.whenOver { phase in
                    guard place.moveCount == count else { return }
                    if phase == .idle {
                        var transaction = Transaction()
                        transaction.disablesAnimations = true
                        withTransaction(transaction, scroll)
                    }
                    finishMove()
                }
            }
        }
    }

    private func drawsTarget(of move: PendingMove) -> Bool {
        switch move {
        case .toCard: place.targetTops[.section(.decisions)] != nil
        case .toIdentifiers: place.holdTops[.marker("page:identifiers")] != nil
        }
    }

    private func finishMove() {
        place.pendingMove = nil
        recordWhereThePageRests()
        scheduleReselect()
    }

    private var held: TaskPageMemory? {
        memory?.taskID == snapshot.task.id ? memory : nil
    }

    private var openItemIDs: Set<String> { Set(openItems.map(\.item.id)) }

    private func recordPlace() {
        guard !moveAwaited else { return }
        recordWhereThePageRests()
    }

    private func recordWhereThePageRests() {
        guard place.restored else { return }
        let anchor = TaskPageAnchor.reading(offsets: place.targetTops.mapValues { $0 - place.rowTop })
        guard anchor != place.anchor else { return }
        place.anchor = anchor
        held?.anchor = anchor
    }

    private var moveAwaited: Bool {
        if place.pendingMove != nil { return true }
        guard let leadingItemID, leadingItemID != place.lead else { return false }
        return Self.operatorChose(from: place.lead, to: leadingItemID, open: openItemIDs)
    }

    private static func operatorChose(from previous: String?, to current: String?, open: Set<String>) -> Bool {
        previous.map(open.contains) ?? (current != nil)
    }

    private func reportHoldTop(_ point: HoldPoint, reporter: UUID, _ top: CGFloat?) {
        guard let top else {
            guard place.holdReporters[point] == reporter else { return }
            place.holdTops[point] = nil
            place.holdReporters[point] = nil
            probe?.holdTops[point.probeKey] = nil
            if point == place.held { scheduleReselect() }
            return
        }
        place.holdTops[point] = top
        place.holdReporters[point] = reporter
        probe?.holdTops[point.probeKey] = top
        guard point == place.held else { return }
        let moved = top - place.heldTop
        place.heldTop = top
        scheduleSettle()
        correct(by: moved)
    }

    private func correct(by moved: CGFloat) {
        guard place.restored, !moveAwaited, abs(moved) >= 0.5, let scrollBy else { return }
        place.correctedPageTops.append((place.correctedPageTops.last ?? place.pageTop) - moved)
        scrollBy(moved)
    }

    private func scheduleSettle() {
        guard !place.settleScheduled else { return }
        place.settleScheduled = true
        Task { @MainActor [place] in
            place.settleScheduled = false
            place.settledTops = place.holdTops
        }
    }

    private func scheduleReselect() {
        guard scrollBy != nil, !place.reselectScheduled else { return }
        place.reselectScheduled = true
        Task { @MainActor [place] in
            place.reselectScheduled = false
            guard !place.holdTops.isEmpty else { return }
            if let gone = place.held, place.holdTops[gone] == nil, let goneTop = place.settledTops[gone],
                let heir = place.settledTops
                    .filter({ $0.value <= goneTop && place.holdTops[$0.key] != nil })
                    .max(by: { $0.value < $1.value }),
                let heirTop = place.holdTops[heir.key]
            {
                correct(by: heirTop - heir.value)
            }
            let pageTop = place.correctedPageTops.last ?? place.pageTop
            let reading = place.holdTops
                .filter { pageTop + $0.value - place.rowTop <= 1 }
                .max { $0.value < $1.value }
            place.held = reading?.key
            place.heldTop = reading?.value ?? 0
            place.settledTops = place.holdTops
        }
    }

    private func moveToOpenedCard() {
        beginMove(.toCard) { scrollProxy?.scrollTo(TaskPageAnchor.section(.decisions), anchor: .top) }
    }

    private func revealIdentifiers() {
        identifiersFold.wrappedValue = true
        beginMove(.toIdentifiers) { scrollProxy?.scrollTo(IdentifiersFooter.top, anchor: .top) }
    }

    private func restorePlace() async {
        guard !place.restored else { return }
        let signpost = FreesideSignposts.view.begin("taskPage.restorePlace")
        defer { FreesideSignposts.view.end("taskPage.restorePlace", signpost) }
        defer { place.restored = true }
        guard let memory else { return }
        let target = memory.restore(taskID: snapshot.task.id, leadsWithCard: leadingCard != nil)
        place.anchor = target
        guard let target else { return }
        guard (try? await Task.sleep(for: .milliseconds(120))) != nil else { return }
        scrollProxy?.scrollTo(target, anchor: .top)
    }

    private func reviewRounds(
        _ timeline: Components.Schemas.TaskTimeline?
    ) -> [String: [Components.Schemas.RunReviewRound]] {
        timeline.map { TaskTimelinePresentation.reviewRounds($0, runTimelines: coordinator.timelinesByRunID) } ?? [:]
    }

    private func position(_ timeline: Components.Schemas.TaskTimeline?) -> TaskDisplay.Position? {
        let task = snapshot.task
        return TaskDisplay.position(
            task, runs: coordinator.runs, attentionItems: coordinator.store.orderedSnapshots, history: timeline,
            stage: currentStage(timeline))
    }

    private func currentStage(_ timeline: Components.Schemas.TaskTimeline?) -> TaskDisplay.CurrentStage? {
        TaskDisplay.currentStage(
            snapshot.task, runs: coordinator.runs, history: timeline, reviewRounds: reviewRounds(timeline))
    }

    func parkedTaskMove(at position: TaskDisplay.Position?) -> ParkedTaskMoveView? {
        let move = ParkedTaskMoveView(
            coordinator: coordinator, taskID: snapshot.task.id, offers: TaskDisplay.moveOffers(position))
        return move.isQuiet ? nil : move
    }

    func header(_ timeline: Components.Schemas.TaskTimeline?) -> some View {
        let task = snapshot.task
        let marker = Self.lookAlikeMarker(task, in: list, now: now, locale: locale, timeZone: timeZone)
        let position = position(timeline)
        let lines = TaskDisplay.rowLines(task, position: position)
        let stage = TaskDisplay.detailStage(
            task, runs: coordinator.runs, history: timeline, reviewRounds: reviewRounds(timeline))
        let open = openItems
        let status = TaskTimelinePresentation.statusLine(
            task, position: position, stage: currentStage(timeline), openItems: open.map(\.item),
            completion: TaskTimelinePresentation.completion(task, runs: coordinator.runs),
            now: now, locale: locale, timeZone: timeZone)
        let pullRequest = TaskTimelinePresentation.pullRequestNumber(
            task, timeline: timeline, runs: coordinator.runs, openItems: open.map(\.item))
        let links = TaskTimelinePresentation.documentLinks(
            task, timeline: timeline,
            completion: TaskTimelinePresentation.completion(task, runs: coordinator.runs),
            items: taskItems.map(\.item))
        let issueLink = links.first(where: \.isIssue)
        let linksPullRequest = links.contains(where: \.isPullRequest)
        return PageHeader(
            identity: TaskDisplay.pageIdentity(task, unlinkedPullRequest: linksPullRequest ? nil : pullRequest),
            title: TaskNameLabel(
                name: TaskTimelinePresentation.headerName(timeline: timeline, snapshot: snapshot),
                font: FreesideFont.readerTitle,
                monoFont: FreesideFont.mono(.title2),
                lineLimit: 3),
            status: status,
            issueLink: { if let issueLink { documentLink(issueLink) } },
            actions: { headerActions(timeline) },
            documents: {
                ForEach(Array(links.filter { !$0.isIssue }.enumerated()), id: \.offset) { _, link in
                    documentLink(link)
                }
            }
        ) {
            if let marker {
                SidebarRowContext(text: marker)
            }
            attachmentsFold
            if let hold = TaskDisplay.holdCallout(task, position: position, stage: stage),
                position?.hold == nil || status.remaining != position?.hold
            {
                holdCallout(hold)
            }
            if let move = parkedTaskMove(at: position) { move }
            switch lines.visibleGuidance(attention: position?.attention == true) {
            case .link(let title):
                if open.isEmpty {
                    if let itemID = position?.attentionItemID, let onOpenItem {
                        Button {
                            onOpenItem(itemID)
                        } label: {
                            FreesideLink(title: title, face: FreesideFont.noticeAction)
                                .multilineTextAlignment(.leading)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                        .buttonStyle(.plain)
                    } else {
                        guidanceSentence(lines.guidance)
                    }
                }
            case .sentence(let sentence):
                guidanceSentence(sentence)
                if let pool = position?.poolLimitTarget { PoolLimitsLink(pool: pool) }
            case nil: EmptyView()
            }
        }
        .readerTreatment()
        .copyMenu {
            Button("Copy task ID") { Clipboard.copy(snapshot.task.id) }
        }
    }

    @ViewBuilder
    private func headerActions(_ timeline: Components.Schemas.TaskTimeline?) -> some View {
        if TaskActionsSlot(compact: compact) == .header {
            taskActionsMenu(timeline)
                .readerTreatment()
                #if os(macOS)
                    .taskLineChangePicker(
                        $lineChangeRequest, coordinator: coordinator, dynamicTypeSize: dynamicTypeSize)
                #endif
                .readerTreatment(false)
        }
    }

    static func lookAlikeMarker(
        _ task: Components.Schemas.Task, in list: UnifiedList, now: Date, locale: Locale, timeZone: TimeZone
    ) -> String? {
        guard TaskDisplay.ambiguousTaskIDs(list.rows.compactMap(\.taskSnapshot)).contains(task.id) else {
            return nil
        }
        return TaskDisplay.lookAlikeMarker(task, now: now, locale: locale, timeZone: timeZone)
    }

    @ViewBuilder
    private func documentLink(_ link: TaskTimelinePresentation.DocumentLink) -> some View {
        let label = ReaderLink(title: markedTitle(link))
        if let hint = link.accessibilityHint, screenshotTimeline == nil {
            switch link {
            case .issue(_, let url?), .pullRequest(_, let url?):
                Link(destination: url) { label.readerTapTarget() }
                    .freesideFocusRing(cornerRadius: 4)
                    .accessibilityLabel(link.spokenTitle)
                    .accessibilityHint(hint)
            case .prompt, .specification:
                Button {
                    documentRequest = link.readerRequest
                } label: {
                    label.readerTapTarget()
                }
                .buttonStyle(.plain)
                .freesideFocusRing(cornerRadius: 4)
                .accessibilityLabel(link.spokenTitle)
                .accessibilityRemoveTraits(.isButton)
                .accessibilityAddTraits(.isLink)
                .accessibilityHint(hint)
            case .issue, .pullRequest, .noPullRequest:
                EmptyView()
            }
        } else if link.accessibilityHint != nil {
            label
        } else {
            markedTitle(link)
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
                .spokenAs(link.spokenTitle)
        }
    }

    private func markedTitle(_ link: TaskTimelinePresentation.DocumentLink) -> Text {
        guard let mark = link.mark, link != .noPullRequest else { return Text(link.title) }
        return Text("\(ForgeGlyph.text(mark, size: linkGlyphSize).foregroundStyle(Color.inkDim))\(link.title)")
    }

    private func reportStateFolds() {
        probe?.openStateFolds =
            openAttachmentFolders.union(showsStopExplanation ? [TaskPagePlaceProbe.whatHappened] : [])
    }

    enum TaskActionsSlot {
        case header
        case navigationBar

        init(compact: Bool) { self = compact ? .navigationBar : .header }
    }

    static func taskActions(
        _ timeline: Components.Schemas.TaskTimeline?, task: TaskTimelinePresentation.TaskIdentifiers,
        decision: [AttentionDisplay.BindingRow] = []
    ) -> [TaskActionsMenu.Action] {
        guard timeline != nil || !decision.isEmpty else { return [] }
        let text = TaskTimelinePresentation.allIdentifiersText(
            TaskTimelinePresentation.identifierGroups(timeline, task: task, decision: decision))
        return [.init(title: "Copy all identifiers") { Clipboard.copy(text) }]
    }

    private func taskActionsMenu(_ timeline: Components.Schemas.TaskTimeline?) -> TaskActionsMenu {
        TaskActionsMenu(
            coordinator: coordinator, taskID: snapshot.task.id,
            actions: Self.taskActions(timeline, task: taskIdentifiers(timeline), decision: decisionIdentifiers),
            confirmation: $stopConfirmation, completion: $completionConfirmation,
            deletion: $deletionConfirmation, lineChange: $lineChangeRequest,
            rendersInteractiveControls: screenshotTimeline == nil)
    }

    private func currentRun(
        _ timeline: Components.Schemas.TaskTimeline
    ) -> TaskTimelinePresentation.CurrentRun? {
        TaskTimelinePresentation.currentRunSection(
            snapshot.task, timeline: timeline, runTimelines: coordinator.timelinesByRunID, runs: coordinator.runs,
            hosts: hosts)
    }

    private func currentRunSection(
        _ current: TaskTimelinePresentation.CurrentRun, in timeline: Components.Schemas.TaskTimeline
    ) -> some View {
        VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
            currentRunHeading(current)
            withRunLines(timeline) { lines in
                currentRunLead(current, in: timeline, line: lines[current.run.run_id])
            }
            if let round = current.externalRound {
                currentRunRow("Round") { externalRoundValue(round) }
                    .accessibilityElement(children: .combine)
            }
            if !current.specificationSteps.isEmpty {
                currentRunRow("Steps") { TimelineRail(rows: current.specificationSteps) }
                    .accessibilityElement(children: .contain)
            }
            if let step = current.verificationStep {
                currentRunRow("Step") { verificationStepValue(step) }
                    .accessibilityElement(children: .combine)
            }
            if current.showsReview {
                currentRunRow("Review") {
                    let runID = current.run.run_id
                    CurrentRunReview(
                        coordinator: coordinator, runID: runID,
                        facts: coordinator.timelinesByRunID[runID]?.review?.value1,
                        liveReviewer: current.liveReviewer,
                        openTranscript: screenshotTimeline == nil
                            ? { openedTranscript = .init(runID: runID, transcript: $0) } : nil)
                }
                .accessibilityElement(children: .contain)
            }
        }
        .padding(ReaderScale.blockPadding)
        .readerBlock()
        .accessibilityElement(children: .contain)
        .task(id: current.verifying ? current.run.run_id : nil) {
            guard current.verifying, screenshotTimeline == nil else { return }
            await followVerification(runID: current.run.run_id)
        }
    }

    private static let verificationPollInterval: Duration = .seconds(5)

    private func followVerification(runID: String) async {
        while !Task.isCancelled {
            try? await Task.sleep(for: Self.verificationPollInterval)
            guard !Task.isCancelled else { return }
            await coordinator.pollTimeline(for: runID)
        }
    }

    @ViewBuilder
    private func currentRunHeading(_ current: TaskTimelinePresentation.CurrentRun) -> some View {
        let heading = ReaderHeading(title: "Current Run")
        if let transcript = current.liveTranscript {
            let runID = current.run.run_id
            let chip = CurrentRunTranscriptChip(
                transcript: transcript,
                open: screenshotTimeline == nil
                    ? { openedTranscript = .init(runID: runID, transcript: transcript) } : nil)
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: 12) {
                    heading
                    Spacer(minLength: 0)
                    chip
                }
                VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                    heading
                    chip
                }
            }
        } else {
            heading
        }
    }

    private func currentRunLead(
        _ current: TaskTimelinePresentation.CurrentRun, in timeline: Components.Schemas.TaskTimeline,
        line: TaskTimelinePresentation.RunLine?
    ) -> some View {
        let run = current.run
        let context = [run.attempt_reason, line?.start.map { "Started \($0)" }].compactMap { $0 }
        return Button {
            onOpenRun(run.run_id)
        } label: {
            VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                ViewThatFits(in: .horizontal) {
                    HStack(alignment: .firstTextBaseline, spacing: 12) {
                        currentRunTitle(run)
                        Spacer(minLength: 0)
                        currentRunLength(line)
                    }
                    VStack(alignment: .leading, spacing: 2) {
                        currentRunTitle(run)
                        currentRunLength(line)
                    }
                }
                .foregroundStyle(Color.ink)
                ViewThatFits(in: .horizontal) {
                    HStack(alignment: .firstTextBaseline, spacing: 16) {
                        currentRunContext(context, agent: current.line)
                        Spacer(minLength: 0)
                        ReaderLink(title: Text("Run Details"), color: .inkDim)
                    }
                    VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                        currentRunContext(context, agent: current.line)
                        ReaderLink(title: Text("Run Details"), color: .inkDim)
                    }
                }
            }
            .multilineTextAlignment(.leading)
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 4)
        .copyMenu { copyItems(TaskTimelinePresentation.technicalRows(run: run, in: timeline)) }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(TaskTimelinePresentation.runCardAccessibilityLabel(run, in: timeline))
        .accessibilityValue(
            TaskTimelinePresentation.currentRunSpokenValue(line, reason: run.attempt_reason, agent: current.line)
        )
        .accessibilityHint("Shows this run's recorded milestones and invocation observations.")
    }

    private func currentRunTitle(_ run: Components.Schemas.TaskTimelineRun) -> some View {
        Text(TaskTimelinePresentation.runTitle(run))
            .font(FreesideFont.readerQuestion)
            .fixedSize(horizontal: false, vertical: true)
    }

    @ViewBuilder
    private func currentRunLength(_ line: TaskTimelinePresentation.RunLine?) -> some View {
        if let length = line?.length {
            Text(length)
                .font(FreesideFont.readerChoice)
                .fixedSize()
        }
    }

    private func currentRunContext(_ facts: [String], agent: String?) -> some View {
        VStack(alignment: .leading, spacing: 2) {
            if let agent { Text(agent) }
            if !facts.isEmpty { Text(facts.joined(separator: " · ")) }
        }
        .font(FreesideFont.readerContext)
        .foregroundStyle(Color.inkDim)
        .fixedSize(horizontal: false, vertical: true)
    }

    private func runLine(
        _ run: Components.Schemas.TaskTimelineRun, in timeline: Components.Schemas.TaskTimeline,
        lines: [String: TaskTimelinePresentation.RunLine], name: some View, spoken: String? = nil
    ) -> some View {
        let line = lines[run.run_id]
        let all = Array(lines.values)
        return Button {
            onOpenRun(run.run_id)
        } label: {
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: 12) {
                    name
                    Spacer(minLength: 8)
                    runLineColumns(line, all: all, aligned: true)
                }
                VStack(alignment: .leading, spacing: 4) {
                    name
                    runLineColumns(line, all: all, aligned: false)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 4)
        .copyMenu { copyItems(TaskTimelinePresentation.technicalRows(run: run, in: timeline)) }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(TaskTimelinePresentation.runCardAccessibilityLabel(run, in: timeline))
        .accessibilityValue(TaskTimelinePresentation.runLineSpokenValue(line, leading: spoken))
        .accessibilityHint("Shows this run's recorded milestones and invocation observations.")
    }

    private func runLineColumns(
        _ line: TaskTimelinePresentation.RunLine?, all: [TaskTimelinePresentation.RunLine], aligned: Bool
    ) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 12) {
            runLineColumn(line?.length, widest: aligned ? all.compactMap(\.length) : [], color: .ink)
            runLineColumn(line?.start, widest: aligned ? all.compactMap(\.start) : [], color: .inkDim)
            Text("\u{203A}")
                .font(FreesideFont.noticeAction)
                .foregroundStyle(Color.accentText)
        }
        .fixedSize()
    }

    private func runLineColumn(_ value: String?, widest: [String], color: Color) -> some View {
        ZStack(alignment: .trailing) {
            ForEach(Array(Set(widest)).sorted(), id: \.self) {
                Text($0).font(FreesideFont.trailingSummary).hidden()
            }
            Text(value ?? "")
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(color)
        }
    }

    @ViewBuilder
    private func withRunLines<Content: View>(
        _ timeline: Components.Schemas.TaskTimeline,
        @ViewBuilder content: @escaping ([String: TaskTimelinePresentation.RunLine]) -> Content
    ) -> some View {
        let runs = TaskTimelinePresentation.timeStripRuns(timeline, task: snapshot.task, synced: coordinator.runs)
        let measure = { (now: Date) in
            TaskTimelinePresentation.runLines(
                runs, attentionItems: coordinator.store.orderedSnapshots, now: now, locale: locale,
                timeZone: timeZone)
        }
        if scrollBy == nil || runs.allSatisfy(\.finished) {
            content(measure(now))
        } else {
            TimelineView(.periodic(from: .now, by: 60)) { context in
                content(measure(pinnedNow ?? context.date))
            }
        }
    }

    @ViewBuilder
    private func runsSection(_ timeline: Components.Schemas.TaskTimeline) -> some View {
        if let section = TaskTimelinePresentation.runsSection(snapshot.task, in: timeline) {
            let runs = section.runs
            VStack(alignment: .leading, spacing: 5) {
                KeywordLabel(text: section.title)
                    .accessibilityAddTraits(.isHeader)
                withRunLines(timeline) { lines in
                    VStack(alignment: .leading, spacing: 0) {
                        ForEach(Array(runs.enumerated()), id: \.element.run_id) { index, run in
                            runLine(
                                run, in: timeline, lines: lines, name: runsRowName(run, in: timeline),
                                spoken: chip(run, in: timeline)?.label
                            )
                            .padding(.vertical, 8)
                            .overlay(alignment: .bottom) {
                                if index < runs.count - 1 { Color.rule.frame(height: 1) }
                            }
                            .background(alignment: .top) { bodyMarker("run-line:" + run.run_id) }
                        }
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func runsRowName(
        _ run: Components.Schemas.TaskTimelineRun, in timeline: Components.Schemas.TaskTimeline
    ) -> some View {
        WrappingHStack(horizontalSpacing: 9, verticalSpacing: 4) {
            Text(TaskTimelinePresentation.runTitle(run))
                .font(FreesideFont.eventTitle)
                .foregroundStyle(Color.ink)
            if let chip = chip(run, in: timeline) {
                StateChip(label: chip.label, cut: chip.cut)
            }
        }
    }

    @ViewBuilder
    private func currentRunRow<Value: View>(_ label: String, @ViewBuilder value: () -> Value) -> some View {
        let labelText = Text(label).font(FreesideFont.readerContext).foregroundStyle(Color.inkDim)
        if dynamicTypeSize >= .accessibility1 {
            VStack(alignment: .leading, spacing: 4) {
                labelText
                value()
            }
        } else {
            HStack(alignment: .firstTextBaseline, spacing: 14) {
                ZStack(alignment: .leading) {
                    ForEach(Self.currentRunRowLabels, id: \.self) {
                        Text($0).font(FreesideFont.readerContext).hidden().accessibilityHidden(true)
                    }
                    labelText
                }
                value()
            }
        }
    }

    private static let currentRunRowLabels = ["Round", "Steps", "Step", "Review"]

    @ViewBuilder
    private func verificationStepValue(_ step: TaskTimelinePresentation.VerificationStep) -> some View {
        let content = { (now: Date) in
            VStack(alignment: .leading, spacing: 2) {
                Text(
                    "\(step.number) of \(step.count) · "
                        + RunTimeStripView.duration(max(0, now.timeIntervalSince(step.startedAt)), locale: locale)
                )
                .font(FreesideFont.readerBody)
                .foregroundStyle(Color.ink)
                Text(step.command)
                    .font(FreesideFont.monoValue)
                    .foregroundStyle(Color.inkDim)
                    .lineLimit(2)
            }
            .fixedSize(horizontal: false, vertical: true)
        }
        if pinnedNow == nil {
            TimelineView(.periodic(from: .now, by: 60)) { context in content(context.date) }
        } else {
            content(now)
        }
    }

    @ViewBuilder
    private func externalRoundValue(_ round: TaskTimelinePresentation.ExternalRound) -> some View {
        let content = { (now: Date) in
            VStack(alignment: .leading, spacing: 2) {
                Text(
                    [
                        "\(round.round)", round.step?.rawValue,
                        RunTimeStripView.duration(round.elapsed(now: now), locale: locale),
                    ]
                    .compactMap { $0 }.joined(separator: " · ")
                )
                .font(FreesideFont.readerBody)
                .foregroundStyle(Color.ink)
                Text(round.trigger)
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
            }
            .fixedSize(horizontal: false, vertical: true)
        }
        if pinnedNow == nil {
            TimelineView(.periodic(from: .now, by: 60)) { context in content(context.date) }
        } else {
            content(now)
        }
    }

    private var stopView: TaskStopView {
        TaskStopView(
            coordinator: coordinator, taskID: snapshot.task.id, explanationExpanded: $showsStopExplanation)
    }

    private var completionView: TaskCompletionView {
        TaskCompletionView(coordinator: coordinator, taskID: snapshot.task.id)
    }

    private var deletionView: TaskDeletionView {
        TaskDeletionView(coordinator: coordinator, taskID: snapshot.task.id)
    }

    private var lineChangeView: TaskLineChangeView {
        TaskLineChangeView(model: coordinator.taskLineChange, taskID: snapshot.task.id)
    }

    private var drawsTaskStates: Bool {
        !stopView.isQuiet || !completionView.isQuiet || !deletionView.isQuiet || !lineChangeView.isQuiet
    }

    @ViewBuilder private var stopStates: some View {
        if !stopView.isQuiet { stopView }
    }

    @ViewBuilder private var completionStates: some View {
        if !completionView.isQuiet { completionView }
    }

    @ViewBuilder private var deletionStates: some View {
        if !deletionView.isQuiet { deletionView }
    }

    @ViewBuilder private var lineChangeStates: some View {
        if !lineChangeView.isQuiet { lineChangeView }
    }

    private func earlierConversationsSection(
        _ earlier: [TaskTimelinePresentation.EarlierConversation]
    ) -> some View {
        VStack(alignment: .leading, spacing: 11) {
            KeywordLabel(text: "Earlier Conversations")
                .accessibilityAddTraits(.isHeader)
            ForEach(earlier, id: \.conversation.conversation.id) { thread in
                let title = AttentionDisplay.title(thread.item)
                let summary = TaskTimelinePresentation.earlierConversationSummary(
                    thread, now: now, locale: locale, timeZone: timeZone)
                SentenceDisclosure(
                    label: title,
                    summary: summary,
                    spokenLabel: "Conversation, \(title), \(summary)",
                    isExpanded: fold(.conversation(thread.conversation.conversation.id))
                ) {
                    ConversationView(
                        snapshot: thread.conversation,
                        showsKeyword: false,
                        namesSpeakers: true,
                        attachments: coordinator.store.attachments,
                        loadsAttachments: screenshotTimeline == nil,
                        now: now,
                        rendersInteractiveControls: screenshotTimeline == nil)
                }
                .background(alignment: .top) {
                    bodyMarker("conversation:" + thread.conversation.conversation.id)
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    @ViewBuilder
    private func timelineSection(_ timeline: Components.Schemas.TaskTimeline?) -> some View {
        if let timeline {
            content(timeline)
        } else if coordinator.taskTimelineLoadStates[snapshot.task.id] == .unavailable {
            UnavailableStateView(
                glyph: .tasks, title: "Timeline unavailable",
                description: "Freeside could not load the daemon's history for this task."
            )
            .frame(maxWidth: .infinity, minHeight: 180)
        } else {
            ProgressView("Loading timeline…")
                .tint(.waterText)
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.inkDim)
                .frame(maxWidth: .infinity, minHeight: 180)
        }
    }

    private func holdCallout(_ hold: TaskDisplay.HoldCallout) -> some View {
        SystemCallout {
            if let stage = hold.stage {
                Text(stage)
                    .font(FreesideFont.cardBody)
            }
            Text(hold.hold)
                .font(FreesideFont.statement)
        }
        .foregroundStyle(Color.ink)
        .fixedSize(horizontal: false, vertical: true)
        .accessibilityElement(children: .combine)
    }

    private func guidanceSentence(_ sentence: String) -> some View {
        Text(sentence)
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
    }

    @ViewBuilder private var attachmentsFold: some View {
        let attachments = snapshot.task.attachments
        if !attachments.isEmpty {
            SentenceDisclosure(
                label: "Attachments",
                summary: Self.folderSummary(attachments),
                isExpanded: fold(.attachments)
            ) {
                VStack(alignment: .leading, spacing: 11) {
                    ForEach(AttachmentGroup.grouped(attachments, name: \.name)) { group in
                        switch group {
                        case .file(let name, let attachment):
                            attachmentRow(attachment, label: name)
                        case .folder(let name, let files):
                            SentenceDisclosure(
                                label: name,
                                summary: Self.folderSummary(files),
                                spokenLabel: "Folder \(name), \(Self.folderSummary(files))",
                                isExpanded: attachmentFolderFold(name)
                            ) {
                                VStack(alignment: .leading, spacing: 11) {
                                    ForEach(files, id: \.name) { file in
                                        attachmentRow(file, label: String(file.name.dropFirst(name.count + 1)))
                                    }
                                }
                            }
                        }
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    static func folderSummary(_ files: [Components.Schemas.TaskAttachment]) -> String {
        let bytes = files.reduce(0) { $0 + Int(clamping: $1.size_bytes) }
        return "\(files.count.formatted()) \(files.count == 1 ? "file" : "files") · "
            + ComposerAttachmentChip.size(bytes)
    }

    private func attachmentFolderFold(_ name: String) -> Binding<Bool> {
        Binding(
            get: { openAttachmentFolders.contains(name) },
            set: { open in
                if open { openAttachmentFolders.insert(name) } else { openAttachmentFolders.remove(name) }
            })
    }

    private func attachmentRow(_ attachment: Components.Schemas.TaskAttachment, label: String) -> some View {
        DecisionDetailView.AttachmentRow(
            label: label,
            digest: attachment.digest,
            reference: AttachmentReference(
                mediaType: attachment.media_type.rawValue,
                sizeBytes: Int(clamping: attachment.size_bytes),
                availability: .available),
            attachments: coordinator.store.attachments,
            loadsAttachments: screenshotTimeline == nil,
            rendersInteractiveControls: screenshotTimeline == nil,
            boxed: true)
    }

    private func content(_ timeline: Components.Schemas.TaskTimeline) -> some View {
        let rows = TaskTimelinePresentation.rows(
            timeline,
            reviewRounds: TaskTimelinePresentation.reviewRounds(timeline, runTimelines: coordinator.timelinesByRunID),
            items: taskItems.map(\.item))
        let disambiguate = TaskTimelinePresentation.campaignCount(timeline) > 1
        let rowMarker: ((String) -> AnyView)? = scrollBy == nil ? nil : { holdMarker($0) }
        return VStack(alignment: .leading, spacing: 22) {
            timeStrip(timeline)
            runsSection(timeline)
                .background(alignment: .top) { bodyMarker("runs") }
            VStack(alignment: .leading, spacing: 11) {
                KeywordLabel(text: "Timeline")
                    .accessibilityAddTraits(.isHeader)
                if let message = TaskTimelinePresentation.availabilityMessage(
                    state: coordinator.taskTimelineLoadStates[snapshot.task.id],
                    answered: coordinator.answeredTaskTimelineIDs.contains(snapshot.task.id),
                    freshness: coordinator.store.freshness)
                {
                    Text(message)
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.inkDim)
                }
                if rows.isEmpty {
                    Text("No recorded events in this history.")
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.inkDim)
                } else {
                    TimelineRail(
                        rows: rows, onOpenItem: onOpenTimelineItem ?? onOpenItem, rowMarker: rowMarker,
                        explanationFold: { fold(.explanation(TaskTimelinePresentation.explanationKey($0))) })
                }
            }
            if timeline.sections.isEmpty {
                Text("No campaigns or runs in this history.")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            }
            ForEach(
                Array(TaskTimelinePresentation.earlierSections(snapshot.task, in: timeline).enumerated()),
                id: \.offset
            ) { _, section in
                let ids = TaskTimelinePresentation.technicalRows(section: section)
                SentenceDisclosure(
                    label: TaskTimelinePresentation.sectionTitle(section, disambiguate: disambiguate),
                    summary: TaskTimelinePresentation.sectionSummary(
                        section, now: now, locale: locale, timeZone: timeZone),
                    isExpanded: fold(.campaign(section.campaign_id)),
                    menuItems: ids.isEmpty ? nil : { copyItems(ids) }
                ) {
                    sectionBody(section, in: timeline)
                        .padding(.top, 3)
                }
            }
        }
    }

    private func identifiers(_ timeline: Components.Schemas.TaskTimeline?) -> some View {
        let task = taskIdentifiers(timeline)
        return TechnicalDetailsSection(
            groups: TaskTimelinePresentation.identifierGroups(timeline, task: task, decision: decisionIdentifiers),
            summary: TaskTimelinePresentation.identifiersSummary(
                timeline, task: task, hasDecision: !decisionIdentifiers.isEmpty),
            isExpanded: identifiersFold
        )
        .padding(.top, 18)
        .overlay(alignment: .top) {
            Color.rule.frame(height: 1)
        }
        .background(alignment: .top) {
            Color.clear
                .frame(height: 0)
                .id(IdentifiersFooter.top)
                .accessibilityHidden(true)
        }
    }

    private func taskIdentifiers(
        _ timeline: Components.Schemas.TaskTimeline?
    ) -> TaskTimelinePresentation.TaskIdentifiers {
        let run = TaskTimelinePresentation.currentRun(snapshot.task, in: timeline)
        return .init(
            snapshot.task,
            policyDigest: run.flatMap { current in
                coordinator.runs.first { $0.run.id == current.run_id }?.run.policy_digest
            })
    }

    private func hasIdentifiersFooter(_ timeline: Components.Schemas.TaskTimeline?) -> Bool {
        timeline != nil || !decisionIdentifiers.isEmpty
    }

    private var identifiersFold: Binding<Bool> {
        let fold = fold(.identifiers)
        return Binding(
            get: { fold.wrappedValue || identifiersOpenAtLaunch },
            set: { expanded in
                if !expanded { identifiersOpenAtLaunch = false }
                fold.wrappedValue = expanded
            })
    }

    private func copyItems(_ rows: [AttentionDisplay.BindingRow]) -> some View {
        ForEach(Array(rows.enumerated()), id: \.offset) { _, row in
            Button(TaskTimelinePresentation.copyMenuTitle(for: row.label)) { Clipboard.copy(row.value) }
        }
    }

    private func sectionBody(
        _ section: Components.Schemas.TaskTimelineSection, in timeline: Components.Schemas.TaskTimeline
    ) -> some View {
        VStack(alignment: .leading, spacing: 12) {
            ForEach(section.runs, id: \.run_id) { run in
                item(verticalPadding: 12, horizontalPadding: 18) { priorRun(run, in: timeline) }
                    .background(alignment: .top) { jumpTarget(.run(run.run_id)) }
            }
        }
    }

    private func item<Content: View>(
        verticalPadding: CGFloat, horizontalPadding: CGFloat, @ViewBuilder content: () -> Content
    ) -> some View {
        content()
            .padding(.vertical, verticalPadding)
            .padding(.horizontal, horizontalPadding)
            .frame(maxWidth: .infinity, alignment: .leading)
            .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Color.itemBorder, lineWidth: 1))
    }

    @ViewBuilder
    private func timeStrip(_ timeline: Components.Schemas.TaskTimeline) -> some View {
        let runs = TaskTimelinePresentation.timeStripRuns(timeline, task: snapshot.task, synced: coordinator.runs)
        if scrollBy == nil || runs.allSatisfy(\.finished) {
            timeStrip(timeline, runs: runs, now: now)
        } else {
            TimelineView(.periodic(from: .now, by: 60)) { context in
                timeStrip(timeline, runs: runs, now: pinnedNow ?? context.date)
            }
        }
    }

    @ViewBuilder
    private func timeStrip(
        _ timeline: Components.Schemas.TaskTimeline, runs: [TaskTimeStrip.Run], now: Date
    ) -> some View {
        if let strip = TaskTimeStrip.strip(
            runs: runs, attentionItems: coordinator.store.orderedSnapshots, now: now)
        {
            TaskTimeStripView(
                strip: strip, timeline: timeline, showsStageTimes: fold(.stageTimes), onOpenRun: onOpenRun)
        }
    }

    private func chip(
        _ run: Components.Schemas.TaskTimelineRun, in timeline: Components.Schemas.TaskTimeline
    )
        -> (label: String, cut: StateChip.Cut)?
    {
        let task = snapshot.task
        return TaskTimelinePresentation.runChip(
            run, task: task,
            position: TaskDisplay.position(
                task, runs: coordinator.runs, attentionItems: coordinator.store.orderedSnapshots, history: timeline),
            synced: coordinator.runs.first { $0.run.id == run.run_id }?.run)
    }

    private func openRunButton(
        _ run: Components.Schemas.TaskTimelineRun, in timeline: Components.Schemas.TaskTimeline,
        fillsRow: Bool = false
    ) -> some View {
        Button {
            onOpenRun(run.run_id)
        } label: {
            FreesideLink(title: "Open run history", face: FreesideFont.noticeAction)
                .frame(maxWidth: fillsRow ? .infinity : nil, alignment: .leading)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .copyMenu { copyItems(TaskTimelinePresentation.technicalRows(run: run, in: timeline)) }
        .accessibilityLabel(TaskTimelinePresentation.runCardAccessibilityLabel(run, in: timeline))
        .accessibilityHint("Shows this run's recorded milestones and invocation observations.")
    }

    private func runTitle(
        _ run: Components.Schemas.TaskTimelineRun, in timeline: Components.Schemas.TaskTimeline
    ) -> some View {
        WrappingHStack(horizontalSpacing: 10, verticalSpacing: 4) {
            Text(TaskTimelinePresentation.runTitle(run))
                .font(FreesideFont.factLabel)
                .foregroundStyle(Color.inkDim)
            if let chip = chip(run, in: timeline) {
                StateChip(label: chip.label, cut: chip.cut)
            }
        }
    }

    private func priorRun(
        _ run: Components.Schemas.TaskTimelineRun, in timeline: Components.Schemas.TaskTimeline
    ) -> some View {
        let isExpanded = fold(.run(run.run_id))
        return VStack(alignment: .leading, spacing: 16) {
            Button {
                isExpanded.wrappedValue.toggle()
            } label: {
                HStack(alignment: .firstTextBaseline, spacing: 10) {
                    Image(systemName: "arrowtriangle.right.fill")
                        .font(FreesideFont.disclosureGlyph)
                        .foregroundStyle(Color.accentText)
                        .rotationEffect(.degrees(isExpanded.wrappedValue ? 90 : 0))
                        .accessibilityHidden(true)
                    ViewThatFits(in: .horizontal) {
                        HStack(alignment: .firstTextBaseline, spacing: 8) {
                            runTitle(run, in: timeline)
                            Spacer(minLength: 8)
                            milestoneTime(run)
                        }
                        VStack(alignment: .leading, spacing: 4) {
                            runTitle(run, in: timeline)
                            milestoneTime(run)
                        }
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .freesideFocusRing(cornerRadius: 4)
            .copyMenu { copyItems(TaskTimelinePresentation.technicalRows(run: run, in: timeline)) }
            .accessibilityValue(isExpanded.wrappedValue ? "Expanded" : "Collapsed")
            if isExpanded.wrappedValue {
                openRunButton(run, in: timeline, fillsRow: true)
                runBody(
                    run, in: timeline, showsReview: run.role == nil || run.role?.value1 == .implementation)
            }
        }
    }

    @ViewBuilder
    private func milestoneTime(_ run: Components.Schemas.TaskTimelineRun) -> some View {
        if let time = TaskTimelinePresentation.newestMilestoneTime(run) {
            Text(FreesideFormat.shortTime(time, now: now, locale: locale, timeZone: timeZone))
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
                .exactInstant(time)
        }
    }

    private func stages(of runID: String) -> [Components.Schemas.Stage] {
        coordinator.runs.first { $0.run.id == runID }?.run.stages ?? []
    }

    @ViewBuilder
    private func runBody(
        _ run: Components.Schemas.TaskTimelineRun, in timeline: Components.Schemas.TaskTimeline, showsReview: Bool
    ) -> some View {
        if showsReview {
            RunReviewSection(
                coordinator: coordinator, runID: run.run_id,
                facts: coordinator.timelinesByRunID[run.run_id]?.review?.value1,
                stages: stages(of: run.run_id),
                hasTimeline: coordinator.timelinesByRunID[run.run_id] != nil,
                previousRoundLine: true,
                folds: .init(
                    facts: { fold(.roundFacts($0)) }, priorRounds: fold(.priorRounds(run.run_id))))
        }
        if TaskTimelinePresentation.hasRunDetails(run) {
            SentenceDisclosure(
                label: "Run Details",
                summary: TaskTimelinePresentation.runDetailsSummary(run),
                isExpanded: fold(.runDetails(run.run_id))
            ) {
                runDetails(run, in: timeline)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
            .background(alignment: .top) { bodyMarker("run-details:" + run.run_id) }
        }
    }

    private func runDetails(
        _ run: Components.Schemas.TaskTimelineRun, in timeline: Components.Schemas.TaskTimeline
    ) -> some View {
        FactGroup(spacing: 8) {
            if let role = run.role?.value1 {
                FactRow(label: "Role", value: TaskTimelinePresentation.label(role))
            }
            if let reason = run.attempt_reason {
                FactRow(label: "Reason", value: reason)
            }
            if let parent = run.parent_run_id {
                runFact("Parent", runID: parent, in: timeline)
            }
            if let successor = run.superseded_by {
                runFact("Superseded By", runID: successor, in: timeline)
            }
            if let hold = run.hold?.value1 {
                FactRow(label: "Recorded Hold", value: RunDisplay.label(hold.reason))
                if let fact = RunDisplay.holdFact(hold, runID: run.run_id, hosts: hosts) {
                    FactRow(label: "Hold Detail", value: fact)
                }
                ForEach(RunDisplay.holdHosts(hold, runID: run.run_id, hosts: hosts)) { host in
                    FactRow(label: host.name, value: host.state)
                }
                FactRow(label: "Hold Code", value: hold.reason.rawValue, valueColor: .inkDim)
            }
        }
    }

    @ViewBuilder
    private func runFact(
        _ label: String, runID: String, in timeline: Components.Schemas.TaskTimeline
    ) -> some View {
        if let title = TaskTimelinePresentation.runLinkTitle(runID, in: timeline) {
            FactLinkRow(label: label, value: title) { onOpenRun(runID) }
        } else {
            FactRow(label: label, value: ShortIdentifier.short(runID))
        }
    }
}

struct BackToTaskLink: View {
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            Label("Back to Task", systemImage: "chevron.left")
                .font(FreesideFont.callout)
                .foregroundStyle(Color.accentText)
        }
        .buttonStyle(.plain)
        .help("Back to Task")
    }
}

extension EnvironmentValues {
    @Entry var taskPageHoldMarker: (@MainActor (String) -> AnyView)? = nil
}

enum TaskPageAnchor: Hashable {
    case section(TaskPageSection)
    case run(String)

    static func reading(offsets: [TaskPageAnchor: CGFloat]) -> TaskPageAnchor? {
        let tolerance: CGFloat = 1
        return offsets.filter { $0.value <= tolerance }.max { $0.value < $1.value }?.key
    }
}

@MainActor final class TaskPagePlaceProbe {
    static let whatHappened = "What Happened"

    var holdTops: [String: CGFloat] = [:]
    var pageTop: CGFloat = 0
    var rowTop: CGFloat = 0
    var viewTops: [String: CGFloat] { holdTops.mapValues { $0 + pageTop } }
    var oneLineItemIDs: Set<String> = []
    var openStateFolds: Set<String> = []
    var openStateFold: ((String) -> Void)?

    var reading: (key: String, top: CGFloat)? {
        viewTops.filter { $0.value - rowTop <= 1 }.max { $0.value < $1.value }.map { ($0.key, $0.value) }
    }
}

extension View {
    @ViewBuilder
    fileprivate func holdsPlace(
        _ point: TaskPageView.HoldPoint?, report: @escaping (TaskPageView.HoldPoint, UUID, CGFloat?) -> Void
    ) -> some View {
        if let point {
            modifier(HoldMarker(point: point, report: report))
        } else {
            self
        }
    }
}

private struct HoldMarker: ViewModifier {
    let point: TaskPageView.HoldPoint
    let report: (TaskPageView.HoldPoint, UUID, CGFloat?) -> Void
    @State private var reporter = UUID()

    func body(content: Content) -> some View {
        content
            .onGeometryChange(for: CGFloat.self, of: { $0.frame(in: .named(TaskPageView.pageSpace)).minY }) {
                report(point, reporter, $0)
            }
            .onDisappear { report(point, reporter, nil) }
    }
}

@MainActor final class TaskPageGlide {
    private var phase = ScrollPhase.idle
    private var onOver: ((ScrollPhase) -> Void)?

    func enter(_ phase: ScrollPhase) {
        self.phase = phase
        guard phase != .animating, let onOver else { return }
        self.onOver = nil
        onOver(phase)
    }

    func whenOver(_ action: @escaping (ScrollPhase) -> Void) {
        if phase == .animating { onOver = action } else { action(phase) }
    }
}

struct TaskPageHost: View {
    @MainActor private final class Offset {
        var y: CGFloat = 0
        var range: ClosedRange<CGFloat> = 0...0
        var asked: CGFloat?

        func reaches(_ asked: CGFloat) -> Bool {
            abs(min(max(asked, range.lowerBound), range.upperBound) - y) <= 1
        }
    }

    private struct ScrollReading: Equatable {
        var y: CGFloat
        var range: ClosedRange<CGFloat>
    }

    let coordinator: SyncCoordinator
    let snapshot: Components.Schemas.TaskSnapshot
    let leadingItemID: String?
    var topMargin: CGFloat? = nil
    var memory: TaskPageMemory? = nil
    let onOpenRun: (String) -> Void
    let onOpenItem: (String) -> Void
    var onOpenTimelineItem: ((String) -> Void)? = nil
    var onReturnToTask: (() -> Void)? = nil
    var identifiersOpenAtLaunch = false
    var disclosures: TaskTimelineDisclosurePreferences? = nil
    var probe: TaskPagePlaceProbe? = nil
    let card: (String, DecisionDetailView.PageSeat) -> DecisionDetailView
    @State private var seatedIdentifiers: [String: [AttentionDisplay.BindingRow]] = [:]
    @State private var identifiersReveals = 0
    @State private var position = ScrollPosition()
    @State private var offset = Offset()
    @State private var glide = TaskPageGlide()
    #if os(iOS)
        @State private var footerHeight: CGFloat = 0
    #endif

    private var title: String { TaskDisplay.projectName(snapshot.task) }

    var body: some View {
        ScrollViewReader { proxy in
            ScrollView {
                TaskPageView(
                    coordinator: coordinator, snapshot: snapshot, onOpenRun: onOpenRun, onOpenItem: onOpenItem,
                    onOpenTimelineItem: onOpenTimelineItem, onReturnToTask: onReturnToTask,
                    leadingItemID: leadingItemID,
                    leadingCard: leadingItemID.map { AnyView(card($0, seat(proxy)).id($0)) },
                    scrollProxy: proxy,
                    scrollBy: scroll(by:), forgetCorrections: { offset.asked = nil }, glide: glide, probe: probe,
                    decisionIdentifiers: leadingItemID.flatMap { seatedIdentifiers[$0] } ?? [],
                    identifiersReveals: identifiersReveals,
                    identifiersOpenAtLaunch: identifiersOpenAtLaunch && leadingItemID != nil,
                    topMargin: topMargin, memory: memory, disclosures: disclosures)
            }
            .coordinateSpace(name: DecisionDetailView.scrollSpace)
            .scrollPosition($position)
            .onScrollPhaseChange { _, phase in glide.enter(phase) }
            .onScrollGeometryChange(
                for: ScrollReading.self,
                of: { geometry in
                    let top = -geometry.contentInsets.top
                    let bottom =
                        geometry.contentSize.height + geometry.contentInsets.bottom
                        - geometry.containerSize.height
                    return ScrollReading(y: geometry.contentOffset.y, range: top...max(top, bottom))
                }
            ) { _, reading in
                offset.y = reading.y
                offset.range = reading.range
                if position.isPositionedByUser { offset.asked = nil }
                if let asked = offset.asked, offset.reaches(asked) { offset.asked = nil }
            }
            #if os(iOS)
                .safeAreaInset(edge: .bottom, spacing: 0) { Color.clear.frame(height: footerHeight) }
                .overlayPreferenceValue(TaskPageFooterKey.self, alignment: .bottom) { footer in
                    VStack(spacing: 0) { footer }
                    .onGeometryChange(for: CGFloat.self, of: \.size.height) { footerHeight = $0 }
                }
            #endif
        }
        .navigationTitle(title)
        .task(
            id: TaskPageView.TimelineRequestKey(
                snapshot: snapshot, cursors: coordinator.cursors,
                discardGeneration: coordinator.cacheDiscardGeneration,
                retry: coordinator.taskTimelineRetries[snapshot.task.id])
        ) {
            await coordinator.refreshTaskTimeline(for: snapshot.task.id)
        }
        .task(id: coordinator.taskReviewRequestKey(for: snapshot.task.id)) {
            await coordinator.refreshTaskReviews(for: snapshot.task.id)
        }
    }

    private func scroll(by distance: CGFloat) {
        let asked = (offset.asked ?? offset.y) + distance
        offset.asked = offset.reaches(asked) ? nil : asked
        var transaction = Transaction()
        transaction.disablesAnimations = true
        withTransaction(transaction) { position.scrollTo(y: asked) }
    }

    private func seat(_ proxy: ScrollViewProxy) -> DecisionDetailView.PageSeat {
        DecisionDetailView.PageSeat(
            scrollProxy: proxy,
            publishIdentifiers: { itemID, rows in seatedIdentifiers = [itemID: rows] },
            revealIdentifiers: { identifiersReveals += 1 })
    }
}

#if os(iOS)
    struct TaskPageFooterKey: PreferenceKey {
        static var defaultValue: AnyView? { nil }

        static func reduce(value: inout AnyView?, nextValue: () -> AnyView?) {
            value = value ?? nextValue()
        }
    }
#endif

enum TaskTimelinePresentation {
    static func events(_ timeline: Components.Schemas.TaskTimeline) -> [Components.Schemas.TaskEvent] {
        guard timeline.events.allSatisfy({ $0.kind == .task_created }) else { return timeline.events }
        var events = timeline.events
        for section in timeline.sections {
            for event in section.events + section.runs.flatMap(\.events) where !events.contains(event) {
                events.append(event)
            }
        }
        return events.enumerated().sorted {
            if $0.element.recorded_at != $1.element.recorded_at {
                return $0.element.recorded_at > $1.element.recorded_at
            }
            return $0.offset < $1.offset
        }.map(\.element)
    }

    static func availabilityMessage(
        state: SyncCoordinator.TimelineLoadState?, answered: Bool, freshness: InboxStore.Freshness
    ) -> String? {
        if answered, !freshness.isFailing {
            return state == .unavailable ? "Task history refresh failed. Showing saved history." : nil
        }
        if state == .loading { return "Showing saved task history while refreshing…" }
        if state == .unavailable { return "Task history refresh failed. Showing saved history." }
        if state != .loaded || freshness.isFailing { return "Saved task history. Freshness unconfirmed." }
        return nil
    }

    enum Entry: Equatable {
        case row(String)
        case section(campaignID: String?)
        case run(String)
        case runsRow(String)
    }

    static func entries(_ timeline: Components.Schemas.TaskTimeline, task: Components.Schemas.Task) -> [Entry] {
        var entries: [Entry] = []
        if let current = currentRunSection(task, timeline: timeline, runTimelines: [:]) {
            entries.append(.run(current.run.run_id))
        }
        entries += (runsSection(task, in: timeline)?.runs ?? []).map { .runsRow($0.run_id) }
        entries += rows(timeline).map { .row($0.label) }
        for section in earlierSections(task, in: timeline) {
            entries.append(.section(campaignID: section.campaign_id))
            entries += section.runs.map { .run($0.run_id) }
        }
        return entries
    }

    private struct StagePosition: Equatable {
        let stage: Components.Schemas.StageName
        let campaignID: String?
    }

    static func rows(
        _ timeline: Components.Schemas.TaskTimeline,
        reviewRounds: [String: [Components.Schemas.RunReviewRound]] = [:],
        items: [Components.Schemas.AttentionItem] = []
    ) -> [TimelineRail.Row] {
        let events = events(timeline)
        var runs: [String: (run: Components.Schemas.TaskTimelineRun, campaignID: String?)] = [:]
        for section in timeline.sections {
            for run in section.runs where runs[run.run_id] == nil {
                runs[run.run_id] = (run, section.campaign_id)
            }
        }
        let reviewInvocations = Set(events.compactMap { $0.review?.value1.invocation_id })
        func remediated(_ milestone: Components.Schemas.RunMilestone?) -> Components.Schemas.RunReviewRound? {
            guard let milestone, let invocation = milestone.invocation_id else { return nil }
            return reviewRounds[milestone.run_id]?.first { $0.remediation?.value1.invocation_id == invocation }
        }
        let remediatorStarts = Set(
            events.compactMap { event -> String? in
                guard let milestone = event.milestone?.value1, milestone.kind == .invocation_started,
                    remediated(milestone) != nil
                else { return nil }
                return milestone.invocation_id
            })
        var unstarted = timeline.sections.reversed().flatMap { $0.runs.reversed() }
            .flatMap { run in
                (reviewRounds[run.run_id] ?? []).compactMap { round in
                    round.remediation.map { (round: round, remediation: $0.value1) }
                }
            }
            .filter { !remediatorStarts.contains($0.remediation.invocation_id) }
            .enumerated()
            .sorted {
                ($0.element.remediation.decided_at ?? .distantFuture, $0.offset)
                    < ($1.element.remediation.decided_at ?? .distantFuture, $1.offset)
            }
            .map(\.element)
        var position: StagePosition?
        var results: [String: Int] = [:]
        var startedRemediations: Set<String> = []
        var oldestFirst: [TimelineRail.Row] = []
        for event in events.reversed() {
            while let next = unstarted.first, let decidedAt = next.remediation.decided_at,
                decidedAt < event.recorded_at
            {
                oldestFirst.append(decidedRow(next.round, next.remediation, items: items))
                unstarted.removeFirst()
            }
            let milestone = event.milestone?.value1
            let source = (event.run_id ?? milestone?.run_id).flatMap { runs[$0] }
            var pass = 1
            var start: Components.Schemas.StageName?
            switch (event.kind, milestone?.kind) {
            case (_, .invocation_started):
                guard let round = remediated(milestone), let remediation = round.remediation?.value1,
                    startedRemediations.insert(remediation.invocation_id).inserted
                else { continue }
                oldestFirst.append(decidedRow(round, remediation, items: items))
                let next = StagePosition(stage: .implementation, campaignID: source?.campaignID)
                let starts = next != position
                position = next
                oldestFirst.append(
                    TimelineRail.Row(
                        kind: starts ? .stageStart(.implementation) : .event,
                        label: (starts ? "Implementation started · Remediation" : "Remediation started")
                            + " · Round \(round.round)",
                        recordedAt: event.recorded_at))
                continue
            case (.campaign_allocated, _):
                continue
            case (_, .run_submitted):
                let next = source?.run.role.map {
                    StagePosition(stage: stage($0.value1), campaignID: source?.campaignID)
                }
                if let next, next != position { start = next.stage }
                position = next
            case (_, .execution_export_recorded):
                if let invocation = milestone?.invocation_id, reviewInvocations.contains(invocation) { continue }
                if remediated(milestone) != nil {
                    oldestFirst.append(
                        TimelineRail.Row(
                            kind: .event, label: "Remediation work finished · Import passed",
                            recordedAt: event.recorded_at))
                    continue
                }
            case (_, .terminal_recorded):
                if let milestone, remediated(milestone) != nil {
                    oldestFirst.append(
                        TimelineRail.Row(
                            kind: recordsFailure(event) ? .failure : .event,
                            label: "Remediation " + (terminalWord(milestone) ?? "ended"),
                            recordedAt: event.recorded_at))
                    continue
                }
                if let invocation = milestone?.invocation_id, reviewInvocations.contains(invocation) { continue }
                if let runID = milestone?.run_id {
                    pass = results[runID, default: 0] + 1
                    results[runID] = pass
                }
            case (.review_requested, _), (.external_review_reentered, _):
                let next = StagePosition(stage: .review, campaignID: source?.campaignID)
                if next != position { start = .review }
                position = next
            case (.verification_recorded, _), (_, .verification_started), (_, .publication_ready),
                (_, .publication_blocked):
                let next = StagePosition(stage: .verification, campaignID: source?.campaignID)
                if next != position { start = .verification }
                position = next
            default:
                break
            }
            let words = rowLabel(event, run: source?.run, pass: pass, startsStage: start != nil)
            let triage = event.triage?.value1
            let answered = triage?.outcome == .answered
            oldestFirst.append(
                TimelineRail.Row(
                    kind: start.map { .stageStart($0) } ?? (recordsFailure(event) ? .failure : .event),
                    label: start.map { stage in
                        ["\(AttentionDisplay.label(stage)) started", words].compactMap { $0 }.joined(separator: " · ")
                    } ?? words ?? "",
                    recordedAt: event.recorded_at, context: answered ? nil : triage?.reason,
                    explanation: answered ? triage?.reason : nil,
                    itemID: linkedItemID(event, items: items)))
        }
        oldestFirst += unstarted.map { decidedRow($0.round, $0.remediation, items: items) }
        var rows = Array(oldestFirst.reversed())
        if !rows.isEmpty { rows[0].isNewest = true }
        return rows
    }

    private static func decidedRow(
        _ round: Components.Schemas.RunReviewRound, _ remediation: Components.Schemas.ReviewRoundRemediation,
        items: [Components.Schemas.AttentionItem]
    ) -> TimelineRail.Row {
        var label = "Round \(round.round) findings decided · \(remediation.finding_ids.count) to remediation"
        if let declined = round.dispositions?.value1.declined, declined > 0 { label += " · \(declined) declined" }
        let item = remediation.decided_at.flatMap { decidedAt in
            items.first {
                [.finding_adjudication, .review_dispute].contains($0._type) && $0.decided_at == decidedAt
            }
        }
        return TimelineRail.Row(kind: .event, label: label, recordedAt: remediation.decided_at, itemID: item?.id)
    }

    private static func linkedItemID(
        _ event: Components.Schemas.TaskEvent, items: [Components.Schemas.AttentionItem]
    ) -> String? {
        if let named = event.verification?.value1.item_id ?? event.external_review?.value1.item_id {
            return items.contains { $0.id == named } ? named : nil
        }
        guard event.kind == .specification_approved, let runID = event.specification_run_id else { return nil }
        return items.first { item in
            guard item._type == .spec_approval, item.status == .resolved, case .run(let subject) = item.subject
            else { return false }
            return subject.run_id == runID
        }?.id
    }

    static func reviewRounds(
        _ timeline: Components.Schemas.TaskTimeline, runTimelines: [String: Components.Schemas.RunTimeline]
    ) -> [String: [Components.Schemas.RunReviewRound]] {
        var rounds: [String: [Components.Schemas.RunReviewRound]] = [:]
        for run in timeline.sections.flatMap(\.runs) {
            if let review = runTimelines[run.run_id]?.review?.value1 { rounds[run.run_id] = review.rounds }
        }
        return rounds
    }

    static func currentRun(
        _ task: Components.Schemas.Task, in timeline: Components.Schemas.TaskTimeline?
    ) -> Components.Schemas.TaskTimelineRun? {
        let runs = timeline?.sections.flatMap(\.runs) ?? []
        return runs.first { $0.run_id == task.current_position?.value1.run_id } ?? runs.first
    }

    private static func currentSectionIndex(
        _ task: Components.Schemas.Task, in timeline: Components.Schemas.TaskTimeline
    ) -> Int? {
        guard !timeline.sections.isEmpty else { return nil }
        let runID = currentRun(task, in: timeline)?.run_id
        return timeline.sections.firstIndex { $0.runs.contains { $0.run_id == runID } } ?? 0
    }

    static func earlierSections(
        _ task: Components.Schemas.Task, in timeline: Components.Schemas.TaskTimeline
    ) -> [Components.Schemas.TaskTimelineSection] {
        let current = currentSectionIndex(task, in: timeline)
        return timeline.sections.indices.filter { $0 != current }.map { timeline.sections[$0] }
    }

    struct CurrentRun {
        let run: Components.Schemas.TaskTimelineRun
        let line: String?
        let showsReview: Bool
        let externalRound: ExternalRound?
        var liveTranscript: LiveTranscript?
        var liveReviewer: LiveTranscript?
        var specificationSteps: [TimelineRail.Row] = []
        var verifying = false
        var verificationStep: VerificationStep?
    }

    struct VerificationStep: Equatable {
        let number: Int
        let count: Int
        let command: String
        let startedAt: Date
    }

    struct LiveTranscript: Equatable {
        let invocationID: String
        let title: String
        let startedAt: Date?
    }

    struct ExternalRound: Equatable {
        enum Step: String {
            case verifying = "Verifying"
            case reviewing = "Reviewing"
            case remediating = "Remediating"
            case publishing = "Publishing"
        }

        let round: Int
        let trigger: String
        let step: Step?
        let since: Date
        let latest: Date

        func elapsed(now: Date) -> TimeInterval { max(now, latest).timeIntervalSince(since) }
    }

    static func externalRound(
        runID: String, timeline: Components.Schemas.TaskTimeline, rounds: [Components.Schemas.RunReviewRound]
    ) -> ExternalRound? {
        let events = events(timeline).filter { ($0.run_id ?? $0.milestone?.value1.run_id) == runID }
        guard
            let opening = events.firstIndex(where: {
                $0.kind == .external_review_reentered || $0.kind == .review_requested
            }),
            events[opening].kind == .external_review_reentered,
            let external = events[opening].external_review?.value1, let number = events[opening].pr_number
        else { return nil }
        let since = events[opening].recorded_at
        let newer = events[..<opening]
        let milestones = newer.compactMap { $0.milestone?.value1 }
        if newer.contains(where: { $0.kind == .review_requested && $0.review?.value1.round != external.round })
            || milestones.contains(where: { $0.kind == .publication_ready || $0.kind == .publication_blocked })
        {
            return nil
        }
        func ended(_ invocation: String?, by kinds: Set<Components.Schemas.RunMilestoneKind>) -> Bool {
            milestones.contains { $0.invocation_id == invocation && kinds.contains($0.kind) }
        }
        let remediators = Set(rounds.compactMap { $0.remediation?.value1.invocation_id })
        var unfinished: [(step: ExternalRound.Step, at: Date)] = milestones.compactMap { milestone in
            switch milestone.kind {
            case .verification_started
            where !ended(milestone.invocation_id, by: [.verification_passed, .verification_failed]):
                return (.verifying, milestone.recorded_at)
            case .invocation_started
            where milestone.invocation_id.map(remediators.contains) == true
                && !ended(milestone.invocation_id, by: [.terminal_recorded]):
                return (.remediating, milestone.recorded_at)
            case .verification_passed:
                return (.publishing, milestone.recorded_at)
            default:
                return nil
            }
        }
        unfinished += rounds.compactMap { round in
            guard round.state == .pending || round.state == .running, let requested = round.requested_at,
                requested >= since
            else { return nil }
            return (.reviewing, requested)
        }
        return ExternalRound(
            round: external.round, trigger: "External review by @\(external.reviewer_login) on #\(number)",
            step: unfinished.max { $0.at < $1.at }?.step, since: since,
            latest: (newer.map(\.recorded_at) + unfinished.map(\.at)).max().map { max($0, since) } ?? since)
    }

    static func currentRunSection(
        _ task: Components.Schemas.Task, timeline: Components.Schemas.TaskTimeline?,
        runTimelines: [String: Components.Schemas.RunTimeline], runs: [Components.Schemas.RunSnapshot] = [],
        hosts: ExecutionHostNames = .init()
    ) -> CurrentRun? {
        guard TaskDisplay.isActive(task), task.cancellation?.value1.closed_pr_merged == nil,
            let timeline, let run = currentRun(task, in: timeline)
        else { return nil }
        let runTimeline = runTimelines[run.run_id]
        let reviews = run.role == nil || run.role?.value1 == .implementation
        return CurrentRun(
            run: run,
            line: currentRunLine(task, run: run, runTimeline: runTimeline, hosts: hosts),
            showsReview: reviews && runTimeline?.review?.value1.rounds.isEmpty == false,
            externalRound: externalRound(
                runID: run.run_id, timeline: timeline, rounds: runTimeline?.review?.value1.rounds ?? []),
            liveTranscript: runTimeline.flatMap { runTimeline in
                runs.first { $0.run.id == run.run_id }.flatMap { liveTranscript(runTimeline, stages: $0.run.stages) }
            },
            liveReviewer: reviews ? runTimeline.flatMap(liveReviewer) : nil,
            specificationSteps: run.role?.value1 == .specification
                ? specificationSteps(runID: run.run_id, timeline: timeline) : [],
            verifying: runTimeline.map(RunDisplay.isVerifying) ?? false,
            verificationStep: runTimeline?.current_verification_step.map(\.value1).map {
                VerificationStep(
                    number: $0.ordinal + 1, count: $0.step_count, command: RunDisplay.commandLine($0.argv),
                    startedAt: $0.started_at)
            })
    }

    static func specificationSteps(
        runID: String, timeline: Components.Schemas.TaskTimeline
    ) -> [TimelineRail.Row] {
        var rows = events(timeline).filter { event in
            event.kind == .specifier_triaged
                || (event.kind == .task_line_set && event.line?.value1.role == .specifier)
                || (event.kind == .run_milestone && event.milestone?.value1.run_id == runID)
        }.map { event in
            let triage = event.triage?.value1
            let answered = triage?.outcome == .answered
            return TimelineRail.Row(
                kind: recordsFailure(event) ? .failure : .event, label: label(event), recordedAt: event.recorded_at,
                context: answered ? nil : triage?.reason, explanation: answered ? triage?.reason : nil)
        }
        if !rows.isEmpty { rows[0].isNewest = true }
        return rows
    }

    static func liveTranscript(
        _ timeline: Components.Schemas.RunTimeline, stages: [Components.Schemas.Stage]
    ) -> LiveTranscript? {
        guard let writer = RunHistoryPresentation.liveWriter(in: timeline, stages: stages) else { return nil }
        let id = writer.invocation_id
        return LiveTranscript(
            invocationID: id,
            title: RunHistoryPresentation.attemptContext(
                invocationID: id, stages: stages, reviewRounds: timeline.review?.value1.rounds ?? []) ?? id,
            startedAt: RunTimeStrip.invocationStart(
                id, milestones: timeline.milestones, clocks: timeline.clocks?.value1))
    }

    static func liveReviewer(_ timeline: Components.Schemas.RunTimeline) -> LiveTranscript? {
        guard let reviewer = RunHistoryPresentation.liveReviewer(in: timeline) else { return nil }
        let id = reviewer.invocation_id
        let rounds = timeline.review?.value1.rounds ?? []
        return LiveTranscript(
            invocationID: id,
            title: RunHistoryPresentation.attemptContext(invocationID: id, stages: [], reviewRounds: rounds) ?? id,
            startedAt: RunTimeStrip.invocationStart(
                id, milestones: timeline.milestones, clocks: timeline.clocks?.value1)
                ?? rounds.first { $0.invocation_id == id }?.requested_at)
    }

    static func currentRunLine(
        _ task: Components.Schemas.Task, run: Components.Schemas.TaskTimelineRun,
        runTimeline: Components.Schemas.RunTimeline?, hosts: ExecutionHostNames = .init()
    ) -> String? {
        let specifies = run.role?.value1 == .specification
        let line = task.task_lines.first { $0.role == (specifies ? .specifier : .implementer) }
        let pool = (line?.provenance?.value1.pool).map { "pool \($0)" }
        let parts: [String?]
        if let admission = runTimeline.flatMap({
            RunDisplay.latestExecutionAdmission($0, role: specifies ? .specifier : .implementer)
        }) {
            parts = [
                RunDisplay.admissionLine(admission, hosts: hosts), pool,
                admission.operating_mode.map { RunDisplay.label($0.value1).lowercased() },
            ]
        } else {
            parts = [line.flatMap { TaskDisplay.lineLabel(agent: $0.agent, selection: $0.selection?.value1) }, pool]
        }
        let present = parts.compactMap { $0 }
        return present.isEmpty ? nil : present.joined(separator: " · ")
    }

    static func allRuns(_ timeline: Components.Schemas.TaskTimeline) -> [Components.Schemas.TaskTimelineRun] {
        var seen: Set<String> = []
        return timeline.sections.flatMap(\.runs).filter { seen.insert($0.run_id).inserted }
    }

    struct RunsSection: Equatable {
        let title: String
        let runs: [Components.Schemas.TaskTimelineRun]
    }

    static func runsSection(
        _ task: Components.Schemas.Task, in timeline: Components.Schemas.TaskTimeline
    ) -> RunsSection? {
        let runs = allRuns(timeline)
        if let current = currentRunSection(task, timeline: timeline, runTimelines: [:]) {
            let earlier = runs.filter { $0.run_id != current.run.run_id }
            return earlier.isEmpty ? nil : RunsSection(title: "Earlier Runs", runs: earlier)
        }
        return runs.isEmpty ? nil : RunsSection(title: "Runs", runs: runs)
    }

    static func stageLabel(_ run: Components.Schemas.TaskTimelineRun) -> String {
        switch run.role?.value1 {
        case .specification:
            return label(.specification)
        case .implementation:
            return [label(.implementation), run.attempt_number.map(String.init)].compactMap { $0 }
                .joined(separator: " · ")
        case .unknown?, nil:
            return runTitle(run)
        }
    }

    static func explanationKey(_ row: TimelineRail.Row) -> String {
        "\(row.label)|\(row.recordedAt.map { "\($0.timeIntervalSince1970)" } ?? "-")"
    }

    struct RunLine: Equatable {
        let length: String?
        let start: String?
    }

    static func runLineSpokenValue(_ line: RunLine?, leading: String? = nil) -> String {
        [leading, line?.length, line?.start.map { "started \($0)" }].compactMap { $0 }.joined(separator: ", ")
    }

    static func currentRunSpokenValue(_ line: RunLine?, reason: String?, agent: String?) -> String {
        let facts = runLineSpokenValue(line, leading: reason)
        return [facts.isEmpty ? nil : facts, agent.map { "Agent, \($0)" }].compactMap { $0 }
            .joined(separator: ", ")
    }

    static func runLines(
        _ runs: [TaskTimeStrip.Run], attentionItems: [Components.Schemas.AttentionItemSnapshot], now: Date,
        locale: Locale, timeZone: TimeZone
    ) -> [String: RunLine] {
        let spans = TaskTimeStrip.runSpans(runs: runs, attentionItems: attentionItems, now: now)
        return Dictionary(
            runs.map { run in
                let span = spans[run.runID]
                return (
                    run.runID,
                    RunLine(
                        length: span.map { RunTimeStripView.duration($0.duration, locale: locale) },
                        start: span.map {
                            FreesideFormat.shortTime($0.start, now: now, locale: locale, timeZone: timeZone)
                        })
                )
            }, uniquingKeysWith: { first, _ in first })
    }

    static func pullRequestOpened(_ timeline: Components.Schemas.TaskTimeline) -> Components.Schemas.TaskEvent? {
        events(timeline).first { $0.kind == .pr_opened }
    }

    static func pullRequestNumber(
        _ task: Components.Schemas.Task, timeline: Components.Schemas.TaskTimeline?,
        runs: [Components.Schemas.RunSnapshot], openItems: [Components.Schemas.AttentionItem]
    ) -> Int? {
        completion(task, runs: runs)?.pr_number
            ?? timeline.flatMap(pullRequestOpened)?.pr_number
            ?? openItems.lazy.compactMap { $0.pr_reference?.value1.number }.first
    }

    enum DocumentLink: Equatable {
        case issue(number: Int, url: URL?)
        case prompt(digest: String)
        case specification(digest: String, version: Int?)
        case pullRequest(number: Int, url: URL?)
        case noPullRequest

        var title: String {
            switch self {
            case .issue(let number, _): "Issue #\(number)"
            case .prompt: "Prompt"
            case .specification(_, let version): version.map { "Specification v\($0)" } ?? "Specification"
            case .pullRequest(let number, _): "Pull request #\(number)"
            case .noPullRequest: "No pull request yet"
            }
        }

        var spokenTitle: String {
            switch self {
            case .issue(let number, _): "Issue \(number)"
            case .prompt: title
            case .specification(_, let version):
                version.map { "Specification version \($0)" } ?? "Specification"
            case .pullRequest(let number, _): "Pull request \(number)"
            case .noPullRequest: title
            }
        }

        var accessibilityHint: String? {
            switch self {
            case .issue(_, let url), .pullRequest(_, let url): url == nil ? nil : "Opens on GitHub"
            case .prompt: "Opens the prompt reader"
            case .specification: "Opens the specification reader"
            case .noPullRequest: nil
            }
        }

        var mark: ForgeGlyph.Mark? {
            switch self {
            case .issue: .issue
            case .pullRequest, .noPullRequest: .pullRequest
            case .prompt, .specification: nil
            }
        }

        var isIssue: Bool {
            if case .issue = self { true } else { false }
        }

        var isPullRequest: Bool {
            if case .pullRequest = self { true } else { false }
        }

        var readerRequest: TaskDocumentRequest? {
            switch self {
            case .prompt(let digest): .init(digest: digest, document: .prompt)
            case .specification(let digest, let version):
                .init(digest: digest, document: .specification(version: version))
            case .issue, .pullRequest, .noPullRequest: nil
            }
        }
    }

    @MainActor static func documentLinks(
        _ task: Components.Schemas.Task, timeline: Components.Schemas.TaskTimeline?,
        completion: Components.Schemas.WorkUnitCompletionFacts?, items: [Components.Schemas.AttentionItem]
    ) -> [DocumentLink] {
        var links: [DocumentLink] = []
        if let issue = linkedIssue(task) {
            links.append(.issue(number: issue.issue_number, url: DecisionModel.issueURL(for: issue)))
        }
        if case .work_item_artifact(let source)? = task.source?.value1 {
            links.append(.prompt(digest: source.work_item_artifact_digest.value1))
        }
        if let digest = approvedSpecificationDigest(task, in: timeline) {
            let version = items.first { item in
                item._type == .spec_approval && DecisionDetailView.specificationClaim(in: item)?.digest == digest
            }.flatMap(DecisionDetailView.specificationVersion(in:))
            links.append(.specification(digest: digest, version: version))
        }
        let opened = timeline.flatMap(pullRequestOpened)
        if let number = completion?.pr_number ?? opened?.pr_number {
            let references =
                [completion?.pr_reference?.value1, opened?.pr_reference?.value1].compactMap { $0 }
                + items.compactMap { $0.pr_reference?.value1 }
            let reference = references.first { $0.number == number }
            links.append(.pullRequest(number: number, url: reference.flatMap(DecisionModel.pullRequestURL(for:))))
        } else if timeline != nil {
            links.append(.noPullRequest)
        }
        return links
    }

    private static func linkedIssue(_ task: Components.Schemas.Task) -> Components.Schemas.IssueSubjectRef? {
        if let issue = task.issue?.value1 { return issue }
        guard case .issue_subject(let source)? = task.source?.value1 else { return nil }
        return source.issue_subject
    }

    static func approvedSpecificationDigest(
        _ task: Components.Schemas.Task, in timeline: Components.Schemas.TaskTimeline?
    ) -> String? {
        guard let timeline, let run = currentRun(task, in: timeline),
            let section = timeline.sections.first(where: { $0.runs.contains { $0.run_id == run.run_id } })
        else { return nil }
        return section.events.first { $0.kind == .specification_approved }?.approved_spec_digest?.value1
    }

    static func completion(
        _ task: Components.Schemas.Task, runs: [Components.Schemas.RunSnapshot]
    ) -> Components.Schemas.WorkUnitCompletionFacts? {
        task.run_ids.lazy.compactMap { id in
            runs.first { $0.run.id == id }?.run.completion?.value1
        }.first
    }

    struct StatusLine: Equatable {
        let state: String
        let cut: StateChipCut
        let stage: String?
        let remaining: String?
        var decisions: String? = nil

        private var waits: Bool { cut == .attention }

        var lead: String {
            waits ? [state, remaining].compactMap { $0 }.joined(separator: " ") : state
        }

        var facts: [String] {
            [decisions, stage, waits ? nil : remaining].compactMap { $0 }
        }

        var spoken: String {
            [state, decisions, stage, remaining].compactMap { $0 }.joined(separator: ", ")
        }
    }

    static func statusLine(
        _ task: Components.Schemas.Task, position: TaskDisplay.Position?, stage: TaskDisplay.CurrentStage?,
        openItems: [Components.Schemas.AttentionItem],
        completion: Components.Schemas.WorkUnitCompletionFacts?, now: Date, locale: Locale, timeZone: TimeZone
    ) -> StatusLine {
        let phase = TaskDisplay.isActive(task) ? TaskDisplay.currentPhaseAndRound(position) : nil
        if let oldest = openItems.compactMap(\.created_at).min() {
            let age = AttentionDisplay.relativeRowTime(oldest, now: now)
            return StatusLine(
                state: "Waiting on You", cut: .attention, stage: phase, remaining: "for \(age)",
                decisions: openItems.count >= 2 ? "\(openItems.count) decisions" : nil)
        }
        if TaskDisplay.isActive(task) {
            let row = TaskDisplay.workingRow(task, position: position, stage: stage)
            let hold = row.keyword == TaskDisplay.parked ? position?.hold : nil
            return StatusLine(state: row.keyword, cut: .ink, stage: phase, remaining: hold)
        }
        if let completion {
            let merged = FreesideFormat.shortTime(completion.recorded_at, now: now, locale: locale, timeZone: timeZone)
            return StatusLine(
                state: "Merged", cut: .faint, stage: nil, remaining: "PR #\(completion.pr_number) · \(merged)")
        }
        let finished = FreesideFormat.shortTime(task.last_activity_at, now: now, locale: locale, timeZone: timeZone)
        return StatusLine(
            state: TaskDisplay.finishedRow(task, position: position).keyword, cut: .faint, stage: nil,
            remaining: finished)
    }

    struct EarlierConversation {
        let item: Components.Schemas.AttentionItem
        let conversation: Components.Schemas.ConversationSnapshot
    }

    static func earlierConversations(
        _ items: [Components.Schemas.AttentionItem], leadingItemID: String?,
        lookup: (String) -> Components.Schemas.ConversationSnapshot?
    ) -> [EarlierConversation] {
        let leading = items.first { $0.id == leadingItemID }?.conversation_id
        var seen: Set<String> = []
        return
            items
            .sorted { ($0.created_at ?? .distantPast) > ($1.created_at ?? .distantPast) }
            .compactMap { item in
                guard let id = item.conversation_id, seen.insert(id).inserted,
                    item.status != .open, id != leading,
                    let conversation = lookup(id), !conversation.conversation.messages.isEmpty
                else { return nil }
                return EarlierConversation(item: item, conversation: conversation)
            }
    }

    static func earlierConversationSummary(
        _ thread: EarlierConversation, now: Date, locale: Locale, timeZone: TimeZone
    ) -> String {
        let messages = thread.conversation.conversation.messages
        let count = messages.count == 1 ? "1 message" : "\(messages.count.formatted()) messages"
        let last = messages.max { $0.sequence < $1.sequence }
        return
            ([AttentionDisplay.label(thread.item.status), count]
            + [last.map { FreesideFormat.shortTime($0.created_at, now: now, locale: locale, timeZone: timeZone) }]
            .compactMap { $0 }).joined(separator: " · ")
    }

    static func newestStage(_ rows: [TimelineRail.Row]) -> Components.Schemas.StageName? {
        newestStageStart(rows)?.stage
    }

    static func newestStageStart(
        _ rows: [TimelineRail.Row]
    ) -> (stage: Components.Schemas.StageName, recordedAt: Date?)? {
        for row in rows {
            if case .stageStart(let stage?) = row.kind { return (stage, row.recordedAt) }
        }
        return nil
    }

    static func newestReviewRound(_ timeline: Components.Schemas.TaskTimeline) -> Int? {
        for event in timeline.events {
            switch event.kind {
            case .external_review_reentered:
                if let round = event.external_review?.value1.round { return round }
            case .review_requested:
                if let round = event.review?.value1.round { return round }
            default:
                continue
            }
        }
        return nil
    }

    private static func stage(_ role: Components.Schemas.TaskRunRole) -> Components.Schemas.StageName {
        switch role {
        case .specification: .specification
        case .implementation: .implementation
        case .unknown: .unknown
        }
    }

    private static func recordsFailure(_ event: Components.Schemas.TaskEvent) -> Bool {
        if event.kind == .review_failed || event.kind == .stop_failed { return true }
        if event.milestone?.value1.kind == .verification_failed { return true }
        guard let milestone = event.milestone?.value1, milestone.kind == .terminal_recorded else { return false }
        return terminalWord(milestone) == Components.Schemas.ObservedInvocationStatus.failed.rawValue
    }

    private static func terminalWord(_ milestone: Components.Schemas.RunMilestone) -> String? {
        (milestone.terminal?.value1.rawValue ?? milestone.outcome?.value1.rawValue)?
            .replacingOccurrences(of: "_", with: " ")
    }

    private static func rowLabel(
        _ event: Components.Schemas.TaskEvent, run: Components.Schemas.TaskTimelineRun?, pass: Int,
        startsStage: Bool = false
    ) -> String? {
        let attempt = run?.role == nil ? nil : run?.attempt_number
        switch event.milestone?.value1.kind {
        case .verification_started?: return startsStage ? nil : "Verification started"
        case .verification_passed?: return "Verification passed"
        case .verification_failed?: return "Verification failed"
        default: break
        }
        if let milestone = event.milestone?.value1, run?.role?.value1 == .specification {
            if milestone.kind == .run_submitted { return startsStage ? nil : "Specification run started" }
            if milestone.kind == .execution_export_recorded { return "Specification run work finished · Import passed" }
            if milestone.kind == .terminal_recorded, let word = terminalWord(milestone) {
                return "Specification run" + (pass > 1 ? ", pass \(pass)" : "") + " \(word)"
            }
        }
        if let milestone = event.milestone?.value1, let attempt {
            if milestone.kind == .run_submitted { return "Attempt \(attempt)" + (startsStage ? "" : " started") }
            if milestone.kind == .execution_export_recorded {
                return "Attempt \(attempt) work finished · Import passed"
            }
            if milestone.kind == .terminal_recorded, let word = terminalWord(milestone) {
                return "Attempt \(attempt)" + (pass > 1 ? ", pass \(pass)" : "") + " \(word)"
            }
        }
        if let external = event.external_review?.value1, let number = event.pr_number,
            event.kind == .external_review_reentered
        {
            return "External review by @\(external.reviewer_login) on #\(number) · Round \(external.round)"
        }
        if let review = event.review?.value1 {
            switch event.kind {
            case .review_requested: return "Round \(review.round) requested"
            case .review_failed: return "Round \(review.round) failed"
            case .review_completed:
                let outcome = review.outcome?.value1.rawValue.replacingOccurrences(of: "_", with: " ").capitalized
                return "Round \(review.round) completed" + (outcome.map { " · \($0)" } ?? "")
            default: break
            }
        }
        if let number = event.pr_number, event.kind == .pr_opened || event.kind == .pr_merged {
            return "\(label(event.kind)) · #\(number)"
        }
        return label(event)
    }

    static func headerName(
        timeline: Components.Schemas.TaskTimeline?, snapshot: Components.Schemas.TaskSnapshot
    ) -> Components.Schemas.DisplayName {
        timeline?.name ?? snapshot.task.display_names.task
    }

    static func runTitle(_ run: Components.Schemas.TaskTimelineRun) -> String {
        let attempt = run.attempt_number.map { "Attempt \($0)" }
        switch run.role?.value1 {
        case .specification:
            return label(.specification)
        case .implementation:
            return [label(.implementation), attempt].compactMap { $0 }.joined(separator: " · ")
        case .unknown?, nil:
            return attempt ?? "Run \(ShortIdentifier.short(run.run_id))"
        }
    }

    static func runCardAccessibilityLabel(
        _ run: Components.Schemas.TaskTimelineRun, in timeline: Components.Schemas.TaskTimeline
    ) -> String {
        var label = "Open detailed run history for \(runTitle(run))"
        if !isUniqueRunControl(run, in: timeline),
            let campaign = campaignID(forRun: run.run_id, in: timeline)
        {
            label += ", campaign \(ShortIdentifier.short(campaign))"
        }
        return label
    }

    private static func isUniqueRunControl(
        _ run: Components.Schemas.TaskTimelineRun, in timeline: Components.Schemas.TaskTimeline
    ) -> Bool {
        let key = runControlKey(run)
        var matches = 0
        for section in timeline.sections {
            for other in section.runs where runControlKey(other) == key {
                matches += 1
                if matches > 1 { return false }
            }
        }
        return true
    }

    private static func runControlKey(
        _ run: Components.Schemas.TaskTimelineRun
    ) -> String {
        "\(runTitle(run))|\(run.role?.value1.rawValue ?? "")"
    }

    static func campaignCount(_ timeline: Components.Schemas.TaskTimeline) -> Int {
        timeline.sections.count { $0.campaign_id != nil }
    }

    static func sectionTitle(
        _ section: Components.Schemas.TaskTimelineSection, disambiguate: Bool = false
    ) -> String {
        guard let campaign = section.campaign_id else { return "Outside a Campaign" }
        return disambiguate ? "Campaign \(ShortIdentifier.short(campaign))" : "Campaign"
    }

    static func runReference(_ runID: String, in timeline: Components.Schemas.TaskTimeline) -> String {
        for section in timeline.sections {
            guard let run = section.runs.first(where: { $0.run_id == runID }) else { continue }
            switch run.role?.value1 {
            case .specification:
                return "specification run"
            case .implementation:
                return run.attempt_number.map { "implementation attempt \($0)" } ?? "implementation run"
            case .unknown?, nil:
                return run.attempt_number.map { "attempt \($0)" } ?? ShortIdentifier.short(runID)
            }
        }
        return ShortIdentifier.short(runID)
    }

    struct TaskIdentifiers {
        let taskID: String
        let repository: String?
        let policyDigest: String?

        init(taskID: String, repository: String? = nil, policyDigest: String? = nil) {
            self.taskID = taskID
            self.repository = repository
            self.policyDigest = policyDigest
        }

        init(_ task: Components.Schemas.Task, policyDigest: String?) {
            var repository: String?
            if case .issue_subject(let source)? = task.source?.value1 { repository = source.issue_subject.repo }
            self.init(taskID: task.id, repository: repository, policyDigest: policyDigest)
        }
    }

    static func technicalRows(task: TaskIdentifiers) -> [AttentionDisplay.BindingRow] {
        [.init(label: "Task ID", value: task.taskID)]
            + [task.repository.map { .init(label: "Repository", value: $0) }].compactMap { $0 }
            + [task.policyDigest.map { .init(label: "Policy Digest", value: $0) }].compactMap { $0 }
    }

    static func technicalRows(
        section: Components.Schemas.TaskTimelineSection
    ) -> [AttentionDisplay.BindingRow] {
        var rows: [AttentionDisplay.BindingRow] = []
        if let campaign = section.campaign_id {
            rows.append(.init(label: "Campaign ID", value: campaign))
        }
        if let digest = section.events.first(where: { $0.kind == .specification_approved })?
            .approved_spec_digest?.value1
        {
            rows.append(.init(label: "Approved Specification Digest", value: digest))
        }
        return rows
    }

    static func technicalRows(
        run: Components.Schemas.TaskTimelineRun, in timeline: Components.Schemas.TaskTimeline
    ) -> [AttentionDisplay.BindingRow] {
        var rows: [AttentionDisplay.BindingRow] = [.init(label: "Run ID", value: run.run_id)]
        if let parent = run.parent_run_id {
            rows.append(.init(label: "Parent Run ID", value: parent))
        }
        if let successor = run.superseded_by {
            rows.append(.init(label: "Superseded by Run ID", value: successor))
        }
        let verifications = verifications(for: run.run_id, in: timeline)
        for (index, verification) in verifications.enumerated() {
            let number = verifications.count > 1 ? " \(index + 1)" : ""
            rows += [
                .init(label: "Verification Inbox Item ID\(number)", value: verification.item_id),
                .init(label: "Verified Head\(number)", value: verification.head_sha),
                .init(label: "Verified Base\(number)", value: verification.base_sha),
            ]
        }
        return rows
    }

    private static func verifications(
        for runID: String, in timeline: Components.Schemas.TaskTimeline
    ) -> [Components.Schemas.TaskEventVerification] {
        var seen: Set<String> = []
        var verifications: [Components.Schemas.TaskEventVerification] = []
        for event in events(timeline) where event.run_id == runID {
            if let verification = event.verification?.value1, seen.insert(verification.item_id).inserted {
                verifications.append(verification)
            }
        }
        return verifications
    }

    static func campaignID(
        forRun runID: String, in timeline: Components.Schemas.TaskTimeline
    ) -> String? {
        for section in timeline.sections where section.runs.contains(where: { $0.run_id == runID }) {
            return section.campaign_id
        }
        return nil
    }

    static func headerMetaLine(_ task: Components.Schemas.Task) -> String {
        ([TaskDisplay.projectName(task)] + [TaskDisplay.issueReference(task)].compactMap { $0 } + [
            TaskDisplay.lifecycleLabel(task).text, TaskDisplay.sourceLine(task),
        ]).joined(separator: " · ")
    }

    static func sectionStart(_ section: Components.Schemas.TaskTimelineSection) -> Date? {
        let events = section.events + section.runs.flatMap(\.events)
        if let allocated = events.filter({ $0.kind == .campaign_allocated }).map(\.recorded_at).min() {
            return allocated
        }
        return section.runs.flatMap(\.milestones).map(\.recorded_at).min()
    }

    static func sectionSummary(
        _ section: Components.Schemas.TaskTimelineSection, now: Date,
        locale: Locale = .current, timeZone: TimeZone = .current
    ) -> String {
        let count = section.runs.count
        let start = sectionStart(section).map {
            FreesideFormat.shortDate($0, now: now, locale: locale, timeZone: timeZone)
        }
        return (["\(count) \(count == 1 ? "run" : "runs")"] + [start].compactMap { $0 }).joined(separator: " · ")
    }

    static func runDetailsSummary(_ run: Components.Schemas.TaskTimelineRun) -> String? {
        let parts = [
            run.role.map { label($0.value1) }, run.attempt_reason,
            run.hold.map { "hold: \(RunDisplay.label($0.value1.reason))" },
        ]
        let present = parts.compactMap { $0 }
        return present.isEmpty ? nil : present.joined(separator: " · ")
    }

    static func runLinkTitle(_ runID: String, in timeline: Components.Schemas.TaskTimeline) -> String? {
        guard let run = timeline.sections.lazy.flatMap(\.runs).first(where: { $0.run_id == runID }) else {
            return nil
        }
        let reference = runReference(runID, in: timeline)
        guard run.role != nil || run.attempt_number != nil else { return reference }
        return reference.prefix(1).uppercased() + reference.dropFirst()
    }

    static func identifierGroups(
        _ timeline: Components.Schemas.TaskTimeline?, task: TaskIdentifiers,
        decision: [AttentionDisplay.BindingRow] = []
    ) -> [IdentifierGroup] {
        var groups = [
            IdentifierGroup(owner: "Task", rows: technicalRows(task: task)),
            IdentifierGroup(owner: "Decision", rows: decision),
        ]
        guard let timeline else { return groups.filter { !$0.rows.isEmpty } }
        let disambiguate = campaignCount(timeline) > 1
        for section in timeline.sections {
            groups.append(
                .init(owner: sectionTitle(section, disambiguate: disambiguate), rows: technicalRows(section: section)))
            for run in section.runs {
                groups.append(
                    .init(owner: identifierOwner(run, in: timeline), rows: technicalRows(run: run, in: timeline)))
            }
        }
        return groups.filter { !$0.rows.isEmpty }
    }

    static func identifierOwner(
        _ run: Components.Schemas.TaskTimelineRun, in timeline: Components.Schemas.TaskTimeline
    ) -> String {
        let title = run.role == nil ? runTitle(run) : runLinkTitle(run.run_id, in: timeline) ?? runTitle(run)
        guard !isUniqueRunControl(run, in: timeline), let campaign = campaignID(forRun: run.run_id, in: timeline)
        else { return title }
        return "\(title), campaign \(ShortIdentifier.short(campaign))"
    }

    static func identifiersSummary(
        _ timeline: Components.Schemas.TaskTimeline?, task: TaskIdentifiers, hasDecision: Bool = false
    ) -> String {
        let sections = timeline?.sections ?? []
        let campaigns = sections.count { !technicalRows(section: $0).isEmpty }
        let runs = sections.reduce(0) { $0 + $1.runs.count }
        return
            (["task", task.repository == nil ? nil : "repo", task.policyDigest == nil ? nil : "policy"]
            + [hasDecision ? "decision" : nil]
            + [campaigns > 0 ? (campaigns == 1 ? "campaign" : "\(campaigns) campaigns") : nil]
            + [runs > 0 ? "\(runs) \(runs == 1 ? "run" : "runs")" : nil])
            .compactMap { $0 }.joined(separator: " · ")
    }

    private static let copyTitleKeptWords: Set<String> = ["ID", "Inbox"]

    static func copyMenuTitle(for label: String) -> String {
        let words = label.split(separator: " ").map { word in
            copyTitleKeptWords.contains(String(word)) ? String(word) : word.lowercased()
        }
        return (["Copy"] + words).joined(separator: " ")
    }

    static func allIdentifiersText(_ groups: [IdentifierGroup]) -> String {
        groups.map { group in
            ([group.owner] + group.rows.map { "\($0.label): \($0.value)" }).joined(separator: "\n")
        }
        .joined(separator: "\n\n")
    }

    static func hasRunDetails(_ run: Components.Schemas.TaskTimelineRun) -> Bool {
        runDetailsSummary(run) != nil || run.superseded_by != nil || run.parent_run_id != nil
    }

    static func runChip(
        _ run: Components.Schemas.TaskTimelineRun, task: Components.Schemas.Task,
        position: TaskDisplay.Position?, synced: Components.Schemas.Run?
    ) -> (label: String, cut: StateChip.Cut)? {
        if task.current_position?.value1.run_id == run.run_id {
            return (
                position?.status ?? TaskDisplay.rowStatus(task, run: synced),
                TaskDisplay.statusCut(task, position: position)
            )
        }
        if run.role?.value1 == .specification, run.superseded_by != nil { return ("Handed Off", .faint) }
        let ended = run.superseded_by != nil || !TaskDisplay.isActive(task)
        let outcome = synced.flatMap { synced in
            ended && [.pending, .unobserved].contains(synced.outcome) ? nil : RunDisplay.label(synced.outcome)
        }
        let parts = [outcome, run.superseded_by == nil ? nil : "Superseded"].compactMap { $0 }
        return parts.isEmpty ? nil : (parts.joined(separator: " · "), .faint)
    }

    static func runIsFinished(
        _ run: Components.Schemas.TaskTimelineRun, task: Components.Schemas.Task, synced: Components.Schemas.Run?
    ) -> Bool {
        if let clocks = run.clocks?.value1 { return clocks.ended_at != nil }
        if let synced, synced.lifecycle != .unknown { return synced.lifecycle == .finished }
        return run.superseded_by != nil || !TaskDisplay.isActive(task)
    }

    static func timeStripRuns(
        _ timeline: Components.Schemas.TaskTimeline, task: Components.Schemas.Task,
        synced: [Components.Schemas.RunSnapshot]
    ) -> [TaskTimeStrip.Run] {
        timeline.sections.flatMap(\.runs).map { run in
            TaskTimeStrip.Run(
                runID: run.run_id,
                finished: runIsFinished(run, task: task, synced: synced.first { $0.run.id == run.run_id }?.run),
                milestones: run.milestones, holdHistory: run.hold_history ?? [], clocks: run.clocks?.value1)
        }
    }

    static func newestMilestoneTime(_ run: Components.Schemas.TaskTimelineRun) -> Date? {
        run.milestones.first?.recorded_at
    }

    static func label(_ role: Components.Schemas.TaskRunRole) -> String {
        switch role {
        case .specification: "Specification"
        case .implementation: "Implementation"
        case .unknown: "Run"
        }
    }

    static func label(_ kind: Components.Schemas.TaskEventKind) -> String {
        switch kind {
        case .task_created: "Task created"
        case .task_started: "Task started"
        case .task_completed: "Task work completed"
        case .task_abandoned: "Task work abandoned"
        case .task_operator_completed: "Task marked complete"
        case .stop_requested: "Stop requested"
        case .task_stopped: "Task stopped"
        case .stop_failed: "Stop failed"
        case .run_milestone: "Run activity"
        case .review_requested: "Review requested"
        case .review_completed: "Review completed"
        case .review_failed: "Review failed"
        case .verification_recorded: "Verification recorded"
        case .campaign_allocated: "Campaign allocated"
        case .specification_approved: "Specification approved"
        case .pr_opened: "PR opened"
        case .pr_merged: "PR merged"
        case .external_review_reentered: "External review re-entered"
        case .task_line_set: "Agent set"
        case .specifier_triaged: "Specifying tier chosen"
        case .unknown: "Task event"
        }
    }

    static func label(_ event: Components.Schemas.TaskEvent) -> String {
        if let milestone = event.milestone?.value1 {
            let detail = RunHistoryPresentation.detail(milestone)
            return RunDisplay.label(milestone.kind) + (detail.map { " · \($0)" } ?? "")
        }
        if let verification = event.verification?.value1 {
            return verification._class == .ready_clean
                ? "Verification recorded · Clean" : "Verification recorded · Degraded"
        }
        if let line = event.line?.value1 {
            return label(line)
        }
        if let triage = event.triage?.value1 {
            return label(triage)
        }
        return label(event.kind)
    }

    static func label(_ triage: Components.Schemas.TaskEventTriage) -> String {
        if let tier = triage.tier?.value1 {
            switch tier {
            case .standard: return "Specifying tier · Standard"
            case .escalated: return "Specifying tier · Escalated"
            case .unknown: return "Specifying tier · Unrecognized"
            }
        }
        let cause =
            switch triage.outcome {
            case .answered: "answered"
            case .call_failed: "call failed"
            case .invalid_answer: "invalid answer"
            case .budget_spent: "budget spent"
            case .no_triager_line: "no triager line"
            case .unknown: "unrecognized outcome"
            }
        return "Specifying tier escalated · \(cause)"
    }

    static func label(_ role: Components.Schemas.TaskLineRole) -> String {
        switch role {
        case .specifier: "Specifying agent"
        case .implementer: "Implementing agent"
        case .remediator: "Remediating agent"
        case .reviewer: "Reviewing agent"
        case .unknown: "Agent"
        }
    }

    static func label(_ line: Components.Schemas.TaskEventTaskLine) -> String {
        let subject = label(line.role)
        let superseded = TaskDisplay.lineLabel(
            agent: line.superseded_agent, selection: line.superseded_selection?.value1)
        guard let agent = TaskDisplay.lineLabel(agent: line.agent, selection: line.selection?.value1) else {
            return "\(subject) back to lineup" + (superseded.map { " · \($0)" } ?? "")
        }
        let actor =
            switch line.source {
            case .router: " by router"
            case .triage: " by triage"
            default: ""
            }
        if let superseded {
            return "\(subject) changed\(actor) · \(superseded) → \(agent)"
        }
        let fallback =
            line.provenance?.value1.passed_over.flatMap { mark in
                (mark.value1.enrollment ?? mark.value1.agent).map { " instead of \($0)" }
            } ?? ""
        return "\(subject) set\(actor) · \(agent)\(fallback)"
    }
}
