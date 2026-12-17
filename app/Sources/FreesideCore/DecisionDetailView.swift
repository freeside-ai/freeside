import Foundation
import FreesideAPI
import SwiftUI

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
        var cacheDiscardGeneration = 0
        var runTimelineRetries: [String: Int] = [:]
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
            return .init(
                snapshot: run, cursors: cursors, discardGeneration: cacheDiscardGeneration,
                retry: runTimelineRetries[run.run.id])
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

    enum ScrollTarget: Hashable {
        case identifiers
        case question(Int)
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
    @State var questionDraft: AgentQuestionDraft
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
        questionDraft: AgentQuestionDraft = .init(),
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
        _questionDraft = State(initialValue: questionDraft)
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
                        takesRecommendationOnReturn(
                            drawn.decisionPageCard(
                                for: snapshot.item._type, compact: horizontalSizeClass == .compact)
                        )
                        .onChange(of: identifiers, initial: true) {
                            seat.publishIdentifiers(itemID, identifiers)
                        }
                        .onChange(of: detailsRevealRequest) {
                            revealIdentifiersIfRequested(using: seat.scrollProxy)
                        }
                        .onChange(of: questionDraft.activeQuestion) {
                            revealActiveQuestion(using: seat.scrollProxy)
                        }
                        .onAppear {
                            revealIdentifiersIfRequested(using: seat.scrollProxy)
                        }
                    } else {
                        ScrollViewReader { scrollProxy in
                            ScrollView {
                                drawn.decisionDetailCard(
                                    for: snapshot.item._type, compact: horizontalSizeClass == .compact,
                                    topMargin: topMargin)
                            }
                            .coordinateSpace(name: Self.scrollSpace)
                            .onChange(of: detailsRevealRequest) {
                                revealIdentifiersIfRequested(using: scrollProxy)
                            }
                            .onChange(of: questionDraft.activeQuestion) {
                                revealActiveQuestion(using: scrollProxy)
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
                        initialMessage: previousQuestionNote(model.snapshot?.item) ?? "",
                        draft: $questionDraft.note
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
                        initialMessage: previousQuestionNote(model.snapshot?.item) ?? "",
                        draft: $questionDraft.note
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

    private func revealActiveQuestion(using scrollProxy: ScrollViewProxy) {
        guard let question = questionDraft.activeQuestion else { return }
        scrollProxy.scrollTo(ScrollTarget.question(question))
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
                    effectProposalFacts: model.effectProposalFacts,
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
