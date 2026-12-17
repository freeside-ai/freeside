import FreesideAPI
import SwiftUI

enum DecisionCardModule: String, CaseIterable {
    case facts
    case foldedFacts
    case agentQuestion
    case specRevision
    case specification
    case factBlock
    case findingFacts
    case recommendation
    case stopCause
    case checklist
    case stageRail
    case comparison
    case yieldChart
    case outcomes
    case summary
    case reviewGuide
    case claims
    case evidence
    case details
}

struct DecisionCardComposition: Equatable {
    let modules: [DecisionCardModule]
    let actionInsertionIndex: Int
    let reviewingActionInsertionIndex: Int?
    var leadsWithItsClaim = false
    var placesReadableClaimsInCard = false
    var drawsLeadClaimsInCard: Bool { leadsWithItsClaim || placesReadableClaimsInCard }
    var foldedModuleCount = 0

    var leadModules: Range<Int> { 0..<controlGroupStart }
    var controlGroupModules: Range<Int> { controlGroupStart..<actionInsertionIndex }
    var foldedModules: Range<Int> {
        actionInsertionIndex..<(actionInsertionIndex + foldedModuleCount)
    }
    var supportingModules: Range<Int> { foldedModules.upperBound..<modules.count }

    private var controlGroupStart: Int { reviewingActionInsertionIndex ?? actionInsertionIndex }

    func claimsAreProminent(at moduleIndex: Int) -> Bool {
        guard let claimsIndex = modules.firstIndex(of: .claims) else { return false }
        return moduleIndex == claimsIndex && claimsIndex < actionInsertionIndex
    }

    func claims(
        from claims: [Components.Schemas.AgentClaim],
        at moduleIndex: Int,
        prominentClaimIndex: Int?
    ) -> [Components.Schemas.AgentClaim] {
        let claims = claims.filter {
            !($0.label == AgentClaimLabels.summary && $0.text != nil)
                && !AgentClaimLabels.isApprovalMaterial($0.label)
        }
        let claimModuleIndices = modules.indices.filter { modules[$0] == .claims }
        guard claimModuleIndices.count > 1 else { return claims }
        let leads = moduleIndex == claimModuleIndices.first
        guard let prominentClaimIndex, claims.indices.contains(prominentClaimIndex) else {
            if leadsWithItsClaim, !claims.contains(where: { $0.text != nil }) {
                return leads ? claims : []
            }
            return claims.filter { ($0.text != nil) == leads }
        }
        return claims.enumerated().compactMap { index, claim in
            leads == (index == prominentClaimIndex) ? claim : nil
        }
    }

    func cardLeadClaims(
        from claims: [Components.Schemas.AgentClaim],
        prominentClaimIndex: Int?
    ) -> [Components.Schemas.AgentClaim] {
        guard drawsLeadClaimsInCard, let lead = modules.firstIndex(of: .claims),
            claimsAreProminent(at: lead)
        else { return [] }
        return self.claims(from: claims, at: lead, prominentClaimIndex: prominentClaimIndex)
    }

    func footClaims(
        from claims: [Components.Schemas.AgentClaim],
        prominentClaimIndex: Int?
    ) -> [Components.Schemas.AgentClaim] {
        let lead = cardLeadClaims(from: claims, prominentClaimIndex: prominentClaimIndex)
        return claims.filter {
            $0.text == nil && !AgentClaimLabels.isApprovalMaterial($0.label) && !lead.contains($0)
        }
    }

    func evidenceClaims(
        from claims: [Components.Schemas.AgentClaim],
        prominentClaimIndex: Int?,
        on platform: UnverifiedContext.Platform
    ) -> [Components.Schemas.AgentClaim] {
        let foot = footClaims(from: claims, prominentClaimIndex: prominentClaimIndex)
        switch platform {
        case .mac:
            return foot
        case .phone:
            let supporting = supportingModules.filter { modules[$0] == .claims }.flatMap {
                claimsInCard(from: claims, at: $0, prominentClaimIndex: prominentClaimIndex, on: .phone)
            }
            return foot + supporting
        }
    }

    func summaries(
        from claims: [Components.Schemas.AgentClaim]
    ) -> [Components.Schemas.AgentClaim] {
        claims.filter { $0.label == AgentClaimLabels.summary && $0.text != nil }
    }

    static func reasonIsAgentSummary(_ type: Components.Schemas.AttentionType) -> Bool {
        switch type {
        case .spec_approval:
            return true
        case .execution_failure, .agent_question, .review_diminishing_returns, .review_dispute,
            .review_contradiction, .review_configuration, .finding_adjudication,
            .ready_for_final_review, .publish_blocked, .task_proposal, .effect_proposal,
            .system_health, .blocked, .unknown:
            return false
        }
    }

    static func reasonIsAgentWritten(_ type: Components.Schemas.AttentionType) -> Bool {
        switch type {
        case .spec_approval, .agent_question:
            return true
        case .execution_failure, .review_diminishing_returns, .review_dispute,
            .review_contradiction, .review_configuration, .finding_adjudication,
            .ready_for_final_review, .publish_blocked, .task_proposal, .effect_proposal,
            .system_health, .blocked:
            return false
        case .unknown:
            return true
        }
    }

    struct Reason: Equatable {
        let text: String
        let isAgentWritten: Bool

        var label: String { isAgentWritten ? "Agent reason" : "Reason" }
    }

    static func reason(for item: Components.Schemas.AttentionItem) -> Reason? {
        guard !item.reason.isEmpty else { return nil }
        return Reason(text: item.reason, isAgentWritten: reasonIsAgentWritten(item._type))
    }

    func drawsReason(for item: Components.Schemas.AttentionItem) -> Bool {
        if item._type == .review_diminishing_returns, item.review_diminishing != nil {
            return false
        }
        return !Self.reasonIsAgentSummary(item._type) || summaries(from: item.agent_claims).isEmpty
    }

    enum Scale {
        private static let ladder = FreesideLadder.current
        static let sectionGap = ladder.sectionGap
        static let headGap: CGFloat = 10
        static let contextGap: CGFloat = 14
        static let moduleGap = ladder.moduleGap
        static let controlGap = ladder.controlGap
        static let foldGap: CGFloat = 10
        static let foldLead = ladder.foldLead
        static let cornerRadius: CGFloat = 12
        #if os(macOS)
            static let columnCap: CGFloat = 960
            static let columnAlignment = Alignment.top
        #else
            static let columnCap: CGFloat = 640
            static let columnAlignment = Alignment.topLeading
        #endif
        static let proseMeasure: CGFloat = 596

        static func paneMargin(compact: Bool) -> EdgeInsets {
            compact
                ? EdgeInsets(top: 16, leading: 16, bottom: 16, trailing: 16)
                : EdgeInsets(top: 20, leading: 24, bottom: 40, trailing: 24)
        }

        static func padding(compact: Bool) -> EdgeInsets {
            compact
                ? EdgeInsets(top: 18, leading: 16, bottom: 16, trailing: 16)
                : EdgeInsets(top: 22, leading: 22, bottom: 20, trailing: 22)
        }
    }

    static func placesConversationWithSpecification(
        for type: Components.Schemas.AttentionType
    ) -> Bool {
        type == .spec_approval
    }

