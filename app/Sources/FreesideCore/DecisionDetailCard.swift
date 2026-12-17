import Foundation
import FreesideAPI
import SwiftUI

private typealias CardScale = DecisionCardComposition.Scale

#if os(iOS)
    import UIKit
#elseif os(macOS)
    import AppKit
#endif

extension DecisionDetailView {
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
        let stackedLayout = accessibilityLayout || compactLayout
        if item._type == .agent_question {
            questionCard(
                modules, stackedLayout: stackedLayout, actionRegionFrameChanged: actionRegionFrameChanged)
        } else {
            boxedCard(
                modules, stackedLayout: stackedLayout, actionRegionFrameChanged: actionRegionFrameChanged)
        }
    }

    private func boxedCard(
        _ modules: CardModules,
        stackedLayout: Bool,
        actionRegionFrameChanged: ((CGRect) -> Void)?
    ) -> some View {
        let item = modules.item
        let register = modules.register
        let rendersInteractiveControls = register.rendersInteractiveControls
        return VStack(alignment: .leading, spacing: CardScale.sectionGap) {
            VStack(alignment: .leading, spacing: CardScale.headGap) {
                eyebrow(item, register: register, accessibilityLayout: modules.accessibilityLayout)
                banner(item)
                if let lead = ConclusionDisplay.leadSentence(item) {
                    Text(lead)
                        .font(FreesideFont.ask)
                        .foregroundStyle(Color.ink)
                        .fixedSize(horizontal: false, vertical: true)
                        .proseMeasure()
                } else if DecisionCardComposition.rendersAsk(for: item) {
                    Text(AttentionDisplay.ask(item, effectProposalFacts: modules.effectProposalFacts))
                        .font(FreesideFont.ask)
                        .foregroundStyle(Color.ink)
                        .fixedSize(horizontal: false, vertical: true)
                        .proseMeasure()
                }
            }
            let reasonPlacement =
                modules.composition.drawsReason(for: item)
                ? DecisionCardComposition.reasonPlacement(for: item) : nil
            if reasonPlacement == .underAsk {
                reasonUnderAsk(item, register: register.at(.reason))
            } else if let lead = DecisionCardComposition.reasonLead(for: item) {
                DecisionReasonLine(text: lead)
            }

            outcome(item, rendersInteractiveControls: rendersInteractiveControls, onPage: modules.onPage)

            if let stale = DecisionCardComposition.staleNotice(for: item) {
                Notice(tone: .wax, keyword: "Stale", sentence: stale)
            }

            cardThread(item, rendersInteractiveControls: rendersInteractiveControls)
            cardColumn(
                modules,
                stackedLayout: stackedLayout,
                actionRegionFrameChanged: actionRegionFrameChanged)
        }
        .coordinateSpace(name: Self.cardCoordinateSpace)
    }

    @ViewBuilder
    func cardThread(
        _ item: Components.Schemas.AttentionItem, rendersInteractiveControls: Bool
    ) -> some View {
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
    }

    struct CardModules {
        let item: Components.Schemas.AttentionItem
        let composition: DecisionCardComposition
        let proposalFacts: Components.Schemas.TaskProposalFactsSnapshot?
        let effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?
        let register: UnverifiedRegister
        let accessibilityLayout: Bool
        let onPage: Bool
    }

    func cardModules(_ range: Range<Int>, _ modules: CardModules) -> some View {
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
        let foot = cardFoot(modules)
        cardModules(modules.composition.leadModules, modules)
        if foot.folds.aboveActions.contains(.evidence) {
            evidenceFold(modules, claims: foot.evidenceClaims)
        }
        controlGroup(
            modules,
            stackedLayout: stackedLayout,
            actionRegionFrameChanged: actionRegionFrameChanged)
        hairlineFolds(modules, foot: foot)
    }

    struct CardFoot {
        let folds: DecisionCardFoot
        let evidenceClaims: [Components.Schemas.AgentClaim]
        let recordedContext: DecisionRecordedContext
        let identifierRows: [AttentionDisplay.BindingRow]
    }

    func cardFoot(_ modules: CardModules) -> CardFoot {
        let item = modules.item
        let evidenceClaims = modules.composition.evidenceClaims(
            from: DecisionCardComposition.listedClaims(item), prominentClaimIndex: graphics.prominentClaimIndex,
            on: DecisionCardComposition.UnverifiedContext.currentPlatform)
        let identifierRows = Self.identifierRows(
            item, proposalFacts: modules.proposalFacts,
            effectProposalFacts: modules.effectProposalFacts)
        let recordedContext = recordedContext(modules)
        return CardFoot(
            folds: DecisionCardFoot(
                evidenceClaims: evidenceClaims,
                attachments: item.evidence_snapshot.count,
                recordedContext: recordedContext,
                identifierRows: identifierRows,
                onPage: modules.onPage),
            evidenceClaims: evidenceClaims,
            recordedContext: recordedContext,
            identifierRows: identifierRows)
    }

    @ViewBuilder
    func controlGroup(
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
                        reviewingAction(
                            item, effectProposalFacts: modules.effectProposalFacts,
                            accessibilityLayout: modules.accessibilityLayout)
                    }
                    cardModules(composition.controlGroupModules, modules)
                }
                #if os(macOS)
                    actionRegion(
                        item,
                        effectProposalFacts: modules.effectProposalFacts,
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
                        effectProposalFacts: modules.effectProposalFacts,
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
    func outcome(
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

    @ViewBuilder
    func hairlineFolds(_ modules: CardModules, foot: CardFoot) -> some View {
        if !foot.folds.underHairline.isEmpty {
            VStack(alignment: .leading, spacing: CardScale.foldGap) {
                if foot.folds.underHairline.contains(.recordedContext) {
                    recordedContextFold(modules, content: foot.recordedContext)
                }
                if foot.folds.underHairline.contains(.identifiers) {
                    TechnicalDetailsSection(
                        rows: foot.identifierRows,
                        summary: Self.identifiersSummary(modules.item, rows: foot.identifierRows),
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
            evidenceRows(item, claims: claims, register: register)
        }
        .foregroundStyle(Color.inkDim)
        .textSelection(.enabled)
    }

    @ViewBuilder
    func evidenceRows(
        _ item: Components.Schemas.AttentionItem, claims: [Components.Schemas.AgentClaim],
        register: UnverifiedRegister
    ) -> some View {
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

    func recordedContext(_ modules: CardModules) -> DecisionRecordedContext {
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
            effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?,
            stackedLayout: Bool,
            accessibilityLayout: Bool,
            includesReviewing: Bool,
            register: UnverifiedRegister
        ) -> some View {
            VStack(alignment: .leading, spacing: CardScale.sectionGap) {
                let recommendation = drawnRecommendation(item)
                if let recommendation {
                    recommendationBlock(
                        recommendation, item: item, effectProposalFacts: effectProposalFacts, register: register)
                }
                let actionClaims = DecisionCardComposition.actionRegionClaims(item.agent_claims)
                if !actionClaims.isEmpty,
                    !DecisionCardComposition.forType(item._type).drawsLeadClaimsInCard
                {
                    let claimsRegister =
                        recommendation?.register.isUnverifiedClaim == true
                        ? register.withoutInfo : register
                    cardSection("Agent Claims", unverified: claimsRegister) {
                        claimRows(actionClaims, unverified: claimsRegister)
                    }
                }
                actions(
                    item,
                    effectProposalFacts: effectProposalFacts,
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
            questionPrompts(item, register: register)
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
                    recommendationBlock(
                        recommendation, item: item, effectProposalFacts: effectProposalFacts, register: register)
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
