import Foundation
import FreesideAPI
import SwiftUI

private typealias CardScale = DecisionCardComposition.Scale

#if os(iOS)
    import UIKit
#elseif os(macOS)
    import AppKit
#endif

struct TechnicalDetailsRevealRequest: Equatable {
    let itemID: String
    let nonce: UUID

    func retained(for selectedItemID: String?) -> Self? {
        itemID == selectedItemID ? self : nil
    }

    func consuming(_ consumedNonce: UUID) -> Self? {
        nonce == consumedNonce ? nil : self
    }
}

enum DecisionLaunchComposerGate {
    static func canPresent(
        _ action: Components.Schemas.Action,
        requested: [Components.Schemas.Action],
        unavailable: [Components.Schemas.Action],
        actionsEnabled: Bool,
        isSubmittable: Bool
    ) -> Bool {
        requested.contains(action) && !unavailable.contains(action)
            && actionsEnabled && isSubmittable
    }
}

struct DecisionDetailView: View {
    struct PageSeat {
        let scrollProxy: ScrollViewProxy
        var publishIdentifiers: (String, [AttentionDisplay.BindingRow]) -> Void = { _, _ in }
        var revealIdentifiers: () -> Void = {}
    }

    struct RunTimelines {
        var timelines: [String: Components.Schemas.RunTimeline] = [:]
        var runs: [Components.Schemas.RunSnapshot] = []
        var cursors: SyncCursors?
        var cacheGeneration = 0
        var load: @MainActor (String) async -> Void = { _ in }

        func requestKey(
            for item: Components.Schemas.AttentionItem
        ) -> RunTimelineView.TimelineRequestKey? {
            guard
                item._type == .ready_for_final_review
                    || item.agent_claims.contains(where: { $0.label == AgentClaimLabels.agentTranscript }),
                let runID = DecisionModel.runID(of: item.subject),
                let run = runs.first(where: { $0.run.id == runID })
            else { return nil }
            return .init(snapshot: run, cursors: cursors, cacheGeneration: cacheGeneration)
        }

        func outcomes(for item: Components.Schemas.AttentionItem) -> Components.Schemas.RunOutcomes? {
            DecisionModel.runID(of: item.subject).flatMap { timelines[$0]?.outcomes }
        }

        func transcript(
            for item: Components.Schemas.AttentionItem, invocationID: String
        ) -> AttachmentRow.Transcript {
            let runID = DecisionModel.runID(of: item.subject)
            let run = runID.flatMap { id in runs.first { $0.run.id == id } }
            let timeline = runID.flatMap { timelines[$0] }
            return .init(
                title: run.map { RunDisplay.timelineTitle($0.run) }
                    ?? "Invocation \(ShortIdentifier.short(invocationID))",
                outcome: .failed,
                workingTime: timeline.flatMap {
                    RunTimeStrip.invocationDuration(invocationID, milestones: $0.milestones, clocks: $0.clocks?.value1)
                })
        }
    }

    static let scrollSpace = "decision-card-scroll"

    private enum ScrollTarget: Hashable {
        case identifiers
    }

    struct PendingConfirmation: Identifiable {
        let action: Components.Schemas.Action
        let reviewedSnapshot: Components.Schemas.AttentionItemSnapshot

        var id: String { "\(action.rawValue)@\(reviewedSnapshot.item.item_version)" }
    }

    enum ProposalEditor: String, Identifiable {
        case revision
        case effectRevision
        case snooze
        var id: String { rawValue }
    }

    enum MessageEditor: String, Identifiable {
        case discuss
        case requestChanges
        case answerAndRetry
        case answerWithoutRetry
        case returnToAgent
        var id: String { rawValue }
    }

    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass
    @Environment(\.openURL) var openURL
    @Environment(\.taskPageHoldMarker) var pageHoldMarker
    @ScaledMetric(relativeTo: .body) var findingEmphasisSize = FreesideLadder.current.body
    @State var model: DecisionModel
    @State var proposalEditor: ProposalEditor?
    @State var messageEditor: MessageEditor?
    @State private var discussAttachments = TaskAttachmentDraft(for: .message)
    @State var specApprovalReader: SpecApprovalReader?
    @State var pendingConfirmation: PendingConfirmation?
    @State var capabilityRetrySnapshot: Components.Schemas.AttentionItemSnapshot?
    @State var alternateAgentRetrySnapshot: Components.Schemas.AttentionItemSnapshot?
    @State var actionDetailsRevealRequest: TechnicalDetailsRevealRequest?
    @State var sectionPreferences: DecisionSectionPreferences
    @State var recommendationVisible = true
    @State var provenanceExpanded = false
    @State var lostResponseExpanded = false
    @State var alternativeSelections: [String: Components.Schemas.AdjudicationRoute]
    @State var questionChoices: [Int: AgentQuestionPresentation.Choice]
    @State var findingReasons: [String: String]
    @State var expandedFindings: Set<String>
    @State var findingReasonPreferences: FindingReasonPreferences
    @State var expandedSummaryReports: Set<DecisionSummaryIdentity> = []
    @State var expandedDisclosures: Set<DecisionDisclosure>
    let expandsSummaryReports: Bool
    let attachments: AttachmentLoader
    let graphics: DecisionGraphicPresentations
    let loadsAttachments: Bool
    let showsValidationProgress: Bool
    let now: Date
    let itemID: String
    private let externalDetailsRevealRequest: TechnicalDetailsRevealRequest?
    private let onConsumeDetailsRevealRequest: (UUID) -> Void
    let launchComposer: LaunchInputs.Composer?
    let onConsumeLaunchComposer: () -> Void
    private let topMargin: CGFloat?
    private let seat: PageSeat?
    let onSelectItem: (String) -> Void
    let tasks: [Components.Schemas.TaskSnapshot]
    let onSelectTask: (String) -> Void
    let usagePools: [Components.Schemas.UsagePoolSnapshot]
    let runTimelines: RunTimelines
    let servesQuestionOptionAnswers: Bool

