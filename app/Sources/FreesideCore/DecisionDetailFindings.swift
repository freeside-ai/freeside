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
    func findingCards(
        _ binding: Components.Schemas.FindingAdjudicationBinding,
        register: UnverifiedRegister
    ) -> some View {
        let infoCardID = FindingCardPresentation.cards(binding).first(where: \.modelBacked)?.id
        let count = binding.proposals.count
        return VStack(alignment: .leading, spacing: ReaderScale.sectionGap) {
            ForEach(Array(binding.proposals.enumerated()), id: \.element.finding_id) { index, proposal in
                let card = FindingCardPresentation(proposal, number: index + 1, binding: binding)
                if index > 0 {
                    ReaderRule()
                }
                VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
                    FindingPrompt(
                        number: count > 1 ? index + 1 : nil, title: card.title, messageBody: card.body,
                        spokenLabel: card.messageAccessibilityLabel)
                    if let closed = closedItem {
                        recordedRoute(card.id, proposed: proposal.route, in: closed, external: false)
                    }
                    findingProposal(
                        card, lineLimit: FindingCardPresentation.reasonLineLimit(findingCount: count),
                        register: card.id == infoCardID ? register : register.withoutInfo)
                    SentenceDisclosure(
                        label: FindingCardPresentation.disclosureTitle,
                        summary: card.disclosureSummary,
                        spokenLabel: card.disclosureAccessibilityLabel,
                        isExpanded: findingExpansion(card.id)
                    ) {
                        findingDetail(
                            card,
                            selection: routeSelection(for: proposal),
                            rendersInteractiveControls: register.rendersInteractiveControls
                        )
                        .padding(.top, ReaderScale.groupGap)
                    }
                }
            }
        }
    }

    private func findingProposal(
        _ card: FindingCardPresentation, lineLimit: Int, register: UnverifiedRegister
    ) -> some View {
        VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
            findingRouteLabel(card, register: register)
            Text(card.route)
                .font(FreesideFont.readerQuestion)
                .foregroundStyle(Color.ink)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityElement(children: .ignore)
                .accessibilityAddTraits(.isStaticText)
                .accessibilityLabel(Text(card.routeAccessibilityLabel))
            ClampedText(
                text: card.rationale, font: FreesideFont.readerContext,
                lineLimit: lineLimit,
                isExpanded: findingReasonExpansion(card.id, itemID: itemID),
                spokenName: card.reasonSpokenName
            )
            if closedItem == nil, let selected = alternativeSelections[card.id] {
                Text(FindingCardPresentation.selectionNotice(selected))
                    .font(FreesideFont.readerChoice)
                    .foregroundStyle(Color.ink)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityElement(children: .ignore)
                    .accessibilityAddTraits(.isStaticText)
                    .accessibilityLabel(Text(card.selectionAccessibilityLabel(selected)))
            }
        }
        .padding(ReaderScale.blockPadding)
        .readerBlock()
    }

    @ViewBuilder
    private func recordedRoute(
        _ findingID: String, proposed: Components.Schemas.AdjudicationRoute?,
        in closed: Components.Schemas.AttentionItem, external: Bool
    ) -> some View {
        if let route = ConclusionDisplay.appliedRoute(for: findingID, proposed: proposed, in: closed) {
            ReaderRecordedLine(
                label: "Decision",
                value: external
                    ? AttentionDisplay.disputeRouteLabel(route, external: true) : AttentionDisplay.label(route))
        }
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

    private func findingDetail(
        _ card: FindingCardPresentation,
        selection: Binding<Components.Schemas.AdjudicationRoute>,
        rendersInteractiveControls: Bool
    ) -> some View {
        VStack(alignment: .leading, spacing: ReaderScale.sectionGap) {
            findingStatements(
                "Assessment", [card.qualities], card: card,
                rendersInteractiveControls: rendersInteractiveControls)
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
                            options: Self.routeOptions(card),
                            selection: .constant(
                                ConclusionDisplay.appliedRoute(
                                    for: card.id, proposed: card.routeOptions.first { $0.isProposed }?.route,
                                    in: closed)),
                            isInert: true, style: .quiet)
                    } else {
                        ChoiceList(
                            accessibilityLabel: "Route for \(card.heading)",
                            options: Self.routeOptions(card),
                            selection: Binding<Components.Schemas.AdjudicationRoute?>(
                                get: { selection.wrappedValue },
                                set: { if let route = $0 { selection.wrappedValue = route } }),
                            style: .quiet)
                    }
                }
            }
            findingStatements(
                card.gatingQuestionsKeyword, card.gatingQuestions, card: card,
                rendersInteractiveControls: rendersInteractiveControls)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private static func spokenRoute(
        _ number: Int, _ label: String, mark: String?, consequence: String?
    ) -> String {
        ["Option \(number)", label, mark, consequence].compactMap(\.self).joined(separator: ", ")
    }

    private static func routeOptions(
        _ card: FindingCardPresentation
    ) -> [ChoiceList<Components.Schemas.AdjudicationRoute?>.Option] {
        card.routeOptions.enumerated().map { index, option in
            .init(
                value: option.route, label: option.label, consequence: option.consequence,
                mark: option.isProposed ? "Proposed" : nil, key: .number(index + 1),
                spokenLabel: Self.spokenRoute(
                    index + 1, option.label, mark: option.isProposed ? "Proposed" : nil,
                    consequence: option.consequence),
                register: card.modelBacked ? .quote : .item)
        }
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
                    Text(statement)
                        .font(FreesideFont.readerBody)
                        .foregroundStyle(Color.ink)
                        .fixedSize(horizontal: false, vertical: true)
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
        VStack(alignment: .leading, spacing: ReaderScale.sectionGap) {
            UnverifiedLabel(
                text: "Findings", carriesInfo: register.carriesInfo,
                rendersInteractiveControls: register.rendersInteractiveControls)
            ForEach(Array(findings.enumerated()), id: \.element.finding_id) { index, finding in
                if index > 0 {
                    ReaderRule()
                }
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
        let severity = finding.severity.rawValue
        let spoken = "\(FindingPresentation.severityLabel(severity)), \(finding.message)"
        return VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
            FindingPrompt(
                number: total > 1 ? number : nil, severity: severity, title: presentation.title,
                messageBody: presentation.body, source: AttentionDisplay.disputedFindingSource(finding),
                spokenLabel: total > 1 ? "Finding \(number) of \(total): \(spoken)" : spoken)
            if let closed = closedItem {
                recordedRoute(
                    finding.finding_id, proposed: finding.settled_route?.value1, in: closed, external: external)
                SentenceDisclosure(
                    label: "Choices Offered", isExpanded: disclosure(.questionOptions(number - 1))
                ) {
                    disputedRoutes(
                        finding,
                        selection: .constant(
                            ConclusionDisplay.appliedRoute(
                                for: finding.finding_id, proposed: finding.settled_route?.value1, in: closed)),
                        isInert: true)
                }
            } else {
                if let settled = finding.settled_route?.value1 {
                    Text(AttentionDisplay.disputeSettledRoute(settled, external: external))
                        .font(FreesideFont.readerBody)
                        .foregroundStyle(Color.ink)
                        .fixedSize(horizontal: false, vertical: true)
                }
                disputedRoutes(
                    finding,
                    selection: Binding(
                        get: { alternativeSelections[finding.finding_id] ?? finding.settled_route?.value1 },
                        set: { alternativeSelections[finding.finding_id] = $0 }),
                    isInert: false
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
                    .padding(.top, ReaderScale.lineGap)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func disputedRoutes(
        _ finding: Components.Schemas.DisputedFinding,
        selection: Binding<Components.Schemas.AdjudicationRoute?>,
        isInert: Bool
    ) -> some View {
        let external = finding.external != nil
        return ChoiceList(
            accessibilityLabel: "Route for \(finding.message)",
            options: Self.findingRouteOptions(finding).enumerated().map { index, route in
                let label = AttentionDisplay.disputeRouteLabel(route, external: external)
                let consequence = AttentionDisplay.disputeRouteConsequence(route, external: external)
                let mark =
                    route == finding.adjudication?.lean?.value1 ? AttentionDisplay.disputedFindingFavoredMark : nil
                return .init(
                    value: route, label: label, consequence: consequence, mark: mark, key: .number(index + 1),
                    spokenLabel: Self.spokenRoute(index + 1, label, mark: mark, consequence: consequence),
                    register: .item)
            },
            selection: selection, isInert: isInert, style: .quiet)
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
        unavailable: [Components.Schemas.Action],
        includesReviewRounds: Bool = true
    ) -> [AttentionDisplay.BindingRow] {
        AttentionDisplay.detailReadingRows(item, includesReviewRounds: includesReviewRounds)
            + AttentionDisplay.unavailableActionRows(unavailable)
    }

    @ViewBuilder
    func proposalRevisionRows(
        _ prior: Components.Schemas.TaskProposalRevisionFacts
    ) -> some View {
        factRow("Prior Intent", value: AttentionDisplay.label(prior.intent))
        factRow("Prior Cost", value: "\(prior.expected_cost_units) units")
        factRow(
            "Prior Scope",
            value: "\(prior.scope.component_count) components, \(prior.scope.declared_path_count) paths")
        factRow(
            "Prior Control Plane", value: prior.scope.touches_control_plane ? "Yes" : "No")
    }

}

private struct FindingPrompt: View {
    let number: Int?
    var severity: String? = nil
    let title: AttributedString?
    let messageBody: [SpecificationBlock]
    var source: String? = nil
    let spokenLabel: String
    @ScaledMetric(relativeTo: .title3) private var emphasisSize: CGFloat = 18
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            if let number {
                Text("\(number).")
                    .font(FreesideFont.readerQuestion)
                    .foregroundStyle(Color.ink)
                    .fixedSize()
                    .accessibilityHidden(true)
            }
            VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                    if let title {
                        heading(title)
                    }
                    if !messageBody.isEmpty {
                        DecisionSummaryText(blocks: messageBody, size: .body)
                    }
                }
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(Text(spokenLabel))
                .accessibilityAddTraits(.isHeader)
                if !severityLeadsTitle {
                    severityChip
                        .accessibilityHidden(true)
                }
                if let source {
                    Text(source)
                        .font(FreesideFont.readerContext)
                        .foregroundStyle(Color.inkDim)
                        .textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var severityLeadsTitle: Bool {
        title != nil && !dynamicTypeSize.isAccessibilitySize
    }

    @ViewBuilder private var severityChip: some View {
        if let severity {
            let chip = FindingPresentation.severityCut(severity)
            StateChip(
                label: FindingPresentation.severityLabel(severity), color: chip.cut.text,
                dashed: chip.dashed, cut: chip.cut)
        }
    }

    private func heading(_ title: AttributedString) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            if severityLeadsTitle {
                severityChip
            }
            Text(DecisionSummaryText.inline(title, size: .body, emphasisSize: emphasisSize))
                .font(FreesideFont.readerQuestion)
                .foregroundStyle(Color.ink)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
    }
}
