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
    func findingCards(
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

    func findingAcceptanceScope(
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

    func selectedAlternatives(
        _ binding: Components.Schemas.FindingAdjudicationBinding
    ) -> [Components.Schemas.AlternativeChoice] {
        Self.selectedAlternatives(binding, selections: alternativeSelections)
    }

    func holdsPick(_ item: Components.Schemas.AttentionItem) -> Bool {
        guard let binding = item.finding_adjudication?.value1 else { return false }
        return !selectedAlternatives(binding).isEmpty
    }

    func disputedFindingCards(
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

    func selectedFindingRoutes(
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

    func actionInputReady(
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
    func proposalRevisionRows(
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

}