    @MainActor
    init(
        store: InboxStore,
        itemID: String,
        detailsExpanded: Bool = false,
        expandedFindings: Set<String> = [],
        alternativeSelections: [String: Components.Schemas.AdjudicationRoute] = [:],
        questionChoices: [Int: AgentQuestionPresentation.Choice] = [:],
        findingReasons: [String: String] = [:],
        expandsSummaryReports: Bool = false,
        expandedDisclosures: Set<DecisionDisclosure> = [],
        detailsRevealRequest: TechnicalDetailsRevealRequest? = nil,
        onConsumeDetailsRevealRequest: @escaping (UUID) -> Void = { _ in },
        launchComposer: LaunchInputs.Composer? = nil,
        onConsumeLaunchComposer: @escaping () -> Void = {},
        graphics: DecisionGraphicPresentations = .init(),
        loadsAttachments: Bool = true,
        showsValidationProgress: Bool = true,
        now: Date = .now,
        sectionPreferences: DecisionSectionPreferences? = nil,
        findingReasonPreferences: FindingReasonPreferences? = nil,
        topMargin: CGFloat? = nil,
        seat: PageSeat? = nil,
        onSelectItem: @escaping (String) -> Void = { _ in },
        tasks: [Components.Schemas.TaskSnapshot] = [],
        onSelectTask: @escaping (String) -> Void = { _ in },
        usagePools: [Components.Schemas.UsagePoolSnapshot] = [],
        runTimelines: RunTimelines = .init(),
        servesQuestionOptionAnswers: Bool = false,
        onConclusion: @escaping @MainActor (DecisionConclusion) -> Void = { _ in },
        model: DecisionModel? = nil
    ) {
        _model = State(
            initialValue: model
                ?? DecisionModel(
                    store: store, itemID: itemID, onConclusion: onConclusion))
        let revealsTechnicalDetails =
            detailsExpanded || detailsRevealRequest?.itemID == itemID
        _sectionPreferences = State(
            initialValue: sectionPreferences
                ?? DecisionSectionPreferences(
                    detailsExpandedOverride: revealsTechnicalDetails ? true : nil))
        _expandedFindings = State(initialValue: expandedFindings)
        _findingReasonPreferences = State(
            initialValue: findingReasonPreferences ?? FindingReasonPreferences(defaults: nil))
        _alternativeSelections = State(initialValue: alternativeSelections)
        _questionChoices = State(initialValue: questionChoices)
        _findingReasons = State(initialValue: findingReasons)
        _expandedDisclosures = State(initialValue: expandedDisclosures)
        attachments = store.attachments
        self.itemID = itemID
        self.expandsSummaryReports = expandsSummaryReports
        self.externalDetailsRevealRequest = detailsRevealRequest
        self.onConsumeDetailsRevealRequest = onConsumeDetailsRevealRequest
        self.launchComposer = launchComposer
        self.onConsumeLaunchComposer = onConsumeLaunchComposer
        self.topMargin = topMargin
        self.seat = seat
        self.onSelectItem = onSelectItem
        self.tasks = tasks
        self.onSelectTask = onSelectTask
        self.usagePools = usagePools
        self.runTimelines = runTimelines
        self.servesQuestionOptionAnswers = servesQuestionOptionAnswers
        self.graphics = graphics
        self.loadsAttachments = loadsAttachments
        self.showsValidationProgress = showsValidationProgress
        self.now = now
    }

    private var outcomesRequestKey: RunTimelineView.TimelineRequestKey? {
        model.snapshot.flatMap { runTimelines.requestKey(for: $0.item) }
    }

    func outcomes(_ item: Components.Schemas.AttentionItem) -> DecisionOutcomesPresentation? {
        DecisionOutcomesPresentation(runTimelines.outcomes(for: item))
    }