    static func factsKeyword(for type: Components.Schemas.AttentionType) -> String {
        switch type {
        case .execution_failure:
            return "Failure"
        case .spec_approval, .agent_question, .review_diminishing_returns, .review_dispute,
            .review_contradiction, .review_configuration, .finding_adjudication,
            .ready_for_final_review, .publish_blocked, .task_proposal, .effect_proposal,
            .system_health, .blocked, .unknown:
            return "Facts"
        }
    }

    static func leadClaimsKeyword(for type: Components.Schemas.AttentionType) -> String {
        switch type {
        case .execution_failure:
            return "Diagnostic"
        case .task_proposal:
            return "Proposal"
        case .spec_approval, .agent_question, .review_diminishing_returns, .review_dispute,
            .review_contradiction, .review_configuration, .finding_adjudication,
            .ready_for_final_review, .publish_blocked, .effect_proposal,
            .system_health, .blocked, .unknown:
            return "Agent Claims"
        }
    }

    static func rendersAsk(for item: Components.Schemas.AttentionItem) -> Bool {
        guard let question = AgentQuestionPresentation(item) else { return true }
        return question.decisions.isEmpty
    }

    static func recordOnlyReceipt(
        action: Components.Schemas.Action,
        item: Components.Schemas.AttentionItem,
        repeatCount: Int
    ) -> String? {
        guard ActionOutcome.of(action) == .records, item.status == .open else { return nil }
        let label = AttentionDisplay.label(action, for: item)
        return repeatCount > 1
            ? "\(label) recorded \(repeatCount) times. This item stays open."
            : "\(label) recorded. This item stays open."
    }

    struct Eyebrow: Equatable {
        let keyword: String
        let carriesInfo: Bool
    }

    static func eyebrow(for item: Components.Schemas.AttentionItem) -> Eyebrow {
        Eyebrow(
            keyword: AttentionDisplay.title(item._type),
            carriesInfo: item._type == .agent_question && !rendersAsk(for: item))
    }

    enum ReasonPlacement: Equatable {
        case underAsk
        case recordedContext
        case detailsOnly
    }

