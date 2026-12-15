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
    func eyebrow(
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
    func banner(_ item: Components.Schemas.AttentionItem) -> some View {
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

    func controlGroupReceipt(_ item: Components.Schemas.AttentionItem) -> String? {
        guard Self.drawsControlGroup(item), let record = model.appliedRecord else { return nil }
        return DecisionCardComposition.recordOnlyReceipt(
            action: record.action, item: item, repeatCount: model.appliedRecordRepeat)
    }

    var offersLostResponseRetry: Bool {
        model.phase != .superseded && model.canRetryLostResponse
    }

    var lostResponseRetry: some View {
        Button("Retry") {
            Task { await model.retryLostResponse() }
        }
        .buttonStyle(FreesideActionButtonStyle(tone: .secondary))
        .accessibilityLabel("Retry the lost decision")
    }

    func recommendationBlock(
        _ recommendation: DecisionRecommendationPresentation,
        item: Components.Schemas.AttentionItem,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?,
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
                effectProposalFacts: effectProposalFacts,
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

    func unverified(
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

    func drawnRecommendation(
        _ item: Components.Schemas.AttentionItem
    ) -> DecisionRecommendationPresentation? {
        guard let recommendation = DecisionRecommendationPresentation.of(item),
            actionRanking(item).recommended == recommendation.action
        else { return nil }
        return recommendation
    }

    func recommendationTone(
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

    func drawsRecommendationModule(_ item: Components.Schemas.AttentionItem) -> Bool {
        #if os(iOS)
            drawnRecommendation(item) != nil
        #else
            false
        #endif
    }

    @ViewBuilder
    func sectionTitle(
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
    func foldedUnverifiedSentence(_ unverified: UnverifiedRegister?) -> some View {
        if let unverified, unverified.infoSlot == nil {
            Text(UnverifiedLabel.explanation)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    func cardSection(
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
    func cardSection(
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

    func keywordSection(
        _ title: String, @ViewBuilder content: () -> some View
    ) -> some View {
        VStack(alignment: .leading, spacing: CardScale.moduleGap) {
            KeywordLabel(text: title)
            content()
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    func factSection(
        _ title: String, @ViewBuilder rows: () -> some View
    ) -> some View {
        keywordSection(title) {
            FactGroup(spacing: CardScale.moduleGap) {
                rows()
            }
        }
    }

    enum FootScale {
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

    func footFold<Content: View>(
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

    func factRow(_ label: String, value: String) -> some View {
        FactRow(label: label, value: value)
    }

    @ViewBuilder
    func factRow(_ fact: AttentionDisplay.FactRow) -> some View {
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

    func offerBlocks(_ offers: [AttentionDisplay.FactRow.Offer]) -> some View {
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

}