    var body: some View {
        platformBody {
            Group {
                if let snapshot = model.snapshot {
                    let drawn = card(
                        snapshot.item,
                        proposalFacts: model.proposalFacts,
                        effectProposalFacts: model.effectProposalFacts,
                        accessibilityLayout: isAccessibilityLayout,
                        compactLayout: horizontalSizeClass == .compact,
                        onPage: seat != nil
                    )
                    if let seat {
                        let identifiers = Self.identifierRows(
                            snapshot.item, proposalFacts: model.proposalFacts,
                            effectProposalFacts: model.effectProposalFacts)
                        takesRecommendationOnReturn(drawn.pageCard(compact: horizontalSizeClass == .compact))
                            .onChange(of: identifiers, initial: true) {
                                seat.publishIdentifiers(itemID, identifiers)
                            }
                            .onChange(of: detailsRevealRequest) {
                                revealIdentifiersIfRequested(using: seat.scrollProxy)
                            }
                            .onAppear {
                                revealIdentifiersIfRequested(using: seat.scrollProxy)
                            }
                    } else {
                        ScrollViewReader { scrollProxy in
                            ScrollView {
                                drawn.detailCard(
                                    compact: horizontalSizeClass == .compact, topMargin: topMargin)
                            }
                            .coordinateSpace(name: Self.scrollSpace)
                            .onChange(of: detailsRevealRequest) {
                                revealIdentifiersIfRequested(using: scrollProxy)
                            }
                            .onAppear {
                                revealIdentifiersIfRequested(using: scrollProxy)
                            }
                        }
                        .navigationTitle(AttentionDisplay.title(snapshot.item))
                    }
                } else if seat == nil {
                    UnavailableStateView(
                        glyph: .inbox, title: "Item unavailable",
                        description: "This attention item is not in the list.",
                        seat: .detailColumn
                    )
                    .navigationTitle("Decision")
                }
            }
            .task(id: model.revalidationID) {
                model.emitCardOpened()
                await model.validate()
                await model.refreshActionSurface()
            }
            .task(id: outcomesRequestKey) {
                guard let outcomesRequestKey else { return }
                await runTimelines.load(outcomesRequestKey.runID)
            }
            .onChange(of: canPresentLaunchComposer, initial: true) {
                presentLaunchComposerIfReady()
            }
            .sheet(item: $proposalEditor) { editor in
                switch editor {
                case .revision:
                    if let facts = model.proposalFacts {
                        TaskProposalRevisionSheet(facts: facts) { revision in
                            await model.submitTaskProposalRevision(revision)
                        }
                    }
                case .effectRevision:
                    if let facts = model.effectProposalFacts {
                        EffectProposalRevisionSheet(facts: facts) { revision in
                            await model.submitEffectProposalRevision(revision)
                        }
                    }
                case .snooze:
                    TaskProposalSnoozeSheet { until in
                        await model.snooze(until: until)
                    }
                }
            }
            .sheet(
                item: $messageEditor, onDismiss: { discussAttachments = TaskAttachmentDraft(for: .message) }
            ) { editor in
                switch editor {
                case .discuss:
                    MessageComposerSheet(
                        eyebrow: AttentionDisplay.label(.discuss),
                        ask: "What do you want to ask the agent?",
                        consequence: "The item stays open while the agent replies.",
                        submitLabel: "Send",
                        thread: model.conversation.map {
                            .init(
                                snapshot: $0, attachments: attachments,
                                loadsAttachments: loadsAttachments, now: now)
                        },
                        attachments: model.acceptsDiscussAttachments ? $discussAttachments : nil
                    ) { message, _ in
                        await model.submitDiscuss(message: message, attachments: discussAttachments.items)
                    }
                case .requestChanges:
                    MessageComposerSheet(
                        eyebrow: AttentionDisplay.label(.request_changes),
                        ask: "What should the specification change?",
                        submitLabel: AttentionDisplay.label(.request_changes),
                        byteLimit: 8192
                    ) { message, _ in
                        await model.submitRequestChanges(message: message)
                    }
                case .answerAndRetry:
                    let answers = chosenQuestionAnswers(model.snapshot?.item)
                    MessageComposerSheet(
                        eyebrow: AttentionDisplay.label(.answer_and_retry),
                        ask: Self.answerAsk(answers),
                        submitLabel: answers.map {
                            AgentQuestionPresentation.confirmLabel(.answer_and_retry, answers: $0)
                        }
                            ?? AttentionDisplay.label(.answer_and_retry),
                        byteLimit: answers == nil ? 8192 : Components.Schemas.QuestionAnswer.maxNoteBytes,
                        routeOptions: AgentQuestionPresentation.answerRoutes(for: model.snapshot?.item),
                        choiceLines: answers.map(AgentQuestionPresentation.choiceLines) ?? [],
                        requiresMessage: answers.map(AgentQuestionPresentation.needsNote) ?? true,
                        initialMessage: previousQuestionNote(model.snapshot?.item) ?? ""
                    ) { message, route in
                        await model.submitAnswer(
                            .answer_and_retry, message: message,
                            answerRoute: route
                                ?? AgentQuestionPresentation.answerRoute(for: model.snapshot?.item),
                            questionAnswers: answers)
                    }
                case .answerWithoutRetry:
                    let answers = chosenQuestionAnswers(model.snapshot?.item)
                    MessageComposerSheet(
                        eyebrow: AttentionDisplay.label(.answer_without_retry),
                        ask: Self.answerAsk(answers),
                        consequence: "The question concludes without restarting work.",
                        submitLabel: answers.map {
                            AgentQuestionPresentation.confirmLabel(.answer_without_retry, answers: $0)
                        }
                            ?? "Record Answer",
                        byteLimit: answers == nil ? 8192 : Components.Schemas.QuestionAnswer.maxNoteBytes,
                        choiceLines: answers.map(AgentQuestionPresentation.choiceLines) ?? [],
                        requiresMessage: answers.map(AgentQuestionPresentation.needsNote) ?? true,
                        initialMessage: previousQuestionNote(model.snapshot?.item) ?? ""
                    ) { message, _ in
                        await model.submitAnswer(.answer_without_retry, message: message, questionAnswers: answers)
                    }
                case .returnToAgent:
                    MessageComposerSheet(
                        eyebrow: AttentionDisplay.label(.return_to_agent),
                        ask: "What should the agent change?",
                        consequence: "The work returns for review after the agent changes it.",
                        submitLabel: AttentionDisplay.label(.return_to_agent), byteLimit: 8192
                    ) { message, _ in
                        await model.submitReturnToAgent(message: message)
                    }
                }
            }
            .confirmationDialog(
                "Choose retry capabilities",
                isPresented: capabilityRetryIsPresented,
                titleVisibility: .visible
            ) {
                if let reviewedSnapshot = capabilityRetrySnapshot {
                    ForEach(
                        reviewedSnapshot.item.execution_failure?.value1.offered_manifests ?? [],
                        id: \.digest
                    ) { manifest in
                        Button("\(manifest.name) · \(manifest.egress_profile.rawValue)") {
                            capabilityRetrySnapshot = nil
                            Task {
                                await model.submitCapabilityRetry(
                                    manifestDigest: manifest.digest,
                                    reviewedSnapshot: reviewedSnapshot)
                            }
                        }
                    }
                }
                Button("Cancel", role: .cancel) { capabilityRetrySnapshot = nil }
            } message: {
                Text("The daemon will verify the selected manifest again before admission.")
            }
            .confirmationDialog(
                "Choose another agent",
                isPresented: alternateAgentRetryIsPresented,
                titleVisibility: .visible
            ) {
                if let reviewedSnapshot = alternateAgentRetrySnapshot {
                    ForEach(
                        AgentChoiceDisplay.offerOptions(
                            reviewedSnapshot.item.alternate_agents ?? [], pools: usagePools, now: Date())
                    ) { option in
                        Button(option.label) {
                            alternateAgentRetrySnapshot = nil
                            Task {
                                await model.submitAlternateAgentRetry(
                                    choice: option.choice, reviewedSnapshot: reviewedSnapshot)
                            }
                        }
                    }
                }
                Button("Cancel", role: .cancel) { alternateAgentRetrySnapshot = nil }
            } message: {
                Text("The daemon checks the agent again before the retry runs.")
            }
            .sheet(item: $specApprovalReader) { reader in
                if let item = model.snapshot?.item {
                    specApprovalReaderSheet(reader, item: item)
                }
            }
            .sheet(item: $pendingConfirmation) { confirmation in
                ConsequenceSheet(
                    action: confirmation.action,
                    item: confirmation.reviewedSnapshot.item,
                    submit: {
                        pendingConfirmation = nil
                        Task {
                            await model.submitConfirmed(
                                confirmation.action,
                                reviewedSnapshot: confirmation.reviewedSnapshot)
                        }
                    },
                    cancel: { pendingConfirmation = nil })
            }
            .onChange(of: model.snapshot?.item.item_version) {
                pendingConfirmation = nil
                capabilityRetrySnapshot = nil
                alternateAgentRetrySnapshot = nil
                recommendationVisible = true
            }
            #if os(macOS)
                .focusedSceneValue(\.decisionCommandActions, focusedDecisionCommandActions)
                .onExitCommand { cancelPendingAction() }
                .onKeyPress(.return) { seat == nil ? takeRecommendationOnReturn() : .ignored }
            #endif
        }
    }

