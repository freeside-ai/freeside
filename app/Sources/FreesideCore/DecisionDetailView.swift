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

    private struct PendingConfirmation: Identifiable {
        let action: Components.Schemas.Action
        let reviewedSnapshot: Components.Schemas.AttentionItemSnapshot

        var id: String { "\(action.rawValue)@\(reviewedSnapshot.item.item_version)" }
    }

    private enum ProposalEditor: String, Identifiable {
        case revision
        case effectRevision
        case snooze
        var id: String { rawValue }
    }

    private enum MessageEditor: String, Identifiable {
        case discuss
        case requestChanges
        case answerAndRetry
        case answerWithoutRetry
        case returnToAgent
        var id: String { rawValue }
    }

    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass
    @Environment(\.openURL) private var openURL
    @Environment(\.taskPageHoldMarker) private var pageHoldMarker
    @ScaledMetric(relativeTo: .body) private var findingEmphasisSize = FreesideLadder.current.body
    @State private var model: DecisionModel
    @State private var proposalEditor: ProposalEditor?
    @State private var messageEditor: MessageEditor?
    @State private var discussAttachments = TaskAttachmentDraft(for: .message)
    @State private var specApprovalReader: SpecApprovalReader?
    @State private var pendingConfirmation: PendingConfirmation?
    @State private var capabilityRetrySnapshot: Components.Schemas.AttentionItemSnapshot?
    @State private var alternateAgentRetrySnapshot: Components.Schemas.AttentionItemSnapshot?
    @State private var actionDetailsRevealRequest: TechnicalDetailsRevealRequest?
    @State private var sectionPreferences: DecisionSectionPreferences
    @State private var recommendationVisible = true
    @State private var provenanceExpanded = false
    @State private var lostResponseExpanded = false
    @State private var alternativeSelections: [String: Components.Schemas.AdjudicationRoute]
    @State private var questionChoices: [Int: AgentQuestionPresentation.Choice]
    @State private var findingReasons: [String: String]
    @State private var expandedFindings: Set<String>
    @State private var findingReasonPreferences: FindingReasonPreferences
    @State private var expandedSummaryReports: Set<DecisionSummaryIdentity> = []
    @State private var expandedDisclosures: Set<DecisionDisclosure>
    private let expandsSummaryReports: Bool
    private let attachments: AttachmentLoader
    private let graphics: DecisionGraphicPresentations
    private let loadsAttachments: Bool
    private let showsValidationProgress: Bool
    private let now: Date
    private let itemID: String
    private let externalDetailsRevealRequest: TechnicalDetailsRevealRequest?
    private let onConsumeDetailsRevealRequest: (UUID) -> Void
    private let launchComposer: LaunchInputs.Composer?
    private let onConsumeLaunchComposer: () -> Void
    private let topMargin: CGFloat?
    private let seat: PageSeat?
    private let onSelectItem: (String) -> Void
    private let tasks: [Components.Schemas.TaskSnapshot]
    private let onSelectTask: (String) -> Void
    private let usagePools: [Components.Schemas.UsagePoolSnapshot]
    private let runTimelines: RunTimelines
    private let servesQuestionOptionAnswers: Bool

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

    private func outcomes(_ item: Components.Schemas.AttentionItem) -> DecisionOutcomesPresentation? {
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
    private func card(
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

    private var closedItem: Components.Schemas.AttentionItem? {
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

    private func proposedIssueTextSection(
        _ title: String,
        text: String,
        unverified: UnverifiedRegister
    ) -> some View {
        cardSection(title: sectionTitle(title, unverified: unverified), dashed: true) {
            Text(AttentionDisplay.screenedIssueTextExplanation)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
            Text(verbatim: text)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    @ViewBuilder
    private func agentSummary(
        _ item: Components.Schemas.AttentionItem, register: UnverifiedRegister
    ) -> some View {
        let claims = DecisionCardComposition.forType(item._type).summaries(from: item.agent_claims)
        let isFinalReview = item._type == .ready_for_final_review
        if isFinalReview || !claims.isEmpty {
            VStack(alignment: .leading, spacing: CardScale.controlGap) {
                sectionTitle("Agent summary", unverified: register)
                if claims.isEmpty {
                    Text("Inline summary unavailable. Any retained report is listed with the claim attachments.")
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.ink)
                        .fixedSize(horizontal: false, vertical: true)
                }
                ForEach(Array(claims.enumerated()), id: \.offset) { _, claim in
                    if let text = claim.text {
                        let presentation = DecisionSummaryPresentation(text)
                        if presentation.isExcerpt {
                            Text("Report excerpt (incomplete)")
                                .font(FreesideFont.cardBody)
                                .foregroundStyle(Color.ink)
                        }
                        QuoteBlock {
                            VStack(alignment: .leading, spacing: CardScale.moduleGap) {
                                DecisionSummaryText(blocks: presentation.leadBlocks)
                                if presentation.isExcerpt {
                                    Text("…")
                                        .font(FreesideFont.summary())
                                        .accessibilityElement(children: .ignore)
                                        .accessibilityAddTraits(.isStaticText)
                                        .accessibilityLabel("Excerpt ends here")
                                }
                                ForEach(presentation.concerns ?? [], id: \.label) { part in
                                    KeywordLabel(text: part.label)
                                    DecisionSummaryText(blocks: part.blocks)
                                }
                            }
                            .proseMeasure()
                        }
                        if presentation.concernsUnknown {
                            Text(
                                "Concerns have not been extracted; read the full report. Concerns may be outside this excerpt."
                            )
                            .font(FreesideFont.cardBody)
                            .foregroundStyle(Color.inkDim)
                            .fixedSize(horizontal: false, vertical: true)
                            .proseMeasure()
                        }
                        SentenceDisclosure(
                            label: QuoteFold.report.label,
                            summary: Self.fullReportSummary(claim, presentation: presentation),
                            isExpanded: summaryReportExpanded(
                                DecisionSummaryIdentity(itemID: item.id, claim: claim))
                        ) {
                            fullSummaryReport(
                                claim, rendersInteractiveControls: register.rendersInteractiveControls
                            )
                            .frame(maxWidth: .infinity, alignment: .leading)
                        }
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func summaryReportExpanded(_ identity: DecisionSummaryIdentity) -> Binding<Bool> {
        Binding(
            get: { expandedSummaryReports.contains(identity) || expandsSummaryReports },
            set: {
                if $0 {
                    expandedSummaryReports.insert(identity)
                } else {
                    expandedSummaryReports.remove(identity)
                }
            })
    }

    static func fullReportSummary(
        _ claim: Components.Schemas.AgentClaim, presentation: DecisionSummaryPresentation
    ) -> String {
        let concerns = presentation.concernCount.map { $0 == 1 ? "1 concern" : "\($0) concerns" }
        return [producerInvocationID(claim), concerns].compactMap { $0 }.joined(separator: " · ")
    }

    private func fullSummaryReport(
        _ claim: Components.Schemas.AgentClaim, rendersInteractiveControls: Bool
    ) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text("Source: agent invocation `\(Self.producerInvocationID(claim))`")
                .font(FreesideFont.cardBody).textSelection(.enabled)
            AttachmentRow(
                label: "Original report", digest: claim.digest, reference: AttachmentReference(claim.metadata),
                attachments: attachments,
                loadsAttachments: false, text: claim.text, drawsTextAsSummary: true,
                rendersInteractiveControls: rendersInteractiveControls)
        }
    }

    private func claimText(
        _ content: String, mediaType: Components.Schemas.ClaimText.media_typePayload
    ) -> some View {
        let attributed =
            mediaType == .text_sol_markdown
            ? try? AttributedString(
                markdown: content, options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace)) : nil
        return Text(attributed ?? AttributedString(content))
            .font(FreesideFont.callout)
            .textSelection(.enabled)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
    }

    private static func producerInvocationID(_ claim: Components.Schemas.AgentClaim) -> String {
        switch claim.provenance {
        case .head_bound(let provenance):
            provenance.producer_invocation_id
        case .head_independent(let provenance):
            provenance.producer_invocation_id
        }
    }

    @ViewBuilder
    private func reasonUnderAsk(
        _ item: Components.Schemas.AttentionItem, register: UnverifiedRegister
    ) -> some View {
        if let reason = DecisionCardComposition.reason(for: item) {
            if reason.isAgentWritten {
                QuoteBlock(
                    producer: reason.label, carriesInfo: register.carriesInfo,
                    rendersInteractiveControls: register.rendersInteractiveControls
                ) { DecisionReasonLine(text: reason.text) }
            } else {
                DecisionReasonLine(text: reason.text)
            }
        }
    }

    @ViewBuilder
    private func detailsReason(
        _ item: Components.Schemas.AttentionItem, register: UnverifiedRegister
    ) -> some View {
        if let reason = DecisionCardComposition.reason(for: item) {
            VStack(alignment: .leading, spacing: 4) {
                if !reason.isAgentWritten {
                    KeywordLabel(text: reason.label)
                }
                reasonText(
                    reason, color: .inkDim, register: register,
                    isSummary: DecisionCardComposition.reasonIsAgentSummary(item._type))
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    @ViewBuilder
    private func reasonText(
        _ reason: DecisionCardComposition.Reason, color: Color, register: UnverifiedRegister,
        isSummary: Bool = false
    ) -> some View {
        let text = Group {
            if isSummary {
                DecisionSummaryText(
                    blocks: DecisionSummaryPresentation.blocks(
                        .init(media_type: .text_sol_markdown, content: reason.text)),
                    color: color)
            } else {
                Text(reason.text)
                    .font(FreesideFont.callout)
                    .foregroundStyle(color)
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
        .proseMeasure()
        if reason.isAgentWritten {
            QuoteBlock(
                producer: reason.label, carriesInfo: register.carriesInfo,
                rendersInteractiveControls: register.rendersInteractiveControls
            ) { text }
        } else {
            text
        }
    }

    private func disclosure(_ disclosure: DecisionDisclosure) -> Binding<Bool> {
        Binding(
            get: { expandedDisclosures.contains(disclosure) },
            set: { expanded in
                if expanded {
                    expandedDisclosures.insert(disclosure)
                } else {
                    expandedDisclosures.remove(disclosure)
                }
            })
    }

    @ViewBuilder
    private func factsSection(
        _ item: Components.Schemas.AttentionItem,
        includesCommitPlan: Bool,
        drawsFold: Bool
    ) -> some View {
        CardEnvironment { locale, timeZone, hosts in
            let placement = DecisionFactPlacement(
                item, includesCommitPlan: includesCommitPlan, now: now, pools: usagePools, hosts: hosts,
                locale: locale, timeZone: timeZone)
            let change = item.diff_stats?.value1
            let rows = placement.visible.filter {
                change == nil || $0.label != AttentionDisplay.diffFactLabel
            }
            if let change, placement.visible.count != rows.count {
                DecisionChangeRow(diff: change)
            }
            if !rows.isEmpty {
                factSection(DecisionCardComposition.factsKeyword(for: item._type)) {
                    ForEach(rows) { fact in
                        factRow(fact)
                    }
                }
            }
            ForEach(placement.folds) { fold in
                placedFold(fold)
            }
            if drawsFold {
                foldedFacts(placement)
            }
        }
    }

    private func placedFold(_ fold: DecisionFactPlacement.Fold) -> some View {
        SentenceDisclosure(
            label: fold.title, summary: fold.summary, isExpanded: disclosure(fold.disclosure)
        ) {
            Group {
                switch fold.content {
                case .facts(let rows):
                    FactGroup(spacing: 8) {
                        ForEach(rows) { fact in
                            factRow(fact)
                        }
                    }
                case .offers(let offers):
                    offerBlocks(offers)
                }
            }
            .font(FreesideFont.callout)
            .foregroundStyle(Color.ink)
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.top, 8)
        }
    }

    @ViewBuilder
    private func foldedFacts(_ placement: DecisionFactPlacement) -> some View {
        if !placement.folded.isEmpty {
            SentenceDisclosure(
                label: DecisionFactPlacement.foldedTitle,
                isExpanded: disclosure(.runDetails)
            ) {
                FactGroup(spacing: 8) {
                    ForEach(placement.folded) { fact in
                        factRow(fact)
                    }
                }
                .font(FreesideFont.callout)
                .foregroundStyle(Color.ink)
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.top, 8)
            }
        }
    }

    @ViewBuilder
    private func factBlocks(
        _ item: Components.Schemas.AttentionItem,
        register: UnverifiedRegister
    ) -> some View {
        if let changeSummary = graphics.changeSummary {
            cardSection("Change summary", unverified: register) {
                Text(changeSummary.text)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(Text(changeSummary.summary))
        }

        if let comparison = graphics.comparison, !comparison.verifiableFacts.isEmpty {
            factSection("Daemon Facts") {
                ForEach(comparison.verifiableFacts) { fact in
                    FactRow(label: fact.label, value: fact.value)
                }
            }
        }

        if let attemptTimings = graphics.attemptTimings {
            factSection(attemptTimings.title) {
                ForEach(attemptTimings.facts) { fact in
                    FactRow(label: fact.label, value: fact.value)
                }
            }
        }
    }

    @ViewBuilder
    private func agentQuestionLead(
        _ item: Components.Schemas.AttentionItem,
        register: UnverifiedRegister
    ) -> some View {
        if let presentation = AgentQuestionPresentation(item) {
            if let scope = presentation.scopeConflict {
                SystemCallout {
                    KeywordLabel(text: "Required work outside scope")
                    Text(scope.paths.joined(separator: ", "))
                        .font(FreesideFont.statement)
                    Group {
                        Text("Allowed paths: \(scope.declared_paths.joined(separator: ", "))")
                        Text("Candidate: \(AttentionDisplay.shortRevision(scope.head_sha))")
                        Text(
                            "Answer to keep scope and record the unmet work. To widen scope, stop and start a new run with a newly approved path policy."
                        )
                    }
                    .font(FreesideFont.cardBody)
                }
                .foregroundStyle(Color.ink)
                .fixedSize(horizontal: false, vertical: true)
            }
            let eyebrowLabelsLead = DecisionCardComposition.eyebrow(for: item).carriesInfo
            let leadFollowsEyebrow =
                eyebrowLabelsLead && presentation.scopeConflict == nil && model.conversation == nil
                && !drawsRecommendationModule(item)
            ForEach(Array(presentation.decisions.enumerated()), id: \.offset) { index, decision in
                VStack(alignment: .leading, spacing: CardScale.sectionGap) {
                    VStack(alignment: .leading, spacing: CardScale.headGap) {
                        if index > 0 || !eyebrowLabelsLead {
                            questionKeywordLine(
                                item, presentation: presentation, index: index,
                                unverified: index == 0 ? register : register.withoutInfo)
                        }
                        VStack(alignment: .leading, spacing: CardScale.contextGap) {
                            Text(decision.question)
                                .font(FreesideFont.ask)
                                .foregroundStyle(Color.ink)
                                .fixedSize(horizontal: false, vertical: true)
                            DecisionReasonLine(text: decision.whyBlocking)
                            if let previous = decision.previousAnswer {
                                Text(Self.previousAnswerLine(previous))
                                    .font(FreesideFont.cardBody)
                                    .foregroundStyle(Color.inkDim)
                                    .lineLimit(3)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                        }
                        .proseMeasure()
                    }
                    if offersQuestionOptionChoice(item) {
                        questionChoiceList(decision, index: index)
                    } else if !decision.options.isEmpty {
                        VStack(alignment: .leading, spacing: CardScale.moduleGap) {
                            ForEach(decision.options, id: \.number) { option in
                                agentQuestionOption(option, number: option.number)
                            }
                        }
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.top, index == 0 && leadFollowsEyebrow ? CardScale.headGap - CardScale.sectionGap : 0)
            }
        }
    }

    @ViewBuilder
    private func questionKeywordLine(
        _ item: Components.Schemas.AttentionItem,
        presentation: AgentQuestionPresentation,
        index: Int,
        unverified: UnverifiedRegister
    ) -> some View {
        let title = presentation.questionKeyword(at: index) ?? "Agent question"
        if index > 0, offersQuestionOptionChoice(item), presentation.decisions.count > 1 {
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: 12) {
                    sectionTitle(title, unverified: unverified)
                    Spacer(minLength: 0)
                    questionState(presentation, index: index)
                }
                VStack(alignment: .leading, spacing: 4) {
                    sectionTitle(title, unverified: unverified)
                    questionState(presentation, index: index)
                }
            }
            .accessibilityElement(children: .combine)
            .accessibilityAddTraits(.isHeader)
        } else {
            sectionTitle(title, unverified: unverified)
        }
    }

    private func questionIsAnswered(_ presentation: AgentQuestionPresentation, index: Int) -> Bool {
        presentation.isAnswered(index, presentation.choices(picked: questionChoices))
    }

    private func questionState(_ presentation: AgentQuestionPresentation, index: Int) -> some View {
        let answered = questionIsAnswered(presentation, index: index)
        return KeywordLabel(
            text: answered ? AgentQuestionPresentation.answeredLabel : AgentQuestionPresentation.unansweredLabel,
            color: answered ? .inkDim : .accentText, isStrong: !answered)
    }

    private func questionPickProgress(
        _ item: Components.Schemas.AttentionItem
    ) -> AgentQuestionPresentation.PickProgress? {
        guard offersQuestionOptionChoice(item), let presentation = AgentQuestionPresentation(item) else {
            return nil
        }
        return presentation.pickProgress(presentation.choices(picked: questionChoices))
    }

    private func questionPickProgressLine(_ progress: AgentQuestionPresentation.PickProgress) -> some View {
        let count = Text(progress.count)
            .font(FreesideFont.monoValue)
            .foregroundStyle(Color.ink)
        let prompt = Text(progress.prompt)
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.inkDim)
        return ViewThatFits(in: .horizontal) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                count
                prompt
            }
            VStack(alignment: .leading, spacing: 2) {
                count
                prompt.fixedSize(horizontal: false, vertical: true)
            }
        }
        .accessibilityElement(children: .combine)
    }

    private func agentQuestionOption(
        _ option: AgentQuestionPresentation.Option,
        number: Int
    ) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            if option.recommended {
                ViewThatFits(in: .horizontal) {
                    HStack(alignment: .firstTextBaseline, spacing: 12) {
                        KeywordLabel(text: "Option \(number)")
                        Spacer(minLength: 0)
                        CompactMark(text: Self.recommendedOptionMark)
                    }
                    VStack(alignment: .leading, spacing: 4) {
                        KeywordLabel(text: "Option \(number)")
                        CompactMark(text: Self.recommendedOptionMark)
                    }
                }
            } else {
                KeywordLabel(text: "Option \(number)")
            }
            Text(option.label)
                .font(FreesideFont.optionLabel)
                .foregroundStyle(Color.ink)
                .fixedSize(horizontal: false, vertical: true)
            Text(option.tradeoffs)
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.ink)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 10)
        .frame(maxWidth: .infinity, alignment: .leading)
        .quoteSurface()
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(Self.agentQuestionOptionAccessibilityLabel(option, number: number))
    }

    static let recommendedOptionMark = "Agent recommends"

    private func offersQuestionOptionChoice(_ item: Components.Schemas.AttentionItem) -> Bool {
        Self.offersQuestionOptionChoice(item, served: servesQuestionOptionAnswers, isOpen: closedItem == nil)
    }

    nonisolated static func offersQuestionOptionChoice(
        _ item: Components.Schemas.AttentionItem, served: Bool, isOpen: Bool
    ) -> Bool {
        served && isOpen
            && item.requested_decision.contains { $0 == .answer_and_retry || $0 == .answer_without_retry }
            && AgentQuestionPresentation(item).map { !$0.decisions.isEmpty && $0.scopeConflict == nil } == true
    }

    private func questionChoiceList(
        _ decision: AgentQuestionPresentation.Decision, index: Int
    ) -> some View {
        let options: [ChoiceList<AgentQuestionPresentation.Choice?>.Option] =
            decision.options.map {
                .init(
                    value: .option($0.label), label: $0.label, consequence: $0.tradeoffs,
                    mark: $0.recommended ? Self.recommendedOptionMark : nil, register: .quote)
            } + [
                .init(
                    value: .other, label: AgentQuestionPresentation.otherAnswerLabel,
                    consequence: "Write your own answer in the note.", register: .item)
            ]
        return ChoiceList(
            accessibilityLabel: "Answer to \(decision.question)",
            options: options,
            selection: Binding(
                get: { questionChoices[index] ?? decision.previousChoice },
                set: { questionChoices[index] = $0 })
        )
        .disabled(!model.actionsEnabled)
    }

    private func chosenQuestionAnswers(
        _ item: Components.Schemas.AttentionItem?
    ) -> [Components.Schemas.QuestionAnswer]? {
        guard let item, offersQuestionOptionChoice(item),
            let presentation = AgentQuestionPresentation(item)
        else { return nil }
        return presentation.answers(presentation.choices(picked: questionChoices))
    }

    private func previousQuestionNote(_ item: Components.Schemas.AttentionItem?) -> String? {
        guard let item, offersQuestionOptionChoice(item),
            let presentation = AgentQuestionPresentation(item)
        else { return nil }
        return presentation.previousNote(presentation.choices(picked: questionChoices))
    }

    nonisolated static func previousAnswerLine(_ previous: AgentQuestionPresentation.PreviousAnswer) -> String {
        "You answered this before: \(previous.text)"
    }

    static func answerAsk(_ answers: [Components.Schemas.QuestionAnswer]?) -> String {
        guard let answers else { return "What is your answer?" }
        return AgentQuestionPresentation.needsNote(answers)
            ? "What is your other answer?" : "Anything to add for the agent?"
    }

    static func agentQuestionOptionAccessibilityLabel(
        _ option: AgentQuestionPresentation.Option, number: Int
    ) -> String {
        let recommendation = option.recommended ? ["\(recommendedOptionMark) (unverified)"] : []
        return (["Option \(number)", option.label] + recommendation + [option.tradeoffs])
            .joined(separator: ", ")
    }

    @ViewBuilder
    private func specRevisionLead(_ item: Components.Schemas.AttentionItem) -> some View {
        if let revision = item.spec_revision?.value1,
            let priorVersion = Self.priorSpecificationVersion(in: item)
        {
            DecisionChangeRow(specification: revision.diff, sinceVersion: priorVersion)
        }
    }

    static func priorExchanges(
        in item: Components.Schemas.AttentionItem
    ) -> [ConversationView.PriorExchange] {
        guard let revision = item.spec_revision?.value1 else { return [] }
        return revision.prior_comments.map { comment in
            .init(
                id: comment.comment_id,
                iteration: comment.iteration,
                comment: comment.body,
                response: revision.claimed_addressals.first {
                    $0.comment_id == comment.comment_id
                }?.response)
        }
    }

    @ViewBuilder
    private func specificationConversation(
        _ item: Components.Schemas.AttentionItem,
        rendersInteractiveControls: Bool
    ) -> some View {
        let priorExchanges = Self.priorExchanges(in: item)
        if DecisionCardComposition.placesConversationWithSpecification(for: item._type),
            model.conversation != nil || !priorExchanges.isEmpty
        {
            let offersReply =
                item.status == .open
                && item.requested_decision.contains(.discuss)
                && !actionRanking(item).unavailable.contains(.discuss)
            ConversationView(
                snapshot: model.conversation,
                priorExchanges: priorExchanges,
                reply: offersReply
                    ? .init(isEnabled: model.actionsEnabled && model.isSubmittable(.discuss)) {
                        trigger(.discuss, item: item)
                    } : nil,
                attachments: attachments,
                loadsAttachments: loadsAttachments,
                now: now,
                rendersInteractiveControls: rendersInteractiveControls
            )
            .background(alignment: .bottom) { pageHoldMarker?("thread") }
        }
    }

    @ViewBuilder
    private func specificationMaterial(
        _ item: Components.Schemas.AttentionItem,
        rendersInteractiveControls: Bool
    ) -> some View {
        if let specification = Self.specificationClaim(in: item) {
            let title =
                Self.specificationVersion(in: item).map { "Version \($0)" }
                ?? "Specification"
            let priorVersion = Self.priorSpecificationVersion(in: item)
            keywordSection("Specification") {
                VStack(alignment: .leading, spacing: 11) {
                    if specification.text != nil {
                        ViewThatFits(in: .horizontal) {
                            HStack(alignment: .center, spacing: 12) {
                                specificationItemTitle(title)
                                Spacer(minLength: 8)
                                specificationLinks(
                                    priorVersion: priorVersion,
                                    rendersInteractiveControls: rendersInteractiveControls)
                            }
                            VStack(alignment: .leading, spacing: 11) {
                                specificationItemTitle(title)
                                specificationLinks(
                                    priorVersion: priorVersion,
                                    rendersInteractiveControls: rendersInteractiveControls)
                            }
                        }
                    } else {
                        AttachmentRow(
                            label: title,
                            digest: specification.digest,
                            reference: AttachmentReference(specification.metadata),
                            attachments: attachments,
                            loadsAttachments: loadsAttachments,
                            rendersInteractiveControls: rendersInteractiveControls)
                        if let priorVersion {
                            readerLink(
                                "Open Diff", reader: .diff,
                                accessibilityLabel: "Open diff from version \(priorVersion)",
                                rendersInteractiveControls: rendersInteractiveControls)
                        }
                    }
                }
                .padding(.horizontal, 18)
                .padding(.vertical, 14)
                .frame(maxWidth: .infinity, alignment: .leading)
                .overlay(
                    RoundedRectangle(cornerRadius: 8).strokeBorder(Color.itemBorder, lineWidth: 1))
            }
        }
    }

    private func specificationItemTitle(_ title: String) -> some View {
        Text(title)
            .font(FreesideFont.factLabel)
            .foregroundStyle(Color.ink)
    }

    private func specificationLinks(
        priorVersion: Int?,
        rendersInteractiveControls: Bool
    ) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 16) {
            readerLink(
                "Open Reader", reader: .specification,
                accessibilityLabel: "Open specification reader",
                rendersInteractiveControls: rendersInteractiveControls)
            if let priorVersion {
                readerLink(
                    "Open Diff", reader: .diff,
                    accessibilityLabel: "Open diff from version \(priorVersion)",
                    rendersInteractiveControls: rendersInteractiveControls)
            }
        }
    }

    static func specificationVersion(
        in item: Components.Schemas.AttentionItem
    ) -> Int? {
        if let iteration = item.spec_revision?.value1.iteration {
            return iteration
        }
        guard let artifactID = specificationClaim(in: item)?.artifact_id,
            let suffix = artifactID.split(separator: "-").last,
            let iteration = Int(suffix), iteration > 0
        else { return nil }
        return iteration
    }

    static func priorSpecificationVersion(
        in item: Components.Schemas.AttentionItem
    ) -> Int? {
        item.spec_revision?.value1.prior_comments.last?.iteration
    }

    @ViewBuilder
    private func readerLink(
        _ title: String,
        reader: SpecApprovalReader,
        accessibilityLabel: String,
        rendersInteractiveControls: Bool
    ) -> some View {
        let link = FreesideLink(title: title, face: FreesideFont.noticeAction)
        if rendersInteractiveControls {
            Button {
                openSpecApprovalReader(reader)
            } label: {
                link.contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .accessibilityLabel(accessibilityLabel)
        } else {
            link
        }
    }

    static func specificationClaim(
        in item: Components.Schemas.AttentionItem
    ) -> Components.Schemas.AgentClaim? {
        item.agent_claims.first { claim in
            claim.label == AgentClaimLabels.specification
        }
    }

    private func openSpecApprovalReader(_ reader: SpecApprovalReader) {
        specApprovalReader = reader
    }

    @ViewBuilder
    private func specApprovalReaderContent(
        _ reader: SpecApprovalReader,
        item: Components.Schemas.AttentionItem,
        rendersScrollableContent: Bool = true,
        expandsTechnicalDetails: Bool = false,
        expandsLaterHunks: Bool = false
    ) -> some View {
        switch reader {
        case .specification:
            if let specification = Self.specificationClaim(in: item),
                let text = specification.text
            {
                SpecificationReaderView(
                    text: text.content,
                    mediaType: text.media_type,
                    digest: specification.digest,
                    rendersScrollableContent: rendersScrollableContent,
                    expandsTechnicalDetails: expandsTechnicalDetails)
            } else {
                UnavailableStateView(
                    glyph: .inbox, title: "Specification unavailable",
                    description: "This approval does not carry a readable specification.")
            }
        case .diff:
            if let revision = item.spec_revision?.value1 {
                UnifiedDiffView(
                    unified: revision.diff.unified,
                    linesAdded: revision.diff.lines_added,
                    linesRemoved: revision.diff.lines_removed,
                    truncated: revision.diff.truncated,
                    rendersScrollableContent: rendersScrollableContent,
                    expandsLaterHunks: expandsLaterHunks)
            } else {
                UnavailableStateView(
                    glyph: .inbox, title: "Diff unavailable",
                    description: "This is the first version of the specification.")
            }
        }
    }

    private func specApprovalReaderSheetHeader(
        _ reader: SpecApprovalReader,
        item: Components.Schemas.AttentionItem
    ) -> some View {
        FreesideSheetHeader(
            eyebrow: reader.keyword,
            chip: SpecApprovalReader.versionChip(Self.specificationVersion(in: item)),
            ask: reader == .specification ? "Specification" : "Specification changes")
    }

    @ViewBuilder
    private func specApprovalReaderSheet(
        _ reader: SpecApprovalReader,
        item: Components.Schemas.AttentionItem
    ) -> some View {
        VStack(spacing: 0) {
            specApprovalReaderSheetHeader(reader, item: item)
            SpecApprovalReaderViewport {
                specApprovalReaderContent(reader, item: item)
            }
            FreesideSheetActionRow.done { specApprovalReader = nil }
        }
        .background(Color.ground2)
        .freesideSheetPresentation()
        #if os(macOS)
            .frame(minWidth: 480, idealWidth: 720, minHeight: 420, idealHeight: 640)
        #endif
    }

    @ViewBuilder
    private func claims(
        _ claims: [Components.Schemas.AgentClaim],
        title: String,
        unverified: UnverifiedRegister
    ) -> some View {
        if !claims.isEmpty {
            cardSection(title, unverified: unverified) {
                claimRows(claims, unverified: unverified)
            }
        }
    }

    @ViewBuilder
    private func claimRows(
        _ claims: [Components.Schemas.AgentClaim],
        unverified: UnverifiedRegister,
        boxed: Bool = false
    ) -> some View {
        ForEach(Array(claims.enumerated()), id: \.offset) { _, claim in
            if let text = claim.text {
                claimProse(
                    claim, text: text,
                    rendersInteractiveControls: unverified.rendersInteractiveControls)
            } else {
                AttachmentRow(
                    label: claim.label, digest: claim.digest,
                    reference: AttachmentReference(claim.metadata),
                    attachments: attachments,
                    loadsAttachments: loadsAttachments,
                    text: claim.text,
                    rendersInteractiveControls: unverified.rendersInteractiveControls,
                    boxed: boxed,
                    transcript: transcript(claim))
            }
        }
    }

    @ViewBuilder
    private func claimProse(
        _ claim: Components.Schemas.AgentClaim,
        text: Components.Schemas.ClaimText,
        rendersInteractiveControls: Bool
    ) -> some View {
        QuoteBlock {
            claimText(text.content, mediaType: text.media_type)
                .proseMeasure()
        }
        SentenceDisclosure(
            label: QuoteFold.source.label,
            isExpanded: disclosure(.claimSource(claim))
        ) {
            FactGroup(spacing: 6) {
                ForEach(
                    Array(Self.claimSourceRows(claim, text: text).enumerated()), id: \.offset
                ) { _, row in
                    TechnicalDetailRow(
                        row: row, rendersInteractiveControls: rendersInteractiveControls)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.top, 8)
        }
    }

    private func transcript(_ claim: Components.Schemas.AgentClaim) -> AttachmentRow.Transcript? {
        guard claim.label == AgentClaimLabels.agentTranscript, let item = model.snapshot?.item else { return nil }
        return runTimelines.transcript(for: item, invocationID: Self.producerInvocationID(claim))
    }

    enum QuoteFold {
        case report
        case source

        var label: String {
            switch self {
            case .report: "Full Report"
            case .source: "Source"
            }
        }
    }

    static func claimSourceRows(
        _ claim: Components.Schemas.AgentClaim,
        text: Components.Schemas.ClaimText
    ) -> [AttentionDisplay.BindingRow] {
        [
            .init(label: "Label", value: claim.label),
            .init(label: "Media Type", value: text.media_type.rawValue),
            .init(label: "Agent Invocation", value: producerInvocationID(claim)),
            .init(label: "Claim Digest", value: claim.digest),
        ]
    }

    @ViewBuilder
    private func proposalRows(_ facts: Components.Schemas.TaskProposalFactsSnapshot) -> some View {
        factRow("Intent", value: facts.intent.rawValue)
        factRow("Expected Cost", value: "\(facts.expected_cost_units) units")
        factRow("Components", value: "\(facts.scope.component_count)")
        factRow("Declared Paths", value: "\(facts.scope.declared_path_count)")
        factRow("Control Plane", value: facts.scope.touches_control_plane ? "Yes" : "No")
    }

    private var evidenceExpanded: Binding<Bool> {
        preferenceBinding(\.evidenceExpanded)
    }

    private var detailsExpanded: Binding<Bool> {
        preferenceBinding(\.detailsExpanded)
    }

    private func preferenceBinding(
        _ keyPath: ReferenceWritableKeyPath<DecisionSectionPreferences, Bool>
    ) -> Binding<Bool> {
        Binding(
            get: { sectionPreferences[keyPath: keyPath] },
            set: { sectionPreferences[keyPath: keyPath] = $0 })
    }

    @ViewBuilder
    func screenshotPageCard(
        _ item: Components.Schemas.AttentionItem,
        at dynamicTypeSize: DynamicTypeSize,
        compactLayout: Bool = false
    ) -> some View {
        card(
            item,
            proposalFacts: nil,
            effectProposalFacts: nil,
            rendersInteractiveControls: false,
            accessibilityLayout: dynamicTypeSize >= .accessibility1,
            compactLayout: compactLayout,
            onPage: true
        )
        .pageCard(compact: compactLayout)
    }

    func screenshotCard(
        _ item: Components.Schemas.AttentionItem,
        at dynamicTypeSize: DynamicTypeSize,
        proposalFacts: Components.Schemas.TaskProposalFactsSnapshot? = nil,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot? = nil,
        compactLayout: Bool = false,
        topMargin: CGFloat? = nil,
        actionRegionFrameChanged: ((CGRect) -> Void)? = nil
    ) -> some View {
        card(
            item,
            proposalFacts: proposalFacts,
            effectProposalFacts: effectProposalFacts,
            rendersInteractiveControls: false,
            accessibilityLayout: dynamicTypeSize >= .accessibility1,
            compactLayout: compactLayout,
            onPage: false,
            actionRegionFrameChanged: actionRegionFrameChanged
        )
        .detailCard(compact: compactLayout, topMargin: topMargin)
    }

    func screenshotBanner() -> some View {
        receipt(.wax, "Failed", "Submission failed: the daemon rejected the command.")
            .padding()
    }

    func screenshotRetryableReceipt(expanded: Bool) -> some View {
        VStack(alignment: .leading, spacing: CardScale.sectionGap) {
            RetryableReceipt(
                isExpanded: .constant(expanded),
                failureMessage: "the daemon did not answer", isUnsent: false)
            lostResponseRetry
        }
        .padding()
        .background(Color.ground)
    }

    func screenshotSpecApprovalReader(
        _ reader: SpecApprovalReader,
        item: Components.Schemas.AttentionItem,
        expandsTechnicalDetails: Bool = false,
        expandsLaterHunks: Bool = false
    ) -> some View {
        VStack(spacing: 0) {
            specApprovalReaderSheetHeader(reader, item: item)
            specApprovalReaderContent(
                reader,
                item: item,
                rendersScrollableContent: false,
                expandsTechnicalDetails: expandsTechnicalDetails,
                expandsLaterHunks: expandsLaterHunks
            )
            .padding()
            .frame(maxWidth: .infinity, alignment: .topLeading)
            FreesideSheetActionRow.done {}
        }
        .background(Color.ground2)
    }

    @ViewBuilder
    private func findingCards(
        _ binding: Components.Schemas.FindingAdjudicationBinding,
        register: UnverifiedRegister
    ) -> some View {
        let infoCardID = FindingCardPresentation.cards(binding).first(where: \.modelBacked)?.id
        let reasonLineLimit = FindingCardPresentation.reasonLineLimit(
            findingCount: binding.proposals.count)
        VStack(alignment: .leading, spacing: CardScale.moduleGap) {
            ForEach(Array(binding.proposals.enumerated()), id: \.element.finding_id) {
                index, proposal in
                let card = FindingCardPresentation(proposal, number: index + 1, binding: binding)
                VStack(alignment: .leading, spacing: 8) {
                    findingHead(card)
                        .fixedSize(horizontal: false, vertical: true)
                        .proseMeasure()
                        .accessibilityElement(children: .ignore)
                        .accessibilityLabel(Text(card.messageAccessibilityLabel))
                        .accessibilityAddTraits(.isHeader)
                    if !card.body.isEmpty {
                        DecisionSummaryText(blocks: card.body, size: .body)
                            .proseMeasure()
                            .accessibilityHidden(true)
                    }
                    VStack(alignment: .leading, spacing: 4) {
                        findingVoice(card) {
                            findingRouteLabel(
                                card,
                                register: card.id == infoCardID ? register : register.withoutInfo)
                            Text(card.route)
                                .font(FreesideFont.optionLabel)
                                .foregroundStyle(Color.ink)
                                .fixedSize(horizontal: false, vertical: true)
                                .accessibilityElement(children: .ignore)
                                .accessibilityAddTraits(.isStaticText)
                                .accessibilityLabel(Text(card.routeAccessibilityLabel))
                            ClampedText(
                                text: card.rationale, font: FreesideFont.cardBody,
                                lineLimit: reasonLineLimit,
                                isExpanded: findingReasonExpansion(card.id, itemID: itemID),
                                spokenName: card.reasonSpokenName
                            )
                            .proseMeasure()
                        }
                        if let selected = alternativeSelections[card.id] {
                            Text(FindingCardPresentation.selectionNotice(selected))
                                .font(FreesideFont.cardBody)
                                .foregroundStyle(Color.ink)
                                .fixedSize(horizontal: false, vertical: true)
                                .accessibilityElement(children: .ignore)
                                .accessibilityAddTraits(.isStaticText)
                                .accessibilityLabel(
                                    Text(card.selectionAccessibilityLabel(selected)))
                        }
                    }
                    SentenceDisclosure(
                        label: FindingCardPresentation.disclosureTitle,
                        summary: card.disclosureSummary,
                        spokenLabel: card.disclosureAccessibilityLabel,
                        isExpanded: findingExpansion(card.id)
                    ) {
                        findingDetail(
                            card,
                            selection: routeSelection(for: proposal),
                            rendersInteractiveControls: register.rendersInteractiveControls)
                    }
                }
                .padding(.horizontal, 16)
                .padding(.vertical, 10)
                .frame(maxWidth: .infinity, alignment: .leading)
                .overlay(
                    RoundedRectangle(cornerRadius: 8).strokeBorder(Color.itemBorder, lineWidth: 1))
            }
        }
    }

    private func findingHead(_ card: FindingCardPresentation) -> Text {
        let heading = Text(card.heading.uppercased())
            .font(FreesideFont.keyword)
            .tracking(FreesideFont.keywordTracking)
            .foregroundStyle(Color.inkDim)
        guard let title = card.title else { return heading }
        return heading
            + Text(
                AttributedString("  ")
                    + DecisionSummaryText.inline(
                        title, size: .body, emphasisSize: findingEmphasisSize)
            )
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.ink)
    }

    @ViewBuilder
    private func findingRouteLabel(
        _ card: FindingCardPresentation,
        register: UnverifiedRegister
    ) -> some View {
        let keyword = Group {
            if card.modelBacked {
                UnverifiedLabel(
                    text: AttentionDisplay.AdjudicationProducerPresentation.keyword,
                    carriesInfo: register.carriesInfo,
                    rendersInteractiveControls: register.rendersInteractiveControls)
            } else {
                KeywordLabel(text: AttentionDisplay.AdjudicationProducerPresentation.keyword)
            }
        }
        let mark = CompactMark(text: card.producer.mark)
            .help(card.producer.sentence)
            .accessibilityHidden(true)
        ViewThatFits(in: .horizontal) {
            HStack(alignment: .firstTextBaseline, spacing: 12) {
                keyword
                Spacer(minLength: 0)
                mark
            }
            VStack(alignment: .leading, spacing: 4) {
                keyword
                mark
            }
        }
    }

    @ViewBuilder
    private func findingVoice(
        _ card: FindingCardPresentation,
        @ViewBuilder content: () -> some View
    ) -> some View {
        let words = VStack(alignment: .leading, spacing: 4) { content() }
            .frame(maxWidth: .infinity, alignment: .leading)
        if card.modelBacked {
            words
                .padding(.horizontal, 14)
                .padding(.vertical, 9)
                .quoteSurface()
        } else {
            words
        }
    }

    private func findingDetail(
        _ card: FindingCardPresentation,
        selection: Binding<Components.Schemas.AdjudicationRoute>,
        rendersInteractiveControls: Bool
    ) -> some View {
        VStack(alignment: .leading, spacing: 14) {
            findingVoice(card) {
                Text(card.qualities)
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
                    .proseMeasure()
            }
            findingStatements(
                "Evidence", card.evidence, card: card,
                rendersInteractiveControls: rendersInteractiveControls)
            factSection("Daemon Facts") {
                ForEach(card.daemonFacts) { factRow($0) }
            }
            findingStatements(
                card.citedRulesKeyword, card.citedRules, card: card,
                rendersInteractiveControls: rendersInteractiveControls)
            findingStatements(
                "Assumes", card.assumptions, card: card,
                rendersInteractiveControls: rendersInteractiveControls)
            if !card.routeOptions.isEmpty {
                keywordSection("Route") {
                    if let closed = closedItem {
                        ChoiceList<Components.Schemas.AdjudicationRoute?>(
                            accessibilityLabel: "Route for \(card.heading)",
                            options: card.routeOptions.map {
                                .init(
                                    value: $0.route, label: $0.label, consequence: $0.consequence,
                                    mark: $0.isProposed ? "Proposed" : nil,
                                    register: card.modelBacked ? .quote : .item)
                            },
                            selection: .constant(
                                ConclusionDisplay.appliedRoute(
                                    for: card.id, proposed: card.routeOptions.first { $0.isProposed }?.route,
                                    in: closed)),
                            isInert: true)
                    } else {
                        ChoiceList(
                            accessibilityLabel: "Route for \(card.heading)",
                            options: card.routeOptions.map {
                                .init(
                                    value: $0.route, label: $0.label, consequence: $0.consequence,
                                    mark: $0.isProposed ? "Proposed" : nil,
                                    register: card.modelBacked ? .quote : .item)
                            },
                            selection: selection)
                    }
                }
            }
            findingStatements(
                card.gatingQuestionsKeyword, card.gatingQuestions, card: card,
                rendersInteractiveControls: rendersInteractiveControls)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    @ViewBuilder
    private func findingStatements(
        _ keyword: String,
        _ statements: [String],
        card: FindingCardPresentation,
        rendersInteractiveControls: Bool
    ) -> some View {
        if !statements.isEmpty {
            VStack(alignment: .leading, spacing: 6) {
                if card.modelBacked {
                    UnverifiedLabel(
                        text: keyword, carriesInfo: false,
                        rendersInteractiveControls: rendersInteractiveControls)
                } else {
                    KeywordLabel(text: keyword)
                }
                ForEach(Array(statements.enumerated()), id: \.offset) { _, statement in
                    findingVoice(card) {
                        Text(statement)
                            .font(FreesideFont.cardBody)
                            .foregroundStyle(Color.ink)
                            .fixedSize(horizontal: false, vertical: true)
                            .proseMeasure()
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func findingReasonExpansion(_ findingID: String, itemID: String) -> Binding<Bool> {
        Binding(
            get: { findingReasonPreferences.isExpanded(findingID: findingID, itemID: itemID) },
            set: { findingReasonPreferences.setExpanded($0, findingID: findingID, itemID: itemID) })
    }

    private func findingExpansion(_ findingID: String) -> Binding<Bool> {
        Binding(
            get: { expandedFindings.contains(findingID) },
            set: { expanded in
                if expanded {
                    expandedFindings.insert(findingID)
                } else {
                    expandedFindings.remove(findingID)
                }
            })
    }

    private func findingAcceptanceScope(
        _ action: Components.Schemas.Action,
        item: Components.Schemas.AttentionItem
    ) -> String? {
        guard action == .accept_recommended_route,
            let binding = item.finding_adjudication?.value1
        else { return nil }
        return FindingCardPresentation.acceptanceScope(findingCount: binding.proposals.count)
    }

    private func routeSelection(
        for proposal: Components.Schemas.FindingAdjudicationProposal
    ) -> Binding<Components.Schemas.AdjudicationRoute> {
        Binding(
            get: { alternativeSelections[proposal.finding_id] ?? proposal.route },
            set: { route in
                alternativeSelections = Self.selections(
                    alternativeSelections, picking: route, for: proposal)
            }
        )
    }

    static func selections(
        _ selections: [String: Components.Schemas.AdjudicationRoute],
        picking route: Components.Schemas.AdjudicationRoute,
        for proposal: Components.Schemas.FindingAdjudicationProposal
    ) -> [String: Components.Schemas.AdjudicationRoute] {
        var next = selections
        next[proposal.finding_id] = route == proposal.route ? nil : route
        return next
    }

    private func selectedAlternatives(
        _ binding: Components.Schemas.FindingAdjudicationBinding
    ) -> [Components.Schemas.AlternativeChoice] {
        Self.selectedAlternatives(binding, selections: alternativeSelections)
    }

    private func holdsPick(_ item: Components.Schemas.AttentionItem) -> Bool {
        guard let binding = item.finding_adjudication?.value1 else { return false }
        return !selectedAlternatives(binding).isEmpty
    }

    private func disputedFindingCards(
        _ findings: [Components.Schemas.DisputedFinding],
        register: UnverifiedRegister
    ) -> some View {
        VStack(alignment: .leading, spacing: CardScale.moduleGap) {
            UnverifiedLabel(
                text: "Findings", carriesInfo: register.carriesInfo,
                rendersInteractiveControls: register.rendersInteractiveControls)
            ForEach(Array(findings.enumerated()), id: \.element.finding_id) { index, finding in
                disputedFindingItem(
                    finding, number: index + 1, of: findings.count,
                    rendersInteractiveControls: register.rendersInteractiveControls)
            }
        }
    }

    private func disputedFindingItem(
        _ finding: Components.Schemas.DisputedFinding,
        number: Int,
        of total: Int,
        rendersInteractiveControls: Bool
    ) -> some View {
        let presentation = FindingPresentation(message: finding.message)
        let external = finding.external != nil
        return VStack(alignment: .leading, spacing: 8) {
            disputedFindingHead(finding, title: presentation.title)
                .fixedSize(horizontal: false, vertical: true)
                .proseMeasure()
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(
                    Text("\(FindingPresentation.severityLabel(finding.severity.rawValue)), \(finding.message)")
                )
                .accessibilityAddTraits(.isHeader)
            if !presentation.body.isEmpty {
                DecisionSummaryText(blocks: presentation.body, size: .body)
                    .proseMeasure()
                    .accessibilityHidden(true)
            }
            if let source = AttentionDisplay.disputedFindingSource(finding) {
                Text(source)
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if let settled = finding.settled_route?.value1 {
                settledRouteNote(settled, finding: finding)
            }
            let routes: [ChoiceList<Components.Schemas.AdjudicationRoute?>.Option] =
                Self.findingRouteOptions(finding).map {
                    .init(
                        value: $0,
                        label: AttentionDisplay.disputeRouteLabel($0, external: external),
                        consequence: AttentionDisplay.disputeRouteConsequence($0, external: external),
                        mark: $0 == finding.adjudication?.lean?.value1
                            ? AttentionDisplay.disputedFindingFavoredMark : nil,
                        register: .item)
                }
            if let closed = closedItem {
                ChoiceList(
                    accessibilityLabel: "Route for \(finding.message)",
                    options: routes,
                    selection: .constant(
                        ConclusionDisplay.appliedRoute(
                            for: finding.finding_id, proposed: finding.settled_route?.value1, in: closed)),
                    isInert: true)
            } else {
                ChoiceList(
                    accessibilityLabel: "Route for \(finding.message)",
                    options: routes,
                    selection: Binding(
                        get: { alternativeSelections[finding.finding_id] ?? finding.settled_route?.value1 },
                        set: { alternativeSelections[finding.finding_id] = $0 })
                )
                .disabled(!model.actionsEnabled)
                if let route = alternativeSelections[finding.finding_id],
                    route != finding.settled_route?.value1,
                    AttentionDisplay.disputeRouteRepliesExternally(route, external: external)
                {
                    replyReasonField(
                        finding.finding_id, number: number,
                        rendersInteractiveControls: rendersInteractiveControls)
                }
            }
            SentenceDisclosure(
                label: "Reason and Source",
                summary: AttentionDisplay.disputedFindingReasonSummary(finding),
                spokenLabel: "Finding \(number) reason and source",
                isExpanded: findingExpansion(finding.finding_id)
            ) {
                disputedFindingReason(finding, rendersInteractiveControls: rendersInteractiveControls)
            }
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 10)
        .frame(maxWidth: .infinity, alignment: .leading)
        .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Color.itemBorder, lineWidth: 1))
        .accessibilityElement(children: .contain)
        .accessibilityLabel(Text("Finding \(number) of \(total)"))
    }

    private func settledRouteNote(
        _ route: Components.Schemas.AdjudicationRoute,
        finding: Components.Schemas.DisputedFinding
    ) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(AttentionDisplay.disputeSettledRoute(route, external: finding.external != nil))
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.ink)
                .fixedSize(horizontal: false, vertical: true)
                .proseMeasure()
            if let rationale = finding.adjudication?.rationale {
                QuoteBlock {
                    Text(rationale)
                        .font(FreesideFont.cardBody)
                        .fixedSize(horizontal: false, vertical: true)
                        .proseMeasure()
                }
            }
        }
    }

    @ViewBuilder private func replyReasonField(
        _ findingID: String,
        number: Int,
        rendersInteractiveControls: Bool
    ) -> some View {
        let draft = findingReasons[findingID] ?? ""
        let placeholder = AttentionDisplay.disputeReplyReasonPlaceholder
        VStack(alignment: .leading, spacing: 4) {
            Group {
                if rendersInteractiveControls {
                    TextField(
                        placeholder,
                        text: Binding(
                            get: { findingReasons[findingID] ?? "" },
                            set: { findingReasons[findingID] = $0 }),
                        axis: .vertical
                    )
                    .lineLimit(2...6)
                    .textFieldStyle(.plain)
                    .disabled(!model.actionsEnabled)
                    .accessibilityLabel("Finding \(number) reply reason")
                } else {
                    Text(draft.isEmpty ? placeholder : draft)
                        .foregroundStyle(draft.isEmpty ? Color.inkDim : Color.ink)
                        .frame(maxWidth: .infinity, minHeight: 36, alignment: .topLeading)
                }
            }
            .font(FreesideFont.callout)
            .padding(8)
            .background(Color.ground, in: RoundedRectangle(cornerRadius: 8))
            .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.rule))
            Text(AttentionDisplay.disputeReplyReasonHint(draft))
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    private func disputedFindingHead(
        _ finding: Components.Schemas.DisputedFinding,
        title: AttributedString?
    ) -> some View {
        let severity = finding.severity.rawValue
        let chip = FindingPresentation.severityCut(severity)
        return HStack(alignment: .firstTextBaseline, spacing: 8) {
            StateChip(
                label: FindingPresentation.severityLabel(severity), color: chip.cut.text,
                dashed: chip.dashed, cut: chip.cut)
            if let title {
                Text(DecisionSummaryText.inline(title, size: .body, emphasisSize: findingEmphasisSize, heading: true))
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.ink)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
    }

    private func disputedFindingReason(
        _ finding: Components.Schemas.DisputedFinding,
        rendersInteractiveControls: Bool
    ) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            if let adjudication = finding.adjudication {
                UnverifiedLabel(
                    text: "Adjudicator", carriesInfo: false,
                    rendersInteractiveControls: rendersInteractiveControls)
                QuoteBlock {
                    Text(adjudication.rationale)
                        .font(FreesideFont.cardBody)
                        .fixedSize(horizontal: false, vertical: true)
                        .proseMeasure()
                }
                ForEach(
                    [
                        AttentionDisplay.disputedFindingThreshold(adjudication),
                        AttentionDisplay.disputedFindingUnofferedFavorite(finding),
                    ].compactMap { $0 }, id: \.self
                ) { sentence in
                    Text(sentence)
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.inkDim)
                        .fixedSize(horizontal: false, vertical: true)
                        .proseMeasure()
                }
            } else {
                Text(AttentionDisplay.disputedFindingNoAdjudication)
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
                    .proseMeasure()
            }
            if let external = finding.external {
                Text("\(external.reviewer_login) · \(external.thread_id)")
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    private func selectedFindingRoutes(
        _ findings: [Components.Schemas.DisputedFinding]
    ) -> [Components.Schemas.FindingRouteChoice] {
        Self.selectedFindingRoutes(findings, selections: alternativeSelections, reasons: findingReasons)
    }

    static func findingRouteOptions(
        _ finding: Components.Schemas.DisputedFinding
    ) -> [Components.Schemas.AdjudicationRoute] {
        let offered = finding.offered_routes.filter { $0 != .unknown }
        guard let settled = finding.settled_route?.value1, settled != .unknown, !offered.contains(settled)
        else { return offered }
        return offered + [settled]
    }

    static func selectedFindingRoutes(
        _ findings: [Components.Schemas.DisputedFinding],
        selections: [String: Components.Schemas.AdjudicationRoute],
        reasons: [String: String] = [:]
    ) -> [Components.Schemas.FindingRouteChoice] {
        findings.compactMap { finding in
            guard let route = selections[finding.finding_id], route != .unknown,
                route != finding.settled_route?.value1,
                finding.offered_routes.contains(route)
            else {
                return nil
            }
            let reason =
                AttentionDisplay.disputeRouteRepliesExternally(route, external: finding.external != nil)
                ? Components.Schemas.FindingRouteChoice.sendableReason(reasons[finding.finding_id] ?? "")
                : nil
            return .init(finding_id: finding.finding_id, route: route, reason: reason)
        }
    }

    static func findingRoutesReady(
        _ findings: [Components.Schemas.DisputedFinding],
        selections: [String: Components.Schemas.AdjudicationRoute],
        reasons: [String: String]
    ) -> Bool {
        let choices = selectedFindingRoutes(findings, selections: selections, reasons: reasons)
        let external = Set(findings.filter { $0.external != nil }.map(\.finding_id))
        let answered = Set(choices.map(\.finding_id))
        return !choices.isEmpty
            && findings.allSatisfy { $0.settled_route != nil || answered.contains($0.finding_id) }
            && choices.allSatisfy { choice in
                !AttentionDisplay.disputeRouteRepliesExternally(
                    choice.route, external: external.contains(choice.finding_id))
                    || choice.reason != nil
            }
    }

    static func decidedFindingRoutes(
        _ findings: [Components.Schemas.DisputedFinding],
        selections: [String: Components.Schemas.AdjudicationRoute]
    ) -> Int {
        findings.count { finding in
            if let route = selections[finding.finding_id] {
                return route == finding.settled_route?.value1 || finding.offered_routes.contains(route)
            }
            return finding.settled_route != nil
        }
    }

    static func selectedAlternatives(
        _ binding: Components.Schemas.FindingAdjudicationBinding,
        selections: [String: Components.Schemas.AdjudicationRoute]
    ) -> [Components.Schemas.AlternativeChoice] {
        binding.proposals.compactMap { proposal in
            guard let route = selections[proposal.finding_id], route != .unknown else { return nil }
            return .init(finding_id: proposal.finding_id, route: route)
        }
    }

    static func taskProposalRevision(
        from facts: Components.Schemas.TaskProposalFactsSnapshot,
        expectedCost: Int,
        componentCount: Int,
        touchesControlPlane: Bool
    ) -> Components.Schemas.TaskProposalRevisionInput? {
        guard
            expectedCost != facts.expected_cost_units
                || componentCount != facts.scope.component_count
                || touchesControlPlane != facts.scope.touches_control_plane
        else { return nil }

        return .init(
            intent: facts.intent,
            expected_cost_units: expectedCost,
            scope: .init(
                component_count: componentCount,
                declared_path_count: facts.scope.declared_path_count,
                touches_control_plane: touchesControlPlane))
    }

    static func effectProposalRevision(
        from facts: Components.Schemas.EffectProposalFactsSnapshot,
        resolves: Bool
    ) -> Components.Schemas.EffectProposalRevisionInput? {
        guard let closure = facts.source_issue_closure?.value1,
            resolves != closure.resolves
        else { return nil }
        return .init(source_issue_closure: .init(resolves: resolves))
    }

    static func parseExpectedCost(_ text: String) -> Int? {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let value = Int(trimmed), (1...1_000_000).contains(value) else { return nil }
        return value
    }

    private func actionInputReady(
        _ action: Components.Schemas.Action,
        item: Components.Schemas.AttentionItem
    ) -> Bool {
        if action == .adjudicate_findings {
            guard let findings = item.review_dispute?.value1.findings else { return false }
            return Self.findingRoutesReady(findings, selections: alternativeSelections, reasons: findingReasons)
        }
        if action == .answer_and_retry || action == .answer_without_retry, offersQuestionOptionChoice(item) {
            return chosenQuestionAnswers(item) != nil
        }
        guard action == .choose_alternative_route else { return true }
        guard let binding = item.finding_adjudication?.value1 else { return false }
        return !selectedAlternatives(binding).isEmpty
    }

    static func identifierRows(
        _ item: Components.Schemas.AttentionItem,
        proposalFacts: Components.Schemas.TaskProposalFactsSnapshot?,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?
    ) -> [AttentionDisplay.BindingRow] {
        var rows = AttentionDisplay.detailIdentifierRows(
            item,
            priorProposalDigest: proposalFacts?.supersedes?.value1.proposal_digest
                ?? effectProposalFacts?.supersedes?.value1.proposal_digest,
            proposalDigest: proposalFacts?.proposal_digest ?? effectProposalFacts?.proposal_digest
        )
        if let merge = effectProposalFacts?.source_issue_closure?.value1.merge {
            rows.append(.init(label: "Bound Head", value: merge.candidate_head_sha))
            rows.append(.init(label: "Bound Base", value: "\(merge.base_ref)@\(merge.base_sha)"))
            rows.append(.init(label: "Publication Identity", value: merge.publication_identity))
        }
        if let effectProposalFacts {
            rows.append(contentsOf: AttentionDisplay.followUpFilingDetailRows(effectProposalFacts))
            rows.append(contentsOf: AttentionDisplay.imagePolicyAdoptionDetailRows(effectProposalFacts))
            rows.append(contentsOf: AttentionDisplay.issueCommentDetailRows(effectProposalFacts))
        }
        return rows
    }

    static func readingRows(
        _ item: Components.Schemas.AttentionItem,
        unavailable: [Components.Schemas.Action]
    ) -> [AttentionDisplay.BindingRow] {
        AttentionDisplay.detailReadingRows(item) + AttentionDisplay.unavailableActionRows(unavailable)
    }

    @ViewBuilder
    private func proposalRevisionRows(
        _ prior: Components.Schemas.TaskProposalRevisionFacts
    ) -> some View {
        factRow("Prior Intent", value: prior.intent.rawValue)
        factRow("Prior Cost", value: "\(prior.expected_cost_units) units")
        factRow(
            "Prior Scope",
            value: "\(prior.scope.component_count) components, \(prior.scope.declared_path_count) paths")
        factRow(
            "Prior Control Plane", value: prior.scope.touches_control_plane ? "Yes" : "No")
    }

    private func eyebrow(
        _ item: Components.Schemas.AttentionItem,
        register: UnverifiedRegister,
        accessibilityLayout: Bool
    ) -> some View {
        let eyebrow = DecisionCardComposition.eyebrow(for: item)
        let questionKeyword = AgentQuestionPresentation(item)?.questionKeyword(at: 0)
        return CardEyebrow(
            keyword: questionKeyword ?? eyebrow.keyword,
            carriesInfo: eyebrow.carriesInfo,
            rendersInteractiveControls: register.rendersInteractiveControls
        ) {
            headerBadges(item, accessibilityLayout: accessibilityLayout)
        }
        .copyMenu {
            ForEach(Self.eyebrowCopyItems(item), id: \.title) { copyItem in
                if let value = copyItem.values.first, copyItem.values.count == 1 {
                    Button(copyItem.title) { Clipboard.copy(value) }
                } else {
                    Menu(copyItem.title) {
                        ForEach(copyItem.values, id: \.self) { value in
                            Button(value) { Clipboard.copy(value) }
                        }
                    }
                }
            }
        }
    }

    struct EyebrowCopyItem: Equatable {
        let title: String
        let values: [String]
    }

    static func eyebrowCopyItems(_ item: Components.Schemas.AttentionItem) -> [EyebrowCopyItem] {
        let digests = AttentionDisplay.uniqueEvidenceDigests(item)
        return [EyebrowCopyItem(title: "Copy item ID", values: [item.id])]
            + (digests.isEmpty ? [] : [EyebrowCopyItem(title: "Copy evidence digest", values: digests)])
    }

    @ViewBuilder
    private func headerBadges(
        _ item: Components.Schemas.AttentionItem,
        accessibilityLayout: Bool
    ) -> some View {
        let layout =
            accessibilityLayout
            ? AnyLayout(VStackLayout(alignment: .leading, spacing: 4))
            : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 8))
        layout {
            if item._type == .spec_approval, Self.priorSpecificationVersion(in: item) != nil,
                let version = Self.specificationVersion(in: item)
            {
                StateChip(label: "Version \(version)", color: .inkDim)
            }
            if AttentionDisplay.showsLifecycleBadge(item.status) {
                StatusBadge(status: item.status)
            }
            if offersQuestionOptionChoice(item), let presentation = AgentQuestionPresentation(item),
                presentation.decisions.count > 1
            {
                let state =
                    questionIsAnswered(presentation, index: 0)
                    ? AgentQuestionPresentation.answeredLabel : AgentQuestionPresentation.unansweredLabel
                questionState(presentation, index: 0)
                    .accessibilityLabel("Question 1, \(state.lowercased())")
            }
        }
    }

    @ViewBuilder
    private func banner(_ item: Components.Schemas.AttentionItem) -> some View {
        if model.phase == .superseded {
            receipt(
                .accent, "Superseded",
                "This item changed before your decision applied. Nothing was committed; re-review the replacement below."
            )
        } else {
            if let record = model.appliedRecord, controlGroupReceipt(item) == nil {
                receipt(
                    .neutral, "Recorded",
                    "Decision applied: \(AttentionDisplay.label(record.action, for: item))")
            }
            if offersLostResponseRetry {
                RetryableReceipt(
                    isExpanded: $lostResponseExpanded,
                    failureMessage: model.submissionError, isUnsent: model.unsentAfterFailedUpload)
                if !Self.drawsControlGroup(item) {
                    lostResponseRetry
                }
            } else if case .failed(let message) = model.validation {
                receipt(.wax, "Failed", "Couldn't validate current state: \(message)")
            } else if let message = model.submissionError {
                receipt(.wax, "Failed", "Submission failed: \(message)")
            }
        }
    }

    private func controlGroupReceipt(_ item: Components.Schemas.AttentionItem) -> String? {
        guard Self.drawsControlGroup(item), let record = model.appliedRecord else { return nil }
        return DecisionCardComposition.recordOnlyReceipt(
            action: record.action, item: item, repeatCount: model.appliedRecordRepeat)
    }

    private var offersLostResponseRetry: Bool {
        model.phase != .superseded && model.canRetryLostResponse
    }

    private var lostResponseRetry: some View {
        Button("Retry") {
            Task { await model.retryLostResponse() }
        }
        .buttonStyle(FreesideActionButtonStyle(tone: .secondary))
        .accessibilityLabel("Retry the lost decision")
    }

    private func recommendationBlock(
        _ recommendation: DecisionRecommendationPresentation,
        item: Components.Schemas.AttentionItem,
        register: UnverifiedRegister
    ) -> some View {
        VStack(alignment: .leading, spacing: CardScale.moduleGap) {
            if recommendation.register.isUnverifiedClaim {
                UnverifiedLabel(
                    text: DecisionRecommendationPresentation.keyword,
                    carriesInfo: register.carriesInfo,
                    rendersInteractiveControls: register.rendersInteractiveControls)
            } else {
                KeywordLabel(text: DecisionRecommendationPresentation.keyword)
            }
            Text(recommendation.sentence(for: item))
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.ink)
                .fixedSize(horizontal: false, vertical: true)
                .proseMeasure()
            if let reason = recommendation.faceReason(for: item) {
                Text(reason)
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
                    .proseMeasure()
            }
            SentenceDisclosure(label: "Provenance", isExpanded: $provenanceExpanded) {
                FactGroup(spacing: 4) {
                    if let reason = recommendation.provenanceReason(for: item) {
                        StackedFact(label: "Reason") {
                            Text(reason)
                                .font(FreesideFont.cardBody)
                                .foregroundStyle(Color.ink)
                        }
                    }
                    ForEach(recommendation.sourceFacts) { fact in
                        factRow(fact.label, value: fact.value)
                    }
                }
            }
            actionButton(
                recommendation.action,
                item: item,
                tone: recommendationTone(recommendation.action, item: item),
                showsIcon: false
            )
            .onGeometryChange(for: Bool.self) { geometry in
                Self.recommendationActionVisible(
                    frame: geometry.frame(in: .named(Self.scrollSpace)),
                    viewportHeight: geometry.bounds(of: .named(Self.scrollSpace))?.height)
            } action: { visible in
                recommendationVisible = visible
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    static func recommendationActionVisible(
        frame: CGRect,
        viewportHeight: CGFloat?
    ) -> Bool {
        guard let viewportHeight else { return frame.maxY > 0 }
        return frame.maxY > 0 && frame.minY < viewportHeight
    }

    struct UnverifiedRegister {
        let rendersInteractiveControls: Bool
        let infoSlot: DecisionCardComposition.UnverifiedSlot?
        var carriesInfo = false

        func at(_ slot: DecisionCardComposition.UnverifiedSlot) -> UnverifiedRegister {
            var register = self
            register.carriesInfo = infoSlot == slot
            return register
        }

        var withoutInfo: UnverifiedRegister {
            var register = self
            register.carriesInfo = false
            return register
        }
    }

    private func unverified(
        _ item: Components.Schemas.AttentionItem,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?,
        rendersInteractiveControls: Bool
    ) -> UnverifiedRegister {
        let context = DecisionCardComposition.UnverifiedContext(
            drawsUnverifiedRecommendation: drawnRecommendation(item)?.register.isUnverifiedClaim
                == true,
            hasChangeSummary: graphics.changeSummary != nil,
            hasComparison: graphics.comparison != nil,
            hasProposedIssueText: effectProposalFacts.flatMap(AttentionDisplay.proposedIssueText)
                != nil,
            hasOutcomeFindings: outcomes(item)?.findings.isEmpty == false,
            prominentClaimIndex: graphics.prominentClaimIndex)
        return UnverifiedRegister(
            rendersInteractiveControls: rendersInteractiveControls,
            infoSlot: DecisionCardComposition.forType(item._type)
                .infoSlot(for: item, in: context))
    }

    private func drawnRecommendation(
        _ item: Components.Schemas.AttentionItem
    ) -> DecisionRecommendationPresentation? {
        guard let recommendation = DecisionRecommendationPresentation.of(item),
            actionRanking(item).recommended == recommendation.action
        else { return nil }
        return recommendation
    }

    private func recommendationTone(
        _ action: Components.Schemas.Action,
        item: Components.Schemas.AttentionItem
    ) -> FreesideActionButtonStyle.Tone {
        if AttentionDisplay.confirmationConsequence(action, for: item) != nil {
            return .destructive
        }
        return DecisionCardComposition.recommendationIsFilled(
            for: item, ranking: actionRanking(item), holdsPick: holdsPick(item))
            ? .primary : .secondary
    }

    private func drawsRecommendationModule(_ item: Components.Schemas.AttentionItem) -> Bool {
        #if os(iOS)
            drawnRecommendation(item) != nil
        #else
            false
        #endif
    }

    @ViewBuilder
    private func sectionTitle(
        _ title: String,
        unverified: UnverifiedRegister?,
        isDisclosureLabel: Bool = false
    ) -> some View {
        if let unverified {
            UnverifiedLabel(
                text: title, carriesInfo: unverified.carriesInfo && !isDisclosureLabel,
                rendersInteractiveControls: unverified.rendersInteractiveControls)
        } else {
            KeywordLabel(text: title)
        }
    }

    @ViewBuilder
    private func foldedUnverifiedSentence(_ unverified: UnverifiedRegister?) -> some View {
        if let unverified, unverified.infoSlot == nil {
            Text(UnverifiedLabel.explanation)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    private func cardSection(
        _ title: String,
        unverified: UnverifiedRegister? = nil,
        border: Color = .rule,
        fill: Color = .ground,
        @ViewBuilder content: () -> some View
    ) -> some View {
        cardSection(
            title: sectionTitle(title, unverified: unverified),
            dashed: false,
            boxed: unverified == nil,
            border: border,
            fill: fill,
            content: content)
    }

    @ViewBuilder
    private func cardSection(
        title: some View,
        dashed: Bool,
        boxed: Bool = true,
        border: Color = .rule,
        fill: Color = .ground,
        @ViewBuilder content: () -> some View
    ) -> some View {
        let section = VStack(alignment: .leading, spacing: 6) {
            title
            content()
                .font(FreesideFont.callout)
                .foregroundStyle(Color.ink)
        }
        if boxed {
            section
                .padding(12)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(RoundedRectangle(cornerRadius: 8).fill(fill))
                .overlay(
                    RoundedRectangle(cornerRadius: 8)
                        .strokeBorder(
                            border,
                            style: StrokeStyle(lineWidth: 1, dash: dashed ? [4, 3] : []))
                )
        } else {
            section.frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func keywordSection(
        _ title: String, @ViewBuilder content: () -> some View
    ) -> some View {
        VStack(alignment: .leading, spacing: CardScale.moduleGap) {
            KeywordLabel(text: title)
            content()
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func factSection(
        _ title: String, @ViewBuilder rows: () -> some View
    ) -> some View {
        keywordSection(title) {
            FactGroup(spacing: CardScale.moduleGap) {
                rows()
            }
        }
    }

    private enum FootScale {
        static let rowIndent: CGFloat = 19
        static let rowGap: CGFloat = 8
    }

    static func evidenceSummary(claims: Int, attachments: Int) -> String {
        [
            claims == 0 ? nil : claims == 1 ? "1 agent claim" : "\(claims) agent claims",
            attachments == 0 ? nil : attachments == 1 ? "1 attachment" : "\(attachments) attachments",
        ].compactMap { $0 }.joined(separator: " · ")
    }

    static func evidenceSpokenLabel(claims: Int, attachments: Int) -> String? {
        guard claims > 0 else { return nil }
        let claimsPart = claims == 1 ? "1 unverified agent claim" : "\(claims) unverified agent claims"
        let attachmentsPart =
            attachments == 0 ? nil : attachments == 1 ? "1 attachment" : "\(attachments) attachments"
        return (["Evidence", claimsPart, attachmentsPart] as [String?]).compactMap { $0 }
            .joined(separator: ", ")
    }

    static func identifiersSummary(
        _ item: Components.Schemas.AttentionItem, rows: [AttentionDisplay.BindingRow]
    ) -> String {
        let digests = rows.filter { $0.label.hasSuffix("Digest") }.count
        return [
            "item v\(item.item_version)",
            item.pr_head_sha.isEmpty ? nil : "pr head \(AttentionDisplay.shortRevision(item.pr_head_sha))",
            digests == 0 ? nil : digests == 1 ? "1 digest" : "\(digests) digests",
        ].compactMap { $0 }.joined(separator: " · ")
    }

    private func footFold<Content: View>(
        _ title: String,
        summary: String,
        spokenLabel: String? = nil,
        isExpanded: Binding<Bool>,
        unverified: UnverifiedRegister? = nil,
        spacing: CGFloat = FootScale.rowGap,
        @ViewBuilder content: @escaping () -> Content
    ) -> some View {
        SentenceDisclosure(
            label: title,
            summary: summary,
            spokenLabel: spokenLabel,
            isExpanded: isExpanded
        ) {
            VStack(alignment: .leading, spacing: spacing) {
                if let unverified {
                    UnverifiedLabel(
                        text: "Agent claims", carriesInfo: false,
                        rendersInteractiveControls: unverified.rendersInteractiveControls)
                }
                foldedUnverifiedSentence(unverified)
                content()
            }
            .padding(.leading, FootScale.rowIndent)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func factRow(_ label: String, value: String) -> some View {
        FactRow(label: label, value: value)
    }

    @ViewBuilder
    private func factRow(_ fact: AttentionDisplay.FactRow) -> some View {
        switch fact.form {
        case .plain:
            factRow(fact.label, value: fact.value)
        case .diffs(let diffs):
            FactRow(label: fact.label, value: fact.value, drawn: DiffCounts.text(diffs))
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(Text("\(fact.label): \(DiffCounts.spoken(diffs))"))
        case .posture(let posture):
            FactRow(label: fact.label, chip: StateChip(posture: posture))
        case .item(let id):
            FactLinkRow(label: fact.label, value: fact.value) { onSelectItem(id) }
        case .task(let id):
            if tasks.contains(where: { $0.task.id == id }) {
                FactLinkRow(label: fact.label, value: fact.value) { onSelectTask(id) }
            } else {
                factRow(fact.label, value: fact.value)
            }
        case .link(let url):
            FactLinkRow(label: fact.label, value: fact.value) { openURL(url) }
        case .instant(let instant):
            factRow(fact.label, value: fact.value).exactInstant(instant)
        case .prose:
            StackedFact(label: fact.label) {
                Text(fact.value)
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.ink)
            }
        case .offers(let offers):
            StackedFact(label: fact.label) {
                offerBlocks(offers)
            }
        }
    }

    private func offerBlocks(_ offers: [AttentionDisplay.FactRow.Offer]) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            ForEach(offers.indices, id: \.self) { index in
                let offer = offers[index]
                VStack(alignment: .leading, spacing: 1) {
                    Text(offer.enrollment)
                        .font(FreesideFont.monoValue)
                    Text(offer.reading)
                        .font(FreesideFont.cardBody)
                }
                .foregroundStyle(Color.ink)
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(Text("\(offer.enrollment), \(offer.reading)"))
                .accessibilityAddTraits(.isStaticText)
            }
        }
    }

    struct AttachmentRow: View {
        let label: String
        let digest: String
        var reference: AttachmentReference? = nil
        let attachments: AttachmentLoader
        let loadsAttachments: Bool
        var text: Components.Schemas.ClaimText? = nil
        var drawsTextAsSummary = false
        var rendersInteractiveControls = true
        var boxed = false
        var transcript: Transcript? = nil

        struct Transcript {
            let title: String
            let outcome: AgentTranscriptSheet.Outcome
            let workingTime: TimeInterval?
        }

        private struct OpenTranscript: Identifiable {
            let id = UUID()
            let bytes: [UInt8]
        }

        private struct AttachmentLoadIdentity: Equatable {
            let digest: String
            let availability: AttachmentReference.Availability?
        }

        @State private var showsImagePreview = false
        @State private var showsNonImagePreview = false
        @State private var nonImagePreview: NonImagePreview?
        @State private var openTranscript: OpenTranscript?
        @State private var previewRequestID: UUID?
        @State private var isDisplayingAttachment = false
        @State private var isHoveringDigest = false

        var body: some View {
            VStack(alignment: .leading, spacing: 6) {
                Text(label)
                    .font(FreesideFont.sans(.callout, weight: .semibold))
                if let text, drawsTextAsSummary {
                    DecisionSummaryText(blocks: DecisionSummaryPresentation.blocks(text))
                } else if let text {
                    claimText(text)
                        .font(FreesideFont.callout)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                } else {
                    fetchedAttachment
                        .task(
                            id: AttachmentLoadIdentity(
                                digest: digest, availability: reference?.availability)
                        ) {
                            guard loadsAttachments else { return }
                            if let reference {
                                await attachments.load(digest, reference: reference)
                            } else {
                                await attachments.load(digest)
                            }
                        }
                    if let reference {
                        metadataCaption(reference)
                    }
                }
                digestCaption
            }
            .padding(.vertical, boxed ? 8 : 0)
            .padding(.horizontal, boxed ? 10 : 0)
            .overlay {
                if boxed {
                    RoundedRectangle(cornerRadius: 6).strokeBorder(Color.itemBorder, lineWidth: 1)
                }
            }
            .onAppear {
                guard rendersInteractiveControls else { return }
                isDisplayingAttachment = true
                attachments.beginDisplaying(digest)
            }
            .onChange(of: digest) { oldDigest, newDigest in
                previewRequestID = nil
                nonImagePreview = nil
                openTranscript = nil
                showsImagePreview = false
                showsNonImagePreview = false
                guard rendersInteractiveControls, isDisplayingAttachment else { return }
                attachments.endDisplaying(oldDigest)
                attachments.beginDisplaying(newDigest)
            }
            .onDisappear {
                previewRequestID = nil
                nonImagePreview = nil
                openTranscript = nil
                showsImagePreview = false
                showsNonImagePreview = false
                guard rendersInteractiveControls, isDisplayingAttachment else { return }
                isDisplayingAttachment = false
                attachments.endDisplaying(digest)
            }
        }

        private func claimText(_ text: Components.Schemas.ClaimText) -> Text {
            switch text.media_type {
            case .text_sol_plain, .unknown:
                return Text(text.content)
            case .text_sol_markdown:
                let attributed = try? AttributedString(
                    markdown: text.content,
                    options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace))
                return Text(attributed ?? AttributedString(text.content))
            }
        }

        @ViewBuilder
        private var fetchedAttachment: some View {
            switch attachments.phase(for: digest) {
            case .image(let image):
                if rendersInteractiveControls {
                    Button {
                        showsImagePreview = true
                    } label: {
                        platformImage(image)
                            .resizable()
                            .scaledToFit()
                            .frame(maxWidth: 320, alignment: .leading)
                            .clipShape(RoundedRectangle(cornerRadius: 6))
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel("Open \(label) attachment image")
                    .sheet(isPresented: $showsImagePreview) {
                        ZoomableAttachmentSheet(label: label, image: image)
                    }
                } else {
                    platformImage(image)
                        .resizable()
                        .scaledToFit()
                        .frame(maxWidth: 320, alignment: .leading)
                        .clipShape(RoundedRectangle(cornerRadius: 6))
                }
            case .notImage(let bytes, let observedByteCount):
                VStack(alignment: .leading, spacing: 6) {
                    Label("Not an image", systemImage: "doc")
                        .accessibilityElement(children: .ignore)
                        .accessibilityAddTraits(.isStaticText)
                        .accessibilityLabel("\(label) attachment, not an image")
                    Text(byteCount(observedByteCount))
                        .foregroundStyle(Color.inkDim)
                    if rendersInteractiveControls {
                        Button("Open attachment") { openNonImage(bytes) }
                    } else {
                        Label("Open attachment", systemImage: "arrow.up.forward.app")
                    }
                }
                .font(FreesideFont.attachmentState())
                .sheet(
                    isPresented: $showsNonImagePreview,
                    onDismiss: { nonImagePreview = nil },
                    content: {
                        if let nonImagePreview {
                            NonImageAttachmentSheet(label: label, preview: nonImagePreview)
                        }
                    }
                )
                .sheet(item: $openTranscript) { opened in
                    if let transcript {
                        AgentTranscriptSheet(
                            digest: digest, bytes: opened.bytes,
                            mediaType: reference?.mediaType ?? "application/jsonl",
                            title: transcript.title, outcome: transcript.outcome,
                            workingTime: transcript.workingTime)
                    }
                }
            case .unavailable:
                VStack(alignment: .leading, spacing: 4) {
                    Label("No bytes available", systemImage: "photo.badge.exclamationmark")
                        .font(FreesideFont.attachmentState(emphasized: true))
                    Text("The daemon reports the attachment bytes are not available")
                        .font(FreesideFont.attachmentState())
                }
                .padding(10)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(Color.waxWash, in: RoundedRectangle(cornerRadius: 8))
                .accessibilityElement(children: .combine)
                .accessibilityLabel(
                    "\(label) attachment has no bytes available. The daemon reports the attachment bytes are not available"
                )
            case .fetchFailed:
                VStack(alignment: .leading, spacing: 6) {
                    Label("Couldn't load", systemImage: "arrow.clockwise.circle")
                        .font(FreesideFont.attachmentState(emphasized: true))
                    Text("The fetch failed. Try again.")
                        .font(FreesideFont.attachmentState())
                    if rendersInteractiveControls, loadsAttachments {
                        Button("Retry") { retryFetch() }
                            .buttonStyle(.bordered)
                            .controlSize(.small)
                            .font(FreesideFont.attachmentState())
                            .accessibilityLabel("Retry loading \(label) attachment")
                    }
                }
                .padding(10)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(Color.waxWash, in: RoundedRectangle(cornerRadius: 8))
                .accessibilityElement(children: .combine)
                .accessibilityLabel(
                    "\(label) attachment failed to load. The fetch failed. Try again."
                )
            case .tooLarge(let reason):
                VStack(alignment: .leading, spacing: 4) {
                    VStack(alignment: .leading, spacing: 4) {
                        Label("Too large here", systemImage: "arrow.up.left.and.arrow.down.right")
                            .font(FreesideFont.attachmentState(emphasized: true))
                        switch reason {
                        case .download(let bytesSeenAtLeast, _):
                            Text("At least \(byteCount(bytesSeenAtLeast))")
                        case .image(let width, let height, _),
                            .imageBudget(let width, let height, _):
                            Text("\(width) × \(height) pixels")
                        }
                        #if os(iOS)
                            Text(iOSTooLargeRecovery(reason))
                        #elseif os(macOS)
                            switch reason {
                            case .download(_, let limit):
                                Text("Exceeds the \(byteCount(limit)) inline preview limit")
                            case .image(_, _, let pixelLimit):
                                Text("Exceeds the \(pixelLimit.formatted())-pixel inline preview limit")
                            case .imageBudget(_, _, let pixelLimit):
                                Text(
                                    "Would exceed the \(pixelLimit.formatted())-pixel active inline image budget"
                                )
                            }
                        #endif
                    }
                    .accessibilityElement(children: .combine)
                    .accessibilityLabel(tooLargeAccessibilityLabel(reason))

                    if case .imageBudget = reason,
                        rendersInteractiveControls,
                        loadsAttachments
                    {
                        Button("Load this image") {
                            Task { await attachments.loadReplacingRetainedImages(digest) }
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                        .accessibilityLabel(
                            "Load \(label) attachment image, replacing retained images if needed")
                    }
                }
                .font(FreesideFont.attachmentState())
                .foregroundStyle(Color.inkDim)
            case .loading, nil:
                HStack(spacing: 8) {
                    if rendersInteractiveControls {
                        ProgressView()
                            .controlSize(.small)
                    } else {
                        Image(systemName: "arrow.triangle.2.circlepath")
                    }
                    Text("fetching by digest…")
                }
                .font(FreesideFont.attachmentState())
                .foregroundStyle(Color.inkDim)
                .accessibilityElement(children: .combine)
                .accessibilityLabel("\(label) attachment loading")
            }
        }

        private func metadataCaption(_ reference: AttachmentReference) -> some View {
            Text("\(reference.mediaType) · \(byteCount(reference.sizeBytes))")
                .font(FreesideFont.attachmentFact)
                .foregroundStyle(Color.inkDim)
                .lineLimit(1)
                .textSelection(.enabled)
                .accessibilityElement(children: .ignore)
                .accessibilityAddTraits(.isStaticText)
                .accessibilityLabel(
                    "\(label): \(reference.mediaType), \(byteCount(reference.sizeBytes))"
                )
        }

        @ViewBuilder private var digestCaption: some View {
            let caption = HStack(spacing: 8) {
                Text("Digest \(digest)")
                    .font(FreesideFont.attachmentFact)
                    .foregroundStyle(Color.inkDim)
                    .lineLimit(1)
                    .truncationMode(.middle)
                    .textSelection(.enabled)
                Spacer(minLength: 0)
                if rendersInteractiveControls {
                    Button(action: copyDigest) {
                        Image(systemName: "doc.on.doc")
                    }
                    .buttonStyle(.borderless)
                    .help("Copy digest")
                    .accessibilityLabel("Copy \(label) attachment digest")
                    .opacity(isHoveringDigest ? 1 : 0)
                }
            }
            if rendersInteractiveControls {
                caption
                    .contentShape(Rectangle())
                    .onHover { isHoveringDigest = $0 }
                    .contextMenu {
                        Button("Copy digest", action: copyDigest)
                    }
            } else {
                caption
            }
        }

        private func copyDigest() {
            #if os(iOS)
                UIPasteboard.general.string = digest
            #elseif os(macOS)
                NSPasteboard.general.clearContents()
                NSPasteboard.general.setString(digest, forType: .string)
            #endif
        }

        private func retryFetch() {
            let requestedDigest = digest
            let reference = reference
            Task {
                if let reference {
                    await attachments.load(requestedDigest, reference: reference)
                } else {
                    await attachments.load(requestedDigest)
                }
            }
        }

        private func openNonImage(_ bytes: Data?) {
            if let bytes {
                previewRequestID = nil
                present(bytes)
                return
            }
            let requestID = UUID()
            let requestedDigest = digest
            previewRequestID = requestID
            Task {
                guard
                    let loadedBytes = await attachments.nonImageBytes(for: requestedDigest),
                    previewRequestID == requestID
                else { return }
                previewRequestID = nil
                present(loadedBytes)
            }
        }

        private func present(_ bytes: Data) {
            if transcript != nil {
                openTranscript = OpenTranscript(bytes: Array(bytes))
            } else {
                nonImagePreview = NonImagePreview(bytes: bytes)
                showsNonImagePreview = true
            }
        }

        private func byteCount(_ count: Int) -> String {
            ByteCountFormatter.string(fromByteCount: Int64(count), countStyle: .file)
        }

        private func tooLargeAccessibilityLabel(
            _ reason: AttachmentLoader.Phase.TooLargeReason
        ) -> String {
            let size: String
            switch reason {
            case .download(let bytesSeenAtLeast, _):
                size = "at least \(byteCount(bytesSeenAtLeast))"
            case .image(let width, let height, _),
                .imageBudget(let width, let height, _):
                size = "\(width) by \(height) pixels"
            }
            #if os(iOS)
                return "\(label) attachment too large here, \(size). \(iOSTooLargeRecovery(reason))"
            #elseif os(macOS)
                let boundary: String
                switch reason {
                case .download(_, let byteLimit):
                    boundary =
                        "exceeding the \(byteCount(byteLimit)) inline preview limit"
                case .image(_, _, let pixelLimit):
                    boundary =
                        "exceeding the \(pixelLimit.formatted())-pixel inline preview limit"
                case .imageBudget(_, _, let pixelLimit):
                    boundary =
                        "exceeding the \(pixelLimit.formatted())-pixel active inline image budget"
                }
                return "\(label) attachment too large here, \(size), \(boundary)"
            #endif
        }

        #if os(iOS)
            private func iOSTooLargeRecovery(
                _ reason: AttachmentLoader.Phase.TooLargeReason
            ) -> String {
                AttachmentLoader.macOSCanPreview(reason)
                    ? "Open on the Mac"
                    : "Too large to preview on the Mac"
            }
        #endif

        private func platformImage(_ image: PlatformImage) -> Image {
            #if canImport(UIKit)
                Image(uiImage: image)
            #elseif canImport(AppKit)
                Image(nsImage: image)
            #endif
        }
    }

    struct NonImagePreview: Equatable {
        static let textByteLimit = 64 << 10

        let byteCount: Int
        let text: String?
        let isTruncated: Bool

        init(bytes: Data) {
            byteCount = bytes.count
            var prefix = Data(bytes.prefix(Self.textByteLimit))
            var decoded = String(data: prefix, encoding: .utf8)
            if decoded == nil, bytes.count > prefix.count {
                for _ in 0..<3 where decoded == nil && !prefix.isEmpty {
                    prefix.removeLast()
                    decoded = String(data: prefix, encoding: .utf8)
                }
            }
            text = decoded
            isTruncated = bytes.count > prefix.count
        }
    }

    private struct ZoomableAttachmentSheet: View {
        let label: String
        let image: PlatformImage
        @Environment(\.dismiss) private var dismiss
        @State private var scale: CGFloat = 1
        @State private var committedScale: CGFloat = 1
        @State private var offset: CGSize = .zero
        @State private var committedOffset: CGSize = .zero

        var body: some View {
            VStack(spacing: 0) {
                FreesideSheetHeader(ask: label)
                GeometryReader { _ in
                    platformImage(image)
                        .resizable()
                        .scaledToFit()
                        .scaleEffect(scale)
                        .offset(offset)
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                        .contentShape(Rectangle())
                        .gesture(zoomAndPan)
                        .accessibilityLabel("\(label) attachment preview")
                }
                .background(Color.ground)
                FreesideSheetActionRow.done { dismiss() }
            }
            .background(Color.ground2)
            .freesideSheetPresentation()
            #if os(macOS)
                .frame(
                    minWidth: 480, idealWidth: 720,
                    minHeight: 360, idealHeight: 600)
            #endif
        }

        private var zoomAndPan: some Gesture {
            SimultaneousGesture(
                MagnifyGesture()
                    .onChanged { value in
                        scale = min(max(committedScale * value.magnification, 1), 6)
                    }
                    .onEnded { _ in
                        committedScale = scale
                        if scale == 1 {
                            offset = .zero
                            committedOffset = .zero
                        }
                    },
                DragGesture()
                    .onChanged { value in
                        guard scale > 1 else { return }
                        offset = CGSize(
                            width: committedOffset.width + value.translation.width,
                            height: committedOffset.height + value.translation.height)
                    }
                    .onEnded { _ in committedOffset = offset }
            )
        }

        private func platformImage(_ image: PlatformImage) -> Image {
            #if os(iOS)
                Image(uiImage: image)
            #elseif os(macOS)
                Image(nsImage: image)
            #endif
        }
    }

    struct NonImageAttachmentSheet: View {
        let label: String
        let preview: NonImagePreview
        var rendersScrollableContent = true
        @Environment(\.dismiss) private var dismiss

        var body: some View {
            VStack(spacing: 0) {
                FreesideSheetHeader(ask: label)
                Group {
                    if let text = preview.text {
                        VStack(alignment: .leading, spacing: 8) {
                            if preview.isTruncated {
                                Text(
                                    "Showing the first \(byteCount(NonImagePreview.textByteLimit)) of \(byteCount(preview.byteCount))"
                                )
                                .font(FreesideFont.caption)
                                .foregroundStyle(Color.inkDim)
                                .padding(.horizontal)
                            }
                            if rendersScrollableContent {
                                ScrollView {
                                    previewText(text)
                                }
                            } else {
                                previewText(text)
                            }
                        }
                    } else {
                        UnavailableStateView(
                            glyph: .inbox, title: "Preview unavailable",
                            description: "This \(byteCount(preview.byteCount)) attachment is not text.")
                    }
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                FreesideSheetActionRow.done { dismiss() }
            }
            .background(Color.ground2)
            .freesideSheetPresentation()
            #if os(macOS)
                .frame(
                    minWidth: 480, idealWidth: 720,
                    minHeight: 360, idealHeight: 600)
            #endif
        }

        private func previewText(_ text: String) -> some View {
            Text(text)
                .font(.system(.body, design: .monospaced))
                .textSelection(.enabled)
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding()
        }

        private func byteCount(_ count: Int) -> String {
            ByteCountFormatter.string(fromByteCount: Int64(count), countStyle: .file)
        }
    }

    private struct RetryableReceipt: View {
        @Binding var isExpanded: Bool
        let failureMessage: String?
        let isUnsent: Bool

        var body: some View {
            VStack(alignment: .leading, spacing: 8) {
                Notice(
                    tone: .accent, keyword: "Unconfirmed",
                    sentence: isUnsent
                        ? "An attachment didn't upload. Nothing was sent."
                        : "The daemon did not answer. Nothing is assumed."
                )
                .accessibilityElement(children: .combine)
                SentenceDisclosure(label: "What Happened", isExpanded: $isExpanded) {
                    VStack(alignment: .leading, spacing: 8) {
                        Text(
                            isUnsent
                                ? "Retry uploads the attachments again and sends the same message."
                                : "The decision may already be recorded. Retry resends the same command and returns the original result."
                        )
                        if let failureMessage {
                            Text(failureMessage)
                        }
                    }
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
            .textSelection(.enabled)
        }
    }

    private func receipt(_ tone: Notice.Tone, _ keyword: String, _ sentence: String) -> some View {
        Notice(tone: tone, keyword: keyword, sentence: sentence)
            .textSelection(.enabled)
            .accessibilityElement(children: .combine)
    }

    @ViewBuilder
    private func actions(
        _ item: Components.Schemas.AttentionItem,
        stackedLayout: Bool,
        accessibilityLayout: Bool,
        includesReviewing: Bool
    ) -> some View {
        let ranking = actionRanking(item)
        let controlGap = CardScale.controlGap
        let filledAction = DecisionCardComposition.filledAction(
            for: item, ranking: ranking, holdsPick: holdsPick(item))
        let filled = filledAction.flatMap(ranking.principal.firstIndex(of:))
        VStack(alignment: .leading, spacing: controlGap) {
            if (ranking.principal + ranking.overflow).contains(.accept_recommended_route),
                let scope = findingAcceptanceScope(.accept_recommended_route, item: item)
            {
                Text(scope)
                    .font(FreesideFont.callout)
                    .foregroundStyle(Color.ink)
                    .fixedSize(horizontal: false, vertical: true)
            }

            if (ranking.principal + ranking.overflow).contains(where: Self.answersQuestion),
                let progress = questionPickProgress(item)
            {
                questionPickProgressLine(progress)
            }

            if !ranking.principal.isEmpty {
                if stackedLayout {
                    VStack(alignment: .leading, spacing: controlGap) {
                        ForEach(Array(ranking.principal.enumerated()), id: \.offset) { index, action in
                            actionButton(action, item: item, tone: index == filled ? .primary : .secondary)
                        }
                    }
                } else {
                    HStack(alignment: .top, spacing: controlGap) {
                        ForEach(Array(ranking.principal.enumerated()), id: \.offset) { index, action in
                            actionButton(action, item: item, tone: index == filled ? .primary : .secondary)
                        }
                    }
                }
            }

            if includesReviewing, let reviewing = ranking.reviewing {
                reviewingActionRow(
                    reviewing,
                    item: item,
                    tone: filledAction == reviewing ? .primary : .secondary,
                    accessibilityLayout: accessibilityLayout)
            }

            overflowMenu(ranking.overflow, item: item)

            if ranking.notDecidableHere {
                receipt(
                    .accent, "Unsupported",
                    "This decision needs a written answer, and this build cannot carry one. Nothing is blocked by opening it; the item stays open until answered."
                )
                .onAppear { model.emitNotDecidableHereShown() }
            }

            if showsValidationProgress && model.validation == .pending {
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small).tint(.waterText)
                    Text("Validating current state…")
                        .font(FreesideFont.trailingSummary)
                        .foregroundStyle(Color.inkFaint)
                }
            }
        }
    }

    @ViewBuilder
    private func reviewingAction(
        _ item: Components.Schemas.AttentionItem,
        accessibilityLayout: Bool
    ) -> some View {
        let ranking = actionRanking(item)
        if let reviewing = ranking.reviewing {
            reviewingActionRow(
                reviewing,
                item: item,
                tone: DecisionCardComposition.filledAction(
                    for: item, ranking: ranking, holdsPick: holdsPick(item)) == reviewing
                    ? .primary : .secondary,
                accessibilityLayout: accessibilityLayout)
        }
    }

    @ViewBuilder
    private func reviewingActionRow(
        _ reviewing: Components.Schemas.Action,
        item: Components.Schemas.AttentionItem,
        tone: FreesideActionButtonStyle.Tone,
        accessibilityLayout: Bool
    ) -> some View {
        if reviewing == .open_pr,
            let link = DecisionCardComposition.copyablePullRequestLink(item)
        {
            if accessibilityLayout {
                VStack(alignment: .leading, spacing: CardScale.controlGap) {
                    actionButton(reviewing, item: item, tone: tone)
                    PullRequestLinkCopyButton(link: link, expands: true)
                }
            } else {
                HStack(spacing: CardScale.controlGap) {
                    actionButton(reviewing, item: item, tone: tone)
                    PullRequestLinkCopyButton(link: link, expands: false)
                }
            }
        } else {
            actionButton(reviewing, item: item, tone: tone)
        }
    }

    private func actionRanking(
        _ item: Components.Schemas.AttentionItem
    ) -> DecisionActionRanking {
        let composition = DecisionCardComposition.forType(item._type)
        return DecisionActionRanking(
            requested: item.requested_decision,
            recommendedAction: DecisionRecommendationPresentation.of(item)?.action,
            reservesRecommendedAction: composition.modules.contains(.recommendation),
            servedActions: model.actionSurface?.actions,
            alsoOverflowing: DecisionCardComposition.overflowActions(for: item._type))
    }

    @ViewBuilder
    private func overflowMenu(
        _ actions: [Components.Schemas.Action],
        item: Components.Schemas.AttentionItem
    ) -> some View {
        if !actions.isEmpty {
            let ordinary = actions.filter {
                AttentionDisplay.confirmationConsequence($0, for: item) == nil
            }
            let consequential = actions.filter {
                AttentionDisplay.confirmationConsequence($0, for: item) != nil
            }
            Menu {
                ForEach(Array(ordinary.enumerated()), id: \.offset) { _, action in
                    Button {
                        trigger(action, item: item)
                    } label: {
                        actionLabel(action, item: item)
                    }
                }
                if !ordinary.isEmpty, !consequential.isEmpty {
                    Divider()
                }
                ForEach(Array(consequential.enumerated()), id: \.offset) { _, action in
                    Button(role: .destructive) {
                        trigger(action, item: item)
                    } label: {
                        actionLabel(action, item: item)
                    }
                }
            } label: {
                Text("More Actions \u{25BE}")
            }
            .menuStyle(.button)
            .buttonStyle(FreesideActionButtonStyle(tone: .tertiary))
            .disabled(!model.actionsEnabled)
            .textSelection(.disabled)
            .accessibilityLabel("More decision actions")
            .frame(maxWidth: .infinity, alignment: .center)
        }
    }

    private func actionButton(
        _ action: Components.Schemas.Action,
        item: Components.Schemas.AttentionItem,
        tone: FreesideActionButtonStyle.Tone,
        showsIcon: Bool = true
    ) -> some View {
        Button {
            trigger(action, item: item)
        } label: {
            HStack {
                actionLabel(action, item: item, showsIcon: showsIcon)
                if model.phase == .submitting(action) {
                    ProgressView().controlSize(.small)
                }
            }
            .frame(maxWidth: .infinity)
        }
        .buttonStyle(FreesideActionButtonStyle(tone: tone))
        .disabled(
            !model.actionsEnabled || !model.isSubmittable(action)
                || !actionInputReady(action, item: item)
        )
        .accessibilityHint(
            Self.answersQuestion(action) ? questionPickProgress(item)?.prompt ?? "" : "")
    }

    private static func answersQuestion(_ action: Components.Schemas.Action) -> Bool {
        action == .answer_and_retry || action == .answer_without_retry
    }

    @ViewBuilder
    private func actionLabel(
        _ action: Components.Schemas.Action,
        item: Components.Schemas.AttentionItem,
        showsIcon: Bool = true
    ) -> some View {
        let label = actionLabelText(action, item: item)
        if showsIcon, let systemImage = AttentionDisplay.systemImage(action) {
            Label(label, systemImage: systemImage)
        } else {
            Text(label)
        }
    }

    private func actionLabelText(
        _ action: Components.Schemas.Action,
        item: Components.Schemas.AttentionItem
    ) -> String {
        guard action == .adjudicate_findings,
            let findings = item.review_dispute?.value1.findings, !findings.isEmpty
        else { return AttentionDisplay.label(action, for: item) }
        return AttentionDisplay.applyFindingRoutesLabel(
            selected: Self.decidedFindingRoutes(findings, selections: alternativeSelections), of: findings.count)
    }

    private var canPresentLaunchComposer: Bool {
        guard let launchComposer, let item = model.snapshot?.item else { return false }
        return DecisionLaunchComposerGate.canPresent(
            launchComposer.action,
            requested: item.requested_decision,
            unavailable: actionRanking(item).unavailable,
            actionsEnabled: model.actionsEnabled,
            isSubmittable: model.isSubmittable(launchComposer.action))
    }

    private func presentLaunchComposerIfReady() {
        guard canPresentLaunchComposer, let launchComposer, let item = model.snapshot?.item
        else { return }
        trigger(launchComposer.action, item: item)
        onConsumeLaunchComposer()
    }

    private func trigger(
        _ action: Components.Schemas.Action,
        item: Components.Schemas.AttentionItem
    ) {
        if AttentionDisplay.confirmationConsequence(action, for: item) != nil {
            guard let snapshot = model.snapshot,
                snapshot.item.id == item.id,
                snapshot.item.item_version == item.item_version
            else { return }
            pendingConfirmation = PendingConfirmation(
                action: action,
                reviewedSnapshot: snapshot)
        } else {
            perform(action, item: item)
        }
    }

    private func perform(
        _ action: Components.Schemas.Action,
        item: Components.Schemas.AttentionItem?
    ) {
        switch action {
        case .inspect_trust_failure:
            actionDetailsRevealRequest = .init(itemID: itemID, nonce: UUID())
        case .discuss:
            messageEditor = .discuss
        case .request_changes:
            messageEditor = .requestChanges
        case .answer_and_retry:
            messageEditor = .answerAndRetry
        case .answer_without_retry:
            messageEditor = .answerWithoutRetry
        case .return_to_agent:
            messageEditor = .returnToAgent
        case .start_with_changes:
            proposalEditor = .revision
        case .approve_with_changes:
            proposalEditor = .effectRevision
        case .snooze:
            proposalEditor = .snooze
        case .choose_alternative_route:
            guard let binding = item?.finding_adjudication?.value1 else { return }
            Task { await model.submitFindingAlternatives(selectedAlternatives(binding)) }
        case .adjudicate_findings:
            guard let findings = item?.review_dispute?.value1.findings else { return }
            Task { await model.submitFindingRoutes(selectedFindingRoutes(findings)) }
        case .retry_with_capabilities:
            capabilityRetrySnapshot = model.snapshot
        case .retry_with_alternate_agent:
            alternateAgentRetrySnapshot = model.snapshot
        default:
            Task { await model.submit(action) }
        }
    }

    #if os(macOS)
        private var focusedDecisionCommandActions: FocusedDecisionCommandActions {
            FocusedDecisionCommandActions(
                canTakeRecommendation: canTakeRecommendation,
                takeRecommendation: takeRecommendationFromKeyboard,
                cancelPendingAction: cancelPendingAction)
        }

        private func takeRecommendationOnReturn() -> KeyPress.Result {
            guard canTakeRecommendation else { return .ignored }
            takeRecommendationFromKeyboard()
            return .handled
        }

        private var canTakeRecommendation: Bool {
            guard let item = model.snapshot?.item else { return false }
            let recommendation = DecisionRecommendationPresentation.of(item)
            let ranking = actionRanking(item)
            return DecisionKeyboardGate.canTakeRecommendation(
                rankedRecommendation: ranking.recommended,
                presentedRecommendation: recommendation?.action,
                recommendationHoldsFill: DecisionCardComposition.recommendationIsFilled(
                    for: item, ranking: ranking, holdsPick: holdsPick(item)),
                actionsEnabled: model.actionsEnabled,
                isSubmittable: recommendation.map { model.isSubmittable($0.action) } ?? false,
                inputIsReady: recommendation.map {
                    actionInputReady($0.action, item: item)
                } ?? false)
        }

        private func takeRecommendationFromKeyboard() {
            guard let item = model.snapshot?.item,
                let recommendation = DecisionRecommendationPresentation.of(item),
                canTakeRecommendation
            else { return }
            trigger(recommendation.action, item: item)
        }

        private func cancelPendingAction() {
            proposalEditor = nil
            messageEditor = nil
            pendingConfirmation = nil
            capabilityRetrySnapshot = nil
            alternateAgentRetrySnapshot = nil
        }
    #endif
}

func screenshotMetricBase(
    _ value: CGFloat,
    relativeTo style: Font.TextStyle
) -> CGFloat {
    #if os(macOS)
        guard FreesideFont.screenshotDynamicTypeSize != nil else { return value }
        let defaultSize = FreesideFont.$screenshotDynamicTypeSize.withValue(.large) {
            FreesideFont.size(of: style)
        }
        return value * FreesideFont.size(of: style) / defaultSize
    #else
        return value
    #endif
}

struct TaskProposalRevisionSheet: View {
    private static var header: FreesideSheetHeader {
        FreesideSheetHeader(eyebrow: "Start with changes", ask: "What should change before it starts?")
    }

    @Environment(\.dismiss) private var dismiss
    @State private var expectedCostText: String
    @State private var componentCount: Int
    @State private var touchesControlPlane: Bool
    @State private var isSubmitting = false
    private let originalFacts: Components.Schemas.TaskProposalFactsSnapshot
    let submit: (Components.Schemas.TaskProposalRevisionInput) async -> Bool

    init(
        facts: Components.Schemas.TaskProposalFactsSnapshot,
        submit: @escaping (Components.Schemas.TaskProposalRevisionInput) async -> Bool
    ) {
        _expectedCostText = State(initialValue: String(facts.expected_cost_units))
        _componentCount = State(initialValue: facts.scope.component_count)
        _touchesControlPlane = State(initialValue: facts.scope.touches_control_plane)
        originalFacts = facts
        self.submit = submit
    }

    private var revision: Components.Schemas.TaskProposalRevisionInput? {
        guard let expectedCost = DecisionDetailView.parseExpectedCost(expectedCostText) else {
            return nil
        }
        return DecisionDetailView.taskProposalRevision(
            from: originalFacts,
            expectedCost: expectedCost,
            componentCount: componentCount,
            touchesControlPlane: touchesControlPlane)
    }

    var body: some View {
        VStack(spacing: 0) {
            Self.header
            Form {
                LabeledContent("Intent", value: "Implement subject")
                    .listRowBackground(Color.ground2)
                LabeledContent("Expected cost (units)") {
                    expectedCostField
                }
                .listRowBackground(Color.ground2)
                Stepper("Components: \(componentCount)", value: $componentCount, in: 1...32)
                    .listRowBackground(Color.ground2)
                LabeledContent(
                    "Declared paths", value: "\(originalFacts.scope.declared_path_count)"
                )
                .listRowBackground(Color.ground2)
                Toggle("Touches control plane", isOn: $touchesControlPlane)
                    .listRowBackground(Color.ground2)
            }
            .formStyle(.grouped)
            .font(FreesideFont.body)
            .foregroundStyle(Color.ink)
            .tint(.accentText)
            .scrollContentBackground(.hidden)

            FreesideSheetActionRow(
                submitLabel: "Submit",
                isSubmitEnabled: revision != nil && !isSubmitting,
                submit: performSubmit,
                cancel: { dismiss() })
        }
        .background(Color.ground)
        .freesideSheetPresentation()
        .frame(minWidth: 380, minHeight: 280)
    }

    private func performSubmit() {
        guard !isSubmitting, let revision else { return }
        isSubmitting = true
        Task {
            let didClaimCommand = await submit(revision)
            isSubmitting = false
            if didClaimCommand {
                dismiss()
            }
        }
    }

    func screenshotContent() -> some View {
        VStack(alignment: .leading, spacing: 0) {
            Self.header
            VStack(alignment: .leading, spacing: 18) {
                VStack(alignment: .leading, spacing: 8) {
                    KeywordLabel(text: "Intent")
                    Text("Implement subject")
                    Divider()
                    KeywordLabel(text: "Expected cost")
                    Text("\(expectedCostText) units")
                    Divider()
                    KeywordLabel(text: "Components")
                    Text("\(componentCount)")
                    Divider()
                    KeywordLabel(text: "Declared paths")
                    Text("\(originalFacts.scope.declared_path_count)")
                    Divider()
                    KeywordLabel(text: "Touches control plane")
                    Text(touchesControlPlane ? "Yes" : "No")
                }
                .font(FreesideFont.body)
                .padding(14)
                .freesideCard()
                Text("Expected cost must be a whole number from 1 to 1,000,000 units.")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            }
            .padding(.horizontal, 16)
            .padding(.bottom, 16)
            FreesideSheetActionRow(
                submitLabel: "Submit",
                isSubmitEnabled: revision != nil,
                submit: {}, cancel: {})
        }
        .frame(maxWidth: 560, alignment: .leading)
        .foregroundStyle(Color.ink)
        .background(Color.ground)
    }

    @ViewBuilder private var expectedCostField: some View {
        let field = TextField("Expected cost", text: $expectedCostText)
            .labelsHidden()
            .accessibilityLabel("Expected cost")
            .multilineTextAlignment(.trailing)

        #if os(iOS)
            field.keyboardType(.numberPad)
        #else
            field
        #endif
    }
}

struct EffectProposalRevisionSheet: View {
    private static var header: FreesideSheetHeader {
        FreesideSheetHeader(eyebrow: "Approve with changes", ask: "Should merging close the issue?")
    }

    @Environment(\.dismiss) private var dismiss
    @State private var resolves: Bool
    @State private var isSubmitting = false
    private let originalFacts: Components.Schemas.EffectProposalFactsSnapshot
    let submit: (Components.Schemas.EffectProposalRevisionInput) async -> Bool

    init(
        facts: Components.Schemas.EffectProposalFactsSnapshot,
        submit: @escaping (Components.Schemas.EffectProposalRevisionInput) async -> Bool
    ) {
        _resolves = State(initialValue: facts.source_issue_closure?.value1.resolves ?? false)
        originalFacts = facts
        self.submit = submit
    }

    private var toggleTitle: String {
        guard let closure = originalFacts.source_issue_closure?.value1 else {
            return "Close the issue when this PR merges"
        }
        return "Close #\(closure.target.issue_number) when this PR merges"
    }

    private var revision: Components.Schemas.EffectProposalRevisionInput? {
        DecisionDetailView.effectProposalRevision(from: originalFacts, resolves: resolves)
    }

    var body: some View {
        VStack(spacing: 0) {
            Self.header
            Form {
                Toggle(toggleTitle, isOn: $resolves)
                    .listRowBackground(Color.ground2)
            }
            .formStyle(.grouped)
            .font(FreesideFont.body)
            .foregroundStyle(Color.ink)
            .tint(.accentText)
            .scrollContentBackground(.hidden)

            FreesideSheetActionRow(
                submitLabel: "Approve",
                isSubmitEnabled: revision != nil && !isSubmitting,
                submit: performSubmit,
                cancel: { dismiss() })
        }
        .background(Color.ground)
        .freesideSheetPresentation()
        .frame(minWidth: 380, minHeight: 220)
    }

    private func performSubmit() {
        guard !isSubmitting, let revision else { return }
        isSubmitting = true
        Task {
            let didClaimCommand = await submit(revision)
            isSubmitting = false
            if didClaimCommand {
                dismiss()
            }
        }
    }

    func screenshotContent() -> some View {
        VStack(alignment: .leading, spacing: 0) {
            Self.header
            VStack(alignment: .leading, spacing: 18) {
                VStack(alignment: .leading, spacing: 8) {
                    KeywordLabel(text: "On merge")
                    Text(resolves ? "Closes the issue" : "Doesn't close the issue")
                    Divider()
                    Text(toggleTitle)
                }
                .font(FreesideFont.body)
                .padding(14)
                .freesideCard()
                Text("Approving with changes flips only whether the pull request closes the issue.")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            }
            .padding(.horizontal, 16)
            .padding(.bottom, 16)
            FreesideSheetActionRow(
                submitLabel: "Approve",
                isSubmitEnabled: revision != nil,
                submit: {}, cancel: {})
        }
        .frame(maxWidth: 560, alignment: .leading)
        .foregroundStyle(Color.ink)
        .background(Color.ground)
    }
}

struct TaskProposalSnoozeSheet: View {
    private static var header: FreesideSheetHeader {
        FreesideSheetHeader(eyebrow: "Snooze proposal", ask: "When should this proposal return?")
    }

    @Environment(\.dismiss) private var dismiss
    @State private var until: Date
    @State private var isSubmitting = false
    private let now: Date
    private let screenshotTimeZone: TimeZone
    let submit: (Date) async -> Bool

    init(
        now: Date = Date(),
        screenshotTimeZone: TimeZone = .current,
        submit: @escaping (Date) async -> Bool
    ) {
        self.now = now
        _until = State(initialValue: now.addingTimeInterval(60 * 60))
        self.screenshotTimeZone = screenshotTimeZone
        self.submit = submit
    }

    static func isValidSnooze(until: Date, now: Date) -> Bool {
        until > now
    }

    private var formattedScreenshotUntil: String {
        let formatter = DateFormatter()
        formatter.dateStyle = .medium
        formatter.timeStyle = .short
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.timeZone = screenshotTimeZone
        return formatter.string(from: until)
    }

    var body: some View {
        VStack(spacing: 0) {
            Self.header
            Form {
                DatePicker(
                    "Snooze until", selection: $until, in: now...,
                    displayedComponents: [.date, .hourAndMinute]
                )
                .listRowBackground(Color.ground2)
            }
            .formStyle(.grouped)
            .font(FreesideFont.body)
            .foregroundStyle(Color.ink)
            .tint(.accentText)
            .scrollContentBackground(.hidden)

            FreesideSheetActionRow(
                submitLabel: "Snooze",
                isSubmitEnabled: Self.isValidSnooze(until: until, now: Date()) && !isSubmitting,
                submit: performSubmit,
                cancel: { dismiss() })
        }
        .background(Color.ground)
        .freesideSheetPresentation()
        .frame(minWidth: 380, minHeight: 220)
    }

    private func performSubmit() {
        guard !isSubmitting, Self.isValidSnooze(until: until, now: Date()) else { return }
        let chosenUntil = until
        isSubmitting = true
        Task {
            let didClaimCommand = await submit(chosenUntil)
            isSubmitting = false
            if didClaimCommand {
                dismiss()
            }
        }
    }

    func screenshotContent() -> some View {
        VStack(alignment: .leading, spacing: 0) {
            Self.header
            VStack(alignment: .leading, spacing: 18) {
                VStack(alignment: .leading, spacing: 8) {
                    KeywordLabel(text: "Snooze until")
                    Text(formattedScreenshotUntil)
                }
                .font(FreesideFont.body)
                .padding(14)
                .freesideCard()
                Text("The proposal becomes active again at this date or time.")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            }
            .padding(.horizontal, 16)
            .padding(.bottom, 16)
            FreesideSheetActionRow(
                submitLabel: "Snooze",
                isSubmitEnabled: Self.isValidSnooze(until: until, now: now),
                submit: {}, cancel: {})
        }
        .frame(maxWidth: 560, alignment: .leading)
        .foregroundStyle(Color.ink)
        .background(Color.ground)
    }
}

extension StateChip {
    init(posture: Components.Schemas.HealthPosture) {
        let color: Color =
            switch posture {
            case .blocking, .unknown: .waxText
            case .advisory: .inkDim
            }
        self.init(label: AttentionDisplay.label(posture), color: color)
    }
}

extension View {
    func detailCard(compact: Bool, topMargin: CGFloat? = nil) -> some View {
        var margin = CardScale.paneMargin(compact: compact)
        if let topMargin { margin.top = topMargin }
        return pageCard(compact: compact)
            .frame(maxWidth: CardScale.columnCap, alignment: .topLeading)
            .padding(margin)
            .frame(maxWidth: .infinity, alignment: CardScale.columnAlignment)
    }

    @ViewBuilder
    func proseMeasure() -> some View {
        #if os(macOS)
            frame(maxWidth: CardScale.proseMeasure, alignment: .leading)
        #else
            self
        #endif
    }

    func pageCard(compact: Bool) -> some View {
        padding(CardScale.padding(compact: compact))
            .frame(maxWidth: .infinity, alignment: .topLeading)
            .freesideCard(cornerRadius: CardScale.cornerRadius)
    }

    func pageColumn(compact: Bool, topMargin: CGFloat? = nil) -> some View {
        var margin = CardScale.paneMargin(compact: compact)
        if let topMargin { margin.top = topMargin }
        return frame(maxWidth: CardScale.columnCap, alignment: .topLeading)
            .padding(margin)
            .frame(maxWidth: .infinity, alignment: CardScale.columnAlignment)
    }

    func timelinePage(compact: Bool, topMargin: CGFloat? = nil) -> some View {
        var margin = compact ? EdgeInsets() : CardScale.paneMargin(compact: false)
        if !compact, let topMargin { margin.top = topMargin }
        let inset =
            compact
            ? EdgeInsets(top: 24, leading: 24, bottom: 24, trailing: 24)
            : CardScale.padding(compact: false)
        return padding(inset)
            .frame(maxWidth: compact ? 820 : .infinity, alignment: compact ? .leading : .topLeading)
            .background {
                if !compact { Color.clear.freesideCard(cornerRadius: CardScale.cornerRadius) }
            }
            .frame(maxWidth: compact ? nil : CardScale.columnCap, alignment: .topLeading)
            .padding(margin)
            .frame(maxWidth: compact ? nil : .infinity, alignment: CardScale.columnAlignment)
    }
}

private struct DecisionReasonLine: View {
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

private struct PullRequestLinkCopyButton: View {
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

private struct CardEnvironment<Content: View>: View {
    @Environment(\.executionHostNames) private var hosts
    @ViewBuilder let content: (Locale, TimeZone, ExecutionHostNames) -> Content

    var body: some View {
        TimeFormatEnvironment { locale, timeZone in
            content(locale, timeZone, hosts)
        }
    }
}