    static func reasonLine(_ text: String) -> String {
        var word = text.prefix(while: { !$0.isWhitespace })
        if let last = word.last, ",;:.".contains(last) {
            word = word.dropLast()
        }
        guard word.wholeMatch(of: /[a-z]+([-'’][a-z]+)*/) != nil else { return text }
        return text.prefix(1).uppercased() + text.dropFirst()
    }

    static func reasonPlacement(
        for type: Components.Schemas.AttentionType
    ) -> ReasonPlacement {
        switch type {
        case .agent_question, .ready_for_final_review, .finding_adjudication, .task_proposal,
            .effect_proposal:
            return .recordedContext
        case .blocked:
            return .detailsOnly
        case .review_dispute, .spec_approval, .execution_failure, .review_diminishing_returns,
            .review_contradiction, .review_configuration, .publish_blocked, .system_health, .unknown:
            return .underAsk
        }
    }

    static func reasonPlacement(
        for item: Components.Schemas.AttentionItem
    ) -> ReasonPlacement {
        if item._type == .task_proposal || item._type == .effect_proposal,
            item.interruption_class != .planned_gate
        {
            return .underAsk
        }
        if item._type == .agent_question, rendersAsk(for: item) { return .underAsk }
        if item._type == .blocked, item.blocked_on?.value1.kind != .spec_approval {
            return .underAsk
        }
        if item._type == .finding_adjudication,
            DecisionRecommendationPresentation.of(item) == nil
        {
            return .underAsk
        }
        return reasonPlacement(for: item._type)
    }

    static func reasonLead(for item: Components.Schemas.AttentionItem) -> String? {
        guard item._type == .finding_adjudication,
            reasonPlacement(for: item) == .recordedContext,
            let line = item.reason.split(separator: "\n")
                .first(where: { $0.hasPrefix("Accepting ") })
        else { return nil }
        guard let end = line.range(of: ". ") else { return String(line) }
        return String(line[..<end.upperBound]).trimmingCharacters(in: .whitespaces)
    }

    enum UnverifiedSlot: Hashable {
        case eyebrow
        case reason
        case module(Int)
        case actionRegion
    }

    struct UnverifiedContext: Equatable {
        enum Platform: CaseIterable {
            case mac
            case phone
        }

        static var currentPlatform: Platform {
            #if os(macOS)
                .mac
            #else
                .phone
            #endif
        }

        var platform: Platform = currentPlatform
        var drawsUnverifiedRecommendation = false
        var hasChangeSummary = false
        var hasComparison = false
        var hasProposedIssueText = false
        var hasOutcomeFindings = false
        var prominentClaimIndex: Int? = nil
    }

    func unverifiedSlots(
        for item: Components.Schemas.AttentionItem,
        in context: UnverifiedContext
    ) -> [UnverifiedSlot] {
        var slots: [UnverifiedSlot] = []
        if Self.eyebrow(for: item).carriesInfo { slots.append(.eyebrow) }
        if drawsReason(for: item), Self.reasonPlacement(for: item) == .underAsk,
            Self.reasonIsAgentWritten(item._type), !item.reason.isEmpty
        {
            slots.append(.reason)
        }
        for (index, module) in modules.enumerated() {
            if index == actionInsertionIndex, drawsUnverifiedInActionRegion(item, in: context) {
                slots.append(.actionRegion)
            }
            if index < actionInsertionIndex,
                drawsUnverifiedKeyword(module, at: index, for: item, in: context)
            {
                slots.append(.module(index))
            }
        }
        if actionInsertionIndex >= modules.count, drawsUnverifiedInActionRegion(item, in: context) {
            slots.append(.actionRegion)
        }
        return slots
    }

    func infoSlot(
        for item: Components.Schemas.AttentionItem,
        in context: UnverifiedContext
    ) -> UnverifiedSlot? {
        unverifiedSlots(for: item, in: context).first
    }

    private func drawsUnverifiedInActionRegion(
        _ item: Components.Schemas.AttentionItem,
        in context: UnverifiedContext
    ) -> Bool {
        guard context.platform == .mac else { return false }
        if context.drawsUnverifiedRecommendation { return true }
        return !drawsLeadClaimsInCard && !Self.actionRegionClaims(item.agent_claims).isEmpty
    }

    static func actionRegionClaims(
        _ claims: [Components.Schemas.AgentClaim]
    ) -> [Components.Schemas.AgentClaim] {
        claims.filter {
            $0.text != nil && $0.label != AgentClaimLabels.summary
                && !AgentClaimLabels.isApprovalMaterial($0.label)
        }
    }

    func claimsInCard(
        from claims: [Components.Schemas.AgentClaim],
        at moduleIndex: Int,
        prominentClaimIndex: Int?,
        on platform: UnverifiedContext.Platform
    ) -> [Components.Schemas.AgentClaim] {
        let module = self.claims(from: claims, at: moduleIndex, prominentClaimIndex: prominentClaimIndex)
        switch platform {
        case .mac:
            return drawsLeadClaimsInCard && claimsAreProminent(at: moduleIndex) ? module : []
        case .phone:
            let foot = footClaims(from: claims, prominentClaimIndex: prominentClaimIndex)
            return module.filter { !foot.contains($0) }
        }
    }

    private func drawsUnverifiedKeyword(
        _ module: DecisionCardModule,
        at index: Int,
        for item: Components.Schemas.AttentionItem,
        in context: UnverifiedContext
    ) -> Bool {
        switch module {
        case .facts:
            return context.hasProposedIssueText
        case .agentQuestion:
            return (AgentQuestionPresentation(item)?.decisions.count ?? 0) > 1
        case .recommendation:
            return context.platform == .phone && context.drawsUnverifiedRecommendation
        case .findingFacts:
            if item.review_dispute?.value1.findings?.isEmpty == false { return true }
            guard let binding = item.finding_adjudication?.value1 else { return false }
            return FindingCardPresentation.cards(binding)
                .contains(where: \.modelBacked)
        case .factBlock:
            return context.hasChangeSummary
        case .summary:
            return item._type == .ready_for_final_review
                || !summaries(from: item.agent_claims).isEmpty
        case .reviewGuide:
            return item.review_guide != nil || item.review_guide_notice?.value1.omission != nil
        case .claims:
            let drawn = claimsInCard(
                from: Self.listedClaims(item), at: index,
                prominentClaimIndex: context.prominentClaimIndex, on: context.platform)
            return !drawn.isEmpty
        case .stopCause:
            return DecisionStopCausePresentation(item)?.audit != nil
        case .comparison:
            return context.hasComparison
        case .outcomes:
            return context.hasOutcomeFindings
        case .foldedFacts, .specRevision, .specification, .checklist, .stageRail,
            .yieldChart, .evidence, .details:
            return false
        }
    }

    static func listedClaims(
        _ item: Components.Schemas.AttentionItem
    ) -> [Components.Schemas.AgentClaim] {
        guard let digest = item.review_guide?.value1.claim_digest else { return item.agent_claims }
        return item.agent_claims.filter {
            !($0.label == AgentClaimLabels.reviewGuide && $0.digest == digest)
        }
    }

    static func reviewGuideClaim(
        _ item: Components.Schemas.AttentionItem
    ) -> Components.Schemas.AgentClaim? {
        guard let digest = item.review_guide?.value1.claim_digest else { return nil }
        return item.agent_claims.first {
            $0.label == AgentClaimLabels.reviewGuide && $0.digest == digest
        }
    }

    static func opensReviewStops(
        _ item: Components.Schemas.AttentionItem, ranking: DecisionActionRanking
    ) -> Bool {
        !isStale(item)
            && ([ranking.recommended, ranking.reviewing].contains(.open_pr)
                || ranking.principal.contains(.open_pr))
    }

    static func openingExcerpt(
        _ stop: Components.Schemas.ReviewStop
    ) -> Components.Schemas.ReviewExcerpt? {
        stop.excerpts.first { $0.side == .head && $0.text != nil }
    }

    @MainActor
    static func copyablePullRequestLink(_ item: Components.Schemas.AttentionItem) -> String? {
        guard item._type == .ready_for_final_review,
            let reference = item.pr_reference?.value1
        else { return nil }
        return DecisionModel.pullRequestURL(for: reference)?.absoluteString
    }

    static func isStale(_ item: Components.Schemas.AttentionItem) -> Bool {
        item._type == .ready_for_final_review && item.readiness_invalidation != nil
    }

    static func staleNotice(for item: Components.Schemas.AttentionItem) -> String? {
        guard isStale(item), let readiness = item.readiness?.value1 else { return nil }
        let was: String
        switch readiness._class {
        case .ready_clean: was = "clean"
        case .ready_degraded: was = "degraded"
        case .unknown: was = "of an unrecognized class"
        }
        let detail = item.readiness_detail?.value1
        guard let invalidation = item.readiness_invalidation?.value1 else { return nil }
        switch invalidation.reason {
        case .head_changed:
            return "The head changed after verification. The verdict below was \(was) at head "
                + "\(AttentionDisplay.shortRevision(invalidation.bound)); the head is now at "
                + "\(AttentionDisplay.shortRevision(invalidation.observed))."
        case .base_advanced, .retargeted, .identity_changed:
            return nil
        case .unknown:
            return "The verdict below was \(was) and is no longer current."
        }
    }

    static func filledAction(
        for item: Components.Schemas.AttentionItem, ranking: DecisionActionRanking,
        holdsPick: Bool = false
    ) -> Components.Schemas.Action? {
        guard !isStale(item), ranking.recommended != nil else { return nil }
        let picksFill =
            holdsPick && item._type == .finding_adjudication
            && ranking.principal.contains(.choose_alternative_route)
        return picksFill ? .choose_alternative_route : nil
    }

    static func readerPrimary(
        for item: Components.Schemas.AttentionItem, ranking: DecisionActionRanking
    ) -> Components.Schemas.Action? {
        guard item._type == .agent_question, ranking.recommended == nil else { return nil }
        let answers: [Components.Schemas.Action] = [.answer_and_retry, .answer_without_retry]
        guard let primary = answers.first(where: item.requested_decision.contains),
            ranking.principal.contains(primary),
            AttentionDisplay.confirmationConsequence(primary, for: item) == nil
        else { return nil }
        return primary
    }

    static func recommendationIsFilled(
        for item: Components.Schemas.AttentionItem, ranking: DecisionActionRanking,
        holdsPick: Bool
    ) -> Bool {
        ranking.recommended != nil
            && filledAction(for: item, ranking: ranking, holdsPick: holdsPick) == nil
    }

    static func overflowActions(
        for type: Components.Schemas.AttentionType
    ) -> Set<Components.Schemas.Action> {
        type == .spec_approval ? [.discuss] : []
    }

    static func foldsRoutineFacts(_ type: Components.Schemas.AttentionType) -> Bool {
        switch type {
        case .agent_question, .review_dispute:
            return true
        case .spec_approval, .execution_failure, .review_diminishing_returns,
            .review_contradiction, .review_configuration, .finding_adjudication,
            .ready_for_final_review, .publish_blocked, .task_proposal, .effect_proposal,
            .system_health, .blocked, .unknown:
            return false
        }
    }

    static let sharedModuleSet = DecisionCardModule.allCases

    static func forType(_ type: Components.Schemas.AttentionType) -> Self {
        switch type {
        case .ready_for_final_review:
            return .init(
                modules: [
                    .recommendation, .summary, .reviewGuide, .facts, .checklist, .factBlock,
                    .yieldChart, .outcomes, .claims, .evidence, .details,
                ],
                actionInsertionIndex: 6,
                reviewingActionInsertionIndex: 5,
                foldedModuleCount: 2)
        case .execution_failure:
            return .init(
                modules: [
                    .recommendation, .claims, .facts, .stageRail, .factBlock, .summary, .claims,
                    .evidence, .details,
                ],
                actionInsertionIndex: 4,
                reviewingActionInsertionIndex: nil,
                placesReadableClaimsInCard: true)
        case .review_dispute:
            return .init(
                modules: [
                    .comparison, .claims, .findingFacts, .factBlock, .facts, .summary, .claims, .evidence,
                    .details,
                ],
                actionInsertionIndex: 5,
                reviewingActionInsertionIndex: nil,
                leadsWithItsClaim: true)
        case .review_diminishing_returns:
            return .init(
                modules: [
                    .recommendation, .stopCause, .yieldChart, .facts, .factBlock, .summary,
                    .claims, .evidence, .details,
                ],
                actionInsertionIndex: 4,
                reviewingActionInsertionIndex: nil)
        case .finding_adjudication:
            return .init(
                modules: [
                    .findingFacts, .facts, .recommendation, .summary, .claims, .evidence,
                    .details,
                ],
                actionInsertionIndex: 3,
                reviewingActionInsertionIndex: nil)
        case .agent_question:
            return .init(
                modules: [
                    .recommendation, .agentQuestion, .facts, .foldedFacts, .factBlock, .summary,
                    .claims, .evidence, .details,
                ],
                actionInsertionIndex: 3,
                reviewingActionInsertionIndex: nil,
                foldedModuleCount: 1)
        case .spec_approval:
            return .init(
                modules: [
                    .recommendation, .summary, .specRevision, .specification, .facts, .factBlock,
                    .claims, .evidence, .details,
                ],
                actionInsertionIndex: 5,
                reviewingActionInsertionIndex: nil)
        case .task_proposal:
            return .init(
                modules: [
                    .recommendation, .claims, .facts, .factBlock, .summary, .claims, .evidence,
                    .details,
                ],
                actionInsertionIndex: 3,
                reviewingActionInsertionIndex: nil,
                placesReadableClaimsInCard: true)
        case .review_contradiction, .review_configuration,
            .publish_blocked, .effect_proposal:
            return .init(
                modules: [
                    .recommendation, .facts, .factBlock, .summary, .claims, .evidence, .details,
                ],
                actionInsertionIndex: 2,
                reviewingActionInsertionIndex: nil)
        case .system_health, .blocked, .unknown:
            return .init(
                modules: [.recommendation, .facts, .factBlock, .claims, .evidence, .details],
                actionInsertionIndex: 2,
                reviewingActionInsertionIndex: nil)
        }
    }
}

struct DecisionCardFoot: Equatable {
    enum Fold: Equatable {
        case evidence
        case recordedContext
        case identifiers
    }

    let aboveActions: [Fold]
    let underHairline: [Fold]

    init(
        evidenceClaims: [Components.Schemas.AgentClaim],
        attachments: Int,
        recordedContext: DecisionRecordedContext,
        identifierRows: [AttentionDisplay.BindingRow],
        onPage: Bool
    ) {
        aboveActions = evidenceClaims.isEmpty && attachments == 0 ? [] : [.evidence]
        var underHairline: [Fold] = []
        if !recordedContext.parts.isEmpty { underHairline.append(.recordedContext) }
        if !onPage, !identifierRows.isEmpty { underHairline.append(.identifiers) }
        self.underHairline = underHairline
    }
}

struct DecisionRecordedContext: Equatable {
    var hasReason = false
    var hasRunDetails = false
    var hasReviewYield = false
    var hasOutcomes = false
    var readingRows: [AttentionDisplay.BindingRow] = []
    var hasFactBlock = false
    var hasAgentSummary = false
    var hasReport = false

    var parts: [String] {
        var parts: [String] = []
        if hasReason { parts.append("reason") }
        if hasRunDetails { parts.append("run details") }
        if hasReviewYield { parts.append("review yield") }
        if hasOutcomes { parts.append("outcomes") }
        let readingParts = Set(readingRows.compactMap { Self.readingPart($0.label) })
        parts.append(contentsOf: Self.readingPartOrder.filter(readingParts.contains))
        if hasFactBlock { parts.append("facts") }
        if hasAgentSummary { parts.append("agent summary") }
        if hasReport { parts.append("report") }
        return parts
    }

    var summary: String { parts.joined(separator: " · ") }

    private static let readingPartOrder = ["posture", "readiness", "review rounds", "not offered here"]

    private static func readingPart(_ label: String) -> String? {
        if label == "Posture" { return "posture" }
        if label == "Readiness" || label.hasPrefix("Requirement ") || label.hasPrefix("Waiver ") {
            return "readiness"
        }
        if label.hasPrefix("Review Round ") || label == "Terminal Review" { return "review rounds" }
        if label == "Requested, Not Available Here" { return "not offered here" }
        return nil
    }
}

enum DecisionDisclosure: Hashable {
    case runDetails
    case otherAgents
    case recordedContext
    case questionOptions(Int)
    case claimSource(label: String, digest: String)

    static func claimSource(_ claim: Components.Schemas.AgentClaim) -> Self {
        .claimSource(label: claim.label, digest: claim.digest)
    }
}

struct DecisionFactPlacement: Equatable {
    static let foldedTitle = "Run and Binding Details"

    struct Fold: Equatable, Identifiable {
        enum Content: Equatable {
            case facts([AttentionDisplay.FactRow])
            case offers([AttentionDisplay.FactRow.Offer])
        }

        let disclosure: DecisionDisclosure
        let title: String
        let summary: String
        let content: Content

        var id: DecisionDisclosure { disclosure }
    }

    let visible: [AttentionDisplay.FactRow]
    let folded: [AttentionDisplay.FactRow]
    let folds: [Fold]

    init(
        _ item: Components.Schemas.AttentionItem,
        includesCommitPlan: Bool,
        now: Date,
        pools: [Components.Schemas.UsagePoolSnapshot],
        hosts: ExecutionHostNames = .init(),
        locale: Locale,
        timeZone: TimeZone
    ) {
        let notices: [AttentionDisplay.FactRow] =
            includesCommitPlan
            ? [item.commit_plan_notice?.value1].compactMap { $0 }.map {
                .init("Commit plan", AttentionDisplay.label($0))
            } : []
        if item._type == .execution_failure,
            let failure = AttentionDisplay.executionFailureFacts(
                item, now: now, pools: pools, hosts: hosts, locale: locale, timeZone: timeZone)
        {
            visible = failure.failure + notices
            folded = []
            folds = [
                Fold(
                    disclosure: .runDetails, title: "Run Details",
                    summary: Self.runDetailsSummary(failure.run), content: .facts(failure.run)),
                failure.otherAgents.flatMap { row -> Fold? in
                    guard case .offers(let offers) = row.form else { return nil }
                    return Fold(
                        disclosure: .otherAgents, title: row.label,
                        summary: Self.otherAgentsSummary(item.alternate_agents ?? [], pools: pools, now: now),
                        content: .offers(offers))
                },
            ].compactMap(\.self)
            return
        }
        let facts = AttentionDisplay.cardFacts(
            item, now: now, pools: pools, hosts: hosts, locale: locale, timeZone: timeZone)
        folds = []
        if DecisionCardComposition.foldsRoutineFacts(item._type) {
            visible = notices
            folded = facts
        } else {
            visible = facts + notices
            folded = []
        }
    }

    static func runDetailsSummary(_ rows: [AttentionDisplay.FactRow]) -> String {
        let named = rows.prefix(5).map { $0.label.lowercased() }
        let more = rows.count - named.count
        return (named + (more > 0 ? ["\(more) more"] : [])).joined(separator: " · ")
    }

    static func otherAgentsSummary(
        _ offers: [Components.Schemas.AlternateAgentOffer],
        pools: [Components.Schemas.UsagePoolSnapshot],
        now: Date
    ) -> String {
        let withQuota = offers.filter {
            AgentChoiceDisplay.hasQuotaLeft(for: $0.enrollment, pools: pools, now: now)
        }.count
        let offered = offers.count == 1 ? "1 enrollment" : "\(offers.count) enrollments"
        return "\(offered) · \(withQuota == 0 ? "none" : "\(withQuota)") with quota left"
    }
}

struct FindingCardPresentation: Equatable, Identifiable {
    static let disclosureTitle = "Evidence and Alternatives"

    struct RouteOption: Equatable {
        let route: Components.Schemas.AdjudicationRoute
        let label: String
        let consequence: String?
        let isProposed: Bool
    }

    let id: String

    let heading: String
    let message: String
    let title: AttributedString?
    let body: [SpecificationBlock]
    let producer: AttentionDisplay.AdjudicationProducerPresentation
    let route: String
    let rationale: String

    var modelBacked: Bool { producer.modelBacked }

    let qualities: String
    let evidence: [String]
    let daemonFacts: [AttentionDisplay.FactRow]
    let citedRules: [String]
    let assumptions: [String]
    let routeOptions: [RouteOption]
    let gatingQuestions: [String]

    static func cards(
        _ binding: Components.Schemas.FindingAdjudicationBinding
    ) -> [FindingCardPresentation] {
        binding.proposals.enumerated().map { index, proposal in
            FindingCardPresentation(proposal, number: index + 1, binding: binding)
        }
    }

    init(
        _ proposal: Components.Schemas.FindingAdjudicationProposal,
        number: Int,
        binding: Components.Schemas.FindingAdjudicationBinding
    ) {
        id = proposal.finding_id
        heading = "Finding \(number)"
        message = proposal.finding_message
        let finding = FindingPresentation(message: proposal.finding_message)
        title = finding.title
        body = finding.body
        producer = AttentionDisplay.adjudicationProducerPresentation(
            proposal.producer, confidence: proposal.confidence?.value1)
        route = AttentionDisplay.label(proposal.route)
        rationale = proposal.rationale
        qualities = [
            Self.quality(proposal.goal_relationship),
            proposal.confidence.map { "\(AttentionDisplay.label($0.value1)) confidence" },
            Self.quality(proposal.compatibility?.value1),
        ]
        .compactMap(\.self)
        .joined(separator: " · ")
        evidence = proposal.evidence

        var daemonFacts: [AttentionDisplay.FactRow] = [
            .init("Finding", proposal.finding_id, monospaced: true)
        ]
        if let location = proposal.finding_location?.value1 {
            daemonFacts.append(
                .init("Location", AttentionDisplay.findingLocation(location), monospaced: true))
        }
        daemonFacts += [
            .init("Run", binding.run_id, monospaced: true),
            .init("Round", "\(binding.round)", monospaced: true),
        ]
        self.daemonFacts = daemonFacts

        citedRules = proposal.cited_rules
        assumptions = proposal.assumptions
        routeOptions =
            proposal.offered_alternatives.isEmpty
            ? []
            : [
                RouteOption(
                    route: proposal.route, label: route, consequence: nil, isProposed: true)
            ]
                + proposal.offered_alternatives.filter { $0.route != .unknown }.map {
                    RouteOption(
                        route: $0.route, label: AttentionDisplay.label($0.route),
                        consequence: $0.consequence, isProposed: false)
                }
        gatingQuestions = proposal.open_questions
    }

    private static func quality(_ relationship: Components.Schemas.GoalRelationship) -> String {
        switch relationship {
        case .required: "Required by the goal"
        case .adjacent: "Adjacent to the goal"
        case .contradictory: "Contradicts the goal"
        case .unclear: "Goal relationship unclear"
        case .unknown: "Goal relationship unrecognized"
        }
    }

    private static func quality(
        _ compatibility: Components.Schemas.WorkUnitCompatibility?
    ) -> String {
        guard let compatibility else { return "compatibility not assessed" }
        return switch compatibility {
        case .allowed: "allowed in the work unit"
        case .work_unit_revision_required: "work-unit revision required"
        case .separate_work_required: "separate work required"
        case .human_decision_required: "human decision required"
        case .unknown: "compatibility unknown"
        }
    }

    var citedRulesKeyword: String { citedRules.count == 1 ? "Cited Rule" : "Cited Rules" }

    var gatingQuestionsKeyword: String {
        gatingQuestions.count == 1 ? "Open Question" : "Open Questions"
    }

    var messageAccessibilityLabel: String {
        message.isEmpty ? heading : "\(heading). \(message)"
    }

    var routeAccessibilityLabel: String {
        let producer = [producer.spokenKeyword, producer.sentence, producer.spokenConfidence]
            .compactMap(\.self)
            .joined(separator: ", ")
        return "\(heading) \(producer): \(route)"
    }

    var reasonSpokenName: String { "reason for \(heading)" }

    var disclosureAccessibilityLabel: String {
        [Self.disclosureTitle, heading, disclosureSummary].compactMap(\.self)
            .joined(separator: ", ")
    }

    var disclosureSummary: String? {
        let counts = [
            Self.count(evidence.count, "evidence", "evidence"),
            Self.count(routeOptions.count, "route", "routes"),
            Self.count(gatingQuestions.count, "question", "questions"),
        ]
        .compactMap(\.self)
        return counts.isEmpty ? nil : counts.joined(separator: " · ")
    }

    private static func count(_ count: Int, _ singular: String, _ plural: String) -> String? {
        count == 0 ? nil : "\(count) \(count == 1 ? singular : plural)"
    }

    static func reasonLineLimit(findingCount: Int) -> Int {
        findingCount <= 1 ? 2 : 1
    }

    static func selectionNotice(_ route: Components.Schemas.AdjudicationRoute) -> String {
        "Selected alternative: \(AttentionDisplay.label(route)). Accepting does not send it."
    }

    func selectionAccessibilityLabel(_ route: Components.Schemas.AdjudicationRoute) -> String {
        "\(heading). \(Self.selectionNotice(route))"
    }

    static func acceptanceScope(findingCount: Int) -> String {
        findingCount == 1
            ? "Accepting covers the proposed route for the one finding above."
            : "Accepting covers every proposed route above: all \(findingCount) findings."
    }
}

struct DecisionGraphicPresentations: Equatable {
    var stageRail: DecisionStageRailPresentation?
    var comparison: DecisionComparisonPresentation?
    var changeSummary: DecisionChangeSummaryPresentation?
    var attemptTimings: DecisionFactPresentation?
    var prominentClaimIndex: Int?

    init(
        stageRail: DecisionStageRailPresentation? = nil,
        comparison: DecisionComparisonPresentation? = nil,
        changeSummary: DecisionChangeSummaryPresentation? = nil,
        attemptTimings: DecisionFactPresentation? = nil,
        prominentClaimIndex: Int? = nil
    ) {
        self.stageRail = stageRail
        self.comparison = comparison
        self.changeSummary = changeSummary
        self.attemptTimings = attemptTimings
        self.prominentClaimIndex = prominentClaimIndex
    }
}

struct DecisionChecklistPresentation: Equatable {
    enum Result: Equatable, CaseIterable {
        case failed
        case waived
        case advisory
        case note
        case passed

        var accessibilityState: String {
            switch self {
            case .failed: "needs attention"
            case .waived: "waived"
            case .advisory: "advisory"
            case .note: "informational"
            case .passed: "passed"
            }
        }

        func countToken(_ count: Int) -> String {
            switch self {
            case .failed: "\(count) failed"
            case .waived: "\(count) waived"
            case .advisory: "\(count) advisory"
            case .note: count == 1 ? "1 note" : "\(count) notes"
            case .passed: "\(count) passed"
            }
        }
    }

    struct Row: Equatable, Identifiable {
        let label: String
        let value: String
        let result: Result
        var isStale = false

        var id: String { label }

        var accessibilityState: String { isStale ? "stale" : result.accessibilityState }
    }

    let verdict: Row?
    let rows: [Row]
    let priorVerdict: String?
    let countSummary: String
    let verdictLine: String
    let summary: String
    let accessibilitySummary: String

    var leadingRows: [Row] { rows.filter { $0.result != .passed } }
    var passedRows: [Row] { rows.filter { $0.result == .passed } }

    init?(_ item: Components.Schemas.AttentionItem) {
        var rows: [Row] = []
        var verdict: Row?
        let detail = item.readiness_detail?.value1
        let invalidation = item.readiness_invalidation?.value1
        let stale = invalidation != nil
        var priorVerdict: String?
        let verdictWord: String? = item.readiness.map {
            switch $0.value1._class {
            case .ready_clean: "Clean"
            case .ready_degraded: "Degraded"
            case .unknown: "Unknown"
            }
        }
        if stale {
            verdict = .init(label: "Verification verdict", value: "Stale", result: .failed)
            priorVerdict = verdictWord.map { "was \($0)" }
        } else if let verdictWord {
            verdict = .init(
                label: "Verification verdict",
                value: verdictWord,
                result: item.readiness?.value1._class == .ready_degraded ? .failed : .passed)
        } else if item._type == .ready_for_final_review {
            verdict = .init(label: "Verification verdict", value: "Unavailable", result: .failed)
        }
        if let detail {
            let head = "Head \(AttentionDisplay.shortRevision(detail.candidate_head))"
            let base =
                "Base \(detail.base.base_ref)@\(AttentionDisplay.shortRevision(detail.base.base_sha))"
            let moved = invalidation.map {
                "\(AttentionDisplay.shortRevision($0.bound)) → \(AttentionDisplay.shortRevision($0.observed))"
            }
            let value: String
            switch (invalidation?.reason, moved) {
            case (.head_changed?, let moved?):
                value = "Head \(moved) · \(base)"
            case (.base_advanced?, _), (.retargeted?, _), (.identity_changed?, _),
                (.head_changed?, nil), (.unknown?, _), (nil, _):
                value = "\(head) · \(base)"
            }
            rows.append(
                .init(
                    label: "Bound to", value: value, result: stale ? .failed : .passed,
                    isStale: stale))
            if let tip = detail.handoff_tip {
                var checked = "Tip \(AttentionDisplay.shortRevision(tip))"
                if let merge = detail.handoff_merge {
                    checked +=
                        " · verified on merge \(AttentionDisplay.shortRevision(merge.merge_sha)) of the head into it"
                }
                rows.append(.init(label: "Checked at", value: checked, result: .passed))
            }
        }
        if let invalidation {
            let movedCoordinateIsBound = detail != nil && invalidation.reason == .head_changed
            if !movedCoordinateIsBound {
                rows.append(
                    .init(
                        label: AttentionDisplay.label(invalidation.reason),
                        value:
                            "\(AttentionDisplay.shortRevision(invalidation.bound)) → "
                            + AttentionDisplay.shortRevision(invalidation.observed),
                        result: .failed, isStale: true))
            }
        }
        for requirement in detail?.requirements ?? [] {
            rows.append(Self.requirementRow(requirement))
        }
        if let scope = item.scope_decision?.value1 {
            rows.append(
                .init(
                    label: "Scope kept",
                    value:
                        "\(scope.paths.joined(separator: ", ")) left unchanged by operator decision; required work remains unmet",
                    result: .note))
        }
        if let notice = item.commit_plan_notice?.value1 {
            rows.append(
                .init(
                    label: "Commit plan",
                    value: AttentionDisplay.label(notice),
                    result: .note))
        }
        if let history = item.yield_history?.value1 {
            let unresolved = history.rounds.reduce(into: 0) { count, round in
                count += round.findings_ingested - round.fixed - round.declined - round.deferred
            }
            if unresolved > 0 {
                rows.append(
                    .init(
                        label: "Terminal review",
                        value: unresolved == 1
                            ? "1 finding unresolved" : "\(unresolved) findings unresolved",
                        result: .failed))
            } else {
                switch history.terminal_outcome {
                case .clean:
                    rows.append(.init(label: "Terminal review", value: "Clean", result: .passed))
                case .findings:
                    rows.append(
                        .init(
                            label: "Terminal review",
                            value: "Findings dispositioned",
                            result: .passed))
                case .unknown:
                    rows.append(.init(label: "Terminal review", value: "Unrecognized outcome", result: .note))
                }
            }
        }
        guard verdict != nil || !rows.isEmpty else { return nil }
        self.verdict = verdict
        self.rows = Result.allCases.flatMap { result in rows.filter { $0.result == result } }
        let countTokens = Result.allCases.compactMap { result -> String? in
            let count = rows.filter { $0.result == result && !$0.isStale }.count
            return count == 0 ? nil : result.countToken(count)
        }
        self.priorVerdict = priorVerdict
        let trailingTokens = [priorVerdict].compactMap { $0 } + countTokens
        countSummary = trailingTokens.joined(separator: " · ")
        let tokens = ([verdict?.value].compactMap { $0 } + trailingTokens)
        verdictLine = tokens.joined(separator: " · ")
        summary = "Readiness checklist: " + tokens.joined(separator: ", ") + "."
        accessibilitySummary =
            summary + " "
            + ([verdict].compactMap { $0 } + self.rows).map { row in
                "\(row.label): \(row.value), \(row.accessibilityState)"
            }.joined(separator: "; ") + "."
    }
}

extension DecisionChecklistPresentation {
    fileprivate static func requirementRow(
        _ requirement: Components.Schemas.ReadinessRequirement
    ) -> Row {
        let advisory = requirement.kind == .optional
        let label = advisory ? "\(requirement.requirement_key) (optional)" : requirement.requirement_key
        let state = AttentionDisplay.label(requirement.state)
        switch requirement.state {
        case .passed:
            return .init(label: label, value: state, result: .passed)
        case .not_applicable:
            return .init(label: label, value: state, result: .note)
        case .failed, .not_run, .unknown:
            if let waiver = requirement.waiver?.value1 {
                return .init(
                    label: label,
                    value:
                        "\(state), waived for \(waiver.dimension) by "
                        + AttentionDisplay.label(waiver.authority).lowercased()
                        + ", waiver \(waiver.id)",
                    result: .waived)
            }
            return .init(
                label: label, value: advisory ? "\(state) (advisory)" : state,
                result: advisory ? .advisory : .failed)
        }
    }
}

struct DecisionYieldPresentation: Equatable {
    struct Round: Equatable, Identifiable {
        let number: Int
        let newFindings: Int
        let recurringFindings: Int

        var id: Int { number }
        var total: Int { newFindings + recurringFindings }
        var text: String {
            total == 0
                ? "Round \(number): no findings"
                : "Round \(number): \(newFindings) new, \(recurringFindings) recurring"
        }
    }

    struct BarFill: Equatable {
        let new: Double
        let recurring: Double
    }

    let rounds: [Round]
    let accessibilityValue: String

    var drawsBars: Bool {
        rounds.count >= 2 && rounds.contains { $0.total > 0 }
    }

    func drawsBar(_ round: Round) -> Bool { drawsBars && round.total > 0 }

    var scale: Int { max(rounds.map(\.total).max() ?? 0, 1) }

    func barFill(_ round: Round) -> BarFill {
        .init(
            new: Double(round.newFindings) / Double(scale),
            recurring: Double(round.recurringFindings) / Double(scale))
    }

    init(rounds: [Round]) {
        self.rounds = rounds
        accessibilityValue = rounds.map(\.text).joined(separator: "; ") + "."
    }

    init?(_ item: Components.Schemas.AttentionItem) {
        guard let history = item.yield_history?.value1 else { return nil }
        self.init(
            rounds: history.rounds.map {
                .init(
                    number: $0.round,
                    newFindings: $0.new_findings,
                    recurringFindings: $0.recurring_findings)
            })
    }
}

struct DecisionComparisonPresentation: Equatable {
    struct Position: Equatable, Identifiable {
        let title: String
        let text: String

        var id: String { title }
    }

    let positions: [Position]
    let verifiableFacts: [DecisionFactPresentation.Fact]
    let summary: String

    init(
        positions: [Position],
        verifiableFacts: [DecisionFactPresentation.Fact]
    ) {
        self.positions = positions
        self.verifiableFacts = verifiableFacts
        let positionSummary = positions.map { "\($0.title): \($0.text)" }.joined(separator: "; ")
        summary = "Disputed positions: \(positionSummary)."
    }
}

struct DecisionChangeSummaryPresentation: Equatable {
    let text: String
    let summary: String

    init(text: String) {
        self.text = text
        summary = "Change summary: \(text)"
    }
}

struct DecisionFactPresentation: Equatable {
    struct Fact: Equatable, Identifiable {
        let label: String
        let value: String

        var id: String { label }
    }

    let title: String
    let facts: [Fact]
}

struct DecisionChangeRow: View {
    enum Measure: Equatable {
        case files(Int)
        case lines
    }

    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    let keyword: String
    let counts: DiffCounts
    let measure: Measure

    init(diff: Components.Schemas.DiffStats) {
        keyword = "Change"
        counts = AttentionDisplay.diffCounts(diff)
        measure = .files(diff.files_changed)
    }

    init(specification diff: Components.Schemas.SpecDiff, sinceVersion prior: Int) {
        keyword = "Change Since Version \(prior)"
        counts = .init(added: diff.lines_added, removed: diff.lines_removed)
        measure = .lines
    }

    var body: some View {
        let layout =
            dynamicTypeSize >= .accessibility1
            ? AnyLayout(VStackLayout(alignment: .leading, spacing: 3))
            : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 12))
        layout {
            KeywordLabel(text: keyword)
            if dynamicTypeSize < .accessibility1 {
                Spacer(minLength: 12)
            }
            Text("\(counts.text)\(trailing)")
                .font(FreesideFont.monoValue)
                .foregroundStyle(Color.ink)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(Text(spokenLabel))
    }

    private var trailing: String {
        switch measure {
        case .files(let count): " · \(AttentionDisplay.fileCount(count))"
        case .lines: " lines"
        }
    }

    var spokenLabel: String {
        switch measure {
        case .files(let count):
            "\(keyword): \(counts.spoken), \(AttentionDisplay.fileCount(count))"
        case .lines:
            "\(keyword): \(counts.added) lines added, \(counts.removed) removed"
        }
    }
}

struct DecisionChecklistModuleView: View {
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @ScaledMetric(relativeTo: .callout) private var markerDiameter: CGFloat = screenshotMetricBase(
        8, relativeTo: .callout)
    @State private var passedExpanded = false
    let presentation: DecisionChecklistPresentation

    private static let rowGap = DecisionCardComposition.Scale.moduleGap

    var body: some View {
        VStack(alignment: .leading, spacing: Self.rowGap) {
            KeywordLabel(text: "Readiness checklist")
            verdictLine
            ForEach(presentation.leadingRows) { row in
                checklistRow(row)
            }
            let passed = presentation.passedRows
            if !passed.isEmpty {
                SentenceDisclosure(
                    label: "\(passed.count) Passed",
                    summary: passedExpanded ? nil : passed.map(\.label).joined(separator: " · "),
                    isExpanded: $passedExpanded
                ) {
                    VStack(alignment: .leading, spacing: Self.rowGap) {
                        ForEach(passed) { row in
                            checklistRow(row)
                        }
                    }
                }
            }
        }
        .padding(.horizontal, 18)
        .padding(.vertical, 16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Color.itemBorder))
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(Text(presentation.accessibilitySummary))
    }

    @ViewBuilder private var verdictLine: some View {
        let layout =
            dynamicTypeSize >= .accessibility1
            ? AnyLayout(VStackLayout(alignment: .leading, spacing: 3))
            : AnyLayout(HStackLayout(alignment: .center, spacing: 10))
        layout {
            if let verdict = presentation.verdict {
                StateChip(
                    label: verdict.value, color: .ink,
                    cut: verdict.result == .failed ? .attention : .ink)
            }
            if !presentation.countSummary.isEmpty {
                Text(presentation.countSummary)
                    .font(FreesideFont.monoValue)
                    .foregroundStyle(Color.ink)
            }
        }
    }

    @ViewBuilder private func checklistRow(
        _ row: DecisionChecklistPresentation.Row
    ) -> some View {
        let needsReading = row.result == .failed || row.result == .waived
        let label = HStack(alignment: .center, spacing: 10) {
            Circle()
                .fill(needsReading ? Color.waxText : Color.ink)
                .frame(width: markerDiameter, height: markerDiameter)
            Text(row.label)
                .font(FreesideFont.factLabel)
                .foregroundStyle(Color.ink)
        }
        let value = Text(row.value)
            .font(FreesideFont.monoValue)
            .foregroundStyle(row.isStale ? Color.waxText : Color.ink)
        if FactRow.stacks(row.value, at: dynamicTypeSize) {
            VStack(alignment: .leading, spacing: 3) {
                label
                value.fixedSize(horizontal: false, vertical: true)
            }
        } else {
            HStack(alignment: .firstTextBaseline, spacing: 12) {
                label
                Spacer(minLength: 12)
                value.multilineTextAlignment(.trailing)
            }
        }
    }
}

struct DecisionYieldChartModuleView: View {
    @ScaledMetric(relativeTo: .caption) private var legendSwatch: CGFloat = 8
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    let presentation: DecisionYieldPresentation