    @ViewBuilder
    private func takesRecommendationOnReturn<Content: View>(_ content: Content) -> some View {
        #if os(macOS)
            content.onKeyPress(.return) { takeRecommendationOnReturn() }
        #else
            content
        #endif
    }

    private var detailsRevealRequest: TechnicalDetailsRevealRequest? {
        actionDetailsRevealRequest ?? externalDetailsRevealRequest
    }

    private func consumeDetailsRevealRequest(_ nonce: UUID) {
        if actionDetailsRevealRequest?.nonce == nonce {
            actionDetailsRevealRequest = nil
            Task { await model.recordTrustFailureInspection() }
        } else {
            onConsumeDetailsRevealRequest(nonce)
        }
    }

    private func revealIdentifiersIfRequested(using scrollProxy: ScrollViewProxy) {
        guard let detailsRevealRequest, detailsRevealRequest.itemID == itemID else { return }
        if let seat {
            seat.revealIdentifiers()
        } else {
            detailsExpanded.wrappedValue = true
            withAnimation {
                scrollProxy.scrollTo(ScrollTarget.identifiers, anchor: .top)
            }
        }
        model.emitDetailsOpenedBeforeActing()
        consumeDetailsRevealRequest(detailsRevealRequest.nonce)
    }

    @ViewBuilder
    private func platformBody<Content: View>(
        @ViewBuilder _ content: @escaping () -> Content
    ) -> some View {
        #if os(iOS)
            if seat == nil {
                content().safeAreaInset(edge: .bottom, spacing: 0) { stickyRecommendation }
            } else {
                content().preference(key: TaskPageFooterKey.self, value: stickyRecommendation)
            }
        #else
            content()
        #endif
    }

    #if os(iOS)
        private var stickyRecommendation: AnyView? {
            guard let item = model.snapshot?.item,
                let recommendation = DecisionRecommendationPresentation.of(item),
                actionRanking(item).recommended == recommendation.action,
                !recommendationVisible
            else { return nil }
            return AnyView(
                actionButton(
                    recommendation.action,
                    item: item,
                    tone: recommendationTone(recommendation.action, item: item),
                    showsIcon: false
                )
                .padding(.horizontal)
                .padding(.vertical, 10)
                .background(.bar))
        }
    #endif

    private var isAccessibilityLayout: Bool {
        dynamicTypeSize >= .accessibility1
    }

    private var capabilityRetryIsPresented: Binding<Bool> {
        Binding(
            get: { capabilityRetrySnapshot != nil },
            set: { presented in
                if !presented { capabilityRetrySnapshot = nil }
            })
    }

    private var alternateAgentRetryIsPresented: Binding<Bool> {
        Binding(
            get: { alternateAgentRetrySnapshot != nil },
            set: { presented in
                if !presented { alternateAgentRetrySnapshot = nil }
            })
    }

