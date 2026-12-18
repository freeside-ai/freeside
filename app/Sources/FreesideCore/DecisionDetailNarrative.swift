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
    func proposedIssueTextSection(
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
    func agentSummary(
        _ item: Components.Schemas.AttentionItem, register: UnverifiedRegister
    ) -> some View {
        let claims = DecisionCardComposition.forType(item._type).summaries(from: item.agent_claims)
        let isFinalReview = item._type == .ready_for_final_review
        if isFinalReview || !claims.isEmpty {
            VStack(alignment: .leading, spacing: CardScale.controlGap) {
                sectionTitle("Agent Summary", unverified: register)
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

    func claimText(
        _ content: String, mediaType: Components.Schemas.ClaimText.media_typePayload
    ) -> some View {
        let attributed =
            mediaType == .text_sol_markdown
            ? try? AttributedString(
                markdown: content, options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace)) : nil
        return Text(attributed ?? AttributedString(content))
            .decisionProse(otherwise: FreesideFont.callout)
            .textSelection(.enabled)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
    }

    static func producerInvocationID(_ claim: Components.Schemas.AgentClaim) -> String {
        switch claim.provenance {
        case .head_bound(let provenance):
            provenance.producer_invocation_id
        case .head_independent(let provenance):
            provenance.producer_invocation_id
        }
    }

    @ViewBuilder
    func reasonUnderAsk(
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
    func detailsReason(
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

    func disclosure(_ disclosure: DecisionDisclosure) -> Binding<Bool> {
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
    func factsSection(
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
                (change == nil || $0.label != AttentionDisplay.diffFactLabel)
                    && !DecisionHeadline.states($0, for: item)
            }
            if let change, placement.visible.contains(where: { $0.label == AttentionDisplay.diffFactLabel }) {
                DecisionChangeRow(diff: change)
            }
            if !rows.isEmpty {
                if DecisionCardComposition.drawsReader(item._type) {
                    FactGroup(spacing: ReaderScale.lineGap) {
                        ForEach(rows) { fact in
                            factRow(fact)
                        }
                    }
                } else {
                    factSection("Facts") {
                        ForEach(rows) { fact in
                            factRow(fact)
                        }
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
    func factBlocks(
        _ item: Components.Schemas.AttentionItem,
        register: UnverifiedRegister
    ) -> some View {
        if let changeSummary = graphics.changeSummary {
            cardSection("Change Summary", unverified: register) {
                Text(changeSummary.text)
                    .decisionProse(otherwise: FreesideFont.callout)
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

    func questionPickProgress(
        _ item: Components.Schemas.AttentionItem
    ) -> AgentQuestionPresentation.PickProgress? {
        guard offersQuestionOptionChoice(item), let presentation = AgentQuestionPresentation(item) else {
            return nil
        }
        return presentation.pickProgress(questionDraft.choices(in: presentation))
    }

    func questionPickProgressLine(_ progress: AgentQuestionPresentation.PickProgress) -> some View {
        let count = Text(progress.count)
            .font(FreesideFont.readerHeading)
            .foregroundStyle(Color.ink)
        let prompt = Text(progress.prompt)
            .font(FreesideFont.readerContext)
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

    static let recommendedOptionMark = "Agent recommends"

    func offersQuestionOptionChoice(_ item: Components.Schemas.AttentionItem) -> Bool {
        Self.offersQuestionOptionChoice(item, served: servesQuestionOptionAnswers, isOpen: closedItem == nil)
    }

    nonisolated static func offersQuestionOptionChoice(
        _ item: Components.Schemas.AttentionItem, served: Bool, isOpen: Bool
    ) -> Bool {
        served && isOpen && item.status == .open
            && item.requested_decision.contains { $0 == .answer_and_retry || $0 == .answer_without_retry }
            && AgentQuestionPresentation(item).map { !$0.decisions.isEmpty && $0.scopeConflict == nil } == true
    }

    func chosenQuestionAnswers(
        _ item: Components.Schemas.AttentionItem?
    ) -> [Components.Schemas.QuestionAnswer]? {
        guard let item, offersQuestionOptionChoice(item),
            let presentation = AgentQuestionPresentation(item)
        else { return nil }
        return presentation.answers(questionDraft.choices(in: presentation))
    }

    func previousQuestionNote(_ item: Components.Schemas.AttentionItem?) -> String? {
        guard let item, offersQuestionOptionChoice(item),
            let presentation = AgentQuestionPresentation(item)
        else { return nil }
        return presentation.previousNote(questionDraft.choices(in: presentation))
    }

    nonisolated static func previousAnswerLine(_ previous: AgentQuestionPresentation.PreviousAnswer) -> String {
        "You answered this before: \(previous.text)"
    }

    static func discussAsk(_ snapshot: Components.Schemas.ConversationSnapshot?) -> String {
        snapshot?.conversation.messages.isEmpty == false
            ? "What is your reply to the agent?" : "What do you want to ask the agent?"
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

}