    var body: some View {
        VStack(alignment: .leading, spacing: DecisionCardComposition.Scale.moduleGap) {
            KeywordLabel(text: Self.title)
            rounds
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(Text("Review yield"))
        .accessibilityValue(Text(presentation.accessibilityValue))
    }

    private static let title = "Review Yield"

    @ViewBuilder
    private var rounds: some View {
        ForEach(presentation.rounds) { round in
            VStack(alignment: .leading, spacing: 5) {
                let layout =
                    dynamicTypeSize.isAccessibilitySize
                    ? AnyLayout(VStackLayout(alignment: .leading, spacing: 3))
                    : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 12))
                layout {
                    Text("Round \(round.number)")
                        .font(FreesideFont.factLabel)
                        .foregroundStyle(Color.ink)
                    if !dynamicTypeSize.isAccessibilitySize { Spacer(minLength: 0) }
                    counts(round)
                        .font(FreesideFont.monoValue)
                        .foregroundStyle(Color.inkDim)
                }
                if presentation.drawsBar(round) {
                    let fill = presentation.barFill(round)
                    GeometryReader { geometry in
                        HStack(spacing: 0) {
                            Rectangle()
                                .fill(Color.accentBorder)
                                .frame(width: geometry.size.width * fill.new)
                            Rectangle()
                                .fill(Color.waxText)
                                .frame(width: geometry.size.width * fill.recurring)
                        }
                        .clipShape(Capsule())
                    }
                    .frame(height: 8)
                }
            }
        }
        if presentation.drawsBars {
            HStack(spacing: 16) {
                legendToken(color: .accentBorder, text: "new findings")
                legendToken(color: .waxText, text: "recurring")
            }
        }
    }

