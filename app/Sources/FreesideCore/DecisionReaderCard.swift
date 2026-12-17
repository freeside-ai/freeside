import FreesideAPI
import SwiftUI

extension DecisionDetailView {
    func readerCard(
        _ modules: CardModules,
        stackedLayout: Bool,
        actionRegionFrameChanged: ((CGRect) -> Void)?
    ) -> some View {
        let item = modules.item
        let foot = cardFoot(modules)
        return VStack(alignment: .leading, spacing: ReaderScale.sectionGap) {
            banner(item)
            VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
                readerHeadline(modules, foot: foot, stackedLayout: stackedLayout)
                if item.status == .open {
                    readerReason(modules)
                }
                if foot.folds.aboveActions.contains(.evidence), evidenceExpanded.wrappedValue {
                    cardEvidence(outsideRequest(modules), claims: foot.evidenceClaims)
                }
            }
            if let stale = DecisionCardComposition.staleNotice(for: item) {
                Notice(tone: .wax, keyword: "Stale", sentence: stale)
            }
            if item.status == .open {
                cardThread(item, rendersInteractiveControls: modules.register.rendersInteractiveControls)
                cardModules(modules.composition.leadModules, modules)
                reviewHistoryFold(modules)
                VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
                    if let question = DecisionHeadline.failureQuestion(for: item), Self.drawsControlGroup(item) {
                        Text(question)
                            .font(FreesideFont.readerQuestion)
                            .foregroundStyle(Color.ink)
                            .fixedSize(horizontal: false, vertical: true)
                            .accessibilityAddTraits(.isHeader)
                    }
                    controlGroup(
                        modules,
                        stackedLayout: stackedLayout,
                        actionRegionFrameChanged: actionRegionFrameChanged)
                }
            } else {
                closedRecord(modules)
            }
            hairlineFolds(outsideRequest(modules), foot: foot)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .coordinateSpace(name: Self.cardCoordinateSpace)
        .decisionReader()
    }

    private func readerHeadline(_ modules: CardModules, foot: CardFoot, stackedLayout: Bool) -> some View {
        let item = modules.item
        let layout =
            stackedLayout
            ? AnyLayout(VStackLayout(alignment: .leading, spacing: ReaderScale.groupGap))
            : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 20))
        return layout {
            VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                Text(DecisionHeadline.text(for: item, effectProposalFacts: modules.effectProposalFacts))
                    .font(FreesideFont.readerTitle)
                    .foregroundStyle(Color.ink)
                    .accessibilityAddTraits(.isHeader)
                if let attribution = DecisionHeadline.attribution(for: item) {
                    Text(attribution)
                        .font(FreesideFont.readerContext)
                        .foregroundStyle(Color.inkDim)
                }
            }
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
            cardHeadingTrailing(item, foot: foot)
        }
        .copyMenu { eyebrowCopyMenu(item) }
    }

    @ViewBuilder
    private func readerReason(_ modules: CardModules) -> some View {
        let item = modules.item
        if modules.composition.drawsReason(for: item), DecisionCardComposition.reasonPlacement(for: item) == .underAsk {
            reasonUnderAsk(item, register: modules.register.at(.reason))
        } else if let lead = DecisionCardComposition.reasonLead(for: item) {
            DecisionReasonLine(text: lead)
        }
    }

    @ViewBuilder
    private func closedRecord(_ modules: CardModules) -> some View {
        let item = modules.item
        let interactive = modules.register.rendersInteractiveControls
        let composition = modules.composition
        let answers = composition.modules.firstIndex(of: .findingFacts)
        outcome(item, rendersInteractiveControls: interactive, onPage: modules.onPage)
        revisedSpecificationLink
        if let answers {
            cardModules(answers..<answers + 1, modules)
        }
        if composition.modules.contains(.specification) {
            specificationMaterial(item, rendersInteractiveControls: interactive)
        }
        reviewHistoryFold(modules)
        SentenceDisclosure(label: "Original Request", isExpanded: disclosure(.originalRequest)) {
            VStack(alignment: .leading, spacing: ReaderScale.sectionGap) {
                VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
                    Text(DecisionHeadline.originalRequest(item, effectProposalFacts: modules.effectProposalFacts))
                        .font(FreesideFont.readerQuestion)
                        .foregroundStyle(Color.ink)
                        .fixedSize(horizontal: false, vertical: true)
                    readerReason(modules)
                }
                cardConversation(item, rendersInteractiveControls: interactive)
                cardModules(0..<(answers ?? composition.leadModules.upperBound), modules)
                if let answers {
                    cardModules(answers + 1..<composition.leadModules.upperBound, modules)
                }
            }
            .padding(.top, ReaderScale.groupGap)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func outsideRequest(_ modules: CardModules) -> CardModules {
        let register = modules.register
        guard modules.item.status != .open,
            register.infoSlot != modules.composition.modules.firstIndex(of: .findingFacts).map({ .module($0) })
        else { return modules }
        return CardModules(
            item: modules.item, composition: modules.composition, proposalFacts: modules.proposalFacts,
            effectProposalFacts: modules.effectProposalFacts,
            register: .init(rendersInteractiveControls: register.rendersInteractiveControls, infoSlot: nil),
            accessibilityLayout: modules.accessibilityLayout, onPage: modules.onPage)
    }

    @ViewBuilder
    private func reviewHistoryFold(_ modules: CardModules) -> some View {
        let item = modules.item
        let rounds = AttentionDisplay.reviewYieldRows(item)
        if DecisionCardComposition.foldsReviewHistory(item._type), !rounds.isEmpty || outcomes(item) != nil {
            SentenceDisclosure(
                label: "Review History", summary: reviewHistorySummary(item), isExpanded: disclosure(.reviewHistory)
            ) {
                VStack(alignment: .leading, spacing: ReaderScale.sectionGap) {
                    if !rounds.isEmpty {
                        FactGroup(spacing: ReaderScale.lineGap) {
                            ForEach(Array(rounds.enumerated()), id: \.offset) { _, row in
                                factRow(row.label, value: row.value)
                            }
                        }
                    }
                    cardModules(modules.composition.foldedModules, modules)
                }
                .padding(.top, ReaderScale.groupGap)
                .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
    }

    private func reviewHistorySummary(_ item: Components.Schemas.AttentionItem) -> String {
        let rounds = item.yield_history?.value1.rounds.count ?? 0
        return [
            rounds == 0 ? nil : rounds == 1 ? "1 round" : "\(rounds) rounds",
            outcomes(item).map { $0.complete ? "outcomes" : "incomplete outcomes" },
        ].compactMap(\.self).joined(separator: " · ")
    }
}