    @ViewBuilder
    func card(
        _ item: Components.Schemas.AttentionItem,
        proposalFacts: Components.Schemas.TaskProposalFactsSnapshot?,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot? = nil,
        rendersInteractiveControls: Bool = true,
        accessibilityLayout: Bool,
        compactLayout: Bool,
        onPage: Bool,
        actionRegionFrameChanged: ((CGRect) -> Void)? = nil
    ) -> some View {
        let composition = DecisionCardComposition.forType(item._type)
        let register = unverified(
            item,
            effectProposalFacts: effectProposalFacts,
            rendersInteractiveControls: rendersInteractiveControls)
        let modules = CardModules(
            item: item,
            composition: composition,
            proposalFacts: proposalFacts,
            effectProposalFacts: effectProposalFacts,
            register: register,
            accessibilityLayout: accessibilityLayout,
            onPage: onPage)
        VStack(alignment: .leading, spacing: CardScale.sectionGap) {
            VStack(alignment: .leading, spacing: CardScale.headGap) {
                eyebrow(item, register: register, accessibilityLayout: accessibilityLayout)
                banner(item)
                if let lead = ConclusionDisplay.leadSentence(item) {
                    Text(lead)
                        .font(FreesideFont.ask)
                        .foregroundStyle(Color.ink)
                        .fixedSize(horizontal: false, vertical: true)
                        .proseMeasure()
                } else if DecisionCardComposition.rendersAsk(for: item) {
                    Text(AttentionDisplay.ask(item))
                        .font(FreesideFont.ask)
                        .foregroundStyle(Color.ink)
                        .fixedSize(horizontal: false, vertical: true)
                        .proseMeasure()
                }
            }
            let reasonPlacement =
                composition.drawsReason(for: item)
                ? DecisionCardComposition.reasonPlacement(for: item) : nil
            if reasonPlacement == .underAsk {
                reasonUnderAsk(item, register: register.at(.reason))
            } else if let lead = DecisionCardComposition.reasonLead(for: item) {
                DecisionReasonLine(text: lead)
            }

            outcome(item, rendersInteractiveControls: rendersInteractiveControls, onPage: onPage)

            if let stale = DecisionCardComposition.staleNotice(for: item) {
                Notice(tone: .wax, keyword: "Stale", sentence: stale)
            }

            if let conversation = model.conversation,
                !DecisionCardComposition.placesConversationWithSpecification(for: item._type)
            {
                ConversationView(
                    snapshot: conversation,
                    attachments: attachments,
                    loadsAttachments: loadsAttachments,
                    now: now,
                    rendersInteractiveControls: rendersInteractiveControls
                )
                .background(alignment: .bottom) { pageHoldMarker?("thread") }
            }

            if let replacement = model.revisedSpecification {
                Button {
                    onSelectItem(replacement.item.id)
                } label: {
                    HStack(alignment: .firstTextBaseline) {
                        Label("Revised specification ready", systemImage: "doc.badge.arrow.up")
                        Spacer()
                        Image(systemName: "chevron.right")
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
                .buttonStyle(FreesideActionButtonStyle(tone: .secondary))
            }

            let stackedLayout = accessibilityLayout || compactLayout
            cardColumn(
                modules,
                stackedLayout: stackedLayout,
                actionRegionFrameChanged: actionRegionFrameChanged)
        }
        .coordinateSpace(name: Self.cardCoordinateSpace)
    }

    private struct CardModules {
        let item: Components.Schemas.AttentionItem
        let composition: DecisionCardComposition
        let proposalFacts: Components.Schemas.TaskProposalFactsSnapshot?
        let effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?
        let register: UnverifiedRegister
        let accessibilityLayout: Bool
        let onPage: Bool
    }

    private func cardModules(_ range: Range<Int>, _ modules: CardModules) -> some View {
        ForEach(Array(modules.composition.modules.enumerated())[range], id: \.offset) {
            index, module in
            cardModule(
                module,
                moduleIndex: index,
                item: modules.item,
                composition: modules.composition,
                proposalFacts: modules.proposalFacts,
                effectProposalFacts: modules.effectProposalFacts,
                register: modules.register.at(.module(index)),
                accessibilityLayout: modules.accessibilityLayout)
        }
    }

    @ViewBuilder
    private func cardColumn(
        _ modules: CardModules,
        stackedLayout: Bool,
        actionRegionFrameChanged: ((CGRect) -> Void)?
    ) -> some View {
        let item = modules.item
        let evidenceClaims = modules.composition.evidenceClaims(
            from: DecisionCardComposition.listedClaims(item), prominentClaimIndex: graphics.prominentClaimIndex,
            on: DecisionCardComposition.UnverifiedContext.currentPlatform)
        let identifierRows = Self.identifierRows(
            item, proposalFacts: modules.proposalFacts,
            effectProposalFacts: modules.effectProposalFacts)
        let recordedContext = recordedContext(modules)
        let foot = DecisionCardFoot(
            evidenceClaims: evidenceClaims,
            attachments: item.evidence_snapshot.count,
            recordedContext: recordedContext,
            identifierRows: identifierRows,
            onPage: modules.onPage)
        cardModules(modules.composition.leadModules, modules)
        if foot.aboveActions.contains(.evidence) {
            evidenceFold(modules, claims: evidenceClaims)
        }
        controlGroup(
            modules,
            stackedLayout: stackedLayout,
            actionRegionFrameChanged: actionRegionFrameChanged)
        if !foot.underHairline.isEmpty {
            hairlineFolds(
                modules, foot: foot, recordedContext: recordedContext, identifierRows: identifierRows)
        }
    }

    @ViewBuilder
    private func controlGroup(
        _ modules: CardModules,
        stackedLayout: Bool,
        actionRegionFrameChanged: ((CGRect) -> Void)?
    ) -> some View {
        let item = modules.item
        let composition = modules.composition
        let hasReviewingAction = composition.reviewingActionInsertionIndex != nil
        let reviewingLeads = !DecisionCardComposition.isStale(item)
        if Self.drawsControlGroup(item) {
            VStack(alignment: .leading, spacing: CardScale.controlGap) {
                if let sentence = controlGroupReceipt(item) {
                    receipt(.neutral, "Recorded", sentence)
                }
                if offersLostResponseRetry {
                    lostResponseRetry
                }
                if hasReviewingAction {
                    if reviewingLeads {
                        reviewingAction(item, accessibilityLayout: modules.accessibilityLayout)
                    }
                    cardModules(composition.controlGroupModules, modules)
                }
                #if os(macOS)
                    actionRegion(
                        item,
                        stackedLayout: stackedLayout,
                        accessibilityLayout: modules.accessibilityLayout,
                        includesReviewing: !hasReviewingAction || !reviewingLeads,
                        register: modules.register.at(.actionRegion)
                    )
                    .onGeometryChange(for: CGRect.self) { geometry in
                        geometry.frame(in: .named(Self.cardCoordinateSpace))
                    } action: { frame in
                        actionRegionFrameChanged?(frame)
                    }
                #else
                    actions(
                        item,
                        stackedLayout: stackedLayout,
                        accessibilityLayout: modules.accessibilityLayout,
                        includesReviewing: !hasReviewingAction || !reviewingLeads)
                #endif
            }
            .background(alignment: .bottom) { pageHoldMarker?("controls") }
        } else if hasReviewingAction {
            cardModules(composition.controlGroupModules, modules)
        }
    }

    @ViewBuilder
    private func outcome(
        _ item: Components.Schemas.AttentionItem, rendersInteractiveControls: Bool, onPage: Bool
    ) -> some View {
        TimeFormatEnvironment { locale, timeZone in
            let facts = ConclusionDisplay.facts(
                item, thisDeviceID: model.deviceID, now: now, locale: locale, timeZone: timeZone)
            if !facts.isEmpty {
                factSection("Outcome") {
                    ForEach(facts) { fact in
                        factRow(fact)
                    }
                }
            }
        }
        if item.status != .open, !onPage, let taskID = ConclusionDisplay.timelineTaskID(for: item, in: tasks) {
            let link = FreesideLink(title: "Open task page", face: FreesideFont.noticeAction)
            if rendersInteractiveControls {
                Button {
                    onSelectTask(taskID)
                } label: {
                    link.contentShape(Rectangle())
                }
                .buttonStyle(.plain)
            } else {
                link
            }
        }
    }

    var closedItem: Components.Schemas.AttentionItem? {
        guard let item = model.snapshot?.item, item.status != .open else { return nil }
        return item
    }

    private func hairlineFolds(
        _ modules: CardModules,
        foot: DecisionCardFoot,
        recordedContext: DecisionRecordedContext,
        identifierRows: [AttentionDisplay.BindingRow]
    ) -> some View {
        VStack(alignment: .leading, spacing: CardScale.foldGap) {
            if foot.underHairline.contains(.recordedContext) {
                recordedContextFold(modules, content: recordedContext)
            }
            if foot.underHairline.contains(.identifiers) {
                TechnicalDetailsSection(
                    rows: identifierRows,
                    summary: Self.identifiersSummary(modules.item, rows: identifierRows),
                    rendersInteractiveControls: modules.register.rendersInteractiveControls,
                    isExpanded: detailsExpanded,
                    rowIndent: FootScale.rowIndent
                )
                .id(ScrollTarget.identifiers)
            }
        }
        .padding(.top, CardScale.foldLead)
        .overlay(alignment: .top) {
            Color.rule.frame(height: 1)
        }
    }

    private func evidenceFold(
        _ modules: CardModules, claims: [Components.Schemas.AgentClaim]
    ) -> some View {
        let item = modules.item
        let register = modules.register.withoutInfo
        let attachmentCount = item.evidence_snapshot.count
        return footFold(
            "Evidence",
            summary: Self.evidenceSummary(claims: claims.count, attachments: attachmentCount),
            spokenLabel: Self.evidenceSpokenLabel(claims: claims.count, attachments: attachmentCount),
            isExpanded: evidenceExpanded,
            unverified: claims.isEmpty ? nil : register
        ) {
            claimRows(claims, unverified: register, boxed: true)
            ForEach(item.evidence_snapshot, id: \.id) { artifact in
                AttachmentRow(
                    label: artifact._type.rawValue,
                    digest: artifact.digest,
                    reference: AttachmentReference(artifact.metadata),
                    attachments: attachments,
                    loadsAttachments: loadsAttachments,
                    rendersInteractiveControls: register.rendersInteractiveControls,
                    boxed: true)
            }
        }
        .foregroundStyle(Color.inkDim)
        .textSelection(.enabled)
    }

    private func recordedContext(_ modules: CardModules) -> DecisionRecordedContext {
        let item = modules.item
        let composition = modules.composition
        func places(_ module: DecisionCardModule, in range: Range<Int>) -> Bool {
            composition.modules[range].contains(module)
        }
        let summaries = composition.summaries(from: item.agent_claims)
        let summaryFolds = places(.summary, in: composition.supportingModules)
        return DecisionRecordedContext(
            hasReason: DecisionCardComposition.reason(for: item) != nil,
            hasRunDetails: places(.foldedFacts, in: composition.foldedModules)
                && !DecisionFactPlacement(
                    item, includesCommitPlan: false, now: now, pools: usagePools, locale: .current,
                    timeZone: .current
                ).folded.isEmpty,
            hasReviewYield: places(.yieldChart, in: composition.foldedModules)
                && DecisionYieldPresentation(item) != nil,
            hasOutcomes: places(.outcomes, in: composition.foldedModules) && outcomes(item) != nil,
            readingRows: Self.readingRows(item, unavailable: actionRanking(item).unavailable),
            hasFactBlock: places(.factBlock, in: composition.supportingModules) && drawsFactBlock,
            hasAgentSummary: summaryFolds
                && (item._type == .ready_for_final_review || !summaries.isEmpty),
            hasReport: summaryFolds && !summaries.isEmpty)
    }

    private var drawsFactBlock: Bool {
        graphics.changeSummary != nil || graphics.attemptTimings != nil
            || graphics.comparison?.verifiableFacts.isEmpty == false
    }

    private func recordedContextFold(
        _ modules: CardModules, content: DecisionRecordedContext
    ) -> some View {
        let item = modules.item
        let register = modules.register.withoutInfo
        let holdsAgentWords =
            DecisionCardComposition.reason(for: item)?.isAgentWritten == true
            || content.hasAgentSummary
            || (content.hasFactBlock && graphics.changeSummary != nil)
            || (content.hasOutcomes && outcomes(item)?.findings.isEmpty == false)
        return footFold(
            "Recorded Context",
            summary: content.summary,
            isExpanded: disclosure(.recordedContext),
            spacing: CardScale.moduleGap
        ) {
            if holdsAgentWords {
                foldedUnverifiedSentence(register)
            }
            detailsReason(item, register: register)
            cardModules(modules.composition.foldedModules, modules)
            if !content.readingRows.isEmpty {
                FactGroup(spacing: 6) {
                    ForEach(Array(content.readingRows.enumerated()), id: \.offset) { _, row in
                        factRow(row.label, value: row.value)
                    }
                }
                .font(FreesideFont.callout)
                .foregroundStyle(Color.ink)
                .textSelection(.enabled)
            }
            cardModules(modules.composition.supportingModules, modules)
        }
    }

    static func drawsControlGroup(_ item: Components.Schemas.AttentionItem) -> Bool {
        guard item.status == .open else { return false }
        return !item.requested_decision.isEmpty
            || (!DecisionCardComposition.forType(item._type).drawsLeadClaimsInCard
                && !DecisionCardComposition.actionRegionClaims(item.agent_claims).isEmpty)
    }

    static let cardCoordinateSpace = "decision-card"

    #if os(macOS)
        @ViewBuilder
        private func actionRegion(
            _ item: Components.Schemas.AttentionItem,
            stackedLayout: Bool,
            accessibilityLayout: Bool,
            includesReviewing: Bool,
            register: UnverifiedRegister
        ) -> some View {
            VStack(alignment: .leading, spacing: CardScale.sectionGap) {
                let recommendation = drawnRecommendation(item)
                if let recommendation {
                    recommendationBlock(recommendation, item: item, register: register)
                }
                let actionClaims = DecisionCardComposition.actionRegionClaims(item.agent_claims)
                if !actionClaims.isEmpty,
                    !DecisionCardComposition.forType(item._type).drawsLeadClaimsInCard
                {
                    let claimsRegister =
                        recommendation?.register.isUnverifiedClaim == true
                        ? register.withoutInfo : register
                    cardSection("Agent claims", unverified: claimsRegister) {
                        claimRows(actionClaims, unverified: claimsRegister)
                    }
                }
                actions(
                    item,
                    stackedLayout: stackedLayout,
                    accessibilityLayout: accessibilityLayout,
                    includesReviewing: includesReviewing)
            }
        }
    #endif

    @ViewBuilder
    private func cardModule(
        _ module: DecisionCardModule,
        moduleIndex: Int,
        item: Components.Schemas.AttentionItem,
        composition: DecisionCardComposition,
        proposalFacts: Components.Schemas.TaskProposalFactsSnapshot?,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?,
        register: UnverifiedRegister,
        accessibilityLayout: Bool
    ) -> some View {
        let rendersInteractiveControls = register.rendersInteractiveControls
        switch module {
        case .foldedFacts:
            CardEnvironment { locale, timeZone, hosts in
                let placement = DecisionFactPlacement(
                    item, includesCommitPlan: false, now: now, pools: usagePools, hosts: hosts, locale: locale,
                    timeZone: timeZone)
                if !placement.folded.isEmpty {
                    factSection(DecisionFactPlacement.foldedTitle) {
                        ForEach(placement.folded) { fact in
                            factRow(fact)
                        }
                    }
                }
            }
        case .facts:
            factsSection(
                item,
                includesCommitPlan: !composition.modules.contains(.checklist),
                drawsFold: !composition.modules.contains(.foldedFacts))
            if let proposalFacts {
                factSection("Facts") {
                    proposalRows(proposalFacts)
                }
                if let prior = proposalFacts.supersedes?.value1 {
                    factSection("Revision Context") {
                        proposalRevisionRows(prior)
                    }
                }
            }
            if let effectProposalFacts,
                let binding = AttentionDisplay.effectBinding(effectProposalFacts)
            {
                Text(
                    "\(binding.lead)\(Text(binding.head).font(FreesideFont.monoValue))\(binding.outcome)"
                )
                .font(FreesideFont.statement)
                .foregroundStyle(Color.ink)
                .fixedSize(horizontal: false, vertical: true)
                .proseMeasure()
                .accessibilityElement(children: .ignore)
                .accessibilityAddTraits(.isStaticText)
                .accessibilityLabel(Text(binding.plain))
            }
            if let effectProposalFacts,
                case let effectRows = AttentionDisplay.effectProposalCardRows(effectProposalFacts),
                !effectRows.isEmpty
            {
                factSection("Facts") {
                    ForEach(effectRows) { fact in
                        factRow(fact)
                    }
                }
            }
            if let effectProposalFacts,
                let proposed = AttentionDisplay.proposedIssueText(effectProposalFacts)
            {
                if let title = proposed.title {
                    proposedIssueTextSection("Proposed title", text: title, unverified: register)
                    proposedIssueTextSection(
                        "Proposed body", text: proposed.body, unverified: register.withoutInfo)
                } else {
                    proposedIssueTextSection("Proposed comment", text: proposed.body, unverified: register)
                }
            }
        case .agentQuestion:
            agentQuestionLead(item, register: register)
        case .specRevision:
            specRevisionLead(item)
        case .specification:
            specificationMaterial(
                item,
                rendersInteractiveControls: rendersInteractiveControls)
            specificationConversation(
                item, rendersInteractiveControls: rendersInteractiveControls)
        case .recommendation:
            #if os(iOS)
                if let recommendation = drawnRecommendation(item) {
                    recommendationBlock(recommendation, item: item, register: register)
                }
            #endif
        case .checklist:
            if let presentation = DecisionChecklistPresentation(item) {
                DecisionChecklistModuleView(presentation: presentation)
            }
        case .stageRail:
            if let presentation = graphics.stageRail {
                keywordSection("Stages") {
                    StageRail(
                        title: nil,
                        presentation: presentation.reachedNewestFirst,
                        axis: .vertical,
                        showsSummaryText: false)
                }
            }
        case .comparison:
            if let presentation = graphics.comparison {
                DecisionComparisonModuleView(
                    presentation: presentation,
                    carriesInfo: register.carriesInfo,
                    rendersInteractiveControls: rendersInteractiveControls)
            }
        case .yieldChart:
            if let presentation = DecisionYieldPresentation(item) {
                DecisionYieldChartModuleView(presentation: presentation)
            }
        case .outcomes:
            if let presentation = outcomes(item) {
                DecisionOutcomesModuleView(
                    presentation: presentation,
                    carriesInfo: register.carriesInfo,
                    rendersInteractiveControls: rendersInteractiveControls)
            }
        case .stopCause:
            if let presentation = DecisionStopCausePresentation(item) {
                DecisionStopCauseModuleView(
                    presentation: presentation,
                    carriesInfo: register.carriesInfo,
                    rendersInteractiveControls: rendersInteractiveControls)
            }
        case .findingFacts:
            if let adjudication = item.finding_adjudication?.value1 {
                findingCards(adjudication, register: register)
            }
            if let findings = item.review_dispute?.value1.findings, !findings.isEmpty {
                disputedFindingCards(findings, register: register)
            }
        case .factBlock:
            factBlocks(item, register: register)
        case .summary:
            agentSummary(item, register: register)
        case .reviewGuide:
            if let guide = item.review_guide?.value1 {
                DecisionReviewGuideView(
                    guide: guide,
                    trims: item.review_guide_notice?.value1.trims ?? [],
                    producerInvocationID: DecisionCardComposition.reviewGuideClaim(item)
                        .map(Self.producerInvocationID),
                    carriesInfo: register.carriesInfo,
                    rendersInteractiveControls: rendersInteractiveControls,
                    openAtStop: DecisionCardComposition.opensReviewStops(
                        item, ranking: actionRanking(item))
                        ? { path, line in Task { await model.openPullRequest(at: path, line: line) } }
                        : nil,
                    actionsEnabled: model.actionsEnabled && model.isSubmittable(.open_pr))
            } else if let omission = item.review_guide_notice?.value1.omission?.value1 {
                DecisionReviewGuideOmissionView(omission: omission)
            }
        case .claims:
            if composition.claimsAreProminent(at: moduleIndex) {
                claims(
                    composition.claimsInCard(
                        from: DecisionCardComposition.listedClaims(item),
                        at: moduleIndex,
                        prominentClaimIndex: graphics.prominentClaimIndex,
                        on: DecisionCardComposition.UnverifiedContext.currentPlatform),
                    title: DecisionCardComposition.leadClaimsKeyword(for: item._type),
                    unverified: register)
            }
        case .evidence, .details:
            EmptyView()
        }
    }

}

struct DecisionReasonLine: View {
    let text: String

    var body: some View {
        Text(DecisionCardComposition.reasonLine(text))
            .font(FreesideFont.statement)
            .foregroundStyle(Color.ink)
            .fixedSize(horizontal: false, vertical: true)
            .proseMeasure()
            .frame(maxWidth: .infinity, alignment: .leading)
    }
}

struct PullRequestLinkCopyButton: View {
    let link: String
    var expands = false

    @State private var copied = false
    @State private var copyGeneration = 0

    var body: some View {
        Button {
            Clipboard.copy(link)
            AccessibilityNotification.Announcement("Pull request link copied").post()
            copied = true
            copyGeneration += 1
        } label: {
            ZStack {
                Image(systemName: "doc.on.doc").hidden()
                Image(systemName: copied ? "checkmark" : "doc.on.doc")
            }
        }
        .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: expands))
        .accessibilityLabel("Copy pull request link")
        .help("Copy pull request link")
        .task(id: copyGeneration) {
            guard copyGeneration > 0 else { return }
            try? await Task.sleep(for: .seconds(2))
            guard !Task.isCancelled else { return }
            copied = false
        }
    }
}

struct TimeFormatEnvironment<Content: View>: View {
    @Environment(\.locale) private var locale
    @Environment(\.timeZone) private var timeZone
    @ViewBuilder let content: (Locale, TimeZone) -> Content

    var body: some View {
        content(locale, timeZone)
    }
}

struct CardEnvironment<Content: View>: View {
    @Environment(\.executionHostNames) private var hosts
    @ViewBuilder let content: (Locale, TimeZone, ExecutionHostNames) -> Content

    var body: some View {
        TimeFormatEnvironment { locale, timeZone in
            content(locale, timeZone, hosts)
        }
    }
}