    private func counts(_ round: DecisionYieldPresentation.Round) -> Text {
        round.total == 0
            ? Text("no findings")
            : Text(
                "\(Text("\(round.newFindings) new").foregroundStyle(Color.accentText)) · \(Text("\(round.recurringFindings) recurring").foregroundStyle(Color.waxText))"
            )
    }

    private func legendToken(color: Color, text: String) -> some View {
        HStack(spacing: 6) {
            Circle()
                .fill(color)
                .frame(width: legendSwatch, height: legendSwatch)
            Text(text)
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.inkDim)
        }
    }
}

struct DecisionComparisonModuleView: View {
    let presentation: DecisionComparisonPresentation
    var carriesInfo = false
    var rendersInteractiveControls = true

    var body: some View {
        VStack(alignment: .leading, spacing: DecisionCardComposition.Scale.sectionGap) {
            ForEach(Array(presentation.positions.enumerated()), id: \.element.id) { index, position in
                VStack(alignment: .leading, spacing: DecisionCardComposition.Scale.moduleGap) {
                    UnverifiedLabel(
                        text: position.title, carriesInfo: carriesInfo && index == 0,
                        rendersInteractiveControls: rendersInteractiveControls)
                    QuoteBlock {
                        Text(position.text)
                            .font(FreesideFont.statement)
                            .foregroundStyle(Color.ink)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .accessibilityElement(children: .ignore)
                    .accessibilityAddTraits(.isStaticText)
                    .accessibilityLabel(Text("\(position.title): \(position.text)"))
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

struct StageRail: View {
    enum LabelStyle {
        case full
        case compact
    }

    @ScaledMetric(relativeTo: .body) private var connectorLength: CGFloat = 44
    @ScaledMetric(relativeTo: .body) private var compactConnectorLength: CGFloat = 14
    let title: String?
    let presentation: DecisionStageRailPresentation
    let axis: Axis
    var showsSummaryText = true
    var labelStyle: LabelStyle = .full

    var body: some View {
        rail
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(Text(presentation.summary))
    }

    private var rail: some View {
        VStack(alignment: .leading, spacing: 12) {
            if let title {
                Text(title)
                    .font(FreesideFont.title)
            }
            switch (axis, labelStyle) {
            case (.vertical, _):
                verticalRail
            case (.horizontal, .full):
                horizontalRail
            case (.horizontal, .compact):
                compactHorizontalRail
            }
            if showsSummaryText || presentation.entries.isEmpty {
                Text(presentation.summary)
                    .font(FreesideFont.callout)
                    .foregroundStyle(Color.inkDim)
            }
        }
    }

    private var verticalRail: some View {
        VStack(alignment: .leading, spacing: 0) {
            ForEach(Array(presentation.entries.enumerated()), id: \.element.id) { index, entry in
                HStack(alignment: .top, spacing: 12) {
                    VStack(spacing: 0) {
                        marker(entry.state)
                        if index < presentation.entries.count - 1 {
                            Rectangle()
                                .fill(Color.milestoneConnector)
                                .frame(width: 2, height: connectorLength)
                                .accessibilityHidden(true)
                        }
                    }
                    entryLabel(entry)
                }
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(Text(entry.accessibilityLabel))
            }
        }
    }

    private var horizontalRail: some View {
        HStack(alignment: .top, spacing: 0) {
            ForEach(Array(presentation.entries.enumerated()), id: \.element.id) { index, entry in
                VStack(spacing: 6) {
                    HStack(spacing: 0) {
                        Rectangle()
                            .fill(index == 0 ? Color.clear : Color.milestoneConnector)
                            .frame(height: 2)
                        marker(entry.state)
                        Rectangle()
                            .fill(
                                index == presentation.entries.count - 1
                                    ? Color.clear : Color.milestoneConnector
                            )
                            .frame(height: 2)
                    }
                    entryLabel(entry)
                        .multilineTextAlignment(.center)
                }
                .frame(maxWidth: .infinity)
            }
        }
    }

    private var compactHorizontalRail: some View {
        HStack(spacing: 0) {
            ForEach(Array(presentation.entries.enumerated()), id: \.element.id) { index, entry in
                if index > 0 {
                    Rectangle()
                        .fill(Color.milestoneConnector)
                        .frame(width: compactConnectorLength, height: 2)
                        .accessibilityHidden(true)
                }
                marker(entry.state)
                    .help(entry.accessibilityLabel)
            }
        }
    }

    @ViewBuilder
    private func marker(_ state: DecisionStageRailPresentation.State) -> some View {
        switch state {
        case .completed:
            ChronologyMarker(isCurrent: false)
        case .current:
            ChronologyMarker(isCurrent: true)
        case .failed, .pending:
            Circle()
                .fill(state == .failed ? Color.waxText : Color.milestoneConnector)
                .frame(width: ChronologyMarker.diameter, height: ChronologyMarker.diameter)
                .accessibilityHidden(true)
        }
    }

    private func entryLabel(_ entry: DecisionStageRailPresentation.Entry) -> some View {
        let emphasized = entry.state == .current || entry.state == .failed
        return Text(entry.title)
            .font(FreesideFont.railTitle(emphasized: emphasized))
            .foregroundStyle(entry.state == .failed ? Color.waxText : emphasized ? Color.ink : Color.inkDim)
            .frame(maxWidth: axis == .horizontal ? .infinity : nil, alignment: .leading)
    }
}
